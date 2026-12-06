package telemetry

import (
	"context"
	"log/slog"

	"github.com/luminyra/obs"
	"go.opentelemetry.io/otel/trace"
)

// TraceLogAttrs returns the trace_id and span_id of the span in ctx. It
// returns nil when ctx carries no valid span context. An unsampled span
// context is valid, so its records stay correlated too.
func TraceLogAttrs(ctx context.Context) []slog.Attr {
	sc := trace.SpanContextFromContext(ctx)
	if !sc.IsValid() {
		return nil
	}
	return []slog.Attr{
		slog.String("trace_id", sc.TraceID().String()),
		slog.String("span_id", sc.SpanID().String()),
	}
}

// LogMiddleware returns [obs.LogMiddleware] with [TraceLogAttrs] followed by
// attrs. Each record logged with a context that carries a valid span gets
// trace_id and span_id at its top level, even inside a Logger.WithGroup.
// Trace attributes take precedence over attrs with the same keys; see
// obs.LogMiddleware for how explicit attributes are handled.
func LogMiddleware(attrs ...obs.AttrFunc) func(slog.Handler) slog.Handler {
	return obs.LogMiddleware(append([]obs.AttrFunc{TraceLogAttrs}, attrs...)...)
}
