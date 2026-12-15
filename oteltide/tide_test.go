package oteltide

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/luminyra/obs/telemetry"
	"github.com/luminyra/tide"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

type approval struct{}

var spec = tide.Spec[approval]{
	Kind:     "approval",
	States:   []tide.State{"pending", "approved", "expired"},
	Initial:  "pending",
	Final:    []tide.State{"approved", "expired"},
	Timeouts: map[tide.State]time.Duration{"pending": time.Hour},
	Events: []tide.Event{
		{Name: "approve", From: []tide.State{"pending"}, To: "approved"},
		{Name: "expire", From: []tide.State{"pending"}, To: "expired", On: tide.Deadline},
	},
}

func counters(t *testing.T, reader *sdkmetric.ManualReader) map[string]map[attribute.Distinct]int64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &rm); err != nil {
		t.Fatal(err)
	}
	out := map[string]map[attribute.Distinct]int64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			out[m.Name] = map[attribute.Distinct]int64{}
			for _, p := range m.Data.(metricdata.Sum[int64]).DataPoints {
				out[m.Name][p.Attributes.Equivalent()] = p.Value
			}
		}
	}
	return out
}

func set(kv ...attribute.KeyValue) attribute.Distinct {
	as := attribute.NewSet(kv...)
	return as.Equivalent()
}

func TestObserve(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	spans := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()); _ = tp.Shutdown(context.Background()) })
	ins := telemetry.New(telemetry.WithMeterProvider(mp), telemetry.WithTracerProvider(tp))

	var mu sync.Mutex
	now := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	var passed int
	engine, err := tide.New(tide.NewMemoryStore(), tide.Config{Now: clock, Observe: Observe(ins, func(context.Context, tide.Transition) { passed++ })})
	if err != nil {
		t.Fatal(err)
	}
	approvals := tide.MustRegister(engine, spec)

	ctx, span := tp.Tracer("test").Start(t.Context(), "request")
	p, err := approvals.Start(ctx, tide.Start[approval]{Key: "deploy-42"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := approvals.Fire(ctx, p.ID, "approve", tide.Change[approval]{}); err != nil {
		t.Fatal(err)
	}
	span.End()
	// A second process expires untraced.
	if _, err := approvals.Start(t.Context(), tide.Start[approval]{Key: "deploy-43"}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	now = now.Add(2 * time.Hour)
	mu.Unlock()
	if n, err := engine.Sweep(t.Context()); err != nil || n != 1 {
		t.Fatalf("Sweep = %d, %v", n, err)
	}
	if passed != 4 {
		t.Errorf("next saw %d transitions, want 4", passed)
	}

	kind := KindKey.String("approval")
	got := counters(t, reader)
	if v := got["tide.processes.started"][set(kind, StateKey.String("pending"))]; v != 2 {
		t.Errorf("started = %d, want 2", v)
	}
	if v := got["tide.transitions"][set(kind, EventKey.String("approve"), FromKey.String("pending"), ToKey.String("approved"), TriggerKey.String("signal"))]; v != 1 {
		t.Errorf("approve transitions = %d, want 1", v)
	}
	if v := got["tide.transitions"][set(kind, EventKey.String("expire"), FromKey.String("pending"), ToKey.String("expired"), TriggerKey.String("deadline"))]; v != 1 {
		t.Errorf("expire transitions = %d, want 1", v)
	}
	for _, state := range []string{"approved", "expired"} {
		if v := got["tide.processes.finished"][set(kind, StateKey.String(state))]; v != 1 {
			t.Errorf("finished %s = %d, want 1", state, v)
		}
	}

	ended := spans.Ended()
	if len(ended) != 1 {
		t.Fatalf("got %d spans, want 1", len(ended))
	}
	events := ended[0].Events()
	if len(events) != 2 || events[0].Name != "tide.start" || events[1].Name != "tide.transition" {
		t.Fatalf("span events = %+v", events)
	}
	attrs := attribute.NewSet(events[1].Attributes...)
	if v, _ := attrs.Value(IDKey); v.AsString() != p.ID {
		t.Errorf("tide.process.id = %q, want %q", v.AsString(), p.ID)
	}
	if v, _ := attrs.Value(ProcessKey); v.AsString() != "deploy-42" {
		t.Errorf("tide.process.key = %q", v.AsString())
	}
	if v, _ := attrs.Value(VersionKey); v.AsInt64() != 2 {
		t.Errorf("tide.process.version = %d, want 2", v.AsInt64())
	}
}

func TestObserveNilNext(t *testing.T) {
	ins := telemetry.New()
	Observe(ins, nil)(t.Context(), tide.Transition{Kind: "approval", To: "pending"})
}
