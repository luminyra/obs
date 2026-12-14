// Package oteldove traces dove publishers, handlers, requests and
// responders with OpenTelemetry, using the providers and propagator of a
// [telemetry.Instruments]. It is a separate module so that services which
// instrument HTTP and gRPC with telemetry do not depend on dove.
//
//	ins := telemetry.New(telemetry.WithTracerProvider(tp), telemetry.WithMeterProvider(mp))
//	publisher := oteldove.Publisher(ins, broker)
//	consumer := dove.NewConsumer(source, handle, dove.ConsumerConfig{
//		Middleware: []dove.Middleware{oteldove.Middleware(ins)},
//	})
//
// For request and reply, wrap the requester and install ResponderMiddleware
// in the responder, so that each request is a client span and its handling
// the server span beneath it:
//
//	requester := oteldove.Requester(ins, exchange)
//	responder := dove.NewResponder(calls, answer, dove.ResponderConfig{
//		Middleware: []dove.Middleware{oteldove.ResponderMiddleware(ins)},
//	})
package oteldove
