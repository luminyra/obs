package otelmoor

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/moor"
	"github.com/luminyra/obs/telemetry"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func setup(t *testing.T, cfg Config) (*Metrics, func() map[string]float64) {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })
	m := New(telemetry.New(telemetry.WithMeterProvider(mp)), cfg)
	return m, func() map[string]float64 {
		var rm metricdata.ResourceMetrics
		if err := reader.Collect(t.Context(), &rm); err != nil {
			t.Fatal(err)
		}
		out := map[string]float64{}
		key := func(name string, set attribute.Set) string {
			var parts []string
			for _, kv := range set.ToSlice() {
				parts = append(parts, string(kv.Key)+"="+kv.Value.String())
			}
			return name + "{" + strings.Join(parts, ",") + "}"
		}
		for _, sm := range rm.ScopeMetrics {
			for _, mt := range sm.Metrics {
				switch d := mt.Data.(type) {
				case metricdata.Sum[int64]:
					for _, p := range d.DataPoints {
						out[key(mt.Name, p.Attributes)] = float64(p.Value)
					}
				case metricdata.Gauge[int64]:
					for _, p := range d.DataPoints {
						out[key(mt.Name, p.Attributes)] = float64(p.Value)
					}
				case metricdata.Histogram[float64]:
					for _, p := range d.DataPoints {
						out[key(mt.Name, p.Attributes)+".count"] = float64(p.Count)
						out[key(mt.Name, p.Attributes)+".sum"] = p.Sum
					}
				}
			}
		}
		return out
	}
}

func expect(t *testing.T, got, want map[string]float64) {
	t.Helper()
	for k, v := range want {
		if g, ok := got[k]; !ok || g != v {
			keys := make([]string, 0, len(got))
			for k := range got {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			t.Errorf("%s = %v (present %v), want %v\nrecorded:\n  %s", k, g, ok, v, strings.Join(keys, "\n  "))
		}
	}
}

func TestObserve(t *testing.T) {
	m, collect := setup(t, Config{
		Platforms: []string{"ios", "web"},
		Stats:     func() moor.Stats { return moor.Stats{Connections: 3, Pending: 2} },
	})
	id := func(p string) moor.Identity { return moor.Identity{User: "u", Platform: p} }
	for _, e := range []moor.Event{
		{Kind: moor.Connected, Transport: "ws", Identity: id("ios")},
		{Kind: moor.Connected, Transport: "ws", Identity: id("ios")},
		{Kind: moor.Connected, Transport: "tcp", Identity: id("symbian")},
		{Kind: moor.Connected, Transport: "ws", Identity: id("")},
		{Kind: moor.Disconnected, Transport: "ws", Identity: id(""), Reason: moor.ReasonNormal, Duration: 90 * time.Second},
		{Kind: moor.Connected, Transport: "ws", Identity: id("web")},
		{Kind: moor.Disconnected, Transport: "ws", Identity: id("web"), Reason: moor.ReasonNormal, Duration: 30 * time.Second},
		{Kind: moor.Refused, Transport: "ws", Reason: moor.ReasonUnauthorized, Err: errors.New("bad token")},
		{Kind: moor.Overflow, Transport: "ws", Identity: id("ios"), Reason: moor.ReasonOverloaded},
		{Kind: moor.RefreshFailed, Transport: "ws", Identity: id("ios"), Reason: moor.ReasonUnauthorized},
		{Kind: moor.Dropped, Count: 5},
		{Kind: moor.Dropped, Count: 2},
	} {
		m.Observe(e)
	}
	got := collect()
	expect(t, got, map[string]float64{
		"moor.connections{moor.platform=ios,moor.transport=ws}":                                              2,
		"moor.connections{moor.platform=other,moor.transport=tcp}":                                           1,
		"moor.connections.pending{}":                                                                         2,
		"moor.messages.dropped{}":                                                                            7,
		"moor.connection.events{moor.event=connected,moor.transport=ws}":                                     4,
		"moor.connection.events{moor.close.reason=normal,moor.event=disconnected,moor.transport=ws}":         2,
		"moor.connection.events{moor.close.reason=unauthorized,moor.event=refused,moor.transport=ws}":        1,
		"moor.connection.events{moor.close.reason=overloaded,moor.event=overflow,moor.transport=ws}":         1,
		"moor.connection.events{moor.close.reason=unauthorized,moor.event=refresh-failed,moor.transport=ws}": 1,
		"moor.connection.duration{moor.close.reason=normal,moor.transport=ws}.count":                         2,
		"moor.connection.duration{moor.close.reason=normal,moor.transport=ws}.sum":                           120,
	})
	if _, ok := got["moor.connections{moor.platform=unknown,moor.transport=ws}"]; ok {
		t.Error("a transport and platform with no connections left is still reported")
	}
}

func TestObserveWithoutPlatforms(t *testing.T) {
	m, collect := setup(t, Config{})
	m.Observe(moor.Event{Kind: moor.Connected, Transport: "ws", Identity: moor.Identity{Platform: "ios"}})
	got := collect()
	expect(t, got, map[string]float64{"moor.connections{moor.transport=ws}": 1})
	for k := range got {
		if strings.HasPrefix(k, "moor.connections.pending") {
			t.Errorf("%s reported without Stats", k)
		}
	}
}

type refusingMeter struct{ noop.Meter }

func (refusingMeter) Int64Counter(string, ...metric.Int64CounterOption) (metric.Int64Counter, error) {
	return nil, errors.New("refused")
}

type refusingProvider struct{ noop.MeterProvider }

func (refusingProvider) Meter(string, ...metric.MeterOption) metric.Meter { return refusingMeter{} }

type refusingRegistration struct{ noop.Meter }

func (refusingRegistration) RegisterCallback(metric.Callback, ...metric.Observable) (metric.Registration, error) {
	return nil, errors.New("refused")
}

type registrationProvider struct{ noop.MeterProvider }

func (registrationProvider) Meter(string, ...metric.MeterOption) metric.Meter {
	return refusingRegistration{}
}

func TestRefused(t *testing.T) {
	var handled int
	defer otel.SetErrorHandler(otel.GetErrorHandler())
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(error) { handled++ }))
	m := New(telemetry.New(telemetry.WithMeterProvider(refusingProvider{})), Config{})
	for _, k := range []moor.EventKind{moor.Connected, moor.Disconnected, moor.Dropped, moor.Refused} {
		m.Observe(moor.Event{Kind: k, Transport: "ws"})
	}
	New(telemetry.New(telemetry.WithMeterProvider(registrationProvider{})), Config{})
	if handled != 2 {
		t.Errorf("handled %d errors", handled)
	}
}

func BenchmarkObserveConnection(b *testing.B) {
	m := New(telemetry.New(telemetry.WithMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(sdkmetric.NewManualReader())))),
		Config{Platforms: []string{"ios"}})
	connected := moor.Event{Kind: moor.Connected, Transport: "ws", Identity: moor.Identity{Platform: "ios"}}
	disconnected := moor.Event{Kind: moor.Disconnected, Transport: "ws", Identity: moor.Identity{Platform: "ios"}, Duration: time.Minute}
	b.ReportAllocs()
	for b.Loop() {
		m.Observe(connected)
		m.Observe(disconnected)
	}
}

// counterRefusingProvider refuses counters and passes the rest to the SDK.
type counterRefusingProvider struct{ metric.MeterProvider }

func (p counterRefusingProvider) Meter(name string, opts ...metric.MeterOption) metric.Meter {
	return counterRefusingMeter{p.MeterProvider.Meter(name, opts...)}
}

type counterRefusingMeter struct{ metric.Meter }

func (counterRefusingMeter) Int64Counter(string, ...metric.Int64CounterOption) (metric.Int64Counter, error) {
	return nil, errors.New("refused")
}

// A refused counter costs only that counter: the connection gauge still
// reports.
func TestGaugeSurvivesRefusedCounter(t *testing.T) {
	defer otel.SetErrorHandler(otel.GetErrorHandler())
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(error) {}))
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })
	m := New(telemetry.New(telemetry.WithMeterProvider(counterRefusingProvider{mp})), Config{})
	m.Observe(moor.Event{Kind: moor.Connected, Transport: "ws"})
	m.Observe(moor.Event{Kind: moor.Dropped, Count: 1})
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &rm); err != nil {
		t.Fatal(err)
	}
	for _, sm := range rm.ScopeMetrics {
		for _, mt := range sm.Metrics {
			if g, ok := mt.Data.(metricdata.Gauge[int64]); ok && mt.Name == "moor.connections" && len(g.DataPoints) == 1 && g.DataPoints[0].Value == 1 {
				return
			}
		}
	}
	t.Fatalf("moor.connections not reported: %v", rm)
}
