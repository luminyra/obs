package telemetry

import (
	"context"
	"runtime/debug"
	"testing"

	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func TestRecordRuntime(t *testing.T) {
	defer debug.SetMemoryLimit(debug.SetMemoryLimit(1 << 40))
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	defer mp.Shutdown(context.Background())
	if err := RecordRuntime(mp); err != nil {
		t.Fatal(err)
	}
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &rm); err != nil {
		t.Fatal(err)
	}
	got := map[string][]metricdata.DataPoint[int64]{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if sum, ok := m.Data.(metricdata.Sum[int64]); ok {
				got[m.Name] = sum.DataPoints
			}
		}
	}
	for _, name := range []string{"go.memory.used", "go.memory.limit", "go.memory.allocated", "go.memory.allocations",
		"go.memory.gc.goal", "go.goroutine.count", "go.processor.limit", "go.config.gogc"} {
		points := got[name]
		if len(points) == 0 || points[0].Value <= 0 {
			t.Errorf("%s = %+v", name, points)
		}
	}
	if n := len(got["go.memory.used"]); n != 2 {
		t.Errorf("go.memory.used has %d points, want stack and other", n)
	}
	if v := got["go.memory.limit"][0].Value; v != 1<<40 {
		t.Errorf("go.memory.limit = %d", v)
	}
}

// Without a memory limit, go.memory.limit is left out.
func TestRecordRuntimeWithoutLimit(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	defer mp.Shutdown(context.Background())
	if err := RecordRuntime(mp); err != nil {
		t.Fatal(err)
	}
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &rm); err != nil {
		t.Fatal(err)
	}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if sum, ok := m.Data.(metricdata.Sum[int64]); m.Name == "go.memory.limit" && ok && len(sum.DataPoints) > 0 {
				t.Errorf("go.memory.limit = %+v", sum.DataPoints)
			}
		}
	}
}
