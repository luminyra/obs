package oteltrans_test

import (
	"github.com/luminyra/obs/oteltrans"
	"github.com/luminyra/obs/telemetry"
	"github.com/luminyra/trans/rest"
)

// ExampleInstrumentation traces the HTTP requests and RPCs of a rest server.
func ExampleInstrumentation() {
	ins := telemetry.New()
	srv := rest.NewServer(rest.ServerOptions{
		Instrumentation: oteltrans.Instrumentation(ins),
	})
	_ = srv
}
