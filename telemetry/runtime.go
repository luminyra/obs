package telemetry

import (
	"context"
	"math"
	"runtime/metrics"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// runtimeSamples are the runtime/metrics samples that [RecordRuntime] reads
// on each collection, in this order.
var runtimeSamples = []string{
	"/memory/classes/total:bytes",
	"/memory/classes/heap/released:bytes",
	"/memory/classes/heap/stacks:bytes",
	"/memory/classes/os-stacks:bytes",
	"/gc/gomemlimit:bytes",
	"/gc/heap/allocs:bytes",
	"/gc/heap/allocs:objects",
	"/gc/heap/goal:bytes",
	"/sched/goroutines:goroutines",
	"/sched/gomaxprocs:threads",
	"/gc/gogc:percent",
}

const (
	sampleTotal = iota
	sampleReleased
	sampleHeapStacks
	sampleOSStacks
	sampleMemLimit
	sampleAllocBytes
	sampleAllocObjects
	sampleHeapGoal
	sampleGoroutines
	sampleProcs
	sampleGOGC
)

var (
	memoryStack = metric.WithAttributeSet(attribute.NewSet(attribute.String("go.memory.type", "stack")))
	memoryOther = metric.WithAttributeSet(attribute.NewSet(attribute.String("go.memory.type", "other")))
)

// RecordRuntime records the Go runtime metrics of the OpenTelemetry semantic
// conventions with mp: go.memory.used by go.memory.type, go.memory.limit,
// go.memory.allocated, go.memory.allocations, go.memory.gc.goal,
// go.goroutine.count, go.processor.limit and go.config.gogc. They are read
// from [runtime/metrics] once per collection, so recording costs nothing
// between collections. [Setup] calls it; call it yourself for a provider you
// build. go.memory.limit is left out while no limit is set.
func RecordRuntime(mp metric.MeterProvider) error {
	m := mp.Meter(proxyScope)
	used, err := m.Int64ObservableUpDownCounter("go.memory.used", metric.WithUnit("By"),
		metric.WithDescription("Memory used by the Go runtime."))
	if err != nil {
		return err
	}
	limit, err := m.Int64ObservableUpDownCounter("go.memory.limit", metric.WithUnit("By"),
		metric.WithDescription("Go runtime memory limit configured by the user, if a limit exists."))
	if err != nil {
		return err
	}
	allocated, err := m.Int64ObservableCounter("go.memory.allocated", metric.WithUnit("By"),
		metric.WithDescription("Memory allocated to the heap by the application."))
	if err != nil {
		return err
	}
	allocations, err := m.Int64ObservableCounter("go.memory.allocations", metric.WithUnit("{allocation}"),
		metric.WithDescription("Count of allocations to the heap by the application."))
	if err != nil {
		return err
	}
	goal, err := m.Int64ObservableUpDownCounter("go.memory.gc.goal", metric.WithUnit("By"),
		metric.WithDescription("Heap size target for the end of the GC cycle."))
	if err != nil {
		return err
	}
	goroutines, err := m.Int64ObservableUpDownCounter("go.goroutine.count", metric.WithUnit("{goroutine}"),
		metric.WithDescription("Count of live goroutines."))
	if err != nil {
		return err
	}
	procs, err := m.Int64ObservableUpDownCounter("go.processor.limit", metric.WithUnit("{thread}"),
		metric.WithDescription("The number of OS threads that can execute user-level Go code simultaneously."))
	if err != nil {
		return err
	}
	gogc, err := m.Int64ObservableUpDownCounter("go.config.gogc", metric.WithUnit("%"),
		metric.WithDescription("Heap size target percentage configured by the user, otherwise 100."))
	if err != nil {
		return err
	}
	_, err = m.RegisterCallback(func(_ context.Context, o metric.Observer) error {
		samples := make([]metrics.Sample, len(runtimeSamples))
		for i, name := range runtimeSamples {
			samples[i].Name = name
		}
		metrics.Read(samples)
		v := func(i int) int64 {
			if samples[i].Value.Kind() != metrics.KindUint64 {
				return 0
			}
			return int64(min(samples[i].Value.Uint64(), math.MaxInt64))
		}
		stack := v(sampleHeapStacks) + v(sampleOSStacks)
		total := v(sampleTotal) - v(sampleReleased)
		o.ObserveInt64(used, stack, memoryStack)
		o.ObserveInt64(used, total-stack, memoryOther)
		if l := v(sampleMemLimit); l != math.MaxInt64 {
			o.ObserveInt64(limit, l)
		}
		o.ObserveInt64(allocated, v(sampleAllocBytes))
		o.ObserveInt64(allocations, v(sampleAllocObjects))
		o.ObserveInt64(goal, v(sampleHeapGoal))
		o.ObserveInt64(goroutines, v(sampleGoroutines))
		o.ObserveInt64(procs, v(sampleProcs))
		o.ObserveInt64(gogc, v(sampleGOGC))
		return nil
	}, used, limit, allocated, allocations, goal, goroutines, procs, gogc)
	return err
}
