// Package otelcask traces and measures cask statements with OpenTelemetry,
// using the providers of a [telemetry.Instruments]. It is a separate module
// so that services which instrument HTTP and gRPC with telemetry do not
// depend on cask and its database drivers.
//
//	ins := telemetry.New(telemetry.WithTracerProvider(tp), telemetry.WithMeterProvider(mp))
//	db, err := cask.New(pool, cask.Config{Dialect: cask.Postgres, Hook: otelcask.Hook(ins)})
package otelcask
