// Package obs adds request-scoped attributes from a [context.Context] to
// every slog record. Wrap a handler with [LogMiddleware] or [NewHandler],
// then pass the operation's context to logger.InfoContext or another
// context-aware logging method.
//
// The package depends on the standard library and the Luminyra foundation library coll.
// The companion module
// github.com/luminyra/obs/telemetry supplies the OpenTelemetry trace_id and
// span_id attributes, and instruments HTTP and gRPC.
package obs
