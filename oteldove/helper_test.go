package oteldove

import (
	"context"
	"testing"

	"github.com/luminyra/obs/telemetry"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func recorded(t *testing.T) (*telemetry.Instruments, *tracetest.SpanRecorder, *sdkmetric.ManualReader) {
	t.Helper()
	spans := tracetest.NewSpanRecorder()
	traces := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(spans))
	reader := sdkmetric.NewManualReader()
	metrics := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = traces.Shutdown(context.Background()); _ = metrics.Shutdown(context.Background()) })
	return telemetry.New(telemetry.WithTracerProvider(traces), telemetry.WithMeterProvider(metrics)), spans, reader
}
