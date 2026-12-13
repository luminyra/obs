<img align="right" src="https://images.luminyra.dev/luminyra/github/obs/logo.webp" alt="A brass lens reveals three points on an orange signal line." width="96" height="96">

# obs

Correlate Go service logs with OpenTelemetry traces. Call `logger.InfoContext(ctx, ...)` to record the current span's `trace_id` and `span_id`, or any other attribute the context carries, as top-level fields, including inside a `Logger.WithGroup`. Use the optional HTTP and gRPC instrumentation to carry the same trace through downstream calls and record spans and metrics.

| Module | Use it for |
| --- | --- |
| `github.com/luminyra/obs` | Add context attributes, such as a tenant ID, to an existing `log/slog` handler. Uses the standard library and Luminyra’s `coll` library. |
| `github.com/luminyra/obs/telemetry` | Add `trace_id` and `span_id` to logs, instrument HTTP and gRPC servers and clients, propagate W3C Trace Context, and record metrics. Does not depend on cask or dove. |
| `github.com/luminyra/obs/otelcask` | Trace and measure cask statements with the providers of a `telemetry.Instruments`. |
| `github.com/luminyra/obs/oteltrans` | Trace and measure a trans server, gRPC and HTTP/JSON, with the providers of a `telemetry.Instruments`. |
| `github.com/luminyra/obs/oteldove` | Trace dove publishers and handlers with the providers and propagator of a `telemetry.Instruments`. |

<p align="center">
  <img src="https://images.luminyra.dev/luminyra/github/obs/cover.webp" alt="A workshop lens follows a signal across three contacts, beside log slips and a histogram." width="640">
</p>

## Install

Go 1.27 or later:

```sh
go get github.com/luminyra/obs
go get github.com/luminyra/obs/telemetry
```

Add the cask or dove instrumentation only if the service uses those libraries:

```sh
go get github.com/luminyra/obs/otelcask
go get github.com/luminyra/obs/oteltrans
go get github.com/luminyra/obs/oteldove
```

## Getting started

If your application already starts spans, wrap the log handler once and pass the active context to each logging call:

```go
logger := slog.New(telemetry.LogMiddleware()(slog.NewJSONHandler(os.Stdout, nil)))
logger.InfoContext(ctx, "order received", "order_id", orderID)
```

<p align="center">
  <a href="https://images.luminyra.dev/luminyra/github/obs/demo.webp"><img src="https://images.luminyra.dev/luminyra/github/obs/demo.webp" alt="One HTTP request passes through a gateway to gRPC. Logs, traces and metrics show how to follow it across services." width="760"></a>
</p>

A valid span context supplies both IDs, including when the trace is unsampled. With no valid span context the logger omits the fields. To try it with an incoming W3C `traceparent`, run the [trace logging example](telemetry/example_test.go):

```sh
cd telemetry && go test -run '^ExampleLogMiddleware$' -v .
```

### Add your own context attributes

The core module works with any attribute the context carries and depends only on the standard library and Luminyra foundation libraries. Pass functions that read it; `telemetry.LogMiddleware` accepts the same functions after the trace IDs:

```go
func tenantAttrs(ctx context.Context) []slog.Attr {
	if id, ok := ctx.Value(tenantKey{}).(string); ok {
		return []slog.Attr{slog.String("tenant", id)}
	}
	return nil
}

logger := slog.New(obs.NewHandler(slog.NewJSONHandler(os.Stdout, nil), tenantAttrs))
```

When keys collide, the first attribute wins: one the caller sets at the top level, with `Logger.With` before any group or in the logging call, takes precedence over a context attribute, and earlier functions take precedence over later ones. [The order request example](example_test.go) reads the authenticated tenant from the request context and overrides it in one log call:

```sh
go test -run '^ExampleNewHandler_orderRequest$' -v .
```

### Start traces at an HTTP entry point

Configure an OpenTelemetry SDK tracer provider so requests without an upstream trace start a new one. This example creates trace contexts locally. To send spans to a backend, configure an exporter on the provider.

```go
tp := sdktrace.NewTracerProvider()
defer tp.Shutdown(context.Background())
ins := telemetry.New(telemetry.WithTracerProvider(tp))

mux := http.NewServeMux()
mux.HandleFunc("POST /orders", func(w http.ResponseWriter, r *http.Request) {
	logger.InfoContext(r.Context(), "order received")
	w.WriteHeader(http.StatusCreated)
})
err := http.ListenAndServe(":8080", ins.HTTP(mux))
```

Here `sdktrace` is `go.opentelemetry.io/otel/sdk/trace`. When a valid `traceparent` arrives, the server span belongs to the upstream trace. Each operation gets its own span ID. To include a support reference in an error response, the application can read `trace.SpanContextFromContext(r.Context())` and return its `TraceID().String()` after checking `IsValid()`.

## Common tasks

### Continue a trace across HTTP or gRPC

Give the client call the context of the operation that initiated it. The transport or stats handler propagates it and records the child operation:

```go
client := &http.Client{Transport: ins.HTTPTransport(nil)}
req, err := http.NewRequestWithContext(ctx, http.MethodGet, stockURL, nil)
// Check err, then call client.Do(req).

server := grpc.NewServer(ins.GRPCServerOption())
conn, err := grpc.NewClient(target, ins.GRPCDialOption(), grpc.WithTransportCredentials(creds))
```

By default, `telemetry.New` uses the global tracer and meter providers and propagates W3C Trace Context and Baggage regardless of the global propagator. Use `WithTracerProvider`, `WithMeterProvider` and `WithPropagator` for per-service configuration; `WithPropagator(otel.GetTextMapPropagator())` follows the global one. The application owns provider shutdown.

### Name routes and log HTTP access

With `http.ServeMux`, the matched pattern supplies the span name and `http.route` attribute. Middleware between `ins.HTTP` and the mux must pass the request on without copying it for automatic route detection. For other routers, including one mounted under a ServeMux prefix such as `/api/`, call `telemetry.SetHTTPRoute(r, "/api/orders/{id}")` in the matched handler; the span and metrics then use that route instead of the prefix.

Place access logging inside the HTTP instrumentation so access records contain the server span. Here `sl` is [`github.com/luminyra/sl`](https://github.com/luminyra/sl); any access logger that logs with the request context works the same way:

```go
access := sl.HTTPMiddleware(logger, sl.HTTPConfig{})(mux)
handler := ins.HTTP(access)
```

The [gateway example](telemetry/examples/gateway/main.go) runs an HTTP gateway in front of a gRPC service and prints correlated logs, spans and metrics. Run it from the telemetry module:

```sh
cd telemetry && go run ./examples/gateway
```

### Instrument trans in-process calls

Give the native [trans/rpc](https://github.com/luminyra/trans) endpoint the gRPC stats handler, and the `trans/rest` gateway the propagator of the instruments. `rest.Mount` applies the endpoint's options to in-process calls, so browser and native calls are observed alike:

```go
endpoint := rpc.NewEndpoint(":9090", rpc.Options{
	StatsHandlers: []stats.Handler{ins.GRPCServerHandler()},
})
gw := rest.Mount(endpoint, rest.Options{
	// Make the HTTP span the parent of the in-process RPC span.
	Propagate: func(ctx context.Context, md rpc.MetadataCarrier) {
		ins.Propagator().Inject(ctx, md)
	},
})
// Register services on gw, then serve:
handler := ins.HTTP(gw)
```

A browser request and its in-process RPC share a trace, and baggage crosses with it. The HTTP handler and the RPC each record their own span. `ins.Propagator()` follows `WithPropagator`, so the gateway injects the same fields that the HTTP and gRPC instrumentation extracts. The [trans observability example](https://github.com/luminyra/trans/tree/main/examples/observability) runs this setup and checks the span parents.

### Export to a collector

`telemetry` takes providers and leaves exporting to the SDK. To choose exporters from the standard `OTEL_*` environment variables, build the providers with [`autoexport`](https://pkg.go.dev/go.opentelemetry.io/contrib/exporters/autoexport). Here `res` is the service's `*resource.Resource`, for example from `resource.New(ctx, resource.WithFromEnv())`:

```go
spans, err := autoexport.NewSpanExporter(ctx)        // OTEL_TRACES_EXPORTER, OTEL_EXPORTER_OTLP_*
reader, err := autoexport.NewMetricReader(ctx)       // OTEL_METRICS_EXPORTER, including prometheus
tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(spans), sdktrace.WithResource(res))
mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader), sdkmetric.WithResource(res))
ins := telemetry.New(telemetry.WithTracerProvider(tp), telemetry.WithMeterProvider(mp))
defer func() { _ = tp.Shutdown(context.Background()); _ = mp.Shutdown(context.Background()) }()
```

### Record Go runtime metrics

Start [`runtime`](https://pkg.go.dev/go.opentelemetry.io/contrib/instrumentation/runtime) instrumentation with the same meter provider for garbage collection, goroutine and memory metrics: `runtime.Start(runtime.WithMeterProvider(mp))`.

### Send logs to an OpenTelemetry backend

To export logs through OTLP, use the [OpenTelemetry slog bridge](https://pkg.go.dev/go.opentelemetry.io/contrib/bridges/otelslog). The bridge carries the span context into the OpenTelemetry log record. For plain JSON and text handlers, `telemetry.LogMiddleware()` adds the equivalent fields to the log output.

## API at a glance

| Task | API |
| --- | --- |
| Context attributes in logs | `obs.LogMiddleware`, `obs.NewHandler`, `obs.AttrFunc` |
| Trace IDs in logs | `telemetry.LogMiddleware`, `telemetry.TraceLogAttrs` |
| Setup from configuration | `telemetry.Setup`, `telemetry.Config`, `WithService`, `WithErrorLogger`, `Instruments.Shutdown` |
| Setup | `telemetry.New`, `WithTracerProvider`, `WithMeterProvider`, `WithPropagator`, `Instruments.TracerProvider`, `Instruments.MeterProvider`, `Instruments.Propagator` |
| cask | `otelcask.Hook` |
| trans | `oteltrans.Instrumentation` |
| dove | `oteldove.Publisher`, `oteldove.Middleware` |
| HTTP | `Instruments.HTTP`, `Instruments.HTTPTransport`, `telemetry.SetHTTPRoute` |
| gRPC | `Instruments.GRPCServerOption`, `Instruments.GRPCDialOption`, `Instruments.GRPCServerHandler`, `Instruments.GRPCClientHandler` |

Run `go doc -all` in any module for the full reference and `make examples` for the runnable examples.

## Trace a message from publication to processing

Wrap the publisher with `oteldove.Publisher(ins, publisher)` and install `oteldove.Middleware(ins)` in the consumer's middleware list. Each ordinary or atomic publish call creates one producer span and injects its context into independent copies of the message headers. A batch with several destinations omits the destination attribute. A consumer span uses the message's trace context as its parent and links any other active local span.

Handler spans include the topic and message ID. Inside a dove consumer, `oteldove.Middleware` reads the system, group and one-based delivery attempt from `dove.FromContext`. The built-in systems are `memory` and `nats`. On the producer side the system comes from the publisher's `System() string` method, which dove's publishers implement and decorators, including `oteldove.Publisher`, pass on; without it the attribute is left out. A failed span's `error.type` is `panic`, the error's `errs` code, `context.DeadlineExceeded`, `context.Canceled` or `_OTHER`. Publishers that assign an ID during transport supply it to the consumer span. The processing histogram `messaging.process.duration` records seconds. The counter `messaging.process.count` counts handler invocations, including retries, with the bounded `messaging.process.result` values `success` and `error`. A panic counts as an error and propagates to the dove consumer. Message IDs and delivery attempts appear only on spans.

Run the [Memory tracing example](oteldove/example_test.go) with `cd oteldove && go test -run '^ExampleMiddleware$' -v .`.

## Set up OpenTelemetry from configuration

```go
type Config struct {
	Telemetry telemetry.Config `yaml:"telemetry" env:"TELEMETRY"` // TELEMETRY_OTLP_ENDPOINT, ...
}

ins, err := telemetry.Setup(ctx, cfg.Telemetry, telemetry.WithErrorLogger(logger))
if err != nil {
	return err
}
defer ins.Shutdown(context.Background())
```

`Setup` builds the SDK a service usually wants: spans batched to an OTLP/gRPC collector and sampled by trace ID, following the caller's decision; metrics exported every `metric_interval`; and a resource with the service name and version, read from the build unless `WithService` sets them, which `OTEL_SERVICE_NAME` and `OTEL_RESOURCE_ATTRIBUTES` override. Without an endpoint, requests are still traced so that their logs share a `trace_id`, but nothing is exported. `Shutdown` flushes and stops what `Setup` built; a container such as ioc calls it on close, and calls after the first return nil.

## Trace a trans server

```go
server := rest.NewServer(rest.ServerOptions{
	GRPCAddr: ":9090", HTTPAddr: ":8080",
	Instrumentation: oteltrans.Instrumentation(ins),
})
```

Every HTTP request gets a span named after its gateway route, such as `GET /v1/orders/{id}`, every RPC, native or from the gateway, gets a server span, and an RPC from the gateway continues its HTTP request's trace. The server's HTTP middleware, such as an access log, runs inside the HTTP span.

## Trace database statements

Set `cask.Config{Hook: otelcask.Hook(ins)}` with the same instruments that handle request tracing, and pass the request context to cask calls. A span is named after the SQL operation and table, such as `SELECT users`, and carries the SQL template and, for a batch, `db.operation.batch.size`. The `db.client.operation.duration` histogram records seconds and omits both, so its series vary only by system, operation, table and error type. `error.type` is the cask error code or the driver's SQLSTATE; a query that finds no row is not an error.

## Versioning

Each module is versioned independently. The tag formats are `vX.Y.Z`, `telemetry/vX.Y.Z`, `otelcask/vX.Y.Z`, `oteldove/vX.Y.Z` and `oteltrans/vX.Y.Z`; each `telemetry` release requires a tagged root release, and each `otelcask`, `oteldove` or `oteltrans` release requires a tagged `telemetry` release. Until v1.0.0 a minor release may change the API. See the [changelog](CHANGELOG.md) for migrations.

## Contributing

Questions, bug reports and pull requests are welcome. See the [contributing guide](https://github.com/luminyra/.github/blob/main/CONTRIBUTING.md), and report security issues as described in the [security policy](https://github.com/luminyra/.github/blob/main/SECURITY.md). `make check` runs the same checks as CI.

obs is released under the [MIT License](LICENSE).
