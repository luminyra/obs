// Package oteltrans observes a github.com/luminyra/trans server with
// OpenTelemetry, using the providers of a [telemetry.Instruments]. It is a
// separate module so that telemetry does not depend on trans.
//
//	server := rest.NewServer(rest.ServerOptions{
//		GRPCAddr: ":9090", HTTPAddr: ":8080",
//		Instrumentation: oteltrans.Instrumentation(ins),
//	})
package oteltrans
