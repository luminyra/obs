// Command gateway sends two HTTP requests through a gateway that calls a gRPC
// health service on loopback, and prints the correlated logs, spans and
// metrics. Signals are collected in memory, so no collector is needed.
//
// newBackend, dialBackend and newGateway hold the telemetry wiring; the rest
// of the file runs them and prints what was recorded.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"time"

	"github.com/luminyra/obs/telemetry"
	"github.com/luminyra/sl"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"google.golang.org/grpc"
	grpccodes "google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
)

const (
	healthRoute   = "/healthz"
	incomingTrace = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
)

// newBackend returns a gRPC server that records a span and metrics per call.
func newBackend(ins *telemetry.Instruments, logger *slog.Logger) *grpc.Server {
	server := grpc.NewServer(ins.GRPCServerOption())
	healthpb.RegisterHealthServer(server, healthService{logger: logger})
	return server
}

// dialBackend returns a client connection that continues the caller's trace.
func dialBackend(ins *telemetry.Instruments, target string) (*grpc.ClientConn, error) {
	return grpc.NewClient(target, ins.GRPCDialOption(),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	)
}

// newGateway serves GET /healthz by calling the backend.
func newGateway(ins *telemetry.Instruments, logger *slog.Logger, backend healthpb.HealthClient) http.Handler {
	mux := http.NewServeMux()
	// ServeMux sets r.Pattern, which names the span and labels the metrics.
	mux.HandleFunc("GET "+healthRoute, func(w http.ResponseWriter, r *http.Request) {
		reply, err := backend.Check(r.Context(), &healthpb.HealthCheckRequest{Service: r.URL.Query().Get("service")})
		if err != nil || reply.GetStatus() != healthpb.HealthCheckResponse_SERVING {
			http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	// The access logger runs inside the HTTP server span, so its records
	// carry the span's trace and span IDs.
	return ins.HTTP(sl.HTTPMiddleware(logger, sl.HTTPConfig{})(mux))
}

type healthService struct {
	healthpb.UnimplementedHealthServer
	logger *slog.Logger
}

func (s healthService) Check(ctx context.Context, req *healthpb.HealthCheckRequest) (*healthpb.HealthCheckResponse, error) {
	if req.GetService() == "unavailable" {
		s.logger.ErrorContext(ctx, "health check failed")
		return nil, status.Error(grpccodes.Unavailable, "service unavailable")
	}
	s.logger.InfoContext(ctx, "health check passed")
	return &healthpb.HealthCheckResponse{Status: healthpb.HealthCheckResponse_SERVING}, nil
}

func main() {
	if err := printSignals(os.Stdout); err != nil {
		log.Fatal(err)
	}
}

func printSignals(output io.Writer) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	result, err := run(ctx, output)
	if err != nil {
		return err
	}
	for _, code := range result.responses {
		fmt.Fprintf(output, "HTTP %d\n", code)
	}
	for _, span := range result.spans {
		fmt.Fprintf(output, "span %s %s status=%s trace_id=%s span_id=%s parent_span_id=%s\n",
			span.SpanKind(), span.Name(), span.Status().Code, span.SpanContext().TraceID(),
			span.SpanContext().SpanID(), span.Parent().SpanID())
	}
	for _, scope := range result.metrics.ScopeMetrics {
		for _, metric := range scope.Metrics {
			if data, ok := metric.Data.(metricdata.Histogram[float64]); ok {
				for _, point := range data.DataPoints {
					fmt.Fprintf(output, "metric %s count=%d %s\n", metric.Name, point.Count,
						point.Attributes.Encoded(attribute.DefaultEncoder()))
				}
			}
		}
	}
	return nil
}

// report holds what one run recorded.
type report struct {
	responses []int
	spans     []sdktrace.ReadOnlySpan
	metrics   metricdata.ResourceMetrics
}

// run configures in-memory providers, serves the backend and the gateway on
// loopback, and sends one successful and one failing request; the failing
// request continues an upstream trace.
func run(ctx context.Context, output io.Writer) (result report, err error) {
	res := resource.NewSchemaless(attribute.String("service.name", "obs-gateway-example"))
	recorder := tracetest.NewSpanRecorder()
	traces := sdktrace.NewTracerProvider(sdktrace.WithResource(res), sdktrace.WithSpanProcessor(recorder))
	reader := sdkmetric.NewManualReader()
	metrics := sdkmetric.NewMeterProvider(sdkmetric.WithResource(res), sdkmetric.WithReader(reader))
	// The application owns the providers and shuts them down last.
	defer func() {
		shutdown, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		err = errors.Join(err, traces.Shutdown(shutdown), metrics.Shutdown(shutdown))
	}()
	ins := telemetry.New(telemetry.WithTracerProvider(traces), telemetry.WithMeterProvider(metrics))
	logger := slog.New(telemetry.LogMiddleware()(slog.NewJSONHandler(output, nil)))

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return result, err
	}
	backend := newBackend(ins, logger)
	done := make(chan error, 1)
	go func() { done <- backend.Serve(listener) }()
	defer func() {
		backend.GracefulStop()
		if serveErr := <-done; !errors.Is(serveErr, grpc.ErrServerStopped) {
			err = errors.Join(err, serveErr)
		}
	}()
	conn, err := dialBackend(ins, listener.Addr().String())
	if err != nil {
		return result, err
	}
	defer conn.Close()
	edge := httptest.NewServer(newGateway(ins, logger, healthpb.NewHealthClient(conn)))
	defer edge.Close()

	for _, path := range []string{healthRoute, healthRoute + "?service=unavailable"} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, edge.URL+path, nil)
		if err != nil {
			return result, err
		}
		if path != healthRoute {
			req.Header.Set("traceparent", incomingTrace)
		}
		res, err := edge.Client().Do(req)
		if err != nil {
			return result, err
		}
		_, readErr := io.Copy(io.Discard, res.Body)
		if err := errors.Join(readErr, res.Body.Close()); err != nil {
			return result, err
		}
		result.responses = append(result.responses, res.StatusCode)
	}
	edge.Close() // wait for the server spans to end
	result.spans = recorder.Ended()
	err = reader.Collect(ctx, &result.metrics)
	return result, err
}
