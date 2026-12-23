package oteltrans

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/luminyra/obs/telemetry"
	"github.com/luminyra/trans/rest"
	"go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

var echo = grpc.ServiceDesc{
	ServiceName: "test.Echo",
	HandlerType: (*any)(nil),
	Methods: []grpc.MethodDesc{{
		MethodName: "Check",
		Handler: func(_ any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
			in := new(healthpb.HealthCheckRequest)
			if err := dec(in); err != nil {
				return nil, err
			}
			return interceptor(ctx, in, &grpc.UnaryServerInfo{FullMethod: "/test.Echo/Check"}, func(context.Context, any) (any, error) {
				return &healthpb.HealthCheckResponse{Status: healthpb.HealthCheckResponse_SERVING}, nil
			})
		},
	}},
}

// A gateway request makes one trace: the HTTP span, named after the route,
// and the RPC's server span below it.
func TestInstrumentation(t *testing.T) {
	spans := tracetest.NewSpanRecorder()
	traces := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	metrics := metric.NewMeterProvider()
	defer traces.Shutdown(context.Background())
	ins := telemetry.New(telemetry.WithTracerProvider(traces), telemetry.WithMeterProvider(metrics))

	var accessTrace trace.TraceID
	server := rest.NewServer(rest.ServerOptions{
		GRPCAddr: "127.0.0.1:0", HTTPAddr: "127.0.0.1:0",
		HTTPMiddleware: []func(http.Handler) http.Handler{func(h http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				h.ServeHTTP(w, r)
				accessTrace = trace.SpanContextFromContext(r.Context()).TraceID()
			})
		}},
		Instrumentation: Instrumentation(ins),
	})
	gw := server.Gateway()
	check := func(ctx context.Context, in *healthpb.HealthCheckRequest, opts ...grpc.CallOption) (*healthpb.HealthCheckResponse, error) {
		out := new(healthpb.HealthCheckResponse)
		return out, gw.Conn().Invoke(ctx, "/test.Echo/Check", in, out, opts...)
	}
	err := gw.Register(rest.Service{
		Name:     "test.Echo",
		Install:  func(s grpc.ServiceRegistrar) { s.RegisterService(&echo, struct{}{}) },
		Bindings: []rest.Binding{rest.Unary("GET /v1/echo/{service}", check)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		server.Shutdown(ctx)
	}()

	resp, err := http.Get("http://" + server.HTTPAddr().String() + "/v1/echo/up")
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}

	// The client can have the whole response before the handler returns and
	// ends the HTTP span. Shutdown waits for the handler.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	ended := spans.Ended()
	byName := map[string]sdktrace.ReadOnlySpan{}
	for _, s := range ended {
		byName[s.Name()] = s
	}
	httpSpan, rpcSpan := byName["GET /v1/echo/{service}"], byName["test.Echo/Check"]
	if httpSpan == nil || rpcSpan == nil {
		names := make([]string, 0, len(ended))
		for _, s := range ended {
			names = append(names, s.Name())
		}
		t.Fatalf("spans = %v", names)
	}
	if rpcSpan.Parent().SpanID() != httpSpan.SpanContext().SpanID() || rpcSpan.SpanContext().TraceID() != httpSpan.SpanContext().TraceID() {
		t.Fatal("the RPC span is not a child of the HTTP span")
	}
	if accessTrace != httpSpan.SpanContext().TraceID() {
		t.Fatal("the HTTP middleware runs outside the span")
	}
}
