package oteldove

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/luminyra/dove"
	"github.com/luminyra/errs"
	"github.com/luminyra/obs/telemetry"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/semconv/v1.45.0/messagingconv"
	"go.opentelemetry.io/otel/trace"
)

const doveScope = "github.com/luminyra/obs/oteldove"

// Publisher traces each Publish call and injects its producer context into
// every message. It preserves the batch, caller-owned headers and the wrapped
// publisher's AtomicPublisher capability. A nil publisher returns nil.
//
// The span's messaging.system is what p reports through a System() string
// method, as the dove Memory and NATS publishers and decorators that pass
// it on do. A publisher without that method, or that reports "", leaves
// messaging.system out. The returned publisher reports the same system.
func Publisher(ins *telemetry.Instruments, p dove.Publisher) dove.Publisher {
	if p == nil {
		return nil
	}
	wrapped := &dovePublisher{p: p, tracer: ins.TracerProvider().Tracer(doveScope), propagator: ins.Propagator(), system: publisherSystem(p)}
	if atomic, ok := p.(dove.AtomicPublisher); ok {
		return &atomicDovePublisher{wrapped, atomic}
	}
	return wrapped
}

type dovePublisher struct {
	p          dove.Publisher
	tracer     trace.Tracer
	propagator propagation.TextMapPropagator
	system     string
}

// publisherSystem returns the system p reports, or "". An arbitrary wrapper
// or SQL outbox need not identify a particular destination broker.
func publisherSystem(p dove.Publisher) string {
	if s, ok := p.(interface{ System() string }); ok {
		return s.System()
	}
	return ""
}

// System returns the messaging system of the wrapped publisher, so that
// further decorators and dove.PublisherSystem see it.
func (p *dovePublisher) System() string { return p.system }

// Publish starts a producer span and forwards the entire input batch once.
func (p *dovePublisher) Publish(ctx context.Context, msgs ...dove.Message) error {
	return p.send(ctx, p.p.Publish, msgs)
}

type atomicDovePublisher struct {
	*dovePublisher
	atomic dove.AtomicPublisher
}

// PublishAtomic forwards all messages in one call to the wrapped atomic publisher.
func (p *atomicDovePublisher) PublishAtomic(ctx context.Context, msgs ...dove.Message) error {
	return p.send(ctx, p.atomic.PublishAtomic, msgs)
}

func (p *dovePublisher) send(ctx context.Context, publish func(context.Context, ...dove.Message) error, msgs []dove.Message) (err error) {
	var topic string
	if len(msgs) > 0 {
		topic = msgs[0].Topic
		for _, msg := range msgs[1:] {
			if msg.Topic != topic {
				topic = ""
				break
			}
		}
	}
	attrs := messageAttrs("send", "send", topic, p.system)
	if len(msgs) > 1 {
		attrs = append(attrs, semconv.MessagingBatchMessageCount(len(msgs)))
	} else if len(msgs) == 1 && msgs[0].ID != "" {
		attrs = append(attrs, semconv.MessagingMessageID(msgs[0].ID))
	}
	ctx, span := p.tracer.Start(ctx, operationName("send", topic), trace.WithSpanKind(trace.SpanKindProducer), trace.WithAttributes(attrs...))
	defer func() {
		if v := recover(); v != nil {
			endMessageSpan(span, panicError(v))
			panic(v)
		}
		endMessageSpan(span, err)
	}()
	out := slices.Clone(msgs)
	for i := range out {
		out[i].Headers = injected(ctx, p.propagator, out[i].Headers)
	}
	return publish(ctx, out...)
}

// injected returns a copy of headers that carries the context of ctx. It
// removes stale trace state and baggage, including HTTP-canonicalized
// spellings, before injecting.
func injected(ctx context.Context, propagator propagation.TextMapPropagator, h map[string]string) map[string]string {
	headers := maps.Clone(h)
	if headers == nil {
		headers = make(map[string]string)
	}
	fields := propagator.Fields()
	for k := range headers {
		for _, field := range fields {
			if strings.EqualFold(k, field) {
				delete(headers, k)
				break
			}
		}
	}
	propagator.Inject(ctx, propagation.MapCarrier(headers))
	return headers
}

// Requester traces each Request call as a client span named "request" and
// the subject, injects its context into the request's headers and records
// the call's duration in messaging.client.operation.duration. A nil
// requester returns nil.
//
// A failed span's error.type is the errs code of the error, such as
// DOVE_NO_RESPONDERS or the code a responder answered with, the name of a
// context error, or _OTHER; an error that a responder sent back, matching
// dove.ErrRemote, also sets dove.error.remote. The span's messaging.system
// is what r reports through a System() string method, as the dove Exchange
// types do, and the returned requester reports the same system.
//
// The returned requester has only the Request method: keep the
// dove.RequestBroker for Answer and Close.
func Requester(ins *telemetry.Instruments, r dove.Requester) dove.Requester {
	if r == nil {
		return nil
	}
	meter := ins.MeterProvider().Meter(doveScope)
	duration, err := messagingconv.NewClientOperationDuration(meter)
	if err != nil {
		otel.Handle(err)
	}
	var system string
	if s, ok := r.(interface{ System() string }); ok {
		system = s.System()
	}
	return &doveRequester{r: r, tracer: ins.TracerProvider().Tracer(doveScope), propagator: ins.Propagator(), duration: duration, system: system}
}

type doveRequester struct {
	r          dove.Requester
	tracer     trace.Tracer
	propagator propagation.TextMapPropagator
	duration   messagingconv.ClientOperationDuration
	system     string
}

// System returns the messaging system of the wrapped requester, so that
// further decorators see it.
func (r *doveRequester) System() string { return r.system }

// Request starts a client span, sends req with its context and records the outcome.
func (r *doveRequester) Request(ctx context.Context, req dove.Message) (reply dove.Message, err error) {
	// A request is sent; waiting for its reply is part of the same operation.
	// The subject goes on the span only: subjects often carry IDs, so the
	// metric attributes leave it out to keep their cardinality bounded.
	attrs := messageAttrs("request", "send", "", r.system)
	opts := []trace.SpanStartOption{trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(attrs...)}
	if req.Topic != "" {
		opts = append(opts, trace.WithAttributes(semconv.MessagingDestinationName(req.Topic)))
	}
	if req.ID != "" {
		opts = append(opts, trace.WithAttributes(semconv.MessagingMessageID(req.ID)))
	}
	ctx, span := r.tracer.Start(ctx, operationName("request", req.Topic), opts...)
	start := time.Now()
	defer func() {
		v := recover()
		outcome := err
		if v != nil {
			outcome = panicError(v)
		}
		if outcome != nil {
			attrs = append(attrs, semconv.ErrorTypeKey.String(errorType(outcome)))
			if errors.Is(outcome, dove.ErrRemote) {
				remote := attribute.Bool("dove.error.remote", true)
				attrs = append(attrs, remote)
				span.SetAttributes(remote)
			}
		}
		r.duration.RecordSet(ctx, time.Since(start).Seconds(), attribute.NewSet(attrs...))
		endMessageSpan(span, outcome)
		if v != nil {
			panic(v)
		}
	}()
	req.Headers = injected(ctx, r.propagator, req.Headers)
	return r.r.Request(ctx, req)
}

func operationName(op, topic string) string {
	if topic == "" {
		return op
	}
	return op + " " + topic
}

func messageAttrs(op, opType, topic, system string) []attribute.KeyValue {
	attrs := []attribute.KeyValue{semconv.MessagingOperationName(op), semconv.MessagingOperationTypeKey.String(opType)}
	if topic != "" {
		attrs = append(attrs, semconv.MessagingDestinationName(topic))
	}
	if system != "" {
		attrs = append(attrs, attribute.String("messaging.system", system), semconv.MessagingSystemNameKey.String(system))
	}
	return attrs
}

func endMessageSpan(span trace.Span, err error) {
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		span.SetAttributes(semconv.ErrorTypeKey.String(errorType(err)))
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
// panic, the errs code, such as DOVE_UNSUPPORTED, the name of a context
// error, or _OTHER.
func errorType(err error) string {
	if errors.Is(err, errPanic) {
		return "panic"
	}
	if code, ok := errs.Code.From(err); ok {
		return code
	}
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "context.DeadlineExceeded"
	case errors.Is(err, context.Canceled):
		return "context.Canceled"
	}
	return "_OTHER"
}

type messageHeaders struct{ propagation.MapCarrier }

// Get accepts the canonical and lowercase propagation headers used by brokers.
func (h messageHeaders) Get(key string) string {
	if value, ok := h.MapCarrier[key]; ok {
		return value
	}
	for k, v := range h.MapCarrier {
		if strings.EqualFold(k, key) {
			return v
		}
	}
	return ""
}

// Middleware traces each handler invocation as a consumer span, continuing
// the context carried in the message. It records the processing duration in
// seconds and counts successful and failed invocations, including retries.
func Middleware(ins *telemetry.Instruments) dove.Middleware {
	return middleware(ins, trace.SpanKindConsumer)
}

// ResponderMiddleware is Middleware for a dove.Responder: it traces each
// request it answers as a server span, the counterpart of the client span
// of Requester, with the same name, attributes and metrics as Middleware.
// Install it in dove.ResponderConfig.Middleware.
func ResponderMiddleware(ins *telemetry.Instruments) dove.Middleware {
	return middleware(ins, trace.SpanKindServer)
}

func middleware(ins *telemetry.Instruments, kind trace.SpanKind) dove.Middleware {
	tracer := ins.TracerProvider().Tracer(doveScope)
	meter := ins.MeterProvider().Meter(doveScope)
	propagator := ins.Propagator()
	duration, err := messagingconv.NewProcessDuration(meter)
	if err != nil {
		otel.Handle(err)
	}
	count, err := meter.Int64Counter("messaging.process.count", metric.WithUnit("{message}"), metric.WithDescription("Number of completed message handler invocations."))
	if err != nil {
		otel.Handle(err)
		count = noop.Int64Counter{}
	}
	return func(next dove.Handler) dove.Handler {
		return func(ctx context.Context, msg dove.Message) (err error) {
			remote := propagator.Extract(ctx, messageHeaders{propagation.MapCarrier(msg.Headers)})
			info, _ := dove.FromContext(ctx)
			// The concrete topic goes on the span only. The metrics carry the
			// subscribed destination, which the code chooses, as
			// messaging.destination.template, so that IDs in topics do not
			// multiply their time series.
			attrs := messageAttrs("process", "process", "", info.System)
			if info.Group != "" {
				attrs = append(attrs, semconv.MessagingConsumerGroupName(info.Group))
			}
			if info.Topic != "" {
				attrs = append(attrs, semconv.MessagingDestinationTemplate(info.Topic))
			}
			opts := []trace.SpanStartOption{trace.WithSpanKind(kind), trace.WithAttributes(attrs...)}
			if msg.Topic != "" {
				opts = append(opts, trace.WithAttributes(semconv.MessagingDestinationName(msg.Topic)))
			}
			if msg.ID != "" {
				opts = append(opts, trace.WithAttributes(semconv.MessagingMessageID(msg.ID)))
			}
			if info.Attempt > 0 {
				opts = append(opts, trace.WithAttributes(attribute.Int("messaging.message.delivery_count", info.Attempt)))
			}
			ambient, parent := trace.SpanContextFromContext(ctx), trace.SpanContextFromContext(remote)
			if ambient.IsValid() && parent.IsValid() && (ambient.TraceID() != parent.TraceID() || ambient.SpanID() != parent.SpanID()) {
				opts = append(opts, trace.WithLinks(trace.LinkFromContext(ctx)))
			}
			ctx, span := tracer.Start(remote, operationName("process", msg.Topic), opts...)
			start := time.Now()
			defer func() {
				v := recover()
				outcome := err
				if v != nil {
					outcome = panicError(v)
				}
				result := "success"
				if outcome != nil {
					result = "error"
				}
				attrs = append(attrs, attribute.String("messaging.process.result", result))
				set := attribute.NewSet(attrs...)
				duration.RecordSet(ctx, time.Since(start).Seconds(), set)
				count.Add(ctx, 1, metric.WithAttributeSet(set))
				endMessageSpan(span, outcome)
				if v != nil {
					panic(v)
				}
			}()
			return next(ctx, msg)
		}
	}
}
