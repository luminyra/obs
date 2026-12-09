// Package telemetry instruments HTTP, gRPC, dove and cask with OpenTelemetry traces and
// metrics, and correlates slog records with the current span. The
// application configures the SDK and its exporters, passes providers to
// [New], and owns their shutdown.
package telemetry

import (
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// Instruments adds tracing and metrics to HTTP, gRPC, dove and cask with one set of
// providers. It is safe for concurrent use. The zero value behaves like
// New() with no options, except that it reads the global providers each
// time an instrument is created rather than once.
type Instruments struct {
	traces     trace.TracerProvider
	metrics    metric.MeterProvider
	propagator propagation.TextMapPropagator
}

// An Option configures [New]. A nil provider or propagator keeps the default.
type Option func(*Instruments)

// WithTracerProvider sets the provider of spans. The default is the global
// provider at the time New is called.
func WithTracerProvider(p trace.TracerProvider) Option {
	return func(ins *Instruments) { ins.traces = p }
}

// WithMeterProvider sets the provider of metrics. The default is the global
// provider at the time New is called.
func WithMeterProvider(p metric.MeterProvider) Option {
	return func(ins *Instruments) { ins.metrics = p }
}

// WithPropagator sets how trace context crosses process boundaries. The
// default is W3C Trace Context and Baggage; the global propagator is not
// consulted, so a service propagates traces without global setup. To follow
// the global propagator instead, pass otel.GetTextMapPropagator().
func WithPropagator(p propagation.TextMapPropagator) Option {
	return func(ins *Instruments) { ins.propagator = p }
}

// New returns Instruments that use the given providers. It never changes the
// global OpenTelemetry state, and it does not own the providers: shut them
// down in the application after the servers stop.
func New(opts ...Option) *Instruments {
	ins := &Instruments{}
	for _, opt := range opts {
		opt(ins)
	}
	ins.traces = ins.tracerProvider()
	ins.metrics = ins.meterProvider()
	ins.propagator = ins.textMapPropagator()
	return ins
}

// defaultPropagator is W3C Trace Context and Baggage.
var defaultPropagator propagation.TextMapPropagator = propagation.NewCompositeTextMapPropagator(
	propagation.TraceContext{}, propagation.Baggage{},
)

func (ins *Instruments) tracerProvider() trace.TracerProvider {
	if ins.traces == nil {
		return otel.GetTracerProvider()
	}
	return ins.traces
}

func (ins *Instruments) meterProvider() metric.MeterProvider {
	if ins.metrics == nil {
		return otel.GetMeterProvider()
	}
	return ins.metrics
}

// Propagator returns the propagator the instruments inject and extract
// trace context with. Use it where another library carries the trace across
// a boundary, so that it follows the same configuration as [WithPropagator]:
//
//	opts.Propagate = func(ctx context.Context, md rpc.MetadataCarrier) {
//		ins.Propagator().Inject(ctx, md)
//	}
func (ins *Instruments) Propagator() propagation.TextMapPropagator {
	return ins.textMapPropagator()
}

func (ins *Instruments) textMapPropagator() propagation.TextMapPropagator {
	if ins.propagator == nil {
		return defaultPropagator
	}
	return ins.propagator
}
