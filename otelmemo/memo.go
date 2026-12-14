package otelmemo

import (
	"context"
	"errors"

	"github.com/luminyra/memo"
	"github.com/luminyra/obs/telemetry"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

const scope = "github.com/luminyra/obs/otelmemo"

// Cache is what Observe reads: a [memo.Cache] of any key and value types.
type Cache interface {
	Stats() memo.Stats
	Len() int
	Cost() int64
}

// Attribute keys of the metrics.
const (
	// NameKey is the name given to Observe.
	NameKey = attribute.Key("cache.name")
	// ResultKey is hit or miss on cache.requests and success or failure on
	// cache.loads.
	ResultKey = attribute.Key("cache.result")
	// ReasonKey is size, for entries evicted to respect Capacity or
	// MaxCost, or expired.
	ReasonKey = attribute.Key("cache.eviction.reason")
)

// Observe records the counters of cache under name with the meter provider
// of ins, until the returned registration is unregistered:
//
//	cache.requests      {request}  counter, cache.result hit or miss
//	cache.loads         {load}     counter, cache.result success or failure
//	cache.load.duration s          counter, total time spent in the Loader
//	cache.evictions     {entry}    counter, cache.eviction.reason size or expired
//	cache.entries       {entry}    gauge, entries stored
//	cache.cost          {cost}     gauge, total cost of the entries, as the Weigher reports it
//
// Every metric carries cache.name. The hit ratio is the rate of hits over
// the rate of cache.requests, and the average load time is
// cache.load.duration over cache.loads. Use a name per cache, such as
// "users"; observing two caches with one name adds their values.
func Observe(ins *telemetry.Instruments, name string, cache Cache) (metric.Registration, error) {
	m := ins.MeterProvider().Meter(scope)
	var errs []error
	counter := func(name, unit, desc string) metric.Int64ObservableCounter {
		c, err := m.Int64ObservableCounter(name, metric.WithUnit(unit), metric.WithDescription(desc))
		errs = append(errs, err)
		return c
	}
	gauge := func(name, unit, desc string) metric.Int64ObservableGauge {
		g, err := m.Int64ObservableGauge(name, metric.WithUnit(unit), metric.WithDescription(desc))
		errs = append(errs, err)
		return g
	}
	requests := counter("cache.requests", "{request}", "Cache lookups by Get and GetMany, by result.")
	loads := counter("cache.loads", "{load}", "Loader calls, by result.")
	evictions := counter("cache.evictions", "{entry}", "Entries removed for space or because they expired.")
	entries := gauge("cache.entries", "{entry}", "Entries stored, including expired entries not yet removed.")
	cost := gauge("cache.cost", "{cost}", "Total cost of the stored entries, as the Weigher reports it.")
	loadTime, err := m.Float64ObservableCounter("cache.load.duration", metric.WithUnit("s"),
		metric.WithDescription("Total time spent in Loader calls."))
	if err := errors.Join(append(errs, err)...); err != nil {
		return nil, err
	}
	n := NameKey.String(name)
	var (
		all     = metric.WithAttributeSet(attribute.NewSet(n))
		hit     = metric.WithAttributeSet(attribute.NewSet(n, ResultKey.String("hit")))
		miss    = metric.WithAttributeSet(attribute.NewSet(n, ResultKey.String("miss")))
		success = metric.WithAttributeSet(attribute.NewSet(n, ResultKey.String("success")))
		failure = metric.WithAttributeSet(attribute.NewSet(n, ResultKey.String("failure")))
		size    = metric.WithAttributeSet(attribute.NewSet(n, ReasonKey.String("size")))
		expired = metric.WithAttributeSet(attribute.NewSet(n, ReasonKey.String("expired")))
	)
	return m.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		st := cache.Stats()
		o.ObserveInt64(requests, clamp(st.Hits), hit)
		o.ObserveInt64(requests, clamp(st.Misses), miss)
		o.ObserveInt64(loads, clamp(st.LoadSuccesses), success)
		o.ObserveInt64(loads, clamp(st.LoadFailures), failure)
		o.ObserveFloat64(loadTime, st.LoadTime.Seconds(), all)
		o.ObserveInt64(evictions, clamp(st.Evictions), size)
		o.ObserveInt64(evictions, clamp(st.Expirations), expired)
		o.ObserveInt64(entries, int64(cache.Len()), all)
		o.ObserveInt64(cost, cache.Cost(), all)
		return nil
	}, requests, loads, loadTime, evictions, entries, cost)
}

func clamp(v uint64) int64 { return int64(min(v, 1<<63-1)) }
