package telemetry

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// Without an endpoint, requests are traced for log correlation and nothing
// is exported.
func TestSetupWithoutEndpoint(t *testing.T) {
	ins, err := Setup(t.Context(), Config{SampleRatio: 1})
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
	ins, err := Setup(t.Context(), Config{Endpoint: "127.0.0.1:1", Insecure: true, SampleRatio: 1, MetricInterval: time.Minute},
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

func TestSetupRejectsBadConfig(t *testing.T) {
	for _, cfg := range []Config{{SampleRatio: 2}, {SampleRatio: -0.1}, {SampleRatio: 1, MetricInterval: -1}} {
		if _, err := Setup(t.Context(), cfg); err == nil {
			t.Errorf("%+v was accepted", cfg)
		}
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
