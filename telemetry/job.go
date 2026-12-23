package telemetry

import (
	"context"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// StartJob starts the span of one run of the background job name, such as a
// ticker that syncs a catalog or flushes a buffer, and returns the context
// that carries it and a function that ends it.
//
// The span is the root of a trace of its own, so that each run is a trace
// rather than a child of whatever started the loop, which would put hours of
// runs into one trace. When ctx carries a span, such as that of an admin
// request that triggered the run, the job's span links to it instead.
//
// end records a non-nil error on the span, sets its status to Error, and
// ends it; call it once, when the run returns:
//
//	ctx, end := ins.StartJob(ctx, "catalog.sync")
//	err := sync(ctx)
//	end(err)
//
// Where something above recovers a panic of the run, defer [End] instead, so
// that the span ends then too.
func (ins *Instruments) StartJob(ctx context.Context, name string, attrs ...attribute.KeyValue) (context.Context, func(error)) {
	opts := []trace.SpanStartOption{trace.WithNewRoot(), trace.WithAttributes(attrs...)}
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		opts = append(opts, trace.WithLinks(trace.Link{SpanContext: sc}))
	}
	ctx, span := ins.tracerProvider().Tracer(proxyScope).Start(ctx, name, opts...)
	return ctx, func(err error) {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		}
		span.End()
	}
}
