<img align="right" src="https://images.luminyra.dev/luminyra/github/obs/logo-v5.webp" alt="A magnifying glass following a trail of coral dots." width="96" height="96">

# obs

Correlate Go service logs with OpenTelemetry traces. Call `logger.InfoContext(ctx, ...)` to record the current span's `trace_id` and `span_id`, or any other attribute the context carries, as top-level fields, including inside a `Logger.WithGroup`. Use the optional HTTP and gRPC instrumentation to carry the same trace through downstream calls and record spans and metrics, send logs over OTLP, record Go runtime metrics, and measure the Luminyra libraries a service uses: databases, messaging, caches, resilience policies, long-lived connections, scheduled jobs, durable processes and webhooks.

| Module | Use it for |
| --- | --- |
| `github.com/luminyra/obs` | Add context attributes, such as a tenant ID, to an existing `log/slog` handler. Uses the standard library and Luminyra’s `coll` library. |
| `github.com/luminyra/obs/telemetry` | Add `trace_id` and `span_id` to logs, export logs over OTLP, instrument HTTP and gRPC servers and clients, propagate W3C Trace Context, record metrics and Go runtime metrics, serve them to Prometheus and measure a reverse proxy. Does not depend on cask, dove or the Prometheus client library. |
| `github.com/luminyra/obs/otelcask` | Trace and measure cask statements with the providers of a `telemetry.Instruments`. |
| `github.com/luminyra/obs/oteltrans` | Trace and measure a trans server, gRPC and HTTP/JSON, with the providers of a `telemetry.Instruments`. |
| `github.com/luminyra/obs/oteldove` | Trace dove publishers, handlers, requests and responders with the providers and propagator of a `telemetry.Instruments`. |
| `github.com/luminyra/obs/otelmemo` | Record memo cache hits, misses, loads, evictions and size. |
| `github.com/luminyra/obs/otelresil` | Record resil calls by outcome and rejection reason, breaker states, retries, adaptive limits, load shedding, ejections and bans. |
| `github.com/luminyra/obs/otelmoor` | Record moor connections, their duration, why they end, and dropped messages. |
| `github.com/luminyra/obs/oteltick` | Trace each run of a tick job and record runs by outcome, their duration and how late they start. |
| `github.com/luminyra/obs/oteltide` | Record tide processes started and finished and their transitions, as metrics and span events. |
| `github.com/luminyra/obs/otelhail` | Carry the trace context of a change to its webhook, trace each delivery attempt and record events by result and age. |

<p align="center">
  <img src="https://images.luminyra.dev/luminyra/github/obs/cover-v4.webp" alt="A magnifying glass enlarges one point on a trace." width="640">
</p>

Give telemetry shutdown a deadline. Providers share the remaining time, with a ten-second default. Prometheus scrapes release the collection lock before writing to clients. Dove processing follows the handler result even if its context was canceled.

## Install

Go 1.27 or later:

```sh
go get github.com/luminyra/obs
go get github.com/luminyra/obs/telemetry
```

Add the instrumentation of a Luminyra library only if the service uses it:

```sh
go get github.com/luminyra/obs/otelcask
go get github.com/luminyra/obs/oteltrans
go get github.com/luminyra/obs/oteldove
go get github.com/luminyra/obs/otelmemo
go get github.com/luminyra/obs/otelresil
go get github.com/luminyra/obs/otelmoor
go get github.com/luminyra/obs/oteltick
go get github.com/luminyra/obs/oteltide
go get github.com/luminyra/obs/otelhail
```

## Getting started

If your application already starts spans, wrap the log handler once and pass the active context to each logging call:

```go
logger := slog.New(telemetry.LogMiddleware()(slog.NewJSONHandler(os.Stdout, nil)))
logger.InfoContext(ctx, "order received", "order_id", orderID)
```

<p align="center">
  <a href="https://images.luminyra.dev/luminyra/github/obs/demo-v4.webp"><img src="https://images.luminyra.dev/luminyra/github/obs/demo-v4.webp" alt="An HTTP request contains a gRPC call. Logs share the trace ID, and metrics summarize request duration." width="760"></a>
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
defer func() {
    ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
    defer cancel()
    _ = tp.Shutdown(ctx)
}()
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

The client span records `url.full` with every query value replaced, as in `https://stock.example.com/items?token=REDACTED&page=REDACTED`, and without user information or a fragment, since these may be credentials. For a client whose URLs carry a credential in the path, such as Slack or Feishu webhooks, hide the path too with `ins.HTTPTransport(base, telemetry.WithRedactedPath())`. The request itself is sent unchanged, and no metric carries the URL.

By default, `telemetry.New` uses the global tracer and meter providers and propagates W3C Trace Context and Baggage regardless of the global propagator. Use `WithTracerProvider`, `WithMeterProvider` and `WithPropagator` for per-service configuration; `WithPropagator(otel.GetTextMapPropagator())` follows the global one. The application owns provider shutdown.

### Name routes and log HTTP access

With `http.ServeMux`, the matched pattern supplies the span name and `http.route` attribute. Middleware between `ins.HTTP` and the mux must pass the request on without copying it for automatic route detection. For other routers, including one mounted under a ServeMux prefix such as `/api/`, call `telemetry.SetHTTPRoute(r, "/api/orders/{id}")` in the matched handler; the span and metrics then use that route instead of the prefix.

The server span carries `server.address` and `server.port`, taken from the `Host` header. The `http.server.*` metrics that `ins.HTTP` records leave them out, because a client could otherwise create a time series per made-up host. Group them by `http.route`, and by the resource attributes for the service.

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

### Call another service

`oteltrans.Client` returns the `rpc.ClientOptions` of a connection to another Luminyra service, for `rpc.Dial` or the `Connect` of a service's SDK. Each call gets a client span that carries the trace to the server, a deadline when it has none, retries of methods the contract marks idempotent, and a breaker per target and method. With the discoverer of `disc/consul.Join`, a `disc:///ward` target follows the instances that pass their checks:

```go
opts := oteltrans.Client(ins, oteltrans.ClientConfig{
	Name: "ward", Discoverer: discoverer, Timeout: 3 * time.Second,
	Metrics: otelresil.New(ins), // retries and breaker states
})
client, err := ward.Connect(ward.ClientConfig{Address: "disc:///ward", SecretKeys: keys}, opts)
```

Set `Identity` to a `seal/workload` identity and the connection uses mutual TLS that checks the server is the service `Name`, and sends a ward service token for `Name` when the identity has a secret. `NewHTTPClient` does the same for HTTP: retries, a breaker and a deadline per attempt from `trans`, a client span, the identity's TLS and token, and a `disc:///coffer` target reached as `https://coffer` through the instances the discoverer reports. `Client` panics when `Identity` is set without `Name`, and `NewHTTPClient` always requires `Name`:

```go
coffer, err := oteltrans.NewHTTPClient(ins, oteltrans.HTTPConfig{
	Name: "coffer", Target: "disc:///coffer", Discoverer: discoverer, Identity: id,
})
defer coffer.Close()
res, err := coffer.Get(coffer.Origin + "/v1/credentials/" + id)
```

### Export to a collector

`telemetry` takes providers and leaves exporting to the SDK. To choose exporters from the standard `OTEL_*` environment variables, build the providers with [`autoexport`](https://pkg.go.dev/go.opentelemetry.io/contrib/exporters/autoexport). Here `res` is the service's `*resource.Resource`, for example from `resource.New(ctx, resource.WithFromEnv())`:

```go
spans, err := autoexport.NewSpanExporter(ctx)        // OTEL_TRACES_EXPORTER, OTEL_EXPORTER_OTLP_*
reader, err := autoexport.NewMetricReader(ctx)       // OTEL_METRICS_EXPORTER
tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(spans), sdktrace.WithResource(res))
mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader), sdkmetric.WithResource(res))
ins := telemetry.New(telemetry.WithTracerProvider(tp), telemetry.WithMeterProvider(mp))
defer func() {
    ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
    defer cancel()
    _ = tp.Shutdown(ctx)
    _ = mp.Shutdown(ctx)
}()
```

### Serve metrics to Prometheus

`telemetry.NewPrometheus` returns a metric reader that is also an `http.Handler`. Register it with the meter provider, next to any other reader, and mount it on an internal listener:

```go
prom := telemetry.NewPrometheus()
mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(prom), sdkmetric.WithResource(res))
ins := telemetry.New(telemetry.WithMeterProvider(mp))

admin := http.NewServeMux()
admin.Handle("GET /metrics", prom)
```

With `telemetry.Setup`, set `Config.Prometheus` (`TELEMETRY_PROMETHEUS=true`) and mount `ins.PrometheusHandler()`; OTLP export, if configured, continues alongside. Each scrape collects the metrics and renders them; nothing is buffered between scrapes. The [Prometheus example](telemetry/example_test.go) prints a scrape: `cd telemetry && go test -run '^ExampleNewPrometheus$' -v .`.

The translation follows the OpenTelemetry [Prometheus compatibility specification](https://opentelemetry.io/docs/specs/otel/compatibility/prometheus_and_openmetrics/) and matches the output of the official exporter, which needs `client_golang`:

| OpenTelemetry | Prometheus |
| --- | --- |
| `http.server.request.duration`, unit `s`, histogram | `http_server_request_duration_seconds_bucket{le=...}`, `_sum`, `_count` |
| `orders.placed`, unit `{order}`, counter | `orders_placed_total` |
| `system.cpu.utilization`, unit `1`, gauge | `system_cpu_utilization_ratio` |
| up-down counter, gauge | gauge |
| attribute `http.route` | label `http_route`; keys that collide join their values with `;` |
| instrumentation scope | labels `otel_scope_name`, `otel_scope_version` on every sample |
| resource | `target_info{service_name=...} 1` |

The response is the text format 0.0.4, or OpenMetrics 1.0.0 when the `Accept` header prefers it, as Prometheus's does. OpenMetrics adds `# UNIT` lines and the trace exemplars of counters and histogram buckets, so a latency bucket links to a trace. Responses are compressed when the client accepts gzip. When two scopes report the same name with different types, the later one is dropped and reported to the OpenTelemetry error handler. Exponential histograms and delta temporality have no text representation and are left out.

### Measure a gateway or reverse proxy

`Instruments.ProxyMetrics` records rate, errors and duration (RED) per route and per upstream. Create the handles when the routing table loads, then start and end each request and attempt:

```go
pm := ins.ProxyMetrics()
route := pm.Route("/v1/orders/{id}")         // once per route
orders := pm.Cluster("orders")               // once per cluster
endpoint := orders.Endpoint("10.0.3.7", 8080) // once per endpoint

req := route.Start(ctx, r.Method)
attempt := endpoint.Start(ctx, r.Method)
res, err := upstream.RoundTrip(out)
attempt.End(ctx, statusOf(res), classify(err)) // e.g. telemetry.ProxyTimeout
if retrying {
	orders.Retry(ctx, classify(err))
}
req.End(ctx, status, classify(err))
```

For a proxied gRPC call, name the route after the full method, such as `orders.v1.Orders/Get`, and end with `EndRPC(ctx, code, errType)`, which records the gRPC status code instead of the HTTP status. Each handle caches the attribute sets it has seen, so recording allocates nothing. Instruments follow the OpenTelemetry HTTP and RPC semantic conventions; the scrape names are what `telemetry.Prometheus` serves:

| Metric | Prometheus | Attributes |
| --- | --- | --- |
| `http.server.request.duration` | `http_server_request_duration_seconds` | `http.request.method`, `http.route`, `http.response.status_code`, `error.type` |
| `http.server.active_requests` | `http_server_active_requests` | `http.request.method`, `http.route` |
| `rpc.server.call.duration` | `rpc_server_call_duration_seconds` | `rpc.system.name`, `rpc.method`, `rpc.response.status_code`, `error.type` |
| `http.client.request.duration` | `http_client_request_duration_seconds` | `proxy.upstream.cluster`, `http.request.method`, `server.address`, `server.port`, `http.response.status_code`, `error.type` |
| `http.client.active_requests` | `http_client_active_requests` | `proxy.upstream.cluster`, `server.address`, `server.port` |
| `rpc.client.call.duration` | `rpc_client_call_duration_seconds` | `proxy.upstream.cluster`, `rpc.system.name`, `server.address`, `server.port`, `rpc.response.status_code`, `error.type` |
| `proxy.upstream.errors` | `proxy_upstream_errors_total` | `proxy.upstream.cluster`, `error.type` |
| `proxy.upstream.retries` | `proxy_upstream_retries_total` | `proxy.upstream.cluster`, `error.type` |

Durations are in seconds, with the bucket boundaries the conventions advise, from 5 ms to 10 s. The request rate is the rate of a histogram's `_count`. `error.type` is the failure (`timeout`, `connect`, `reset`, `tls`, `protocol`, `no_healthy_upstream`, `overflow`, `canceled` or `_OTHER`) or else an error status: HTTP 5xx downstream and 4xx or 5xx upstream; the gRPC codes that indicate a server fault downstream and any code but `OK` upstream. A failed attempt also counts in `proxy.upstream.errors`; `Cluster.Error` counts failures with no attempt, such as no healthy endpoint. Endpoints come and go with deployments, and every endpoint adds series; for series per cluster only, use `orders.Endpoint("", 0)`. `Instruments.HTTP`, `HTTPTransport` and the gRPC stats handlers record the same duration histograms, so don't put them on the requests that `ProxyMetrics` records. Run the [proxy example](telemetry/example_test.go) with `cd telemetry && go test -run '^ExampleProxyMetrics$' -v .`.

### Trace background jobs

Start each run of a ticker, worker or scheduled task with `ins.StartJob(ctx, name)`. Its span is the root of a new trace, so every run is a trace of its own instead of a child of whatever started the loop; when `ctx` carries a span, such as that of an admin request that triggered the run, the job's span links to it. The returned function records a non-nil error, sets the Error status and ends the span:

```go
ctx, end := ins.StartJob(ctx, "catalog.sync", attribute.Int("catalog.sources", n))
end(sync(ctx))
```

Where something above recovers a panic of the run, as `tick` does for its jobs, end the span with `telemetry.End` so that a panic ends it too. It hands `end` an error that wraps `telemetry.ErrPanic`, and the panic goes on:

```go
func run(ctx context.Context) (err error) {
	ctx, end := ins.StartJob(ctx, "catalog.sync")
	defer telemetry.End(end, &err)
	return sync(ctx)
}
```

### Record Go runtime metrics

`telemetry.Setup` records the Go runtime metrics of the OpenTelemetry [semantic conventions](https://opentelemetry.io/docs/specs/semconv/runtime/go-metrics/) wherever its metrics go: `go.memory.used` by `go.memory.type`, `go.memory.limit`, `go.memory.allocated`, `go.memory.allocations`, `go.memory.gc.goal`, `go.goroutine.count`, `go.processor.limit` and `go.config.gogc`. For a meter provider you build, call `telemetry.RecordRuntime(mp)`. The values are read from `runtime/metrics` once per collection, so nothing is recorded between scrapes or exports.

### Send logs to an OpenTelemetry backend

Set `Config.Logs` (`TELEMETRY_OTLP_LOGS=true`) next to an endpoint, and wrap the service's handler once `Setup` has returned. Each record still goes to the handler, and also, batched, to the collector:

```go
logger := slog.New(telemetry.LogMiddleware()(slog.NewJSONHandler(os.Stdout, nil)))
ins, err := telemetry.Setup(ctx, cfg.Telemetry, telemetry.WithErrorLogger(logger))
// Check err.
logger = slog.New(ins.LogHandler(logger.Handler()))
```

The collector receives the message as the body, the level as the severity, the attributes with groups as maps, and the span of the logging call's context as the record's trace and span ID, so a backend links each record to its trace. `telemetry.LogMiddleware` adds `trace_id` and `span_id` to the console output only: `LogHandler` hands the record over before the middleware runs. Give `WithErrorLogger` the logger from before `LogHandler`, as above, so that a failing export is not reported through itself. Without `Config.Logs` or an endpoint, `LogHandler` returns the handler unchanged. The bridge is `telemetry.NewLogHandler(provider)`, a `slog.Handler` for any OpenTelemetry logger provider; `telemetry.WithLoggerProvider` gives `telemetry.New` one.

### Profile a running service

Profiles come from the standard library. Mount `net/http/pprof` on the internal listener that serves `/metrics` and the probes, never on the public one, and fetch them with `go tool pprof`:

```go
import "net/http/pprof"

routes := map[string]http.Handler{
	"GET /metrics":              ins.PrometheusHandler(),
	"GET /debug/pprof/":         http.HandlerFunc(pprof.Index),
	"GET /debug/pprof/profile":  http.HandlerFunc(pprof.Profile),
	"GET /debug/pprof/trace":    http.HandlerFunc(pprof.Trace),
	"GET /debug/pprof/symbol":   http.HandlerFunc(pprof.Symbol),
	"GET /debug/pprof/cmdline":  http.HandlerFunc(pprof.Cmdline),
}
internal := app.InternalServer(":9100", routes) // github.com/luminyra/srv
```

`pprof.Index` also serves the named profiles, such as `/debug/pprof/heap` and `/debug/pprof/goroutine`. Importing `net/http/pprof` registers the same handlers on `http.DefaultServeMux`, so a service must not serve the default mux publicly. The Go runtime metrics above show when to look: a rising `go.goroutine.count` or `go.memory.used` is the cue to take a goroutine or heap profile.

### Measure caches

Observe each memo cache once, by name, with [`otelmemo`](otelmemo):

```go
users, err := memo.New(memo.Config[int, User]{Capacity: 10_000, TTL: time.Minute, Loader: loadUsers})
_, err = otelmemo.Observe(ins, "users", users)
```

The metrics are read from `Cache.Stats` on each collection, so lookups cost nothing more. All carry `cache.name`:

| Metric | Prometheus | Attributes |
| --- | --- | --- |
| `cache.requests` | `cache_requests_total` | `cache.result` `hit` or `miss` |
| `cache.loads` | `cache_loads_total` | `cache.result` `success` or `failure` |
| `cache.load.duration` | `cache_load_duration_seconds_total` | total time in the Loader |
| `cache.evictions` | `cache_evictions_total` | `cache.eviction.reason` `size` or `expired` |
| `cache.entries` | `cache_entries` | |
| `cache.cost` | `cache_cost` | total cost, as the Weigher reports it |
| `memo.remote.hits` | `memo_remote_hits_total` | Shared hits |
| `memo.remote.misses` | `memo_remote_misses_total` | Shared misses |
| `memo.remote.errors` | `memo_remote_errors_total` | Remote operation failures by `op` (get, set, delete, publish). Sum across operations for the previous total. |
| `memo.invalidations.sent` | `memo_invalidations_sent_total` | Invalidated keys published |
| `memo.invalidations.received` | `memo_invalidations_received_total` | Invalidated keys received |

The hit ratio is `rate(cache_requests_total{cache_result="hit"}[5m]) / rate(cache_requests_total[5m])`.

These counters carry `cache.name`. The adapter samples Stats and emits no per-operation spans. Instrument the client for remote traces.

Where caches come and go, such as per route of a gateway whose configuration reloads, register once with `otelmemo.ObserveAll(ins, caches)`, where `caches` returns an `iter.Seq2[string, otelmemo.Cache]` of the current ones; each collection then reports exactly those.

### Measure resilience policies

[`otelresil`](otelresil) builds resil policies that report what they do, and counts the outcome of each call through a guarded policy:

```go
m := otelresil.New(ins)
breaker, err := m.NewBreaker("payments", resil.BreakerConfig{})
retry := m.Retry("payments", resil.Retry{Attempts: 3})
payments := m.Guard("payments", breaker)

err = retry.Do(ctx, func(ctx context.Context) error {
	return payments.Do(ctx, charge)
})
```

`Guarded.Get` returns a value as resil's `Get` does. For breakers that come and go with a reloaded configuration, build each from `m.BreakerConfig(name, cfg)`, which counts transitions, and register once with `m.ObserveBreakers(breakers)`, which reports the state of those the function yields on each collection. For a `KeyedLimiter`, `SharedLimiter` or `Bans`, whose `Do` takes a key, pass the error through `m.Count(ctx, "sends", err)`. The config methods add counting to the hooks of a config and still call the hooks it already has: `m.OutlierConfig`, `m.BanConfig` and `m.SharedLimiterConfig`. All metrics carry `resil.policy`, the name given:

| Metric | Prometheus | Source |
| --- | --- | --- |
| `resil.calls` | `resil_calls_total` | `Guard`, `Count`: `resil.outcome` `success`, `error`, `timeout`, `canceled` or `rejected`, and `resil.reason` `open`, `full`, `limited`, `overloaded`, `banned` or `other` |
| `resil.breaker.state` | `resil_breaker_state` | `NewBreaker`: 1 for the current `resil.breaker.state`, 0 for the others |
| `resil.breaker.transitions` | `resil_breaker_transitions_total` | `NewBreaker`: by the state entered |
| `resil.retries` | `resil_retries_total` | `Retry` |
| `resil.adaptive.limit`, `resil.adaptive.inflight` | `resil_adaptive_limit`, `resil_adaptive_inflight` | `NewAdaptiveLimiter` |
| `resil.shedder.usage` | `resil_shedder_usage_ratio` | `NewShedder` |
| `resil.outlier.ejections` | `resil_outlier_ejections_total` | `OutlierConfig` |
| `resil.bans` | `resil_bans_total` | `BanConfig` |
| `resil.store.errors` | `resil_store_errors_total` | `BanConfig`, `SharedLimiterConfig` |

Recording does not allocate: attribute sets are cached per policy and outcome.

### Measure a moor server

[`otelmoor`](otelmoor) turns the events of a moor server into metrics. Pass `Observe` to the server, or call it from the server's own `Observe` function:

```go
var server *moor.Server
m := otelmoor.New(ins, otelmoor.Config{
	Platforms: []string{"ios", "android", "web"},
	Stats:     func() moor.Stats { return server.Stats() },
})
server = &moor.Server{Router: router, Auth: auth, Observe: m.Observe}
```

| Metric | Prometheus | Attributes |
| --- | --- | --- |
| `moor.connections` | `moor_connections` | `moor.transport`, and `moor.platform` with `Config.Platforms` |
| `moor.connections.pending` | `moor_connections_pending` | with `Config.Stats` |
| `moor.connection.duration` | `moor_connection_duration_seconds` | `moor.transport`, `moor.close.reason` |
| `moor.connection.events` | `moor_connection_events_total` | `moor.event` (`connected`, `disconnected`, `refused`, `overflow`, `refresh-failed`), `moor.close.reason`, `moor.transport` |
| `moor.messages.dropped` | `moor_messages_dropped_total` | |

A platform outside `Config.Platforms` counts as `other` and an empty one as `unknown`, so clients cannot add time series.

### Trace and measure scheduled jobs, processes and webhooks

[`oteltick`](oteltick) records what a tick scheduler does with each occurrence, and gives each run of a wrapped job or handler a span that is the root of its own trace:

```go
s := &tick.Scheduler{Observe: oteltick.Observe(ins, nil)}
s.Add(oteltick.Job(ins, tick.Job{Name: "catalog.sync", Schedule: tick.Every(time.Minute), Run: sync}))
s.Handle("reminder", oteltick.Handler(ins, "reminder", remind))
```

[`oteltide`](oteltide) counts the transitions a tide engine commits and adds each to the span of the context that made it. Wrap the sweeper with `oteltick.Job`, so that deadline and lease-expiry transitions land on a span too:

```go
engine, err := tide.New(store, tide.Config{Observe: oteltide.Observe(ins, nil)})
s.Add(oteltick.Job(ins, engine.SweepJob(time.Second)))
```

[`otelhail`](otelhail) stores the trace context of each `Enqueue` with the event, continues it in the delivery attempt's client span and counts what came of each event:

```go
queue, err := hail.NewQueue(db, hail.QueueConfig{Inject: otelhail.Inject(ins)})
dispatcher, err := hail.NewDispatcher(queue, resolver, hail.DispatcherConfig{
	Extract:    otelhail.Extract(ins),
	Middleware: []hail.Middleware{otelhail.Middleware(ins)},
	OnOutcome:  otelhail.OnOutcome(ins, nil),
})
```

Each `Observe` and `OnOutcome` takes the callback the program already had, or nil, and calls it after recording.

| Metric | Prometheus | Attributes |
| --- | --- | --- |
| `tick.runs` | `tick_runs_total` | `tick.job`, `tick.outcome` (`succeeded`, `failed`, `timed_out`, `canceled`, `overlapped`, `claimed_elsewhere`) |
| `tick.run.duration` | `tick_run_duration_seconds` | `tick.job`, `tick.outcome`, runs that started |
| `tick.run.delay` | `tick_run_delay_seconds` | `tick.job`: scheduled instant to start |
| `tide.processes.started` | `tide_processes_started_total` | `tide.kind`, `tide.state` |
| `tide.transitions` | `tide_transitions_total` | `tide.kind`, `tide.event`, `tide.state.from`, `tide.state.to`, `tide.trigger` (`signal`, `deadline`, `lease-expiry`) |
| `tide.processes.finished` | `tide_processes_finished_total` | `tide.kind`, `tide.state`, the final state |
| `hail.events` | `hail_events_total` | `hail.result` (`delivered`, `failed`, `expired`, `discarded`, `filtered`), `hail.event.type` |
| `hail.attempt.duration` | `hail_attempt_duration_seconds` | `hail.result`, `hail.event.type` |
| `hail.event.age` | `hail_event_age_seconds` | `hail.result`, `hail.event.type`: enqueued to delivered or expired |

Entry IDs, process IDs and keys, tenants and event IDs go on spans and span events only, so the number of series does not grow with them.

## API at a glance

| Task | API |
| --- | --- |
| Context attributes in logs | `obs.LogMiddleware`, `obs.NewHandler`, `obs.AttrFunc` |
| Trace IDs in logs | `telemetry.LogMiddleware`, `telemetry.TraceLogAttrs` |
| Logs over OTLP | `Config.Logs`, `Instruments.LogHandler`, `telemetry.NewLogHandler`, `WithLoggerProvider`, `Instruments.LoggerProvider` |
| Go runtime metrics | `telemetry.RecordRuntime` |
| Profiles | `net/http/pprof` on the internal listener |
| Setup from configuration | `telemetry.Setup`, `telemetry.Config`, `WithService`, `WithErrorLogger`, `Instruments.Shutdown`, `Instruments.PrometheusHandler` |
| Prometheus | `telemetry.NewPrometheus`, `Prometheus.ServeHTTP` |
| Gateway metrics | `Instruments.ProxyMetrics`, `ProxyMetrics.Route`, `ProxyMetrics.Cluster`, `ProxyCluster.Endpoint`, `ProxyRoute.Start`, `ProxyEndpoint.Start`, `ProxyRequest.End`, `ProxyRequest.EndRPC`, `ProxyAttempt.End`, `ProxyAttempt.EndRPC`, `ProxyCluster.Retry`, `ProxyCluster.Error`, `ProxyErrorType`, `ProxyClusterKey` |
| Background jobs | `Instruments.StartJob`, `End`, `ErrPanic` |
| Setup | `telemetry.New`, `WithTracerProvider`, `WithMeterProvider`, `WithPropagator`, `Instruments.TracerProvider`, `Instruments.MeterProvider`, `Instruments.Propagator` |
| cask | `otelcask.Hook` |
| trans | `oteltrans.Instrumentation` |
| dove | `oteldove.Publisher`, `oteldove.Middleware`, `oteldove.ObserveConnection`, `oteldove.Requester`, `oteldove.ResponderMiddleware` |
| memo | `otelmemo.Observe`, `otelmemo.ObserveAll` |
| resil | `otelresil.New`, `Metrics.Guard`, `Metrics.Count`, `Metrics.NewBreaker`, `Metrics.BreakerConfig`, `Metrics.ObserveBreakers`, `Metrics.Retry`, `Metrics.NewAdaptiveLimiter`, `Metrics.NewShedder`, `Metrics.OutlierConfig`, `Metrics.BanConfig`, `Metrics.SharedLimiterConfig`, `otelresil.Classify` |
| moor | `otelmoor.New`, `Metrics.Observe` |
| tick | `oteltick.Observe`, `oteltick.Job`, `oteltick.Handler`, `oteltick.OutcomeName` |
| tide | `oteltide.Observe` |
| hail | `otelhail.Inject`, `otelhail.Extract`, `otelhail.Middleware`, `otelhail.OnOutcome` |
| HTTP | `Instruments.HTTP`, `Instruments.HTTPTransport`, `telemetry.WithRedactedPath`, `telemetry.SetHTTPRoute` |
| gRPC | `Instruments.GRPCServerOption`, `Instruments.GRPCDialOption`, `Instruments.GRPCServerHandler`, `Instruments.GRPCClientHandler` |

Run `go doc -all` in any module for the full reference and `make examples` for the runnable examples.

## Trace a message from publication to processing

Wrap the publisher with `oteldove.Publisher(ins, publisher)` and install `oteldove.Middleware(ins)` in the consumer's middleware list. Each ordinary or atomic publish call creates one producer span and injects its context into independent copies of the message headers. A batch with several destinations omits the destination attribute. A consumer span uses the message's trace context as its parent and links any other active local span.

Handler spans include the topic and message ID. Inside a dove consumer, `oteldove.Middleware` reads the system, group and one-based delivery attempt from `dove.FromContext`. The built-in systems are `memory` and `nats`. On the producer side the system comes from the publisher's `System() string` method, which dove's publishers implement and decorators, including `oteldove.Publisher`, pass on; without it the attribute is left out. A failed span's `error.type` is `panic`, the error's `errs` code, `context.DeadlineExceeded`, `context.Canceled` or `_OTHER`. Publishers that assign an ID during transport supply it to the consumer span. The processing histogram `messaging.process.duration` records seconds. The counter `messaging.process.count` counts handler invocations, including retries, with the bounded `messaging.process.result` values `success` and `error`. A panic counts as an error and propagates to the dove consumer. The metrics carry the subscribed destination from `dove.FromContext` as `messaging.destination.template`; concrete topics, message IDs and delivery attempts appear only on spans, so IDs in topics do not multiply the time series.

A service whose events wait in an outbox works on without its broker, so an outage is something to alert on, not a reason to fail readiness and leave service discovery. `oteldove.ObserveConnection(ins, "nats", conn)` records the gauge `messaging.client.connected` for any connection with an `IsConnected() bool` method, such as the one `nats.Connect` returns: 1 while connected and 0 while not, with the `messaging.system` attribute. In Prometheus the series is `messaging_client_connected`. A service with several connections names each, as in `oteldove.ObserveConnection(ins, "nats", conn, attribute.String("messaging.client.id", "events"))`; without a name they share one series, which shows only one of them.

Run the [Memory tracing example](oteldove/example_test.go) with `cd oteldove && go test -run '^ExampleMiddleware$' -v .`.

## Trace a request and its reply

Wrap the requester with `oteldove.Requester(ins, requester)`, such as a `dove.Exchange` or a NATS exchange, and install `oteldove.ResponderMiddleware(ins)` in `dove.ResponderConfig.Middleware`. Each `Request` call creates one client span, `request <subject>` with `messaging.operation.name` `request` and `messaging.operation.type` `send`, which lasts until the reply arrives or the call fails, and injects its context into a copy of the request headers. The responder's server span, `process <subject>`, uses that context as its parent, so the requester and the responder form a client and server pair in a service graph. The server span has the same attributes and metrics as a consumer span of `oteldove.Middleware`, with the subject as the destination and the group as the consumer group; `oteldove.Middleware` works in a responder too, but records a consumer span.

The system comes from the requester's `System() string` method, which dove's exchanges implement and `oteldove.Requester` passes on; the requester it returns has only `Request`, so keep the broker for `Answer` and `Close`. A failed request's `error.type` is the error's `errs` code, such as `DOVE_NO_RESPONDERS` or the code the responder answered with, `context.DeadlineExceeded`, `context.Canceled`, `panic` or `_OTHER`; an error sent back by the responder, matching `dove.ErrRemote`, also sets `dove.error.remote` to true. The histogram `messaging.client.operation.duration` records each request's duration in seconds with the operation, system, `error.type` and `dove.error.remote` attributes. Subjects, which often carry IDs, and message IDs appear only on spans.

Run the [request tracing example](oteldove/example_test.go) with `cd oteldove && go test -run '^ExampleRequester$' -v .`.

## Set up OpenTelemetry from configuration

```go
type Config struct {
	Telemetry telemetry.Config `toml:"telemetry" env:"TELEMETRY"` // TELEMETRY_OTLP_ENDPOINT, ...
}

ins, err := telemetry.Setup(ctx, cfg.Telemetry, telemetry.WithErrorLogger(logger))
if err != nil {
	return err
}
defer func() {
    ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
    defer cancel()
    _ = ins.Shutdown(ctx)
}()
```

`Setup` builds the SDK a service usually wants: spans batched to an OTLP/gRPC collector and sampled by trace ID, following the caller's decision; metrics, with the Go runtime metrics, exported every `metric_interval` and, with `prometheus` set, served on each scrape of `ins.PrometheusHandler()`; with `otlp_logs` set, the records of `ins.LogHandler` batched to the collector; and a resource with the service name and version, read from the build unless `WithService` sets them, which `OTEL_SERVICE_NAME` and `OTEL_RESOURCE_ATTRIBUTES` override. Without an endpoint, requests are still traced so that their logs share a `trace_id`, but nothing is exported. `Shutdown` flushes and stops what `Setup` built; a container such as ioc calls it on close, and calls after the first return nil.

## Trace a trans server

```go
server := rest.NewServer(rest.ServerOptions{
	GRPCAddr: ":9090", HTTPAddr: ":8080",
	Instrumentation: oteltrans.Instrumentation(ins),
})
```

Every HTTP request gets a span named after its gateway route, such as `GET /v1/orders/{id}`, every RPC, native or from the gateway, gets a server span, and an RPC from the gateway continues its HTTP request's trace. The server's HTTP middleware, such as an access log, runs inside the HTTP span.

## Trace database statements

Set `cask.Config{Hook: otelcask.Hook(ins)}` with the same instruments that handle request tracing, and pass the request context to cask calls. A span is named after the SQL operation and table, such as `SELECT users`, and carries the SQL template and, for a batch of two or more rows, `db.operation.batch.size`. The `db.client.operation.duration` histogram records seconds and omits both, so its series vary only by system, operation, table and error type. `error.type` is the cask error code or the driver's SQLSTATE; a query that finds no row is not an error.

## Performance

Apple M4, Go 1.27, OpenTelemetry SDK 1.48 (`make bench BENCH='Proxy|Prometheus|Guard|Observe|LogHandler'`):

| Operation | Time | Allocations |
| --- | --- | --- |
| Route request, `Start` and `End` (active +1/−1, duration) | 334 ns | 0 |
| Upstream attempt, `Start` and `End` | 404 ns | 0 |
| Request with a failed attempt, a retry and a second attempt | 1.31 µs | 0 |
| gRPC call, route and attempt with `EndRPC` | 730 ns | 0 |
| Route request, 10 goroutines on one series | 209 ns | 0 |
| The same route recording with attributes built per request | 845 ns | 12 (1 KB) |
| Prometheus scrape, about 3,000 sample lines, text format | 342 µs | 102 |
| The same scrape in OpenMetrics | 372 µs | 102 |
| The same scrape, gzip | 557 µs | 101 |
| `otelresil` guarded breaker call, counted | 127 ns | 0 |
| `otelmoor` connection opened and closed | 485 ns | 0 |
| JSON log record, alone | 460 ns | 2 |
| The same record through `LogHandler`, also emitted to an OpenTelemetry provider | 1.06 µs | 5 |

The SDK's own aggregation is most of the recording time. Scrape times include the SDK's collection, which makes nearly all of the allocations: rendering reuses its buffers and caches translated names.

## Versioning

Each module is versioned independently. The tag formats are `vX.Y.Z`, `telemetry/vX.Y.Z`, `otelcask/vX.Y.Z`, `oteldove/vX.Y.Z`, `oteltrans/vX.Y.Z`, `otelmemo/vX.Y.Z`, `otelresil/vX.Y.Z`, `otelmoor/vX.Y.Z`, `oteltick/vX.Y.Z`, `oteltide/vX.Y.Z` and `otelhail/vX.Y.Z`; each `telemetry` release requires a tagged root release, and each release of another module requires a tagged `telemetry` release. Until v1.0.0 a minor release may change the API. See the [changelog](CHANGELOG.md) for migrations.

## Contributing

Questions, bug reports and pull requests are welcome. See the [contributing guide](https://github.com/luminyra/.github/blob/main/CONTRIBUTING.md), and report security issues as described in the [security policy](https://github.com/luminyra/.github/blob/main/SECURITY.md). `make check` runs the same checks as CI.

obs is released under the [MIT License](LICENSE).
