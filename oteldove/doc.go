// Package oteldove traces dove publishers and handlers with OpenTelemetry,
// using the providers and propagator of a [telemetry.Instruments]. It is a
// separate module so that services which instrument HTTP and gRPC with
// telemetry do not depend on dove.
//
//	ins := telemetry.New(telemetry.WithTracerProvider(tp), telemetry.WithMeterProvider(mp))
//	publisher := oteldove.Publisher(ins, broker)
//	consumer := dove.NewConsumer(source, handle, dove.ConsumerConfig{
//		Middleware: []dove.Middleware{oteldove.Middleware(ins)},
//	})
package oteldove
