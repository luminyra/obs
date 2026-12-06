// Command traceid logs an existing W3C trace context. See the gateway
// example for starting new spans and tracing calls between services.
package main

import (
	"context"
	"log/slog"
	"os"

	"github.com/luminyra/obs/telemetry"
	"go.opentelemetry.io/otel/propagation"
)

func main() {
	logger := slog.New(telemetry.LogMiddleware()(slog.NewJSONHandler(os.Stdout, nil)))
	// The trailing 00 marks the trace as unsampled: no spans are recorded, but
	// the logs still carry the IDs so they can be matched with other services.
	carrier := propagation.MapCarrier{
		"traceparent": "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-00",
	}
	ctx := propagation.TraceContext{}.Extract(context.Background(), carrier)
	logger.InfoContext(ctx, "received order event", "order_id", 42)
}
