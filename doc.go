// Package obs adds request-scoped attributes from a [context.Context] to
// every slog record. Wrap a handler with [LogMiddleware] or [NewHandler],
// then pass the operation's context to logger.InfoContext or another
// context-aware logging method.
//
// The package depends only on the standard library. The companion module
// github.com/luminyra/obs/telemetry supplies the OpenTelemetry trace_id and
// span_id attributes, and instruments HTTP and gRPC.
package obs
