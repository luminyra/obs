package oteltick_test

import (
	"context"
	"fmt"
	"time"

	"github.com/luminyra/obs/oteltick"
	"github.com/luminyra/obs/telemetry"
	"github.com/luminyra/tick"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// Trace and count the runs of a job, then read them as a backend would.
func Example() {
	reader := sdkmetric.NewManualReader()
	spans := tracetest.NewSpanRecorder()
	ins := telemetry.New(
		telemetry.WithMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))),
		telemetry.WithTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))),
	)

	ctx, cancel := context.WithCancel(context.Background())
	runs := 0
	s := &tick.Scheduler{Observe: oteltick.Observe(ins, nil)}
	s.Add(oteltick.Job(ins, tick.Job{
		Name:     "catalog.sync",
		Schedule: tick.Every(10 * time.Millisecond),
		Run: func(context.Context) error {
			if runs++; runs == 3 {
				cancel()
			}
			return nil
		},
	}))
	_ = s.Run(ctx)

	fmt.Println(spans.Ended()[0].Name())
	var rm metricdata.ResourceMetrics
	_ = reader.Collect(context.Background(), &rm)
	for _, m := range rm.ScopeMetrics[0].Metrics {
		if m.Name == "tick.runs" {
			for _, p := range m.Data.(metricdata.Sum[int64]).DataPoints {
				outcome, _ := p.Attributes.Value(oteltick.OutcomeKey)
				fmt.Println(outcome.AsString(), p.Value)
			}
		}
	}
	// Output:
	// catalog.sync
	// succeeded 3
}
