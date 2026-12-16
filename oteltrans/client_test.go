package oteltrans

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"

	"github.com/luminyra/disc"
	"github.com/luminyra/obs/otelresil"
	"github.com/luminyra/obs/telemetry"
	"github.com/luminyra/resil"
	"github.com/luminyra/trans/rpc"
	"go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
)

type health struct {
	healthpb.UnimplementedHealthServer
	calls    atomic.Int32
	deadline atomic.Bool
	trace    atomic.Value // trace.TraceID
	fail     bool
}

func (h *health) Check(ctx context.Context, _ *healthpb.HealthCheckRequest) (*healthpb.HealthCheckResponse, error) {
	h.calls.Add(1)
	_, ok := ctx.Deadline()
	h.deadline.Store(ok)
	h.trace.Store(trace.SpanContextFromContext(ctx).TraceID())
	if h.fail {
		return nil, status.Error(codes.Unavailable, "down")
	}
	return &healthpb.HealthCheckResponse{Status: healthpb.HealthCheckResponse_SERVING}, nil
}

func serve(t *testing.T, h *health, ins *telemetry.Instruments) string {
	t.Helper()
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := grpc.NewServer(ins.GRPCServerOption())
	healthpb.RegisterHealthServer(s, h)
	go s.Serve(lis)
	t.Cleanup(s.Stop)
	return lis.Addr().String()
}

// A call through a disc:/// target continues the caller's trace at the
// server, and gets a deadline it did not have.
func TestClient(t *testing.T) {
	spans := tracetest.NewSpanRecorder()
	traces := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	defer traces.Shutdown(context.Background())
	ins := telemetry.New(telemetry.WithTracerProvider(traces), telemetry.WithMeterProvider(metric.NewMeterProvider()))

	h := &health{}
	addr := serve(t, h, ins)
	opts := Client(ins, ClientConfig{Name: "health", Discoverer: disc.NewStatic(disc.Instance{Service: "health", Addr: addr})})
	conn, err := rpc.Dial("disc:///health", opts)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	ctx, span := traces.Tracer("test").Start(t.Context(), "caller")
	_, err = healthpb.NewHealthClient(conn).Check(ctx, &healthpb.HealthCheckRequest{})
	span.End()
	if err != nil {
		t.Fatal(err)
	}
	if got := h.trace.Load(); got != span.SpanContext().TraceID() {
		t.Fatalf("server trace %v, caller %v", got, span.SpanContext().TraceID())
	}
	if !h.deadline.Load() {
		t.Fatal("the call had no deadline")
	}
	var client bool
	for _, s := range spans.Ended() {
		client = client || s.SpanKind() == trace.SpanKindClient
	}
	if !client {
		t.Fatal("no client span")
	}
}

// A dependency that keeps failing opens the breaker, which then fails calls
// without reaching it.
func TestClientBreaker(t *testing.T) {
	ins := telemetry.New(telemetry.WithMeterProvider(metric.NewMeterProvider()))
	h := &health{fail: true}
	opts := Client(ins, ClientConfig{Name: "health", Breaker: resil.BreakerConfig{Failures: 2}, Metrics: otelresil.New(ins)})
	conn, err := rpc.Dial(serve(t, h, ins), opts)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	client := healthpb.NewHealthClient(conn)
	for range 2 {
		if _, err := client.Check(t.Context(), &healthpb.HealthCheckRequest{}); status.Code(err) != codes.Unavailable {
			t.Fatal(err)
		}
	}
	_, err = client.Check(t.Context(), &healthpb.HealthCheckRequest{})
	if !errors.Is(err, resil.ErrOpen) || h.calls.Load() != 2 {
		t.Fatal(err, h.calls.Load())
	}
}

// One attempt calls once; an unnamed dependency still gets its policies.
func TestClientWithoutRetries(t *testing.T) {
	ins := telemetry.New(telemetry.WithMeterProvider(metric.NewMeterProvider()))
	opts := Client(ins, ClientConfig{Retry: resil.Retry{Attempts: 1}})
	if len(opts.UnaryInterceptors) != 2 || opts.Discoverer != nil || len(opts.StatsHandlers) != 1 {
		t.Fatal(len(opts.UnaryInterceptors), opts.Discoverer, len(opts.StatsHandlers))
	}
	if opts := Client(ins, ClientConfig{}); len(opts.UnaryInterceptors) != 3 {
		t.Fatal(len(opts.UnaryInterceptors))
	}
}
