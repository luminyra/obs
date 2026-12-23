package otelcask

import (
	"errors"
	"testing"

	"github.com/luminyra/cask"
	"github.com/luminyra/obs/telemetry"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

func BenchmarkHook(b *testing.B) {
	for _, bc := range []struct {
		name    string
		sampler sdktrace.Sampler
		stmt    cask.Statement
		err     error
	}{
		{"unsampled", sdktrace.NeverSample(), cask.Statement{System: "postgresql", Op: "select", Table: "orders", SQL: "SELECT id FROM orders WHERE id = $1"}, nil},
		{"unsampled-failed", sdktrace.NeverSample(), cask.Statement{System: "postgresql", Op: "select", Table: "orders", SQL: "SELECT id FROM orders WHERE id = $1"}, errors.New("closed")},
		{"unsampled-lowercase", sdktrace.NeverSample(), cask.Statement{System: "postgresql", Op: "exec", SQL: "update orders set paid = $1"}, nil},
		{"sampled", sdktrace.AlwaysSample(), cask.Statement{System: "postgresql", Op: "select", Table: "orders", SQL: "SELECT id FROM orders WHERE id = $1"}, nil},
	} {
		b.Run(bc.name, func(b *testing.B) {
			hook := Hook(telemetry.New(
				telemetry.WithTracerProvider(sdktrace.NewTracerProvider(sdktrace.WithSampler(bc.sampler))),
				telemetry.WithMeterProvider(sdkmetric.NewMeterProvider(sdkmetric.WithReader(sdkmetric.NewManualReader()))),
			))
			b.ReportAllocs()
			for b.Loop() {
				_, end := hook(b.Context(), bc.stmt)
				end(bc.err)
			}
		})
	}
}
