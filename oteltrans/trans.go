package oteltrans

import (
	"context"
	"net/http"

	"github.com/luminyra/obs/telemetry"
	"github.com/luminyra/trans/rest"
	"github.com/luminyra/trans/rpc"
	"google.golang.org/grpc/stats"
)

// Instrumentation traces and measures a [rest.Server] with the providers
// of ins:
//
//   - every HTTP request gets a span and metrics through ins.HTTP, named
//     after the matched gateway route, such as "POST /v1/orders", rather
//     than the prefix the gateway is mounted under;
//   - every RPC, native or from the gateway, through the gRPC server stats
//     handler;
//   - an RPC from the gateway continues the trace of its HTTP request, as
//     a child of the HTTP span.
//
// The server's HTTP middleware, such as an access log, runs inside the
// HTTP span, so its records carry the trace.
func Instrumentation(ins *telemetry.Instruments) rest.Instrumentation {
	propagator := ins.Propagator()
	return rest.Instrumentation{
		HTTP:          ins.HTTP,
		StatsHandlers: []stats.Handler{ins.GRPCServerHandler()},
		Propagate: func(ctx context.Context, md rpc.MetadataCarrier) {
			propagator.Inject(ctx, md)
		},
		Route: func(r *http.Request, template string) { telemetry.SetHTTPRoute(r, template) },
	}
}
