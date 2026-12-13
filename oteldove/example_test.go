package oteldove_test

import (
	"context"
	"fmt"

	"github.com/luminyra/dove"
	"github.com/luminyra/obs/oteldove"
	"github.com/luminyra/obs/telemetry"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func ExampleMiddleware() {
	ctx := context.Background()
	spans := tracetest.NewSpanRecorder()
	traces := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	defer traces.Shutdown(ctx)
	ins := telemetry.New(telemetry.WithTracerProvider(traces))

	broker := dove.NewMemory()
	defer broker.Close()
	source, err := broker.Subscribe("orders.created", "payments")
	if err != nil {
		panic(err)
	}
	processed := make(chan struct{})
	consumer := dove.NewConsumer(source, func(context.Context, dove.Message) error {
		close(processed)
		return nil
	}, dove.ConsumerConfig{Middleware: []dove.Middleware{oteldove.Middleware(ins)}})
	if err := consumer.Start(ctx); err != nil {
		panic(err)
	}
	publisher := oteldove.Publisher(ins, broker)
	if err := publisher.Publish(ctx, dove.Message{Topic: "orders.created", ID: "order-7"}); err != nil {
		panic(err)
	}
	<-processed
	if err := consumer.Shutdown(ctx); err != nil {
		panic(err)
	}

	for _, span := range spans.Ended() {
		fmt.Println(span.Name(), span.Parent().IsRemote())
	}
	// Unordered output:
	// send orders.created false
	// process orders.created true
}
