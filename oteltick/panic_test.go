package oteltick_test

import (
	"context"
	"errors"
	"testing"

	"github.com/luminyra/obs/oteltick"
	"github.com/luminyra/obs/telemetry"
	"github.com/luminyra/tick"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// The scheduler recovers a panicking job, so the program goes on and the
// span of the run must end, with the panic as its error.
func TestPanicEndsSpan(t *testing.T) {
	recorder := tracetest.NewSpanRecorder()
	ins := telemetry.New(telemetry.WithTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))))
	cause := errors.New("boom")
	job := oteltick.Job(ins, tick.Job{Name: "job", Run: func(context.Context) error { panic(cause) }})
	handler := oteltick.Handler(ins, "handler", tick.Handler{Run: func(context.Context, tick.Firing) error { panic(cause) }})
	for _, run := range []func(){
		func() { _ = job.Run(t.Context()) },
		func() { _ = handler.Run(t.Context(), tick.Firing{}) },
	} {
		func() {
			defer func() {
				if v := recover(); v != cause {
					t.Errorf("recovered %v, want the job's own panic", v)
				}
			}()
			run()
		}()
	}
	spans := recorder.Ended()
	if len(spans) != 2 {
		t.Fatalf("%d of %d spans ended", len(spans), len(recorder.Started()))
	}
	for _, s := range spans {
		if s.Status().Code != codes.Error || s.Status().Description != "panic: boom" {
			t.Errorf("%s: status %+v", s.Name(), s.Status())
		}
	}
}
