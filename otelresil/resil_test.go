package otelresil

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/obs/telemetry"
	"github.com/luminyra/resil"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

func setup(t *testing.T) (*Metrics, func() map[string]float64) {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })
	m := New(telemetry.New(telemetry.WithMeterProvider(mp)))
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
				case metricdata.Gauge[float64]:
					for _, p := range d.DataPoints {
						out[key(mt.Name, p.Attributes)] = p.Value
					}
				}
			}
		}
		return out
	}
}

func expect(t *testing.T, got map[string]float64, want map[string]float64) {
	t.Helper()
	for k, v := range want {
		if g, ok := got[k]; !ok || g != v {
			keys := make([]string, 0, len(got))
			for k := range got {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			t.Errorf("%s = %v (present %v), want %v\nrecorded: %s", k, g, ok, v, strings.Join(keys, "\n  "))
		}
	}
}

func TestClassify(t *testing.T) {
	for _, tc := range []struct {
		err             error
		outcome, reason string
	}{
		{nil, "success", ""},
		{resil.ErrOpen, "rejected", "open"},
		{fmt.Errorf("charge: %w", resil.ErrFull), "rejected", "full"},
		{resil.ErrLimited, "rejected", "limited"},
		{resil.ErrOverloaded, "rejected", "overloaded"},
		{resil.ErrBanned, "rejected", "banned"},
		{fmt.Errorf("custom: %w", resil.ErrRejected), "rejected", "other"},
		{resil.ErrTimeout, "timeout", ""},
		{context.Canceled, "canceled", ""},
		{errors.New("boom"), "error", ""},
	} {
		if o, r := Classify(tc.err); o != tc.outcome || r != tc.reason {
			t.Errorf("Classify(%v) = %q, %q; want %q, %q", tc.err, o, r, tc.outcome, tc.reason)
		}
	}
}

func TestGuardAndBreaker(t *testing.T) {
	m, collect := setup(t)
	var changes []string
	b, err := m.NewBreaker("payments", resil.BreakerConfig{Failures: 1, OnStateChange: func(from, to resil.State) {
		changes = append(changes, from.String()+">"+to.String())
	}})
	if err != nil {
		t.Fatal(err)
	}
	g := m.Guard("payments", b)
	ctx := t.Context()
	if v, err := Get(ctx, g, func(context.Context) (int, error) { return 7, nil }); v != 7 || err != nil {
		t.Fatalf("Get = %v, %v", v, err)
	}
	_ = g.Do(ctx, func(context.Context) error { return errors.New("declined") }) // opens the breaker
	_ = g.Do(ctx, func(context.Context) error { return nil })                    // rejected
	if v, err := Get(ctx, g, func(context.Context) (int, error) { return 1, nil }); v != 0 || !errors.Is(err, resil.ErrOpen) {
		t.Fatalf("Get on an open breaker = %v, %v", v, err)
	}
	if !slices.Equal(changes, []string{"closed>open"}) {
		t.Errorf("OnStateChange saw %v", changes)
	}
	expect(t, collect(), map[string]float64{
		"resil.calls{resil.outcome=success,resil.policy=payments}":                    1,
		"resil.calls{resil.outcome=error,resil.policy=payments}":                      1,
		"resil.calls{resil.outcome=rejected,resil.policy=payments,resil.reason=open}": 2,
		"resil.breaker.transitions{resil.breaker.state=open,resil.policy=payments}":   1,
		"resil.breaker.state{resil.breaker.state=open,resil.policy=payments}":         1,
		"resil.breaker.state{resil.breaker.state=closed,resil.policy=payments}":       0,
		"resil.breaker.state{resil.breaker.state=half-open,resil.policy=payments}":    0,
	})
}

func TestGuardedGetMethod(t *testing.T) {
	m, collect := setup(t)
	g := m.Guard("lookup", resil.Timeout(time.Second))
	v, err := g.Get[string](t.Context(), func(context.Context) (string, error) { return "ok", nil })
	if v != "ok" || err != nil {
		t.Fatalf("Get = %q, %v", v, err)
	}
	expect(t, collect(), map[string]float64{"resil.calls{resil.outcome=success,resil.policy=lookup}": 1})
}

// Get calls the generic method; a helper keeps the call sites short.
func Get[T any](ctx context.Context, g *Guarded, op func(context.Context) (T, error)) (T, error) {
	return g.Get[T](ctx, op)
}

func TestRetry(t *testing.T) {
	m, collect := setup(t)
	var seen int
	r := m.Retry("inventory", resil.Retry{Attempts: 3, Delay: time.Microsecond, OnRetry: func(int, error, time.Duration) { seen++ }})
	_ = r.Do(t.Context(), func(context.Context) error { return errors.New("busy") })
	if seen != 2 {
		t.Errorf("OnRetry ran %d times", seen)
	}
	expect(t, collect(), map[string]float64{"resil.retries{resil.policy=inventory}": 2})
	// Without a hook of its own.
	r = m.Retry("inventory", resil.Retry{Attempts: 2, Delay: time.Microsecond})
	_ = r.Do(t.Context(), func(context.Context) error { return errors.New("busy") })
	expect(t, collect(), map[string]float64{"resil.retries{resil.policy=inventory}": 3})
}

func TestAdaptiveLimiterAndShedder(t *testing.T) {
	m, collect := setup(t)
	l, err := m.NewAdaptiveLimiter("orders", resil.AdaptiveLimiterConfig{InitialLimit: 10})
	if err != nil {
		t.Fatal(err)
	}
	s, err := m.NewShedder("front", resil.ShedderConfig{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	expect(t, collect(), map[string]float64{
		"resil.adaptive.limit{resil.policy=orders}":    float64(l.Limit()),
		"resil.adaptive.inflight{resil.policy=orders}": 0,
		"resil.shedder.usage{resil.policy=front}":      s.Usage(),
	})
	if _, err := m.NewAdaptiveLimiter("bad", resil.AdaptiveLimiterConfig{MinLimit: 5, MaxLimit: 1}); err == nil {
		t.Error("an invalid adaptive limiter config is accepted")
	}
	if _, err := m.NewShedder("bad", resil.ShedderConfig{Threshold: 2}); err == nil {
		t.Error("an invalid shedder config is accepted")
	}
	if _, err := m.NewBreaker("bad", resil.BreakerConfig{FailureRate: 2}); err == nil {
		t.Error("an invalid breaker config is accepted")
	}
}

func TestConfigHooks(t *testing.T) {
	m, collect := setup(t)
	var ejected, banned, storeErrs int
	oc := m.OutlierConfig[string]("upstreams", resil.OutlierConfig[string]{OnEject: func(string, time.Duration) { ejected++ }})
	oc.OnEject("10.0.0.1", time.Second)
	oc = m.OutlierConfig[string]("upstreams", resil.OutlierConfig[string]{})
	oc.OnEject("10.0.0.2", time.Second)

	bc := m.BanConfig("logins", resil.BanConfig{OnBan: func(string, time.Duration) { banned++ }, OnStoreError: func(error) { storeErrs++ }})
	bc.OnBan("1.2.3.4", time.Minute)
	bc.OnStoreError(errors.New("down"))
	bc = m.BanConfig("logins", resil.BanConfig{})
	bc.OnBan("1.2.3.5", time.Minute)
	bc.OnStoreError(errors.New("down"))

	sc := m.SharedLimiterConfig("sends", resil.SharedLimiterConfig{})
	sc.OnStoreError(errors.New("down"))

	if ejected != 1 || banned != 1 || storeErrs != 1 {
		t.Errorf("hooks ran %d, %d, %d times", ejected, banned, storeErrs)
	}
	expect(t, collect(), map[string]float64{
		"resil.outlier.ejections{resil.policy=upstreams}": 2,
		"resil.bans{resil.policy=logins}":                 2,
		"resil.store.errors{resil.policy=logins}":         2,
		"resil.store.errors{resil.policy=sends}":          1,
	})
}

func TestCountKeyed(t *testing.T) {
	m, collect := setup(t)
	k, err := resil.NewKeyedLimiter(resil.LimiterConfig{Rate: 1, Per: time.Hour, Burst: 1}, 10)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	for range 2 {
		_ = m.Count(ctx, "sends", k.Do(ctx, "u1", func(context.Context) error { return nil }))
	}
	expect(t, collect(), map[string]float64{
		"resil.calls{resil.outcome=success,resil.policy=sends}":                       1,
		"resil.calls{resil.outcome=rejected,resil.policy=sends,resil.reason=limited}": 1,
	})
}

// A provider that refuses instruments makes New report the error and the
// policies work without metrics.
type refusingMeter struct{ noop.Meter }

func (refusingMeter) Int64Counter(string, ...metric.Int64CounterOption) (metric.Int64Counter, error) {
	return nil, errors.New("refused")
}
func (refusingMeter) Int64ObservableGauge(string, ...metric.Int64ObservableGaugeOption) (metric.Int64ObservableGauge, error) {
	return nil, errors.New("refused")
}

type refusingProvider struct{ noop.MeterProvider }

func (refusingProvider) Meter(string, ...metric.MeterOption) metric.Meter { return refusingMeter{} }

func TestRefusedInstruments(t *testing.T) {
	var handled []error
	defer otel.SetErrorHandler(otel.GetErrorHandler())
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) { handled = append(handled, err) }))
	m := New(telemetry.New(telemetry.WithMeterProvider(refusingProvider{})))
	if len(handled) != 1 {
		t.Fatalf("handled %v", handled)
	}
	b, err := m.NewBreaker("p", resil.BreakerConfig{Failures: 1})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	_ = m.Guard("p", b).Do(ctx, func(context.Context) error { return errors.New("x") })
	if _, err := m.NewAdaptiveLimiter("p", resil.AdaptiveLimiterConfig{}); err != nil {
		t.Fatal(err)
	}
	_ = m.Retry("p", resil.Retry{Attempts: 2, Delay: time.Microsecond}).Do(ctx, func(context.Context) error { return errors.New("x") })
	m.OutlierConfig[int]("p", resil.OutlierConfig[int]{}).OnEject(1, time.Second)
	bc := m.BanConfig("p", resil.BanConfig{})
	bc.OnBan("k", time.Second)
	bc.OnStoreError(errors.New("x"))
	if b.State() != resil.Open {
		t.Error("the breaker does not work without metrics")
	}
}

// A callback the meter refuses is reported, not returned.
type refusingRegistration struct{ noop.Meter }

func (refusingRegistration) RegisterCallback(metric.Callback, ...metric.Observable) (metric.Registration, error) {
	return nil, errors.New("refused")
}

type registrationProvider struct{ noop.MeterProvider }

func (registrationProvider) Meter(string, ...metric.MeterOption) metric.Meter {
	return refusingRegistration{}
}

func TestRefusedCallback(t *testing.T) {
	var handled int
	defer otel.SetErrorHandler(otel.GetErrorHandler())
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(error) { handled++ }))
	m := New(telemetry.New(telemetry.WithMeterProvider(registrationProvider{})))
	if _, err := m.NewBreaker("p", resil.BreakerConfig{}); err != nil {
		t.Fatal(err)
	}
	if handled != 1 {
		t.Errorf("handled %d errors", handled)
	}
}

func BenchmarkGuardDo(b *testing.B) {
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	m := New(telemetry.New(telemetry.WithMeterProvider(mp)))
	br, _ := m.NewBreaker("payments", resil.BreakerConfig{})
	g := m.Guard("payments", br)
	ctx := context.Background()
	op := func(context.Context) error { return nil }
	b.ReportAllocs()
	for b.Loop() {
		_ = g.Do(ctx, op)
	}
}

func BenchmarkCountRejected(b *testing.B) {
	m := New(telemetry.New(telemetry.WithMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(sdkmetric.NewManualReader())))))
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		_ = m.Count(ctx, "sends", resil.ErrLimited)
	}
}

func TestObserveBreakers(t *testing.T) {
	m, collect := setup(t)
	routes := map[string]*resil.Breaker{}
	for _, name := range []string{"orders", "users"} {
		b, err := resil.NewBreaker(m.BreakerConfig(name, resil.BreakerConfig{Failures: 1}))
		if err != nil {
			t.Fatal(err)
		}
		routes[name] = b
	}
	m.ObserveBreakers(func() iter.Seq2[string, *resil.Breaker] { return maps.All(routes) })
	_ = routes["orders"].Do(t.Context(), func(context.Context) error { return errors.New("down") })
	delete(routes, "users")
	got := collect()
	expect(t, got, map[string]float64{
		"resil.breaker.state{resil.breaker.state=open,resil.policy=orders}":       1,
		"resil.breaker.transitions{resil.breaker.state=open,resil.policy=orders}": 1,
	})
	if _, ok := got["resil.breaker.state{resil.breaker.state=closed,resil.policy=users}"]; ok {
		t.Error("a breaker no longer yielded is still reported")
	}
}

// countingProvider counts the callbacks registered and not yet unregistered.
type countingProvider struct {
	metric.MeterProvider
	live *int
}

func (p countingProvider) Meter(name string, opts ...metric.MeterOption) metric.Meter {
	return countingMeter{p.MeterProvider.Meter(name, opts...), p.live}
}

type countingMeter struct {
	metric.Meter
	live *int
}

func (m countingMeter) RegisterCallback(f metric.Callback, instruments ...metric.Observable) (metric.Registration, error) {
	reg, err := m.Meter.RegisterCallback(f, instruments...)
	if err != nil {
		return nil, err
	}
	*m.live++
	return countingRegistration{reg, m.live}, nil
}

type countingRegistration struct {
	metric.Registration
	live *int
}

func (r countingRegistration) Unregister() error {
	*r.live--
	return r.Registration.Unregister()
}

func TestReplaceAndForget(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })
	var live int
	m := New(telemetry.New(telemetry.WithMeterProvider(countingProvider{mp, &live})))
	// A reload builds the policies again under the same names.
	for range 3 {
		if _, err := m.NewBreaker("orders", resil.BreakerConfig{}); err != nil {
			t.Fatal(err)
		}
		if _, err := m.NewAdaptiveLimiter("orders", resil.AdaptiveLimiterConfig{}); err != nil {
			t.Fatal(err)
		}
		s, err := m.NewShedder("orders", resil.ShedderConfig{})
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
	}
	if live != 3 {
		t.Fatalf("%d callbacks registered after reloads, want 3", live)
	}
	m.Forget("orders")
	if live != 0 {
		t.Fatalf("%d callbacks registered after Forget, want 0", live)
	}
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &rm); err != nil {
		t.Fatal(err)
	}
	for _, sm := range rm.ScopeMetrics {
		for _, mt := range sm.Metrics {
			if g, ok := mt.Data.(metricdata.Gauge[int64]); ok && len(g.DataPoints) > 0 {
				t.Errorf("%s still reported: %v", mt.Name, g.DataPoints)
			}
			if g, ok := mt.Data.(metricdata.Gauge[float64]); ok && len(g.DataPoints) > 0 {
				t.Errorf("%s still reported: %v", mt.Name, g.DataPoints)
			}
		}
	}
	m.Forget("orders") // nothing left to forget
}

// hookMeter runs hook inside RegisterCallback, after registering.
type hookMeter struct {
	metric.Meter
	hook func()
}

func (m hookMeter) RegisterCallback(f metric.Callback, instruments ...metric.Observable) (metric.Registration, error) {
	reg, err := m.Meter.RegisterCallback(f, instruments...)
	m.hook()
	return reg, err
}

type hookProvider struct {
	metric.MeterProvider
	hook *func()
}

func (p hookProvider) Meter(name string, opts ...metric.MeterOption) metric.Meter {
	return hookMeter{p.MeterProvider.Meter(name, opts...), func() { (*p.hook)() }}
}

// A Forget that runs while a policy under the name is being registered
// waits for it, so that the policy is not observed after Forget returns.
func TestForgetDuringRegistration(t *testing.T) {
	var live int
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(sdkmetric.NewManualReader()))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })
	hook := func() {}
	m := New(telemetry.New(telemetry.WithMeterProvider(hookProvider{countingProvider{mp, &live}, &hook})))
	forgotten := make(chan struct{})
	hook = func() {
		hook = func() {}
		go func() { m.Forget("orders"); close(forgotten) }()
		// Forget must not finish while the registration is in progress.
		select {
		case <-forgotten:
		case <-time.After(50 * time.Millisecond):
		}
	}
	if _, err := m.NewBreaker("orders", resil.BreakerConfig{}); err != nil {
		t.Fatal(err)
	}
	<-forgotten
	if live != 0 {
		t.Fatalf("%d callbacks registered after Forget, want 0", live)
	}
}
