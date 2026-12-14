package otelmoor_test

import (
	"context"
	"fmt"
	"time"

	"github.com/luminyra/moor"
	"github.com/luminyra/obs/otelmoor"
	"github.com/luminyra/obs/telemetry"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// Record a server's events, then read the connection gauge as a metrics
// backend would. A real server calls Observe for each event.
func ExampleNew() {
	reader := sdkmetric.NewManualReader()
	ins := telemetry.New(telemetry.WithMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))))

	var server *moor.Server
	m := otelmoor.New(ins, otelmoor.Config{
		Platforms: []string{"ios", "android", "web"},
		Stats:     func() moor.Stats { return server.Stats() },
	})
	server = &moor.Server{Observe: m.Observe}

	ios := moor.Identity{User: "ada", Device: "phone", Platform: "ios"}
	m.Observe(moor.Event{Kind: moor.Connected, Transport: "ws", Identity: ios})
	m.Observe(moor.Event{Kind: moor.Connected, Transport: "tcp", Identity: ios})
	m.Observe(moor.Event{Kind: moor.Disconnected, Transport: "tcp", Identity: ios, Duration: time.Minute})

	var rm metricdata.ResourceMetrics
	_ = reader.Collect(context.Background(), &rm)
	for _, mt := range rm.ScopeMetrics[0].Metrics {
		if mt.Name == "moor.connections" {
			for _, p := range mt.Data.(metricdata.Gauge[int64]).DataPoints {
				transport, _ := p.Attributes.Value(otelmoor.TransportKey)
				platform, _ := p.Attributes.Value(otelmoor.PlatformKey)
				fmt.Println(transport.AsString(), platform.AsString(), p.Value)
			}
		}
	}
	// Output: ws ios 1
}
