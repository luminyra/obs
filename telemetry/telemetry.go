// Package telemetry instruments HTTP and gRPC with OpenTelemetry traces and
// metrics, and correlates slog records with the current span. [Setup]
// builds the SDK with OTLP exporters and, optionally, a Prometheus scrape
// endpoint from a [Config]; an application that configures the SDK itself
// passes its providers to [New] and owns their shutdown.
//
// [Prometheus] is a metric reader that serves the Prometheus text and
// OpenMetrics formats without the Prometheus client library.
// [ProxyMetrics] records rate, errors and duration for a reverse proxy per
// route and per upstream, without allocating per request.
//
// Instrumentation for cask and dove lives in the separate modules
// github.com/luminyra/obs/otelcask and github.com/luminyra/obs/oteldove, so
// that this module does not depend on them. Both take an [*Instruments].
package telemetry

import (
	"context"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

// Instruments adds tracing and metrics to HTTP and gRPC with one set of
// providers. It is safe for concurrent use. The zero value behaves like
// New() with no options, except that it reads the global providers each
// time an instrument is created rather than once.
type Instruments struct {
	traces     trace.TracerProvider
	metrics    metric.MeterProvider
	propagator propagation.TextMapPropagator
	shutdown   func(context.Context) error // set by Setup
	prometheus *Prometheus                 // set by Setup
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

// TracerProvider returns the provider the instruments create spans with.
// Instrumentation for other libraries, such as otelcask and oteldove, uses it
// to follow the same configuration as [WithTracerProvider].
func (ins *Instruments) TracerProvider() trace.TracerProvider {
	return ins.tracerProvider()
}

// MeterProvider returns the provider the instruments record metrics with.
// Instrumentation for other libraries, such as otelcask and oteldove, uses it
// to follow the same configuration as [WithMeterProvider].
func (ins *Instruments) MeterProvider() metric.MeterProvider {
	return ins.meterProvider()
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
