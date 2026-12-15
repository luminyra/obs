package oteltide_test

import (
	"context"
	"fmt"

	"github.com/luminyra/obs/oteltide"
	"github.com/luminyra/obs/telemetry"
	"github.com/luminyra/tide"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

type Approval struct{}

// Count an approval's transitions, then read them as a backend would.
func ExampleObserve() {
	reader := sdkmetric.NewManualReader()
	ins := telemetry.New(telemetry.WithMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))))

	engine, _ := tide.New(tide.NewMemoryStore(), tide.Config{Observe: oteltide.Observe(ins, nil)})
	approvals := tide.MustRegister(engine, tide.Spec[Approval]{
		Kind:    "approval",
		States:  []tide.State{"pending", "approved"},
		Initial: "pending",
		Final:   []tide.State{"approved"},
		Events:  []tide.Event{{Name: "approve", From: []tide.State{"pending"}, To: "approved"}},
	})
	ctx := context.Background()
	p, _ := approvals.Start(ctx, tide.Start[Approval]{Key: "deploy-42"})
	_, _ = approvals.Fire(ctx, p.ID, "approve", tide.Change[Approval]{})

	var rm metricdata.ResourceMetrics
	_ = reader.Collect(ctx, &rm)
	for _, m := range rm.ScopeMetrics[0].Metrics {
		for _, p := range m.Data.(metricdata.Sum[int64]).DataPoints {
			state, _ := p.Attributes.Value(oteltide.StateKey)
			if m.Name == "tide.transitions" {
				state, _ = p.Attributes.Value(oteltide.ToKey)
			}
			fmt.Println(m.Name, state.AsString(), p.Value)
		}
	}
	// Unordered output:
	// tide.processes.started pending 1
	// tide.transitions approved 1
	// tide.processes.finished approved 1
}
