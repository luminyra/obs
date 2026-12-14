package otelmemo_test

import (
	"context"
	"fmt"

	"github.com/luminyra/memo"
	"github.com/luminyra/obs/otelmemo"
	"github.com/luminyra/obs/telemetry"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// Observe a cache, then read its hit counter as a metrics backend would.
func ExampleObserve() {
	reader := sdkmetric.NewManualReader()
	ins := telemetry.New(telemetry.WithMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))))

	prices, _ := memo.New(memo.Config[string, int]{
		Capacity: 100,
		Loader: func(_ context.Context, skus []string) (map[string]int, error) {
			return map[string]int{skus[0]: 1999}, nil
		},
	})
	if _, err := otelmemo.Observe(ins, "prices", prices); err != nil {
		panic(err)
	}
	ctx := context.Background()
	for range 4 {
		prices.Get(ctx, "tea")
	}

	var rm metricdata.ResourceMetrics
	_ = reader.Collect(ctx, &rm)
	for _, m := range rm.ScopeMetrics[0].Metrics {
		if m.Name == "cache.requests" {
			for _, p := range m.Data.(metricdata.Sum[int64]).DataPoints {
				result, _ := p.Attributes.Value(otelmemo.ResultKey)
				fmt.Println(result.AsString(), p.Value)
			}
		}
	}
	// Unordered output:
	// hit 3
	// miss 1
}
