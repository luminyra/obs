package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/stats"
)

func recorded(t *testing.T) (*Instruments, *tracetest.SpanRecorder, *sdkmetric.ManualReader) {
	t.Helper()
	spans := tracetest.NewSpanRecorder()
	traces := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	reader := sdkmetric.NewManualReader()
	metrics := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = traces.Shutdown(context.Background()); _ = metrics.Shutdown(context.Background()) })
	return New(WithTracerProvider(traces), WithMeterProvider(metrics)), spans, reader
}

func TestNewDefaults(t *testing.T) {
	for name, ins := range map[string]*Instruments{
		"no options":  New(),
		"nil options": New(WithTracerProvider(nil), WithMeterProvider(nil), WithPropagator(nil)),
		"zero value":  {},
	} {
		if ins.TracerProvider() != otel.GetTracerProvider() || ins.MeterProvider() != otel.GetMeterProvider() {
			t.Errorf("%s: default providers are not the global ones", name)
		}
		if got := ins.Propagator().Fields(); !slices.Contains(got, "traceparent") || !slices.Contains(got, "baggage") {
			t.Errorf("%s: default propagator fields = %v", name, got)
		}
	}
	if New(WithPropagator(propagation.Baggage{})).Propagator() != (propagation.Baggage{}) {
		t.Fatal("WithPropagator ignored")
	}
}

// The zero value instruments requests like New().
func TestZeroInstruments(t *testing.T) {
	var ins Instruments
	headers := make(chan http.Header, 1)
	backend := httptest.NewServer(ins.HTTP(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		headers <- r.Header.Clone()
	})))
	defer backend.Close()
	ctx := trace.ContextWithSpanContext(t.Context(), unsampled)
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, backend.URL, nil)
	res, err := (&http.Client{Transport: ins.HTTPTransport(nil)}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if got := (<-headers).Get("Traceparent"); !strings.Contains(got, unsampled.TraceID().String()) {
		t.Fatalf("traceparent = %q", got)
	}
}

var unsampled = trace.NewSpanContext(trace.SpanContextConfig{TraceID: trace.TraceID{15: 1}, SpanID: trace.SpanID{7: 2}})

func TestTraceLogAttrs(t *testing.T) {
	if got := TraceLogAttrs(t.Context()); got != nil {
		t.Fatalf("attributes without a span: %v", got)
	}
	got := TraceLogAttrs(trace.ContextWithSpanContext(t.Context(), unsampled))
	if len(got) != 2 || !got[0].Equal(slog.String("trace_id", unsampled.TraceID().String())) ||
		!got[1].Equal(slog.String("span_id", unsampled.SpanID().String())) {
		t.Fatalf("unsampled span: %v", got)
	}
}

func TestLogMiddleware(t *testing.T) {
	tel, _, _ := recorded(t)
	ctx, span := tel.traces.Tracer("test").Start(t.Context(), "op")
	defer span.End()
	sc := span.SpanContext()
	shadow := func(context.Context) []slog.Attr {
		return []slog.Attr{slog.String("trace_id", "shadow"), slog.String("tenant", "acme")}
	}
	var out bytes.Buffer
	logger := slog.New(LogMiddleware(shadow)(slog.NewJSONHandler(&out, nil)))
	logger.WithGroup("g").InfoContext(ctx, "correlated", "k", 1)
	logger.Info("no context")
	var got []map[string]any
	for dec := json.NewDecoder(&out); dec.More(); {
		var m map[string]any
		if err := dec.Decode(&m); err != nil {
			t.Fatal(err)
		}
		delete(m, slog.TimeKey)
		got = append(got, m)
	}
	want := []map[string]any{
		{"level": "INFO", "msg": "correlated", "trace_id": sc.TraceID().String(), "span_id": sc.SpanID().String(),
			"tenant": "acme", "g": map[string]any{"k": 1.0}},
		{"level": "INFO", "msg": "no context", "trace_id": "shadow", "tenant": "acme"}, // no span: attrs apply as given
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("records\n got  %v\n want %v", got, want)
	}
}

func TestSetHTTPRoute(t *testing.T) {
	SetHTTPRoute(httptest.NewRequest(http.MethodGet, "/", nil), "/outside/{id}") // no span: no effect

	tel, spans, reader := recorded(t)
	// A router that does not set Request.Pattern.
	h := tel.HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		SetHTTPRoute(r, "")
		SetHTTPRoute(r, "/users/{id}")
		w.WriteHeader(http.StatusNoContent)
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/users/7", nil))

	ended := spans.Ended()
	if len(ended) != 1 || ended[0].Name() != "GET /users/{id}" {
		t.Fatalf("spans = %v", ended)
	}
	if !slices.Contains(ended[0].Attributes(), attribute.String("http.route", "/users/{id}")) {
		t.Fatalf("span attributes = %v", ended[0].Attributes())
	}
	if got := metricRoute(t, reader); got != "/users/{id}" {
		t.Fatalf("metric route = %q", got)
	}
}

// An unknown method does not reach the span name, which a client could
// otherwise vary without bound.
func TestSetHTTPRouteUnknownMethod(t *testing.T) {
	tel, spans, _ := recorded(t)
	h := tel.HTTP(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		SetHTTPRoute(r, "/users/{id}")
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("BREW-7f3a", "/users/7", nil))
	if ended := spans.Ended(); len(ended) != 1 || ended[0].Name() != "HTTP /users/{id}" {
		t.Fatalf("spans = %v", ended)
	}
}

// A router mounted under a ServeMux prefix keeps its route, also when it
// copies the request before calling SetHTTPRoute.
func TestSetHTTPRouteUnderPrefix(t *testing.T) {
	for _, copied := range []bool{false, true} {
		tel, spans, reader := recorded(t)
		mux := http.NewServeMux()
		mux.Handle("/api/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if copied {
				r = r.WithContext(r.Context())
			}
			SetHTTPRoute(r, "/api/users/{id}")
			w.WriteHeader(http.StatusNoContent)
		}))
		tel.HTTP(mux).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/users/7", nil))
		ended := spans.Ended()
		if len(ended) != 1 || ended[0].Name() != "GET /api/users/{id}" {
			t.Fatalf("copied=%v: spans = %v", copied, ended)
		}
		if !copied && metricRoute(t, reader) != "/api/users/{id}" {
			t.Fatalf("metric route = %q", metricRoute(t, reader))
		}
	}
}

func TestHTTPSpanNames(t *testing.T) {
	tel, spans, _ := recorded(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET example.com/items/{id}", func(http.ResponseWriter, *http.Request) {})
	h := tel.HTTP(mux)
	for _, r := range []*http.Request{
		httptest.NewRequest(http.MethodGet, "http://example.com/items/1", nil),
		httptest.NewRequest(http.MethodPost, "/missing", nil),
		httptest.NewRequest("BREW", "/pot", nil),
	} {
		h.ServeHTTP(httptest.NewRecorder(), r)
	}
	var names []string
	for _, s := range spans.Ended() {
		names = append(names, s.Name())
	}
	if want := []string{"GET /items/{id}", "POST", "HTTP"}; !slices.Equal(names, want) {
		t.Fatalf("span names = %v, want %v", names, want)
	}
}

func metricRoute(t *testing.T, reader *sdkmetric.ManualReader) string {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &rm); err != nil {
		t.Fatal(err)
	}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if h, ok := m.Data.(metricdata.Histogram[float64]); ok && m.Name == "http.server.request.duration" {
				for _, p := range h.DataPoints {
					if v, ok := p.Attributes.Value("http.route"); ok {
						return v.AsString()
					}
				}
			}
		}
	}
	return ""
}

func TestHTTPTransport(t *testing.T) {
	tel, spans, _ := recorded(t)
	headers := make(chan http.Header, 1)
	backend := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		headers <- r.Header.Clone()
	}))
	defer backend.Close()

	ctx := t.Context()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, backend.URL, nil)
	res, err := (&http.Client{Transport: tel.HTTPTransport(nil)}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()

	ended := spans.Ended()
	if len(ended) != 1 || ended[0].SpanKind() != trace.SpanKindClient {
		t.Fatalf("spans = %v", ended)
	}
	h := <-headers
	remote := propagation.TraceContext{}.Extract(t.Context(), propagation.HeaderCarrier(h))
	sc := trace.SpanContextFromContext(remote)
	if !sc.IsRemote() || sc.TraceID() != ended[0].SpanContext().TraceID() || sc.SpanID() != ended[0].SpanContext().SpanID() {
		t.Fatalf("backend received traceparent %q", h.Get("Traceparent"))
	}
}

func TestGRPCOptionsPropagateTrace(t *testing.T) {
	tel, spans, _ := recorded(t)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := grpc.NewServer(tel.GRPCServerOption())
	healthpb.RegisterHealthServer(server, health.NewServer())
	go server.Serve(listener)
	defer server.Stop()
	conn, err := grpc.NewClient(listener.Addr().String(), tel.GRPCDialOption(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ctx, parent := tel.traces.Tracer("test").Start(ctx, "upstream")
	defer parent.End()
	_, err = healthpb.NewHealthClient(conn).Check(ctx, &healthpb.HealthCheckRequest{})
	if err != nil {
		t.Fatal(err)
	}
	server.GracefulStop() // Wait for the server stats handler to finish the RPC span.
	var client, backend sdktrace.ReadOnlySpan
	for _, span := range spans.Ended() {
		switch span.SpanKind() {
		case trace.SpanKindClient:
			client = span
		case trace.SpanKindServer:
			backend = span
		}
	}
	if client == nil || backend == nil {
		t.Fatalf("missing RPC spans: %v", spans.Ended())
	}
	if client.SpanContext().TraceID() != parent.SpanContext().TraceID() || backend.SpanContext().TraceID() != parent.SpanContext().TraceID() ||
		client.Parent().SpanID() != parent.SpanContext().SpanID() || backend.Parent().SpanID() != client.SpanContext().SpanID() {
		t.Fatalf("RPC trace disconnected: parent=%v client=%v backend=%v", parent.SpanContext(), client.SpanContext(), backend.SpanContext())
	}
}

func TestHTTPClientClosesIdleConnections(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Client-Address", r.RemoteAddr)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer backend.Close()
	base := &http.Transport{}
	defer base.CloseIdleConnections()
	client := &http.Client{Transport: New().HTTPTransport(base)}
	peer := func() string {
		t.Helper()
		res, err := client.Get(backend.URL)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.Header.Get("Client-Address")
	}
	if tr, ok := client.Transport.(interface{ Unwrap() http.RoundTripper }); !ok || tr.Unwrap() != base {
		t.Fatal("transport does not unwrap to its base")
	}
	first := peer()
	if first != peer() {
		t.Fatal("connection was not reused before closing")
	}
	client.CloseIdleConnections()
	if first == peer() {
		t.Error("connection was reused after CloseIdleConnections")
	}
}

// The stats handlers work without a grpc.Server, as with trans.Options.
func TestGRPCHandlers(t *testing.T) {
	tel, spans, _ := recorded(t)
	for _, tc := range []struct {
		handler stats.Handler
		kind    trace.SpanKind
		client  bool
	}{{tel.GRPCServerHandler(), trace.SpanKindServer, false}, {tel.GRPCClientHandler(), trace.SpanKindClient, true}} {
		ctx := tc.handler.TagRPC(t.Context(), &stats.RPCTagInfo{FullMethodName: "/jobs.v1.Jobs/Get"})
		if !tc.client {
			ctx = metadata.NewIncomingContext(ctx, metadata.MD{})
		}
		tc.handler.HandleRPC(ctx, &stats.Begin{Client: tc.client, BeginTime: time.Now()})
		tc.handler.HandleRPC(ctx, &stats.End{Client: tc.client, EndTime: time.Now()})
		ended := spans.Ended()
		if len(ended) == 0 || ended[len(ended)-1].SpanKind() != tc.kind || ended[len(ended)-1].Name() != "jobs.v1.Jobs/Get" {
			t.Fatalf("spans = %v", ended)
		}
	}
}
