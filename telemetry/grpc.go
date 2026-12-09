package telemetry

import (
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"google.golang.org/grpc"
	"google.golang.org/grpc/stats"
)

// GRPCServerOption installs [Instruments.GRPCServerHandler] on a server to
// record a server span and metrics for each RPC:
//
//	server := grpc.NewServer(ins.GRPCServerOption())
func (ins *Instruments) GRPCServerOption() grpc.ServerOption {
	return grpc.StatsHandler(ins.GRPCServerHandler())
}

// GRPCDialOption installs [Instruments.GRPCClientHandler] on a client
// connection to record client spans and metrics and propagate trace context
// to the server:
//
//	conn, err := grpc.NewClient(target, ins.GRPCDialOption(), grpc.WithTransportCredentials(creds))
func (ins *Instruments) GRPCDialOption() grpc.DialOption {
	return grpc.WithStatsHandler(ins.GRPCClientHandler())
}

// GRPCServerHandler returns the stats handler that records a server span and
// metrics per RPC. Use it where server options do not apply, such as
// rpc.Options.StatsHandlers from github.com/luminyra/trans/rpc, which
// trans/rest also applies to in-process calls.
func (ins *Instruments) GRPCServerHandler() stats.Handler {
	return otelgrpc.NewServerHandler(ins.grpcOptions()...)
}

// GRPCClientHandler returns the stats handler that records a client span and
// metrics per RPC and sends the trace context.
func (ins *Instruments) GRPCClientHandler() stats.Handler {
	return otelgrpc.NewClientHandler(ins.grpcOptions()...)
}

func (ins *Instruments) grpcOptions() []otelgrpc.Option {
	return []otelgrpc.Option{
		otelgrpc.WithTracerProvider(ins.tracerProvider()),
		otelgrpc.WithMeterProvider(ins.meterProvider()),
		otelgrpc.WithPropagators(ins.textMapPropagator()),
	}
}
