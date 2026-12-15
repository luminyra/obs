package oteltick

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/luminyra/obs/telemetry"
	"github.com/luminyra/tick"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

type setup struct {
	ins    *telemetry.Instruments
	reader *sdkmetric.ManualReader
	spans  *tracetest.SpanRecorder
}

func newSetup(t *testing.T) setup {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	spans := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	t.Cleanup(func() {
		_ = mp.Shutdown(context.Background())
		_ = tp.Shutdown(context.Background())
	})
	return setup{telemetry.New(telemetry.WithMeterProvider(mp), telemetry.WithTracerProvider(tp)), reader, spans}
}

// points returns, by metric name and attribute set, the counter values and
// histogram counts.
func (s setup) points(t *testing.T) map[string]map[attribute.Distinct]float64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := s.reader.Collect(t.Context(), &rm); err != nil {
		t.Fatal(err)
	}
	out := map[string]map[attribute.Distinct]float64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			out[m.Name] = map[attribute.Distinct]float64{}
			switch d := m.Data.(type) {
			case metricdata.Sum[int64]:
				for _, p := range d.DataPoints {
					out[m.Name][p.Attributes.Equivalent()] = float64(p.Value)
				}
			case metricdata.Histogram[float64]:
				for _, p := range d.DataPoints {
					out[m.Name][p.Attributes.Equivalent()] = float64(p.Count)
				}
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
	s := newSetup(t)
	var passed []tick.Event
	observe := Observe(s.ins, func(e tick.Event) { passed = append(passed, e) })
	now := time.Now()
	observe(tick.Event{Job: "sync", Scheduled: now, Started: now.Add(2 * time.Second), Duration: time.Second, Outcome: tick.Succeeded})
	observe(tick.Event{Job: "sync", Scheduled: now, Started: now, Duration: time.Second, Outcome: tick.Failed, Err: errors.New("down")})
	observe(tick.Event{Job: "sync", Scheduled: now, Outcome: tick.Overlapped})
	observe(tick.Event{Job: "sync", Scheduled: now, Outcome: tick.ClaimedElsewhere})
	if len(passed) != 4 {
		t.Fatalf("next saw %d events, want 4", len(passed))
	}
	got := s.points(t)
	job := JobKey.String("sync")
	for outcome, want := range map[string]float64{"succeeded": 1, "failed": 1, "overlapped": 1, "claimed_elsewhere": 1} {
		if v := got["tick.runs"][set(job, OutcomeKey.String(outcome))]; v != want {
			t.Errorf("tick.runs %s = %v, want %v", outcome, v, want)
		}
	}
	if v := got["tick.run.duration"][set(job, OutcomeKey.String("succeeded"))]; v != 1 {
		t.Errorf("tick.run.duration succeeded count = %v, want 1", v)
	}
	if _, ok := got["tick.run.duration"][set(job, OutcomeKey.String("overlapped"))]; ok {
		t.Error("an occurrence that never started has a duration")
	}
	if v := got["tick.run.delay"][set(job)]; v != 2 {
		t.Errorf("tick.run.delay count = %v, want 2", v)
	}
	// A nil next is allowed.
	Observe(s.ins, nil)(tick.Event{Job: "sync", Outcome: tick.Canceled})
}

func TestOutcomeName(t *testing.T) {
	for o, want := range map[tick.Outcome]string{tick.Succeeded: "succeeded", tick.TimedOut: "timed_out", tick.Canceled: "canceled", -1: "unknown", 99: "unknown"} {
		if got := OutcomeName(o); got != want {
			t.Errorf("OutcomeName(%d) = %q, want %q", o, got, want)
		}
	}
}

func TestJob(t *testing.T) {
	s := newSetup(t)
	ran := make(chan error, 4)
	failure := errors.New("catalog down")
	calls := 0
	job := Job(s.ins, tick.Job{Name: "catalog.sync", Schedule: tick.Every(10 * time.Millisecond), Run: func(context.Context) error {
		calls++
		if calls == 1 {
			ran <- failure
			return failure
		}
		ran <- nil
		return nil
	}})
	sched := &tick.Scheduler{Observe: Observe(s.ins, nil)}
	sched.Add(job)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- sched.Run(ctx) }()
	<-ran
	<-ran
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	ended := s.spans.Ended()
	if len(ended) < 2 {
		t.Fatalf("got %d spans, want at least 2", len(ended))
	}
	first := ended[0]
	if first.Name() != "catalog.sync" || first.Status().Code != codes.Error || first.Parent().IsValid() {
		t.Errorf("first span = %q, status %v, parent %v", first.Name(), first.Status().Code, first.Parent())
	}
	attrs := attribute.NewSet(first.Attributes()...)
	if v, _ := attrs.Value(JobKey); v.AsString() != "catalog.sync" {
		t.Errorf("tick.job = %q", v.AsString())
	}
	if v, ok := attrs.Value(ScheduledKey); !ok || v.AsString() == "" {
		t.Error("no tick.scheduled")
	}
	if ended[1].Status().Code == codes.Error {
		t.Error("a successful run's span has status Error")
	}
	if got := s.points(t)["tick.runs"][set(JobKey.String("catalog.sync"), OutcomeKey.String("failed"))]; got != 1 {
		t.Errorf("failed runs = %v, want 1", got)
	}
}

func TestJobNilRun(t *testing.T) {
	s := newSetup(t)
	if got := Job(s.ins, tick.Job{Name: "empty"}); got.Run != nil {
		t.Error("Job gave a nil Run a body")
	}
	if got := Handler(s.ins, "empty", tick.Handler{}); got.Run != nil {
		t.Error("Handler gave a nil Run a body")
	}
}

func TestHandler(t *testing.T) {
	s := newSetup(t)
	var saw tick.Firing
	h := Handler(s.ins, "reminder", tick.Handler{Run: func(ctx context.Context, f tick.Firing) error {
		saw = f
		return nil
	}})
	if err := h.Run(t.Context(), tick.Firing{Entry: tick.Entry{ID: "r-1", Handler: "reminder"}}); err != nil {
		t.Fatal(err)
	}
	if saw.Entry.ID != "r-1" {
		t.Fatalf("handler saw %+v", saw)
	}
	ended := s.spans.Ended()
	if len(ended) != 1 || ended[0].Name() != "reminder" {
		t.Fatalf("spans = %v", ended)
	}
	attrs := attribute.NewSet(ended[0].Attributes()...)
	if v, _ := attrs.Value(EntryKey); v.AsString() != "r-1" {
		t.Errorf("tick.entry = %q", v.AsString())
	}
	if _, ok := attrs.Value(ScheduledKey); ok {
		t.Error("tick.scheduled outside a scheduled run")
	}
}
