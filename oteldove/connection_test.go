package oteldove

import (
	"errors"
	"maps"
	"sync/atomic"
	"testing"

	"github.com/luminyra/obs/telemetry"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

type fakeConn struct{ up atomic.Bool }

func (c *fakeConn) IsConnected() bool { return c.up.Load() }

func connected(t *testing.T, reader *sdkmetric.ManualReader) []metricdata.DataPoint[int64] {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &rm); err != nil {
		t.Fatal(err)
	}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name == "messaging.client.connected" {
				return m.Data.(metricdata.Gauge[int64]).DataPoints
			}
		}
	}
	return nil
}

func TestObserveConnection(t *testing.T) {
	ins, _, reader := recorded(t)
	conn := &fakeConn{}
	reg, err := ObserveConnection(ins, "nats", conn)
	if err != nil {
		t.Fatal(err)
	}
	for _, up := range []bool{false, true, false} {
		conn.up.Store(up)
		points := connected(t, reader)
		if len(points) != 1 || (points[0].Value == 1) != up {
			t.Fatalf("connected %v recorded as %+v", up, points)
		}
		if v, _ := points[0].Attributes.Value("messaging.system"); v.AsString() != "nats" {
			t.Fatalf("messaging.system = %q", v.AsString())
		}
	}
	if err := reg.Unregister(); err != nil {
		t.Fatal(err)
	}
	if points := connected(t, reader); len(points) != 0 {
		t.Fatalf("still recorded after Unregister: %+v", points)
	}
}

// Connections with a name of their own do not hide each other's outage.
func TestObserveConnections(t *testing.T) {
	ins, _, reader := recorded(t)
	events, jobs := &fakeConn{}, &fakeConn{}
	events.up.Store(true)
	for name, conn := range map[string]*fakeConn{"events": events, "jobs": jobs} {
		if _, err := ObserveConnection(ins, "nats", conn, attribute.String("messaging.client.id", name)); err != nil {
			t.Fatal(err)
		}
	}
	got := map[string]int64{}
	for _, p := range connected(t, reader) {
		system, _ := p.Attributes.Value("messaging.system")
		name, _ := p.Attributes.Value("messaging.client.id")
		got[system.AsString()+" "+name.AsString()] = p.Value
	}
	if want := map[string]int64{"nats events": 1, "nats jobs": 0}; !maps.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

type noGauge struct{ noop.MeterProvider }

func (noGauge) Meter(string, ...metric.MeterOption) metric.Meter { return noGaugeMeter{} }

type noGaugeMeter struct{ noop.Meter }

func (noGaugeMeter) Int64ObservableGauge(string, ...metric.Int64ObservableGaugeOption) (metric.Int64ObservableGauge, error) {
	return nil, errors.New("no gauge")
}

func TestObserveConnectionInstrumentError(t *testing.T) {
	if _, err := ObserveConnection(telemetry.New(telemetry.WithMeterProvider(noGauge{})), "nats", &fakeConn{}); err == nil {
		t.Fatal("no error")
	}
}
