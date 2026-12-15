package oteltide

import (
	"context"

	"github.com/luminyra/obs/telemetry"
	"github.com/luminyra/tide"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/trace"
)

const scope = "github.com/luminyra/obs/oteltide"

// Attribute keys of the metrics and span events. Kinds, events and states
// come from the specs, so their values are few; process IDs and keys are
// set on span events only.
const (
	// KindKey is the kind of the process.
	KindKey = attribute.Key("tide.kind")
	// EventKey is the event applied.
	EventKey = attribute.Key("tide.event")
	// FromKey is the state the process left.
	FromKey = attribute.Key("tide.state.from")
	// ToKey is the state the process entered.
	ToKey = attribute.Key("tide.state.to")
	// StateKey is the state a process started or finished in.
	StateKey = attribute.Key("tide.state")
	// TriggerKey is what fired the event: signal, deadline or lease-expiry.
	TriggerKey = attribute.Key("tide.trigger")
	// IDKey is the process ID, on span events.
	IDKey = attribute.Key("tide.process.id")
	// ProcessKey is the process's idempotency key, on span events.
	ProcessKey = attribute.Key("tide.process.key")
	// VersionKey is the process's version after the transition, on span
	// events.
	VersionKey = attribute.Key("tide.process.version")
)

// Observe returns a callback for [tide.Config.Observe] that records each
// committed transition with the meter provider of ins, then passes it to
// next unless next is nil:
//
//	tide.processes.started   {process}     counter, by tide.kind and tide.state
//	tide.transitions         {transition}  counter, by tide.kind, tide.event, tide.state.from, tide.state.to and tide.trigger
//	tide.processes.finished  {process}     counter, by tide.kind and tide.state, the final state
//
// Start counts as a started process, not as a transition. The processes
// in flight of a kind are the started ones less the finished ones. Rising
// deadline or lease-expiry transitions mean that people or executors do
// not keep up.
//
// When the context of the transition carries a recording span, the
// callback also adds a span event, "tide.start" or "tide.transition", with
// these attributes and the process's ID, key and version.
func Observe(ins *telemetry.Instruments, next func(context.Context, tide.Transition)) func(context.Context, tide.Transition) {
	m := ins.MeterProvider().Meter(scope)
	started, err := m.Int64Counter("tide.processes.started", metric.WithUnit("{process}"),
		metric.WithDescription("Processes started, by kind and initial state."))
	if handle(err) {
		started = noop.Int64Counter{}
	}
	transitions, err := m.Int64Counter("tide.transitions", metric.WithUnit("{transition}"),
		metric.WithDescription("Committed transitions, by kind, event, states and trigger."))
	if handle(err) {
		transitions = noop.Int64Counter{}
	}
	finished, err := m.Int64Counter("tide.processes.finished", metric.WithUnit("{process}"),
		metric.WithDescription("Processes that entered a final state, by kind and state."))
	if handle(err) {
		finished = noop.Int64Counter{}
	}
	return func(ctx context.Context, t tide.Transition) {
		kind := KindKey.String(t.Kind)
		var attrs []attribute.KeyValue
		name := "tide.transition"
		if t.Event == "" && t.From == "" {
			name = "tide.start"
			attrs = []attribute.KeyValue{kind, StateKey.String(string(t.To))}
			started.Add(ctx, 1, metric.WithAttributeSet(attribute.NewSet(attrs...)))
		} else {
			attrs = []attribute.KeyValue{kind, EventKey.String(t.Event), FromKey.String(string(t.From)),
				ToKey.String(string(t.To)), TriggerKey.String(t.Trigger.String())}
			transitions.Add(ctx, 1, metric.WithAttributeSet(attribute.NewSet(attrs...)))
		}
		if t.Finished {
			finished.Add(ctx, 1, metric.WithAttributeSet(attribute.NewSet(kind, StateKey.String(string(t.To)))))
		}
		if span := trace.SpanFromContext(ctx); span.IsRecording() {
			attrs = append(attrs, IDKey.String(t.ID), ProcessKey.String(t.Key), VersionKey.Int64(t.Version))
			span.AddEvent(name, trace.WithAttributes(attrs...), trace.WithTimestamp(t.Time))
		}
		if next != nil {
			next(ctx, t)
		}
	}
}

// handle reports an instrument that could not be created to the global
// error handler and reports whether there was one, so that the caller
// records nothing with it.
func handle(err error) bool {
	if err != nil {
		otel.Handle(err)
	}
	return err != nil
}
