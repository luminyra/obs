package otelmemo

import (
	"context"
	"errors"
	"iter"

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
//	memo.remote.hits             {key}    counter, hits in the shared tier
//	memo.remote.misses           {key}    counter, misses in the shared tier
//	memo.remote.errors           {error}  counter, failed remote operations, by op (get, set, delete, publish)
//	memo.invalidations.sent      {key}    counter, invalidated keys published
//	memo.invalidations.received  {key}    counter, invalidated keys received
//
// Every metric carries cache.name. The hit ratio is the rate of hits over
// the rate of cache.requests, and the average load time is
// cache.load.duration over cache.loads. Use a name per cache, such as
// "users"; observing two caches with one name adds their values.
func Observe(ins *telemetry.Instruments, name string, cache Cache) (metric.Registration, error) {
	return ObserveAll(ins, func() iter.Seq2[string, Cache] {
		return func(yield func(string, Cache) bool) { yield(name, cache) }
	})
}

// ObserveAll records the caches that caches yields, by name, on each
// collection, with the metrics of [Observe]. Use it where caches come and
// go, such as per route of a gateway whose configuration reloads: the
// metrics follow the current set without registering each cache. Two caches
// yielded with one name would report conflicting values; give each its own.
func ObserveAll(ins *telemetry.Instruments, caches func() iter.Seq2[string, Cache]) (metric.Registration, error) {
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
	remoteHits := counter("memo.remote.hits", "{key}", "Shared hits.")
	remoteMisses := counter("memo.remote.misses", "{key}", "Shared misses.")
	remoteErrors := counter("memo.remote.errors", "{error}", "Remote operation failures.")
	invalidationsSent := counter("memo.invalidations.sent", "{key}", "Invalidated keys published.")
	invalidationsReceived := counter("memo.invalidations.received", "{key}", "Invalidated keys received.")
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
	return m.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		for name, cache := range caches() {
			observe(o, name, cache, remoteHits, remoteMisses, remoteErrors, invalidationsSent, invalidationsReceived, requests, loads, evictions, entries, cost, loadTime)
		}
		return nil
	}, remoteHits, remoteMisses, remoteErrors, invalidationsSent, invalidationsReceived, requests, loads, loadTime, evictions, entries, cost)
}

func observe(o metric.Observer, name string, cache Cache, remoteHits, remoteMisses, remoteErrors, invalidationsSent, invalidationsReceived, requests, loads, evictions metric.Int64ObservableCounter,
	entries, cost metric.Int64ObservableGauge, loadTime metric.Float64ObservableCounter) {
	n := NameKey.String(name)
	all := metric.WithAttributeSet(attribute.NewSet(n))
	st := cache.Stats()
	o.ObserveInt64(remoteHits, clamp(st.RemoteHits), all)
	o.ObserveInt64(remoteMisses, clamp(st.RemoteMisses), all)
	observeErrors := func(op string, count uint64) {
		o.ObserveInt64(remoteErrors, clamp(count), metric.WithAttributeSet(attribute.NewSet(n, attribute.String("op", op))))
	}
	observeErrors("get", st.RemoteGetErrors)
	observeErrors("set", st.RemoteSetErrors)
	observeErrors("delete", st.RemoteDeleteErrors)
	observeErrors("publish", st.RemotePublishErrors)
	o.ObserveInt64(invalidationsSent, clamp(st.InvalidationsSent), all)
	o.ObserveInt64(invalidationsReceived, clamp(st.InvalidationsReceived), all)

	o.ObserveInt64(requests, clamp(st.Hits), metric.WithAttributeSet(attribute.NewSet(n, ResultKey.String("hit"))))
	o.ObserveInt64(requests, clamp(st.Misses), metric.WithAttributeSet(attribute.NewSet(n, ResultKey.String("miss"))))
	o.ObserveInt64(loads, clamp(st.LoadSuccesses), metric.WithAttributeSet(attribute.NewSet(n, ResultKey.String("success"))))
	o.ObserveInt64(loads, clamp(st.LoadFailures), metric.WithAttributeSet(attribute.NewSet(n, ResultKey.String("failure"))))
	o.ObserveFloat64(loadTime, st.LoadTime.Seconds(), all)
	o.ObserveInt64(evictions, clamp(st.Evictions), metric.WithAttributeSet(attribute.NewSet(n, ReasonKey.String("size"))))
	o.ObserveInt64(evictions, clamp(st.Expirations), metric.WithAttributeSet(attribute.NewSet(n, ReasonKey.String("expired"))))
	o.ObserveInt64(entries, int64(cache.Len()), all)
	o.ObserveInt64(cost, cache.Cost(), all)
}

func clamp(v uint64) int64 { return int64(min(v, 1<<63-1)) }
