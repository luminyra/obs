package otelhail_test

import (
	"context"
	"fmt"

	"github.com/luminyra/hail"
	"github.com/luminyra/obs/otelhail"
	"github.com/luminyra/obs/telemetry"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// The trace context of the change that enqueued an event follows it to its
// delivery attempt, whose span becomes a child of the change's.
func ExampleMiddleware() {
	spans := tracetest.NewSpanRecorder()
	traces := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	ins := telemetry.New(telemetry.WithTracerProvider(traces))

	// The request that changed a user enqueues a webhook.
	ctx, change := traces.Tracer("app").Start(context.Background(), "POST /users")
	headers := map[string]string{}
	otelhail.Inject(ins)(ctx, headers)
	change.End()

	// Later, a dispatcher delivers it.
	send := otelhail.Middleware(ins)(func(context.Context, hail.Delivery) error { return nil })
	attempt := otelhail.Extract(ins)(context.Background(), headers)
	_ = send(attempt, hail.Delivery{Event: hail.Event{Type: "user.created", Headers: headers}, Attempt: 1})

	deliver := spans.Ended()[1]
	fmt.Println(deliver.Name(), deliver.Parent().SpanID() == change.SpanContext().SpanID())
	// Output:
	// deliver user.created true
}
