package telemetry_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"

	"github.com/luminyra/obs"
	"github.com/luminyra/obs/telemetry"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/baggage"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// textHandler writes text records without the time, to keep the output stable.
func textHandler() slog.Handler {
	return slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && a.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return a
		},
	})
}

func ExampleNew() {
	spans := tracetest.NewSpanRecorder()
	// In production, configure the provider with an exporter instead.
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	defer tp.Shutdown(context.Background())
	ins := telemetry.New(telemetry.WithTracerProvider(tp))

	mux := http.NewServeMux()
	mux.HandleFunc("POST /orders", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
	})
	server := httptest.NewServer(ins.HTTP(mux)) // or &http.Server{Handler: ins.HTTP(mux)}
	defer server.Close()

	client := &http.Client{Transport: ins.HTTPTransport(nil)}
	res, err := client.Post(server.URL+"/orders", "application/json", strings.NewReader(`{"sku":"A1"}`))
	if err != nil {
		fmt.Println(err)
		return
	}
	_, _ = io.Copy(io.Discard, res.Body)
	res.Body.Close()
	server.Close() // wait for the server span to end

	fmt.Println(res.Status)
	// The client span starts the trace and the server span continues it.
	for _, span := range spans.Ended() {
		fmt.Println(span.SpanKind(), span.Parent().IsValid())
	}
	// Unordered output:
	// 201 Created
	// client false
	// server true
}

func ExampleInstruments_Propagator() {
	ins := telemetry.New()
	ctx := propagation.TraceContext{}.Extract(context.Background(), propagation.MapCarrier{
		"traceparent": "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
	})
	tenant, _ := baggage.NewMember("tenant", "acme")
	bag, _ := baggage.New(tenant)
	ctx = baggage.ContextWithBaggage(ctx, bag)

	// A carrier of another library, such as rpc.MetadataCarrier, receives
	// the same fields that the HTTP and gRPC instrumentation send.
	carrier := propagation.MapCarrier{}
	ins.Propagator().Inject(ctx, carrier)
	fmt.Println(carrier.Get("traceparent"))
	fmt.Println(carrier.Get("baggage"))
	// Output:
	// 00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01
	// tenant=acme
}

func ExampleTraceLogAttrs() {
	// TraceLogAttrs is an obs.AttrFunc, so it also composes with obs.NewHandler
	// and any other handler that accepts attribute functions.
	logger := slog.New(obs.NewHandler(textHandler(), telemetry.TraceLogAttrs))
	ctx := propagation.TraceContext{}.Extract(context.Background(), propagation.MapCarrier{
		"traceparent": "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-00",
	})
	logger.InfoContext(ctx, "charged")
	// Output:
	// level=INFO msg=charged trace_id=4bf92f3577b34da6a3ce929d0e0e4736 span_id=00f067aa0ba902b7
}

type tenantKey struct{}

func ExampleLogMiddleware() {
	tenant := func(ctx context.Context) []slog.Attr {
		if id, ok := ctx.Value(tenantKey{}).(string); ok {
			return []slog.Attr{slog.String("tenant", id)}
		}
		return nil
	}
	logger := slog.New(telemetry.LogMiddleware(tenant)(textHandler()))

	// A handler instrumented with Instruments.HTTP receives the server span in
	// its context. Here the span context comes from an upstream traceparent.
	ctx := propagation.TraceContext{}.Extract(context.Background(), propagation.MapCarrier{
		"traceparent": "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-00",
	})
	ctx = context.WithValue(ctx, tenantKey{}, "acme")
	logger.WithGroup("payment").InfoContext(ctx, "charged", "amount", 120)
	// Output:
	// level=INFO msg=charged trace_id=4bf92f3577b34da6a3ce929d0e0e4736 span_id=00f067aa0ba902b7 tenant=acme payment.amount=120
}

func ExampleSetHTTPRoute() {
	spans := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	defer tp.Shutdown(context.Background())
	ins := telemetry.New(telemetry.WithTracerProvider(tp))

	// A router mounted under a ServeMux prefix reports its own route.
	api := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		telemetry.SetHTTPRoute(r, "/api/orders/{id}")
		w.WriteHeader(http.StatusNoContent)
	})
	mux := http.NewServeMux()
	mux.Handle("/api/", api)

	ins.HTTP(mux).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/orders/7", nil))
	fmt.Println(spans.Ended()[0].Name())
	// Output:
	// GET /api/orders/{id}
}

func ExampleNewPrometheus() {
	prom := telemetry.NewPrometheus()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(prom), sdkmetric.WithResource(resource.Empty()))
	defer mp.Shutdown(context.Background())

	counter, _ := mp.Meter("example.com/orders").Int64Counter("orders.placed", metric.WithUnit("{order}"))
	counter.Add(context.Background(), 3, metric.WithAttributes(attribute.String("payment.method", "card")))

	// In production, mount prom on an internal listener: admin.Handle("GET /metrics", prom).
	rec := httptest.NewRecorder()
	prom.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	fmt.Print(rec.Body.String())
	// Output:
	// # TYPE orders_placed_total counter
	// orders_placed_total{payment_method="card",otel_scope_name="example.com/orders"} 3
}

func ExampleProxyMetrics() {
	prom := telemetry.NewPrometheus()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(prom), sdkmetric.WithResource(resource.Empty()))
	defer mp.Shutdown(context.Background())
	pm := telemetry.New(telemetry.WithMeterProvider(mp)).ProxyMetrics()

	// Create the handles when the routing table is loaded.
	route := pm.Route("/v1/orders/{id}")
	orders := pm.Cluster("orders")
	endpoint := orders.Endpoint("10.0.3.7", 8080)

	// Per request: the first attempt times out and the retry succeeds.
	ctx := context.Background()
	req := route.Start(ctx, http.MethodGet)
	endpoint.Start(ctx, http.MethodGet).End(ctx, 0, telemetry.ProxyTimeout)
	orders.Retry(ctx, telemetry.ProxyTimeout)
	endpoint.Start(ctx, http.MethodGet).End(ctx, http.StatusOK, telemetry.ProxyOK)
	req.End(ctx, http.StatusOK, telemetry.ProxyOK)

	rec := httptest.NewRecorder()
	prom.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	for line := range strings.Lines(rec.Body.String()) {
		if strings.Contains(line, "_count{") || strings.Contains(line, "_total{") {
			fmt.Print(strings.ReplaceAll(line, `,otel_scope_name="github.com/luminyra/obs/telemetry"`, ""))
		}
	}
	// Unordered output:
	// http_client_request_duration_seconds_count{error_type="timeout",http_request_method="GET",proxy_upstream_cluster="orders",server_address="10.0.3.7",server_port="8080"} 1
	// http_client_request_duration_seconds_count{http_request_method="GET",http_response_status_code="200",proxy_upstream_cluster="orders",server_address="10.0.3.7",server_port="8080"} 1
	// http_server_request_duration_seconds_count{http_request_method="GET",http_response_status_code="200",http_route="/v1/orders/{id}"} 1
	// proxy_upstream_errors_total{error_type="timeout",proxy_upstream_cluster="orders"} 1
	// proxy_upstream_retries_total{error_type="timeout",proxy_upstream_cluster="orders"} 1
}

func ExampleInstruments_StartJob() {
	spans := tracetest.NewSpanRecorder()
	ins := telemetry.New(telemetry.WithTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))))

	// Each run of a background job is a trace of its own.
	sync := func(ctx context.Context) error { return errors.New("upstream unavailable") }
	for range 2 {
		ctx, end := ins.StartJob(context.Background(), "catalog.sync")
		end(sync(ctx))
	}

	ended := spans.Ended()
	fmt.Println(ended[0].Name(), ended[0].Status().Code, ended[0].Status().Description)
	fmt.Println(ended[0].SpanContext().TraceID() != ended[1].SpanContext().TraceID())
	// Output:
	// catalog.sync Error upstream unavailable
	// true
}
