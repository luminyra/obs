package otelhail

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/luminyra/hail"
	"github.com/luminyra/obs/telemetry"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

type setup struct {
	ins    *telemetry.Instruments
	tp     *sdktrace.TracerProvider
	reader *sdkmetric.ManualReader
	spans  *tracetest.SpanRecorder
}

func newSetup(t *testing.T) setup {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	spans := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()); _ = tp.Shutdown(context.Background()) })
	return setup{telemetry.New(telemetry.WithMeterProvider(mp), telemetry.WithTracerProvider(tp)), tp, reader, spans}
}

func TestPropagation(t *testing.T) {
	s := newSetup(t)
	ctx, span := s.tp.Tracer("test").Start(t.Context(), "change")
	headers := map[string]string{}
	Inject(s.ins)(ctx, headers)
	span.End()
	if headers["traceparent"] == "" {
		t.Fatalf("Inject wrote %v", headers)
	}
	got := trace.SpanContextFromContext(Extract(s.ins)(context.Background(), headers))
	if got.TraceID() != span.SpanContext().TraceID() || got.SpanID() != span.SpanContext().SpanID() || !got.IsRemote() {
		t.Errorf("Extract = %v, want the span of %v", got, span.SpanContext())
	}
}

func TestMiddleware(t *testing.T) {
	s := newSetup(t)
	answer := error(nil)
	h := Middleware(s.ins)(func(ctx context.Context, d hail.Delivery) error {
		if !trace.SpanFromContext(ctx).SpanContext().IsValid() {
			t.Error("the handler's context has no span")
		}
		return answer
	})
	d := hail.Delivery{Event: hail.Event{ID: "e-1", Tenant: "app-1", Type: "user.created"}, Endpoint: hail.Endpoint{URL: "https://hooks.example.com/in"}, Attempt: 2}
	if err := h(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	answer = &hail.StatusError{Code: 503}
	if err := h(t.Context(), d); !errors.Is(err, answer) {
		t.Fatalf("err = %v", err)
	}
	answer = context.DeadlineExceeded
	_ = h(t.Context(), hail.Delivery{Endpoint: hail.Endpoint{URL: "::bad"}})
	answer = errors.New("connection refused")
	_ = h(t.Context(), d)

	ended := s.spans.Ended()
	if len(ended) != 4 {
		t.Fatalf("got %d spans, want 4", len(ended))
	}
	ok := ended[0]
	if ok.Name() != "deliver user.created" || ok.SpanKind() != trace.SpanKindClient || ok.Status().Code == codes.Error {
		t.Errorf("span = %q %v %v", ok.Name(), ok.SpanKind(), ok.Status())
	}
	attrs := attribute.NewSet(ok.Attributes()...)
	for key, want := range map[attribute.Key]string{IDKey: "e-1", TenantKey: "app-1", TypeKey: "user.created", ServerKey: "hooks.example.com"} {
		if v, _ := attrs.Value(key); v.AsString() != want {
			t.Errorf("%s = %q, want %q", key, v.AsString(), want)
		}
	}
	if v, _ := attrs.Value(AttemptKey); v.AsInt64() != 2 {
		t.Errorf("attempt = %d", v.AsInt64())
	}
	for i, want := range []string{"503", "context.DeadlineExceeded", "_OTHER"} {
		span := ended[i+1]
		attrs := attribute.NewSet(span.Attributes()...)
		if v, _ := attrs.Value("error.type"); v.AsString() != want || span.Status().Code != codes.Error {
			t.Errorf("span %d error.type = %q, status %v, want %q", i+1, v.AsString(), span.Status().Code, want)
		}
	}
	failed := attribute.NewSet(ended[1].Attributes()...)
	if v, _ := failed.Value(StatusKey); v.AsInt64() != 503 {
		t.Errorf("status code = %d", v.AsInt64())
	}
	if ended[2].Name() != "deliver" {
		t.Errorf("untyped span name = %q", ended[2].Name())
	}
	untyped := attribute.NewSet(ended[2].Attributes()...)
	if _, ok := untyped.Value(ServerKey); ok {
		t.Error("server.address from an invalid URL")
	}
}

func TestMiddlewarePanic(t *testing.T) {
	s := newSetup(t)
	h := Middleware(s.ins)(func(context.Context, hail.Delivery) error { panic("boom") })
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic was swallowed")
			}
		}()
		_ = h(t.Context(), hail.Delivery{})
	}()
	ended := s.spans.Ended()
	if len(ended) != 1 || ended[0].Status().Code != codes.Error {
		t.Fatalf("spans = %v", ended)
	}
	attrs := attribute.NewSet(ended[0].Attributes()...)
	if kind, _ := attrs.Value("error.type"); kind.AsString() != "panic" {
		t.Errorf("error.type = %q, want panic", kind.AsString())
	}
}

// A panic with an error keeps the error's chain.
func TestPanicErrorChain(t *testing.T) {
	cause := errors.New("cause")
	err := panicError(cause)
	if !errors.Is(err, cause) || !errors.Is(err, errPanic) || errorType(err) != "panic" {
		t.Fatal(err)
	}
	if err := panicError("boom"); err.Error() != "panic: boom" {
		t.Fatal(err)
	}
}

func TestOnOutcome(t *testing.T) {
	s := newSetup(t)
	var passed int
	on := OnOutcome(s.ins, func(context.Context, hail.Outcome) { passed++ })
	created := time.Now().Add(-time.Minute)
	ev := hail.Event{Type: "user.created", CreatedAt: created}
	on(t.Context(), hail.Outcome{Event: ev, Result: hail.Delivered, Attempt: 1, Duration: time.Second})
	on(t.Context(), hail.Outcome{Event: ev, Result: hail.Failed, Attempt: 1, Duration: time.Second})
	on(t.Context(), hail.Outcome{Event: ev, Result: hail.Expired, Attempt: 9, Duration: time.Second})
	on(t.Context(), hail.Outcome{Event: ev, Result: hail.Filtered})
	OnOutcome(s.ins, nil)(t.Context(), hail.Outcome{Event: hail.Event{Type: "user.created"}, Result: hail.Discarded})
	if passed != 4 {
		t.Errorf("next saw %d outcomes, want 4", passed)
	}

	var rm metricdata.ResourceMetrics
	if err := s.reader.Collect(t.Context(), &rm); err != nil {
		t.Fatal(err)
	}
	counts := map[string]map[string]int64{}
	for _, m := range rm.ScopeMetrics[0].Metrics {
		counts[m.Name] = map[string]int64{}
		add := func(set attribute.Set, n int64) {
			if v, _ := set.Value(TypeKey); v.AsString() != "user.created" {
				t.Errorf("%s has type %q", m.Name, v.AsString())
			}
			result, _ := set.Value(ResultKey)
			counts[m.Name][result.AsString()] = n
		}
		switch d := m.Data.(type) {
		case metricdata.Sum[int64]:
			for _, p := range d.DataPoints {
				add(p.Attributes, p.Value)
			}
		case metricdata.Histogram[float64]:
			for _, p := range d.DataPoints {
				add(p.Attributes, int64(p.Count))
			}
		}
	}
	want := map[string]map[string]int64{
		"hail.events":           {"delivered": 1, "failed": 1, "expired": 1, "filtered": 1, "discarded": 1},
		"hail.attempt.duration": {"delivered": 1, "failed": 1, "expired": 1},
		"hail.event.age":        {"delivered": 1, "expired": 1},
	}
	for name, results := range want {
		for result, n := range results {
			if counts[name][result] != n {
				t.Errorf("%s %s = %d, want %d", name, result, counts[name][result], n)
			}
		}
		if len(counts[name]) != len(results) {
			t.Errorf("%s has results %v, want %v", name, counts[name], results)
		}
	}
}
