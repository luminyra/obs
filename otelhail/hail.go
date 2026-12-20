package otelhail

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/luminyra/hail"
	"github.com/luminyra/obs/telemetry"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
)

const scope = "github.com/luminyra/obs/otelhail"

// Attribute keys of the metrics and spans.
const (
	// TypeKey is the event type, such as user.created.
	TypeKey = attribute.Key("hail.event.type")
	// ResultKey is what came of an event: delivered, failed, expired,
	// discarded or filtered.
	ResultKey = attribute.Key("hail.result")
	// IDKey is the event ID, on spans.
	IDKey = attribute.Key("hail.event.id")
	// TenantKey is the tenant the event goes to, on spans.
	TenantKey = attribute.Key("hail.tenant")
	// AttemptKey counts the attempts at the event, from 1, on spans.
	AttemptKey = attribute.Key("hail.attempt")
	// StatusKey is the HTTP status the endpoint answered other than 2xx, on spans.
	StatusKey = attribute.Key("http.response.status_code")
	// ServerKey is the host of the endpoint, on spans.
	ServerKey = attribute.Key("server.address")
)

// Inject returns a [hail.QueueConfig.Inject] that stores the trace context
// of each Enqueue with the events, in the format of the propagator of ins.
func Inject(ins *telemetry.Instruments) func(ctx context.Context, headers map[string]string) {
	propagator := ins.Propagator()
	return func(ctx context.Context, headers map[string]string) {
		propagator.Inject(ctx, propagation.MapCarrier(headers))
	}
}

// Extract returns a [hail.DispatcherConfig.Extract] that continues the
// trace context that [Inject] stored, so that an attempt's span is a child
// of the span that enqueued the event.
func Extract(ins *telemetry.Instruments) func(ctx context.Context, headers map[string]string) context.Context {
	propagator := ins.Propagator()
	return func(ctx context.Context, headers map[string]string) context.Context {
		return propagator.Extract(ctx, propagation.MapCarrier(headers))
	}
}

// Middleware traces each attempt as a client span named "deliver" and the
// event type, with the event's ID, type, tenant and attempt and the
// endpoint's host. An endpoint's answer other than 2xx sets
// http.response.status_code. A failed attempt sets the span's status to
// Error and error.type: the status code, the name of a context error,
// panic for a recovered panic, or _OTHER. The trace context is not sent to the endpoint.
func Middleware(ins *telemetry.Instruments) hail.Middleware {
	tracer := ins.TracerProvider().Tracer(scope)
	return func(next hail.Handler) hail.Handler {
		return func(ctx context.Context, d hail.Delivery) (err error) {
			attrs := []attribute.KeyValue{TypeKey.String(d.Event.Type), IDKey.String(d.Event.ID),
				TenantKey.String(d.Event.Tenant), AttemptKey.Int(d.Attempt)}
			if u, err := url.Parse(d.Endpoint.URL); err == nil && u.Hostname() != "" {
				attrs = append(attrs, ServerKey.String(u.Hostname()))
			}
			name := "deliver"
			if d.Event.Type != "" {
				name += " " + d.Event.Type
			}
			ctx, span := tracer.Start(ctx, name, trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(attrs...))
			defer func() {
				if v := recover(); v != nil {
					end(span, panicError(v))
					panic(v)
				}
				end(span, err)
			}()
			return next(ctx, d)
		}
	}
}

func end(span trace.Span, err error) {
	if err != nil {
		if status, ok := errors.AsType[*hail.StatusError](err); ok {
			span.SetAttributes(StatusKey.Int(status.Code))
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		span.SetAttributes(attribute.String("error.type", errorType(err)))
	}
	span.End()
}

// errPanic marks the error that stands for a recovered panic.
var errPanic = errors.New("panic")

// panicError returns the error recorded for a recovered panic value v. It
// matches errPanic and, when v is an error, v as well.
func panicError(v any) error {
	if err, ok := v.(error); ok {
		return fmt.Errorf("%w: %w", errPanic, err)
	}
	return fmt.Errorf("%w: %v", errPanic, v)
}

// errorType returns a low-cardinality error.type: "panic" for a recovered
// panic, the status code, the name of a context error, or _OTHER.
func errorType(err error) string {
	if errors.Is(err, errPanic) {
		return "panic"
	}
	if status, ok := errors.AsType[*hail.StatusError](err); ok {
		return fmt.Sprint(status.Code)
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "context.DeadlineExceeded"
	case errors.Is(err, context.Canceled):
		return "context.Canceled"
	}
	return "_OTHER"
}

// Boundaries of the attempt duration histogram, in seconds, up to the
// default attempt timeout and beyond.
var attemptBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 15, 30, 60}

// Boundaries of the event age histogram, in seconds: a healthy endpoint
// takes events within seconds, a failing one keeps them up to their
// lifetime, days.
var ageBuckets = []float64{0.1, 0.5, 1, 5, 15, 60, 300, 900, 3600, 4 * 3600, 12 * 3600, 86400, 3 * 86400}

// OnOutcome returns a [hail.DispatcherConfig.OnOutcome] that records each
// event a dispatcher handles with the meter provider of ins, then passes
// the outcome to next unless next is nil:
//
//	hail.events            {event}  counter, by hail.result and hail.event.type
//	hail.attempt.duration  s        histogram, by hail.result and hail.event.type, of events that were tried
//	hail.event.age         s        histogram, by hail.result and hail.event.type, from enqueueing to delivered or expired
//
// A failed result is one attempt of an event that will be tried again;
// expired is an event given up. The age of delivered events is how far
// behind the deliveries are.
func OnOutcome(ins *telemetry.Instruments, next func(context.Context, hail.Outcome)) func(context.Context, hail.Outcome) {
	m := ins.MeterProvider().Meter(scope)
	events, err := m.Int64Counter("hail.events", metric.WithUnit("{event}"),
		metric.WithDescription("Events handled by a dispatcher, by result."))
	if handle(err) {
		events = noop.Int64Counter{}
	}
	duration, err := m.Float64Histogram("hail.attempt.duration", metric.WithUnit("s"),
		metric.WithDescription("Duration of delivery attempts, by result."), metric.WithExplicitBucketBoundaries(attemptBuckets...))
	if handle(err) {
		duration = noop.Float64Histogram{}
	}
	age, err := m.Float64Histogram("hail.event.age", metric.WithUnit("s"),
		metric.WithDescription("Time from enqueueing an event to its delivery or expiry."), metric.WithExplicitBucketBoundaries(ageBuckets...))
	if handle(err) {
		age = noop.Float64Histogram{}
	}
	return func(ctx context.Context, o hail.Outcome) {
		set := metric.WithAttributeSet(attribute.NewSet(ResultKey.String(o.Result.String()), TypeKey.String(o.Event.Type)))
		events.Add(ctx, 1, set)
		if o.Attempt > 0 {
			duration.Record(ctx, o.Duration.Seconds(), set)
		}
		if (o.Result == hail.Delivered || o.Result == hail.Expired) && !o.Event.CreatedAt.IsZero() {
			age.Record(ctx, max(time.Since(o.Event.CreatedAt), 0).Seconds(), set)
		}
		if next != nil {
			next(ctx, o)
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
