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

func ExampleRequester() {
	ctx := context.Background()
	spans := tracetest.NewSpanRecorder()
	traces := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	defer traces.Shutdown(ctx)
	ins := telemetry.New(telemetry.WithTracerProvider(traces))

	exchange := dove.NewExchange(dove.ExchangeConfig{})
	defer exchange.Close()
	calls, err := exchange.Answer("users.get", "users")
	if err != nil {
		panic(err)
	}
	responder := dove.NewResponder(calls, func(_ context.Context, req dove.Message) (dove.Message, error) {
		return dove.Message{Payload: []byte("user " + string(req.Payload))}, nil
	}, dove.ResponderConfig{Middleware: []dove.Middleware{oteldove.ResponderMiddleware(ins)}})
	if err := responder.Start(ctx); err != nil {
		panic(err)
	}
	requester := oteldove.Requester(ins, exchange)
	reply, err := requester.Request(ctx, dove.Message{Topic: "users.get", Payload: []byte("7")})
	if err != nil {
		panic(err)
	}
	if err := responder.Shutdown(ctx); err != nil {
		panic(err)
	}

	fmt.Println(string(reply.Payload))
	for _, span := range spans.Ended() {
		fmt.Println(span.Name(), span.SpanKind())
	}
	// Output:
	// user 7
	// process users.get server
	// request users.get client
}
