package telemetry

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// Without an endpoint, requests are traced for log correlation and nothing
// is exported.
func TestSetupWithoutEndpoint(t *testing.T) {
	ins, err := Setup(t.Context(), Config{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := ins.TracerProvider().(*sdktrace.TracerProvider); !ok {
		t.Fatalf("tracer provider = %T", ins.TracerProvider())
	}
	ctx, span := ins.TracerProvider().Tracer("test").Start(t.Context(), "request")
	span.End()
	if len(TraceLogAttrs(ctx)) == 0 {
		t.Fatal("the span carries no trace ID for logs")
	}
	if err := ins.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// With an endpoint, the exporters are built without connecting, and an
// unreachable collector does not stop shutdown.
func TestSetupExports(t *testing.T) {
	defer otel.SetErrorHandler(otel.GetErrorHandler())
	var out bytes.Buffer
	ins, err := Setup(t.Context(), Config{Endpoint: "127.0.0.1:1", Insecure: true, MetricInterval: time.Minute},
		WithService("orders", "v1.2.3"), WithErrorLogger(slog.New(slog.NewTextHandler(&out, nil))))
	if err != nil {
		t.Fatal(err)
	}
	_, span := ins.TracerProvider().Tracer("test").Start(t.Context(), "request")
	span.End()
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	_ = ins.Shutdown(ctx) // the collector is unreachable; shutdown still returns
	otel.Handle(errors.New("export refused"))
	if !strings.Contains(out.String(), "telemetry export failed") {
		t.Fatalf("export errors are not logged: %q", out.String())
	}
}

// Logs are exported only with an endpoint and Config.Logs, through the
// handler of LogHandler; Prometheus includes the runtime metrics.
func TestSetupLogsAndRuntime(t *testing.T) {
	ins, err := Setup(t.Context(), Config{Logs: true, Prometheus: true})
	if err != nil {
		t.Fatal(err)
	}
	if ins.LoggerProvider() != nil {
		t.Error("logs are exported without an endpoint")
	}
	rec := httptest.NewRecorder()
	ins.PrometheusHandler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if !strings.Contains(rec.Body.String(), "go_goroutine_count") {
		t.Errorf("no runtime metrics in the scrape:\n%s", rec.Body.String())
	}
	_ = ins.Shutdown(t.Context())

	ins, err = Setup(t.Context(), Config{Endpoint: "127.0.0.1:1", Insecure: true, Logs: true})
	if err != nil {
		t.Fatal(err)
	}
	if ins.LoggerProvider() == nil {
		t.Fatal("no logger provider with an endpoint and Logs")
	}
	var out bytes.Buffer
	next := slog.NewTextHandler(&out, nil)
	slog.New(ins.LogHandler(next)).Info("sent")
	if !strings.Contains(out.String(), "msg=sent") {
		t.Errorf("output %q", out.String())
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	_ = ins.Shutdown(ctx)
}

func TestSetupRejectsBadConfig(t *testing.T) {
	for _, cfg := range []Config{{SampleRatio: new(2.0)}, {SampleRatio: new(-0.1)}, {MetricInterval: -1}} {
		if _, err := Setup(t.Context(), cfg); err == nil || !strings.HasPrefix(err.Error(), "telemetry: ") {
			t.Errorf("%+v: err = %v", cfg, err)
		}
	}
}

// A nil ratio records every new trace, as the default tag does; an explicit
// zero records none.
func TestSetupSampleRatio(t *testing.T) {
	for ratio, sampled := range map[*float64]bool{nil: true, new(1.0): true, new(0.0): false} {
		ins, err := Setup(t.Context(), Config{SampleRatio: ratio})
		if err != nil {
			t.Fatal(err)
		}
		_, span := ins.TracerProvider().Tracer("test").Start(t.Context(), "request")
		if got := span.SpanContext().IsSampled(); got != sampled {
			t.Errorf("ratio %v: sampled = %v", ratio, got)
		}
		span.End()
	}
}

func TestShutdownOfNewIsANoOp(t *testing.T) {
	if err := New().Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestSetupOptions(t *testing.T) {
	s := defaultSetup()
	if s.name == "" || s.version == "" {
		t.Fatalf("defaults = %+v", s)
	}
	WithService("orders", "")(s)
	if s.name != "orders" || s.version == "" {
		t.Fatalf("after WithService = %+v", s)
	}
	WithService("", "v2")(s)
	if s.name != "orders" || s.version != "v2" {
		t.Fatalf("after WithService = %+v", s)
	}
}

// Shutdown may be called by both a defer and a container; only the first
// call stops the providers.
func TestShutdownIsIdempotent(t *testing.T) {
	ins, err := Setup(t.Context(), Config{Endpoint: "127.0.0.1:1", Insecure: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	_ = ins.Shutdown(ctx) // the collector is unreachable
	if err := ins.Shutdown(ctx); err != nil {
		t.Fatalf("second Shutdown = %v", err)
	}
}

func TestShutdownDeadlineSharing(t *testing.T) {
	for _, timeout := range []time.Duration{0, 6 * time.Second} {
		ctx := context.Background()
		if timeout != 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, timeout)
			defer cancel()
		}
		var deadlines []time.Time
		stop := func(ctx context.Context) error {
			d, ok := ctx.Deadline()
			if !ok {
				t.Error("unbounded shutdown")
			}
			deadlines = append(deadlines, d)
			return nil
		}
		_ = shutdownAll(ctx, []func(context.Context) error{stop, stop, stop})
		if !deadlines[0].Before(deadlines[1]) || !deadlines[1].Before(deadlines[2]) {
			t.Error(deadlines)
		}
	}
}

func TestLateSetupFailurePreservesErrorHandler(t *testing.T) {
	defer otel.SetErrorHandler(otel.GetErrorHandler())
	var seen bool
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(error) { seen = true }))
	failure := errors.New("runtime registration")
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	_, err := setupRuntime(ctx, Config{Endpoint: "127.0.0.1:1", Insecure: true}, func(metric.MeterProvider) error { return failure }, WithErrorLogger(slog.New(slog.DiscardHandler)))
	otel.Handle(failure)
	if !errors.Is(err, failure) || !seen {
		t.Fatalf("handler lost on setup failure: %v", err)
	}
}

// A malformed OTEL_RESOURCE_ATTRIBUTES is reported, not fatal: the service
// still starts with the attributes that parsed.
func TestSetupPartialResource(t *testing.T) {
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "deployment.environment=prod,broken")
	var out bytes.Buffer
	ins, err := Setup(t.Context(), Config{}, WithService("orders", "v1"), WithErrorLogger(slog.New(slog.NewTextHandler(&out, nil))))
	if err != nil {
		t.Fatal(err)
	}
	defer ins.Shutdown(t.Context())
	_, span := ins.TracerProvider().Tracer("test").Start(t.Context(), "request")
	span.End()
	res := span.(sdktrace.ReadOnlySpan).Resource()
	name, _ := res.Set().Value("service.name")
	env, _ := res.Set().Value("deployment.environment")
	if name.AsString() != "orders" || env.AsString() != "prod" {
		t.Fatal(res)
	}
	if !strings.Contains(out.String(), "telemetry: resource:") {
		t.Fatalf("the partial resource is not reported: %q", out.String())
	}
}

func TestConfigEndpoint(t *testing.T) {
	for endpoint, ok := range map[string]bool{
		"": true, "collector:4317": true, "127.0.0.1:4317": true, "[::1]:4317": true,
		"dns:///collector:4317": true, "passthrough:///collector:4317": true, "unix:///run/collector.sock": true,
		"http://collector:4317": false, "https://me:SECRET@collector:4317": false, "me:SECRET@collector:4317": false,
		"dns:///me:SECRET@collector:4317": false, "collector": false, "collector:SECRET": false,
		"collector:4317/v1/SECRET": false, "SECRET\x7f:4317": false,
	} {
		cfg := Config{Endpoint: endpoint}
		err := cfg.Validate()
		if (err == nil) != ok || err != nil && (!strings.Contains(err.Error(), "otlp_endpoint must be") || strings.Contains(err.Error(), "SECRET")) {
			t.Errorf("%q: %v", endpoint, err)
		}
		if !ok {
			if _, err := Setup(t.Context(), cfg); err == nil || strings.Contains(err.Error(), "SECRET") {
				t.Errorf("Setup with %q: %v", endpoint, err)
			}
		}
	}
}
