package otelmemo

import (
	"context"
	"errors"
	"iter"
	"testing"

	"github.com/luminyra/memo"
	"github.com/luminyra/obs/telemetry"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func collect(t *testing.T, reader *sdkmetric.ManualReader) map[string]map[string]float64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &rm); err != nil {
		t.Fatal(err)
	}
	out := map[string]map[string]float64{}
	add := func(name string, set attribute.Set, v float64) {
		if out[name] == nil {
			out[name] = map[string]float64{}
		}
		key := ""
		for _, kv := range set.ToSlice() {
			key += string(kv.Key) + "=" + kv.Value.String() + ","
		}
		out[name][key] = v
	}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			switch d := m.Data.(type) {
			case metricdata.Sum[int64]:
				for _, p := range d.DataPoints {
					add(m.Name, p.Attributes, float64(p.Value))
				}
			case metricdata.Sum[float64]:
				for _, p := range d.DataPoints {
					add(m.Name, p.Attributes, p.Value)
				}
			case metricdata.Gauge[int64]:
				for _, p := range d.DataPoints {
					add(m.Name, p.Attributes, float64(p.Value))
				}
			}
		}
	}
	return out
}

func TestObserve(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	defer mp.Shutdown(context.Background())
	ins := telemetry.New(telemetry.WithMeterProvider(mp))

	c, err := memo.New(memo.Config[int, string]{
		Capacity: 1,
		MaxCost:  100,
		Weigher:  func(_ int, v string) int64 { return int64(len(v)) },
		Loader: func(_ context.Context, keys []int) (map[int]string, error) {
			if keys[0] < 0 {
				return nil, errors.New("down")
			}
			return map[int]string{keys[0]: "value"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	reg, err := Observe(ins, "users", c)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	c.Get(ctx, 1)
	c.Get(ctx, 1)
	c.Get(ctx, -1)
	c.Set(2, "two") // evicts 1

	got := collect(t, reader)
	want := map[string]map[string]float64{
		"cache.requests":      {"cache.name=users,cache.result=hit,": 1, "cache.name=users,cache.result=miss,": 2},
		"cache.loads":         {"cache.name=users,cache.result=success,": 1, "cache.name=users,cache.result=failure,": 1},
		"cache.evictions":     {"cache.eviction.reason=size,cache.name=users,": 1, "cache.eviction.reason=expired,cache.name=users,": 0},
		"cache.entries":       {"cache.name=users,": 1},
		"cache.cost":          {"cache.name=users,": 3},
		"cache.load.duration": nil,
	}
	for name, points := range want {
		if _, ok := got[name]; !ok {
			t.Errorf("%s not recorded", name)
			continue
		}
		for k, v := range points {
			if got[name][k] != v {
				t.Errorf("%s{%s} = %v, want %v (all: %v)", name, k, got[name][k], v, got[name])
			}
		}
	}
	if err := reg.Unregister(); err != nil {
		t.Fatal(err)
	}
	if got := collect(t, reader); len(got["cache.requests"]) != 0 {
		t.Errorf("still recorded after Unregister: %v", got["cache.requests"])
	}
}

// failingMeter refuses to create instruments.
type failingMeter struct{ noop.Meter }

func (failingMeter) Int64ObservableGauge(string, ...metric.Int64ObservableGaugeOption) (metric.Int64ObservableGauge, error) {
	return nil, errors.New("refused")
}

type failingProvider struct{ noop.MeterProvider }

func (failingProvider) Meter(string, ...metric.MeterOption) metric.Meter { return failingMeter{} }

func TestObserveInstrumentError(t *testing.T) {
	c, _ := memo.New(memo.Config[int, int]{Capacity: 1})
	if _, err := Observe(telemetry.New(telemetry.WithMeterProvider(failingProvider{})), "c", c); err == nil {
		t.Fatal("no error")
	}
}

func TestObserveAll(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	defer mp.Shutdown(context.Background())
	caches := map[string]*memo.Cache[int, int]{}
	for _, name := range []string{"a", "b"} {
		c, _ := memo.New(memo.Config[int, int]{Capacity: 4})
		caches[name] = c
	}
	_, err := ObserveAll(telemetry.New(telemetry.WithMeterProvider(mp)), func() iter.Seq2[string, Cache] {
		return func(yield func(string, Cache) bool) {
			for name, c := range caches {
				if !yield(name, c) {
					return
				}
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	caches["a"].Get(t.Context(), 1)
	delete(caches, "b") // gone after a reload
	got := collect(t, reader)
	if len(got["cache.entries"]) != 1 || got["cache.requests"]["cache.name=a,cache.result=miss,"] != 1 {
		t.Errorf("recorded %v", got)
	}
}

type distributed struct{ Cache }

func (distributed) Stats() memo.Stats {
	return memo.Stats{RemoteHits: 1, RemoteMisses: 2, RemoteErrors: 18, RemoteGetErrors: 3, RemoteSetErrors: 4, RemoteDeleteErrors: 5, RemotePublishErrors: 6, InvalidationsSent: 4, InvalidationsReceived: 5}
}
func TestDistributed(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	defer mp.Shutdown(context.Background())
	c, _ := memo.New(memo.Config[int, int]{Capacity: 1})
	defer c.Close()
	reg, err := Observe(telemetry.New(telemetry.WithMeterProvider(mp)), "sessions", distributed{c})
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Unregister()
	got := collect(t, reader)
	for i, k := range []string{"memo.remote.hits", "memo.remote.misses", "memo.remote.errors", "memo.invalidations.sent", "memo.invalidations.received"} {
		if k == "memo.remote.errors" {
			if len(got[k]) != 4 {
				t.Fatal(got[k])
			}
			for j, op := range []string{"get", "set", "delete", "publish"} {
				if got[k]["cache.name=sessions,op="+op+","] != float64(j+3) {
					t.Fatal(k, got[k])
				}
			}
			continue
		}
		if got[k]["cache.name=sessions,"] != float64(i+1) {
			t.Fatal(k, got[k])
		}
	}
}
