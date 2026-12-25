package oteldove

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/luminyra/dove"
	"github.com/luminyra/errs"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

type requestFunc func(context.Context, dove.Message) (dove.Message, error)

func (f requestFunc) Request(ctx context.Context, req dove.Message) (dove.Message, error) {
	return f(ctx, req)
}

// A traced request over an Exchange reaches a traced responder: the client
// span is the parent of the server span, and the outcome of each request is
// on its span and in the duration histogram.
func TestDoveRequestAndResponder(t *testing.T) {
	ins, spans, reader := recorded(t)
	if Requester(ins, nil) != nil {
		t.Fatal("nil requester")
	}
	x := dove.NewExchange(dove.ExchangeConfig{})
	t.Cleanup(func() { _ = x.Close() })
	calls, err := x.Answer("users.get", "users")
	if err != nil {
		t.Fatal(err)
	}
	responder := dove.NewResponder(calls, func(ctx context.Context, req dove.Message) (dove.Message, error) {
		if !trace.SpanContextFromContext(ctx).IsValid() {
			t.Error("handler without a span")
		}
		if string(req.Payload) == "missing" {
			return dove.Message{}, errs.New("no such user", errs.Code.Attr("NOT_FOUND"))
		}
		return dove.Message{Payload: []byte("ada")}, nil
	}, dove.ResponderConfig{Middleware: []dove.Middleware{ResponderMiddleware(ins)}})
	if err := responder.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = responder.Close() })

	r := Requester(ins, x)
	if r.(interface{ System() string }).System() != "memory" {
		t.Fatal("system not passed on")
	}
	ctx, parent := ins.TracerProvider().Tracer("gateway").Start(t.Context(), "command")
	defer parent.End()
	h := map[string]string{"tenant": "west", "Traceparent": "stale"}
	reply, err := r.Request(ctx, dove.Message{Topic: "users.get", ID: "req-1", Headers: h, Payload: []byte("7")})
	if err != nil || string(reply.Payload) != "ada" || len(h) != 2 || h["Traceparent"] != "stale" {
		t.Fatal(reply, err, h)
	}
	_, remote := r.Request(ctx, dove.Message{Topic: "users.get", Payload: []byte("missing")})
	if code, _ := errs.Code.From(remote); !errors.Is(remote, dove.ErrRemote) || code != "NOT_FOUND" {
		t.Fatal(remote)
	}
	if _, err := r.Request(ctx, dove.Message{Topic: "nobody"}); !errors.Is(err, dove.ErrNoResponders) {
		t.Fatal(err)
	}
	expired, cancel := context.WithTimeout(ctx, time.Nanosecond)
	defer cancel()
	<-expired.Done()
	if _, err := r.Request(expired, dove.Message{Topic: "users.get"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if err := responder.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}

	var clients, servers []sdktrace.ReadOnlySpan
	for _, s := range spans.Ended() {
		switch s.SpanKind() {
		case trace.SpanKindClient:
			clients = append(clients, s)
		case trace.SpanKindServer:
			servers = append(servers, s)
		}
	}
	if len(clients) != 4 || len(servers) != 2 {
		t.Fatalf("%d client and %d server spans", len(clients), len(servers))
	}
	for i, want := range []struct {
		name, errorType string
		remote          bool
	}{
		{"request users.get", "", false},
		{"request users.get", "NOT_FOUND", true},
		{"request nobody", "DOVE_NO_RESPONDERS", false},
		{"request users.get", "context.DeadlineExceeded", false},
	} {
		s := clients[i]
		attrs := attribute.NewSet(s.Attributes()...)
		op, _ := attrs.Value("messaging.operation.name")
		opType, _ := attrs.Value("messaging.operation.type")
		system, _ := attrs.Value("messaging.system")
		kind, _ := attrs.Value("error.type")
		remote, _ := attrs.Value("dove.error.remote")
		if s.Name() != want.name || op.AsString() != "request" || opType.AsString() != "send" || system.AsString() != "memory" ||
			s.Parent().SpanID() != parent.SpanContext().SpanID() || kind.AsString() != want.errorType || remote.AsBool() != want.remote ||
			(s.Status().Code == codes.Error) != (want.errorType != "") {
			t.Fatalf("span %d: %s %v %v", i, s.Name(), s.Attributes(), s.Status())
		}
		if dest, _ := attrs.Value("messaging.destination.name"); "request "+dest.AsString() != want.name {
			t.Fatal(s.Attributes())
		}
		if id, _ := attrs.Value("messaging.message.id"); (i == 0) != (id.AsString() == "req-1") {
			t.Fatal(s.Attributes())
		}
	}
	for i, s := range servers {
		attrs := attribute.NewSet(s.Attributes()...)
		group, _ := attrs.Value("messaging.consumer.group.name")
		system, _ := attrs.Value("messaging.system")
		if s.Name() != "process users.get" || group.AsString() != "users" || system.AsString() != "memory" ||
			s.Parent().SpanID() != clients[i].SpanContext().SpanID() || !s.Parent().IsRemote() || (s.Status().Code == codes.Error) != (i == 1) {
			t.Fatalf("server span %d: %v %v", i, s.Attributes(), s.Parent())
		}
	}

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &rm); err != nil {
		t.Fatal(err)
	}
	var points []metricdata.HistogramDataPoint[float64]
	for _, scope := range rm.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name == "messaging.client.operation.duration" {
				if m.Unit != "s" {
					t.Fatal(m.Unit)
				}
				points = m.Data.(metricdata.Histogram[float64]).DataPoints
			}
		}
	}
	got := map[string]bool{}
	for _, d := range points {
		if !slices.Equal(d.Bounds, durationBuckets) {
			t.Fatalf("bounds = %v", d.Bounds)
		}
		kind, _ := d.Attributes.Value("error.type")
		remote, _ := d.Attributes.Value("dove.error.remote")
		got[kind.AsString()] = remote.AsBool()
		if d.Count != 1 || d.Attributes.HasValue("messaging.message.id") || d.Attributes.HasValue("messaging.destination.name") {
			t.Fatal(d)
		}
	}
	if len(got) != 4 || !got["NOT_FOUND"] || got["DOVE_NO_RESPONDERS"] || got[""] {
		t.Fatal(got)
	}
}

// A panicking requester fails its span and keeps panicking.
func TestDoveRequesterPanic(t *testing.T) {
	ins, spans, _ := recorded(t)
	r := Requester(ins, requestFunc(func(context.Context, dove.Message) (dove.Message, error) { panic("lost") }))
	if r.(interface{ System() string }).System() != "" {
		t.Fatal("invented a system")
	}
	func() {
		defer func() {
			if recover() != "lost" {
				t.Fatal("panic changed")
			}
		}()
		_, _ = r.Request(t.Context(), dove.Message{Topic: "users.get"})
	}()
	s := spans.Ended()[0]
	attrs := attribute.NewSet(s.Attributes()...)
	if kind, _ := attrs.Value("error.type"); kind.AsString() != "panic" || s.Status().Code != codes.Error || attrs.HasValue("messaging.system") {
		t.Fatal(s.Attributes())
	}
}
