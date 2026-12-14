package otelresil_test

import (
	"context"
	"errors"
	"fmt"

	"github.com/luminyra/obs/otelresil"
	"github.com/luminyra/obs/telemetry"
	"github.com/luminyra/resil"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// Guard a breaker so that its calls are counted by outcome, then read the
// counts as a metrics backend would.
func ExampleMetrics_Guard() {
	reader := sdkmetric.NewManualReader()
	ins := telemetry.New(telemetry.WithMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))))
	m := otelresil.New(ins)

	breaker, err := m.NewBreaker("payments", resil.BreakerConfig{Failures: 2})
	if err != nil {
		panic(err)
	}
	payments := m.Guard("payments", breaker)
	ctx := context.Background()
	for range 4 {
		_ = payments.Do(ctx, func(context.Context) error { return errors.New("gateway down") })
	}

	var rm metricdata.ResourceMetrics
	_ = reader.Collect(ctx, &rm)
	for _, sm := range rm.ScopeMetrics {
		for _, mt := range sm.Metrics {
			if mt.Name != "resil.calls" {
				continue
			}
			for _, p := range mt.Data.(metricdata.Sum[int64]).DataPoints {
				outcome, _ := p.Attributes.Value(otelresil.OutcomeKey)
				reason, _ := p.Attributes.Value(otelresil.ReasonKey)
				fmt.Println(outcome.AsString(), reason.AsString(), p.Value)
			}
		}
	}
	// Unordered output:
	// error  2
	// rejected open 2
}
