package oteldove

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/luminyra/dove"
	"github.com/luminyra/errs"
	"github.com/luminyra/obs/telemetry"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/trace"
)

type publishFunc func(context.Context, ...dove.Message) error

func (f publishFunc) Publish(ctx context.Context, msgs ...dove.Message) error { return f(ctx, msgs...) }

type atomicSpy struct {
	normal, atomic int
	msgs           []dove.Message
	err            error
}

func (p *atomicSpy) Publish(_ context.Context, msgs ...dove.Message) error {
	p.normal++
	p.msgs = msgs
	return p.err
}
func (p *atomicSpy) PublishAtomic(_ context.Context, msgs ...dove.Message) error {
	p.atomic++
	p.msgs = msgs
	return p.err
}

func TestDovePublishBatchAndPropagation(t *testing.T) {
	ins, spans, _ := recorded(t)
	if Publisher(ins, nil) != nil {
		t.Fatal("nil publisher")
	}
	ctx, parent := ins.TracerProvider().Tracer("checkout").Start(t.Context(), "order")
	defer parent.End()
	member, _ := baggage.NewMember("tenant", "west")
	bag, _ := baggage.New(member)
	ctx = baggage.ContextWithBaggage(ctx, bag)
	raw := &atomicSpy{}
	p := Publisher(ins, raw)
	h := map[string]string{"tenant-local": "tenant", "Traceparent": "old", "Tracestate": "vendor=stale", "Baggage": "old=one"}
	orig := maps.Clone(h)
	msgs := []dove.Message{{Topic: "orders", ID: "one", Headers: h}, {Topic: "orders", ID: "two", Headers: h}}
	if err := p.(dove.AtomicPublisher).PublishAtomic(ctx, msgs...); err != nil {
		t.Fatal(err)
	}
	if raw.normal != 0 || raw.atomic != 1 || len(raw.msgs) != 2 || !maps.Equal(h, orig) {
		t.Fatal(raw, h)
	}
	for _, m := range raw.msgs {
		if m.Headers["traceparent"] == "" || m.Headers["baggage"] != "tenant=west" || len(m.Headers) != 3 || m.Headers["tenant-local"] != "tenant" {
			t.Fatal(m.Headers)
		}
	}
	raw.msgs[0].Headers["private"] = "1"
	if raw.msgs[1].Headers["private"] != "" {
		t.Fatal("batch records shared a header map")
	}
	ended := spans.Ended()[0]
	attrs := attribute.NewSet(ended.Attributes()...)
	if ended.Name() != "send orders" || ended.SpanKind() != trace.SpanKindProducer || ended.Parent().SpanID() != parent.SpanContext().SpanID() {
		t.Fatal(ended)
	}
	if count, _ := attrs.Value("messaging.batch.message_count"); count.AsInt64() != 2 || attrs.HasValue("messaging.message.id") || attrs.HasValue("messaging.system") {
		t.Fatal(attrs)
	}
	if err := p.Publish(ctx, dove.Message{Topic: "one"}, dove.Message{Topic: "two"}); err != nil {
		t.Fatal(err)
	}
	if s := spans.Ended()[1]; s.Name() != "send" || slices.ContainsFunc(s.Attributes(), func(k attribute.KeyValue) bool { return k.Key == "messaging.destination.name" }) {
		t.Fatal(s)
	}
	if err := p.Publish(ctx); err != nil || raw.msgs != nil {
		t.Fatal(err, raw.msgs)
	}
	raw.err = errors.New("atomic failure")
	if err := p.(dove.AtomicPublisher).PublishAtomic(ctx, dove.Message{Topic: "one", ID: "known"}); err != raw.err {
		t.Fatal(err)
	}
	s := spans.Ended()[3]
	attrs = attribute.NewSet(s.Attributes()...)
	if id, _ := attrs.Value("messaging.message.id"); id.AsString() != "known" || s.Status().Code != codes.Error || len(s.Events()) != 1 {
		t.Fatal(s)
	}
	only := Publisher(ins, publishFunc(func(context.Context, ...dove.Message) error { panic("send") }))
	if _, ok := only.(dove.AtomicPublisher); ok {
		t.Fatal("claimed unsupported capability")
	}
	func() {
		defer func() {
			if recover() != "send" {
				t.Fatal("panic changed")
			}
		}()
		_ = only.Publish(ctx, dove.Message{})
	}()
	if spans.Ended()[4].Status().Code != codes.Error {
		t.Fatal("failed span")
	}
}

func TestDoveMiddlewareRecordsDurationsAndErrors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ins, spans, reader := recorded(t)
		ctx, ambient := ins.TracerProvider().Tracer("local").Start(t.Context(), "worker")
		defer ambient.End()
		msg := dove.Message{Topic: "jobs", ID: "job-id", Headers: map[string]string{"Traceparent": "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01", "Baggage": "tenant=west"}}
		fail := errors.New("bad payload")
		for _, result := range []string{"success", "error", "panic", "cancel"} {
			handler := Middleware(ins)(func(h context.Context, _ dove.Message) error {
				if baggage.FromContext(h).Member("tenant").Value() != "west" {
					t.Fatal("baggage missing")
				}
				synctest.Sleep(time.Second)
				switch result {
				case "error":
					return fail
				case "panic":
					panic(fail)
				}
				return nil
			})
			if result == "cancel" {
				c, cancel := context.WithCancel(ctx)
				cancel()
				ctx = c
			}
			func() {
				defer func() {
					if v := recover(); (result == "panic") != (v == fail) {
						t.Fatalf("recovered %v on %s", v, result)
					}
				}()
				err := handler(ctx, msg)
				if (result == "error") != (err == fail) {
					t.Fatal(err)
				}
			}()
		}
		for i, s := range spans.Ended() {
			if s.Name() != "process jobs" || s.SpanKind() != trace.SpanKindConsumer || !s.Parent().IsRemote() || s.Parent().SpanID().String() != "00f067aa0ba902b7" || len(s.Links()) != 1 || s.Links()[0].SpanContext.SpanID() != ambient.SpanContext().SpanID() {
				t.Fatal(s)
			}
			if (s.Status().Code == codes.Error) != (i == 1 || i == 2) {
				t.Fatal(s.Status())
			}
			attrs := attribute.NewSet(s.Attributes()...)
			kind, _ := attrs.Value("error.type")
			if want := []string{"", "_OTHER", "panic", ""}[i]; kind.AsString() != want {
				t.Fatalf("error.type = %q, want %q", kind.AsString(), want)
			}
		}
		var rm metricdata.ResourceMetrics
		if err := reader.Collect(t.Context(), &rm); err != nil {
			t.Fatal(err)
		}
		want := map[string]int64{"success": 2, "error": 2}
		var n int
		for _, scope := range rm.ScopeMetrics {
			for _, m := range scope.Metrics {
				switch m.Name {
				case "messaging.process.count":
					n++
					ds := m.Data.(metricdata.Sum[int64]).DataPoints
					if len(ds) != 2 {
						t.Fatal(ds)
					}
					for _, d := range ds {
						result, _ := d.Attributes.Value("messaging.process.result")
						if d.Value != want[result.AsString()] || d.Attributes.HasValue("messaging.message.id") {
							t.Fatal(d)
						}
					}
				case "messaging.process.duration":
					n++
					if m.Unit != "s" {
						t.Fatal(m.Unit)
					}
					for _, d := range m.Data.(metricdata.Histogram[float64]).DataPoints {
						result, _ := d.Attributes.Value("messaging.process.result")
						if int64(d.Count) != want[result.AsString()] || d.Sum != float64(d.Count) || d.Attributes.HasValue("messaging.system") {
							t.Fatal(d)
						}
					}
				}
			}
		}
		if n != 2 {
			t.Fatal(rm)
		}
	})
}

func TestDoveMemoryGroupAndConcurrentPublish(t *testing.T) {
	ins, spans, reader := recorded(t)
	b := dove.NewMemory()
	defer b.Close()
	p := Publisher(ins, b)
	src, err := b.Subscribe("jobs", "workers")
	if err != nil {
		t.Fatal(err)
	}
	// Redeliver one message before starting the consumer so its span records
	// the transport's second attempt alongside the fresh concurrent messages.
	if err := p.Publish(t.Context(), dove.Message{Topic: "jobs", ID: "retry"}); err != nil {
		t.Fatal(err)
	}
	first, err := src.Fetch(t.Context(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if err := first[0].Nack(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
	delivered := make(chan string, 17)
	c := dove.NewConsumer(src, func(_ context.Context, m dove.Message) error { delivered <- m.ID; return nil }, dove.ConsumerConfig{Middleware: []dove.Middleware{Middleware(ins)}})
	if err := c.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	h := map[string]string{"user": "same"}
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			if err := p.Publish(t.Context(), dove.Message{Topic: "jobs", Headers: h}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	for range 17 {
		if id := <-delivered; id == "" {
			t.Fatal("missing generated identity")
		}
	}
	if err := c.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(h) != 1 {
		t.Fatal(h)
	}
	var n int
	for _, s := range spans.Ended() {
		attrs := attribute.NewSet(s.Attributes()...)
		system, _ := attrs.Value("messaging.system")
		if system.AsString() != "memory" {
			t.Fatal(system, s)
		}
		if s.SpanKind() == trace.SpanKindConsumer {
			group, _ := attrs.Value("messaging.consumer.group.name")
			attempt, _ := attrs.Value("messaging.message.delivery_count")
			id, _ := attrs.Value("messaging.message.id")
			want := int64(1)
			if id.AsString() == "retry" {
				want = 2
			}
			if group.AsString() != "workers" || attempt.AsInt64() != want || id.AsString() == "" || !s.Parent().IsValid() {
				t.Fatal(s)
			}
			n++
		}
	}
	if n != 17 {
		t.Fatal(n)
	}
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &rm); err != nil {
		t.Fatal(err)
	}
	for _, scope := range rm.ScopeMetrics {
		for _, metric := range scope.Metrics {
			if metric.Name == "messaging.process.count" {
				points := metric.Data.(metricdata.Sum[int64]).DataPoints
				if len(points) != 1 || points[0].Value != 17 {
					t.Fatal(points)
				}
				attrs := points[0].Attributes
				system, _ := attrs.Value("messaging.system")
				group, _ := attrs.Value("messaging.consumer.group.name")
				template, _ := attrs.Value("messaging.destination.template")
				if system.AsString() != "memory" || group.AsString() != "workers" || template.AsString() != "jobs" ||
					attrs.HasValue("messaging.message.delivery_count") || attrs.HasValue("messaging.destination.name") {
					t.Fatal(attrs)
				}
			}
		}
	}
}

func TestDoveCustomPropagator(t *testing.T) {
	ins := telemetry.New(telemetry.WithPropagator(propagation.Baggage{}))
	out := &atomicSpy{}
	p := Publisher(ins, out)
	if err := p.Publish(t.Context(), dove.Message{Headers: map[string]string{"traceparent": "leave", "baggage": "stale=one"}}); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(out.msgs[0].Headers, map[string]string{"traceparent": "leave"}) {
		t.Fatal(out.msgs[0].Headers)
	}
	handler := Middleware(ins)(func(ctx context.Context, m dove.Message) error {
		if trace.SpanContextFromContext(ctx).IsValid() {
			t.Fatal("unconfigured trace extraction")
		}
		return nil
	})
	if err := handler(t.Context(), dove.Message{}); err != nil {
		t.Fatal(err)
	}
}

type systemPublisher struct {
	dove.Publisher
	system string
}

func (p systemPublisher) System() string { return p.system }

// A publisher that reports its system, such as a decorator, sets
// messaging.system even when its type is not one oteldove knows.
func TestDovePublisherReportedSystem(t *testing.T) {
	ins, spans, _ := recorded(t)
	inner := publishFunc(func(context.Context, ...dove.Message) error { return nil })
	if err := Publisher(ins, systemPublisher{inner, "custom"}).Publish(t.Context(), dove.Message{Topic: "orders"}); err != nil {
		t.Fatal(err)
	}
	attrs := attribute.NewSet(spans.Ended()[0].Attributes()...)
	if system, _ := attrs.Value("messaging.system"); system.AsString() != "custom" {
		t.Fatal(attrs)
	}
}

func TestDoveErrorType(t *testing.T) {
	for _, tt := range []struct {
		err  error
		want string
	}{
		{errs.Wrap(errors.New("refused"), "dove: publish", errs.Code.Attr("DOVE_UNSUPPORTED")), "DOVE_UNSUPPORTED"},
		{fmt.Errorf("publish: %w", context.DeadlineExceeded), "context.DeadlineExceeded"},
		{context.Canceled, "context.Canceled"},
		{fmt.Errorf("%w: %v", errPanic, "boom"), "panic"},
		{errors.New("bad payload"), "_OTHER"},
	} {
		if got := errorType(tt.err); got != tt.want {
			t.Errorf("%v: %s, want %s", tt.err, got, tt.want)
		}
	}
}

// A traced publisher reports the system of the one it wraps, so a second
// decorator sees it too.
func TestDovePublisherPassesSystemOn(t *testing.T) {
	ins, spans, _ := recorded(t)
	inner := Publisher(ins, systemPublisher{publishFunc(func(context.Context, ...dove.Message) error { return nil }), "custom"})
	if err := Publisher(ins, inner).Publish(t.Context(), dove.Message{Topic: "orders"}); err != nil {
		t.Fatal(err)
	}
	for _, s := range spans.Ended() {
		attrs := attribute.NewSet(s.Attributes()...)
		if system, _ := attrs.Value("messaging.system"); system.AsString() != "custom" {
			t.Fatal(s.Attributes())
		}
	}
}

// Concrete topics, which often carry IDs, stay on the spans: the metrics
// keep one series however many topics a handler sees.
func TestDoveMetricsLeaveOutTopics(t *testing.T) {
	ins, spans, reader := recorded(t)
	handler := Middleware(ins)(func(context.Context, dove.Message) error { return nil })
	for _, topic := range []string{"users.1", "users.2", "users.3"} {
		if err := handler(t.Context(), dove.Message{Topic: topic}); err != nil {
			t.Fatal(err)
		}
	}
	for i, s := range spans.Ended() {
		attrs := attribute.NewSet(s.Attributes()...)
		name, _ := attrs.Value("messaging.destination.name")
		if want := fmt.Sprintf("users.%d", i+1); name.AsString() != want || s.Name() != "process "+want {
			t.Fatal(s.Name(), s.Attributes())
		}
	}
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &rm); err != nil {
		t.Fatal(err)
	}
	var n int
	for _, scope := range rm.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != "messaging.process.count" {
				continue
			}
			n++
			points := m.Data.(metricdata.Sum[int64]).DataPoints
			if len(points) != 1 || points[0].Value != 3 || points[0].Attributes.HasValue("messaging.destination.name") {
				t.Fatal(points)
			}
		}
	}
	if n != 1 {
		t.Fatal(rm)
	}
}

// A panic with an error keeps the error's chain.
func TestDovePanicErrorChain(t *testing.T) {
	cause := errors.New("cause")
	err := panicError(cause)
	if !errors.Is(err, cause) || !errors.Is(err, errPanic) || errorType(err) != "panic" {
		t.Fatal(err)
	}
	if err := panicError("boom"); err.Error() != "panic: boom" {
		t.Fatal(err)
	}
}
