# Changelog

The root module, `telemetry`, `otelcask`, `oteldove`, `oteltrans`, `otelmemo`, `otelresil`, `otelmoor`, `oteltick`, `oteltide` and `otelhail` are versioned independently.

## [Unreleased]

## [telemetry 0.12.0] - 2027-01-01

Released as `telemetry/v0.12.0`.

### Changed

- **Breaking:** telemetry: the metrics of gRPC calls, those of `ProxyMetrics` among them, have the status in `rpc.status_code` (`rpc_status_code` in Prometheus) instead of `rpc.response.status_code`, as the semantic conventions now name it. Change queries and dashboards that use it. `rpc.server.call.duration` and `rpc.client.call.duration` of `GRPCServerOption` and `GRPCDialOption` also have finer buckets.
- telemetry: the body size metrics of `HTTP` and `HTTPTransport` are off by default. Name them in the environment variable `OTEL_GO_X_HTTP_METRICS_OPTIN`, for example `http.server.request.body.size,http.server.response.body.size`.
- telemetry: server spans have `url.query`, with the names of the parameters and `REDACTED` for their values.

### Dependencies

- telemetry requires `otelhttp` and `otelgrpc` v0.73.0 and `sl` v0.7.2.

## [otelcask 0.1.7, oteldove 0.4.1, otelhail 0.1.4, otelmemo 0.4.2, otelmoor 0.1.3, otelresil 0.3.2, oteltick 0.1.3, oteltide 0.1.2, oteltrans 0.5.1, telemetry 0.11.1] - 2026-12-29

Released as `otelcask/v0.1.7`, `oteldove/v0.4.1`, `otelhail/v0.1.4`, `otelmemo/v0.4.2`, `otelmoor/v0.1.3`, `otelresil/v0.3.2`, `oteltick/v0.1.3`, `oteltide/v0.1.2`, `oteltrans/v0.5.1`, `telemetry/v0.11.1`.

### Dependencies

- [`otelcask`](https://github.com/luminyra/obs/compare/otelcask/v0.1.6...otelcask/v0.1.7) updates its Go module dependencies, including `cask v0.8.1`, `obs/telemetry v0.11.0`.
- [`oteldove`](https://github.com/luminyra/obs/compare/oteldove/v0.4.0...oteldove/v0.4.1) updates its Go module dependencies, including `obs/telemetry v0.11.0`.
- [`otelhail`](https://github.com/luminyra/obs/compare/otelhail/v0.1.3...otelhail/v0.1.4) updates its Go module dependencies, including `obs/telemetry v0.11.0`.
- [`otelmemo`](https://github.com/luminyra/obs/compare/otelmemo/v0.4.1...otelmemo/v0.4.2) updates its Go module dependencies, including `memo v0.9.4`, `obs/telemetry v0.11.0`.
- [`otelmoor`](https://github.com/luminyra/obs/compare/otelmoor/v0.1.2...otelmoor/v0.1.3) updates its Go module dependencies, including `moor v0.4.2`, `obs/telemetry v0.11.0`.
- [`otelresil`](https://github.com/luminyra/obs/compare/otelresil/v0.3.1...otelresil/v0.3.2) updates its Go module dependencies, including `obs/telemetry v0.11.0`, `resil v0.8.1`.
- [`oteltick`](https://github.com/luminyra/obs/compare/oteltick/v0.1.2...oteltick/v0.1.3) updates its Go module dependencies, including `obs/telemetry v0.11.0`.
- [`oteltide`](https://github.com/luminyra/obs/compare/oteltide/v0.1.1...oteltide/v0.1.2) updates its Go module dependencies, including `obs/telemetry v0.11.0`, `tide v0.5.0`.
- [`oteltrans`](https://github.com/luminyra/obs/compare/oteltrans/v0.5.0...oteltrans/v0.5.1) updates its Go module dependencies, including `disc v0.6.0`, `mint v0.2.1`, `obs/otelresil v0.3.1`, `obs/telemetry v0.11.0`.
- [`telemetry`](https://github.com/luminyra/obs/compare/telemetry/v0.11.0...telemetry/v0.11.1) updates its Go module dependencies, including `sl v0.7.1`, `veto v0.4.1`.

## [telemetry 0.11.0, oteldove 0.4.0, otelcask 0.1.6] - 2026-12-27

Released as `telemetry/v0.11.0`, `oteldove/v0.4.0`, `otelcask/v0.1.6`.

### Changed

- **Breaking:** telemetry: `Config.Validate`, and so `Setup`, refuses an `otlp_endpoint` that is not `host:port` or a gRPC target such as `dns:///collector:4317`. With `http://collector:4317` a service started and never exported anything: write `collector:4317`, and `otlp_insecure = true` when the collector has no TLS. The error does not quote the endpoint.

### Added

- oteldove: `ObserveConnection` records whether a broker connection is up as the gauge `messaging.client.connected`, for services that keep working and stay ready without their broker. Further attributes tell several connections of one service apart.

### Fixed

- otelcask, oteldove: `db.client.operation.duration`, `messaging.client.operation.duration` and `messaging.process.duration` have the bucket boundaries that the semantic conventions advise. Before, they had the SDK's defaults, which are meant for milliseconds: everything under 5 seconds fell into one bucket, so no quantile below that could be read. The series of these histograms get other `le` values.

## [otelcask 0.1.5, oteltick 0.1.2, oteldove 0.3.1, otelhail 0.1.3] - 2026-12-23

Released as `otelcask/v0.1.5`, `oteltick/v0.1.2`, `oteldove/v0.3.1`, `otelhail/v0.1.3`.

### Fixed

- oteltick: a job that panics ends its span, with the status Error. Before, the scheduler recovered the panic and the span was never ended or exported, so exactly the runs that crashed were missing from the traces.

### Changed

- otelcask: the hook builds the attributes of a statement once per system, operation, table and error type instead of on every statement, and leaves the query text out of spans that are not recorded. An unsampled statement takes 5 allocations instead of 16, a sampled one 8 instead of 18. Spans and metrics are unchanged.
- oteldove and otelhail end their spans with `telemetry.End`. No behavior change.
- The four modules require obs/telemetry v0.10.0; otelcask requires cask v0.8.0, oteltick tick v0.4.0, oteldove dove v0.6.0 and otelhail hail v0.10.0.

## [telemetry 0.10.0] - 2026-12-23

Released as `telemetry/v0.10.0`.

### Added

- telemetry: `End` ends the span of the function that defers it, also when the function panics, and `ErrPanic` marks the error it passes for a panic. `oteltick`, `oteldove` and `otelhail` share it, so they need this telemetry release.

## [telemetry 0.9.0] - 2026-12-22

Released as `telemetry/v0.9.0`.

### Security

- telemetry: the client spans of `HTTPTransport` no longer export credentials in `url.full`. Every query value is recorded as `REDACTED`, and the fragment is left out. Before, a webhook URL such as `?access_token=...` reached the trace backend whole.

### Added

- telemetry: `WithRedactedPath`, an option of `HTTPTransport`, hides the path in `url.full` as well, for URLs that carry a credential there, such as Slack and Feishu webhooks. `HTTPTransport` now takes options: calls compile as before, but a method value or an interface with the old signature needs updating.

### Changed

- telemetry: the `http.server.*` metrics of `Instruments.HTTP` no longer carry `server.address` and `server.port`. They came from the `Host` header, so a client could create a time series per made-up host until the metric overflowed and real hosts lost theirs. Spans keep both. Dashboards, alerts and recording rules that group or filter `http_server_*` by `server_address` or `server_port` need updating; use `http_route` or the resource attributes.

## [telemetry 0.8.1, oteltrans 0.5.0, oteldove 0.3.0, otelresil 0.3.1, otelmoor 0.1.2, otelcask 0.1.4, otelhail 0.1.2] - 2026-12-20

Released as `telemetry/v0.8.1`, `oteltrans/v0.5.0`, `oteldove/v0.3.0`, `otelresil/v0.3.1`, `otelmoor/v0.1.2`, `otelcask/v0.1.4`, `otelhail/v0.1.2`.

### Changed

- oteltrans: `Client` panics when `ClientConfig.Identity` is set and `Name` is empty. Before, it checked the server only against the dialed host and asked for service tokens with an empty audience. `NewHTTPClient` already required `Name`.
- oteldove: concrete topics and subjects, which often carry IDs, are no longer metric attributes. `messaging.process.duration` and `messaging.process.count` carry the subscribed destination from `dove.FromContext` as `messaging.destination.template` instead of `messaging.destination.name`, and `messaging.client.operation.duration` drops the subject. Spans keep `messaging.destination.name`. Dashboards and alerts that group these metrics by `messaging.destination.name` need updating.
- otelhail: a panic in a delivery sets `error.type` to `panic` instead of `_OTHER`.

### Fixed

- telemetry: a malformed `OTEL_RESOURCE_ATTRIBUTES` no longer stops `Setup`. The entries that parse are kept, and the error goes to the `WithErrorLogger` logger or the OpenTelemetry error handler. Errors returned by `Setup` start with `telemetry:`.
- telemetry: `SetHTTPRoute` names the span `HTTP <route>` for a method outside the standard set, as the server span already did, so clients cannot vary span names without bound.
- telemetry: the Prometheus exporter drops attributes that would become an empty label name, an `le` label on a histogram bucket or a `quantile` label on a summary. Prometheus rejects a scrape that contains any of these.
- otelresil: a `Forget` that runs while a policy with the same name is being registered waits for that registration. Concurrent registrations under one name keep the last one.
- otelmoor: when the provider refuses an instrument, the `moor.connections` and `moor.connections.pending` gauges that it accepted are still registered.
- otelcask: `db.operation.batch.size` is set only for batches of two or more rows, as the semantic conventions require.
- oteldove, otelhail: the error recorded for a panic whose value is an error wraps that error, so it keeps the error chain.
- otelmemo: the `Observe` documentation lists the `memo.remote.*` and `memo.invalidations.*` metrics (documentation only, no release).

## [otelcask 0.1.3, oteldove 0.2.2, otelhail 0.1.1, otelmemo 0.4.1, otelmoor 0.1.1, oteltick 0.1.1, oteltide 0.1.1] - 2026-12-19

Released as `otelcask/v0.1.3`, `oteldove/v0.2.2`, `otelhail/v0.1.1`, `otelmemo/v0.4.1`, `otelmoor/v0.1.1`, `oteltick/v0.1.1`, `oteltide/v0.1.1`.

### Changed

- The modules require telemetry v0.8.0 and the latest releases of the packages they instrument: cask v0.6.0, hail v0.8.1, memo v0.9.1, moor v0.4.1 and tide v0.3.1.

## [oteltrans 0.4.0] - 2026-12-18

Released as `oteltrans/v0.4.0`.

### Changed

- oteltrans: requires trans v0.7.0, rest v0.6.0 and rpc v0.7.0, and builds `NewHTTPClient` from `trans/client` middleware.

## [otelresil 0.3.0, telemetry 0.8.0, oteltrans 0.3.1] - 2026-12-18

Released as `otelresil/v0.3.0`, `telemetry/v0.8.0`, `oteltrans/v0.3.1`.

### Added

- otelresil: `Metrics.Forget` stops reporting the breaker, adaptive limiter and shedder created under a name, for a policy that a configuration reload removes.

### Changed

- telemetry: the Prometheus exporter formats slice attribute values with `attribute.Value.String`, the OpenTelemetry representation for non-OTLP protocols, instead of the deprecated `Emit`: boolean slices read `[true,false]`, string slices are no longer HTML-escaped, and float slices holding infinities or NaN are valid JSON. Scalar values are unchanged.

### Fixed

- otelresil: `NewBreaker`, `NewAdaptiveLimiter` and `NewShedder` replace the callback of an earlier policy with the same name instead of adding one, so a policy rebuilt on each configuration reload no longer keeps the old one alive and reporting stale series.
- oteltrans: the documentation of `NewHTTPClient` gives the order of its layers as they are: the deadline per attempt is innermost.

## [oteltrans 0.3.0] - 2026-12-16

Released as `oteltrans/v0.3.0`.

### Added

- oteltrans: `ClientConfig.Identity` calls with the mutual TLS and service tokens of a `seal/workload` identity. `NewHTTPClient` returns an HTTP client for another service with a span, retries, a breaker and a deadline per attempt, the identity's TLS and token, and `disc:///` targets. Requires seal v0.8.0 and disc v0.5.0.

## [oteltrans 0.2.0] - 2026-12-16

Released as `oteltrans/v0.2.0`.

### Added

- oteltrans: `Client` and `ClientConfig` return the `rpc.ClientOptions` of a connection to another service: a client span that carries the trace, a default deadline, retries of idempotent methods and a breaker, with metrics from `otelresil`, and `disc:///` targets resolved by a discoverer. Requires telemetry v0.7.0 and otelresil v0.2.0.

## [telemetry 0.7.0] - 2026-12-16

Released as `telemetry/v0.7.0`.

### Changed

- telemetry: `Config` carries `toml` tags instead of `yaml` tags; requires sl v0.7.0.

## [oteltick 0.1.0, oteltide 0.1.0, otelhail 0.1.0] - 2026-12-15

Released as `oteltick/v0.1.0`, `oteltide/v0.1.0`, `otelhail/v0.1.0`.

- New module `oteltick`: `Observe` records `tick.runs` by outcome, `tick.run.duration` and `tick.run.delay` from a scheduler's events; `Job` and `Handler` give each run a root span with `tick.job`, `tick.scheduled` and `tick.entry`.
- New module `oteltide`: `Observe` records `tide.processes.started`, `tide.transitions` and `tide.processes.finished` and adds `tide.start` and `tide.transition` events to the span of the context that made the change.
- New module `otelhail`: `Inject` and `Extract` carry the trace context from `Enqueue` to delivery, `Middleware` traces each attempt as a client span, and `OnOutcome` records `hail.events`, `hail.attempt.duration` and `hail.event.age`.

## [oteltrans 0.1.2] - 2026-12-15

Released as `oteltrans/v0.1.2`.

- Use bounded telemetry shutdown and release collection locks before writing. Export remote cache errors by operation and classify successful message handlers by return value.

## [otelmemo 0.4.0, oteldove 0.2.1, otelcask 0.1.2] - 2026-12-15

Released as `otelmemo/v0.4.0`, `oteldove/v0.2.1`, `otelcask/v0.1.2`.

- Use bounded telemetry shutdown and release collection locks before writing. Export remote cache errors by operation and classify successful message handlers by return value.

## [telemetry 0.6.1] - 2026-12-15

Released as `telemetry/v0.6.1`.

- Use bounded telemetry shutdown and release collection locks before writing. Export remote cache errors by operation and classify successful message handlers by return value.

## [0.1.3] - 2026-12-15

Released as `v0.1.3`.

- otelmemo reports memo.remote.errors by op. Sum across get, set, delete and publish to retain existing totals.

- Release the Prometheus lock before writes, share a bounded shutdown deadline, clean up failed setup, tolerate missing proxy instruments and classify successful Dove handlers by their return value.

## [otelmemo 0.3.0] - 2026-12-15

- Export shared cache hits, misses, failures and invalidation counters with memo v0.5.0.

## [otelmemo 0.2.0] - 2026-12-15

Released as `otelmemo/v0.2.0` and `otelresil/v0.2.0`.

### Added

- `otelmemo.ObserveAll(ins, caches)` records the caches that a function yields by name on each collection, for caches that come and go with a reloaded configuration, without registering each one.
- `otelresil`: `Metrics.BreakerConfig(name, cfg)` counts a breaker's transitions, and `Metrics.ObserveBreakers(breakers)` reports the state of the breakers a function yields on each collection, for breakers that come and go. `NewBreaker` is built on them.

## [telemetry 0.6.0] - 2026-12-15

Released as `telemetry/v0.6.0`, `otelmemo/v0.1.0`, `otelresil/v0.1.0` and `otelmoor/v0.1.0`.

### Added

- `telemetry`: `Instruments.StartJob(ctx, name, attrs...)` starts the span of one run of a background job as the root of a new trace, linked to the span in `ctx` if any, and returns the context and a function that records a non-nil error, sets the Error status and ends the span.
- `telemetry.Config.Logs` (`otlp_logs`, `TELEMETRY_OTLP_LOGS`) makes `Setup` build an OpenTelemetry logger provider that batches records to the OTLP/gRPC collector, and `Instruments.LogHandler(next)` sends each slog record both to `next` and to that provider. `next` decides the enabled levels; without a provider, `LogHandler` returns `next`.
- `telemetry.NewLogHandler(provider)` is a `slog.Handler` that emits OpenTelemetry log records, the bridge behind `LogHandler`, replacing the contrib `otelslog` bridge: the message is the body, levels map to severities, groups become map values, an error attribute sets the record's error, and the context's span links the record to its trace. It passes `testing/slogtest`.
- `telemetry.WithLoggerProvider` and `Instruments.LoggerProvider`.
- `telemetry.RecordRuntime(mp)` records the Go runtime metrics of the semantic conventions (`go.memory.used`, `go.memory.limit`, `go.memory.allocated`, `go.memory.allocations`, `go.memory.gc.goal`, `go.goroutine.count`, `go.processor.limit`, `go.config.gogc`) from `runtime/metrics`, replacing the contrib `runtime` instrumentation. `Setup` records them wherever its metrics go.
- `otelmemo` 0.1.0: `otelmemo.Observe(ins, name, cache)` records a memo cache's requests by hit or miss, loads by result and their total time, evictions by size or expiry, entries and cost, read from `memo.Cache.Stats` on each collection.
- `otelresil` 0.1.0: `otelresil.New(ins)` records resil policies. `Guard` and `Count` count calls by outcome and rejection reason; `NewBreaker` reports breaker state and transitions; `Retry` counts retries; `NewAdaptiveLimiter` and `NewShedder` report limits, calls in flight and CPU usage; `OutlierConfig`, `BanConfig` and `SharedLimiterConfig` count ejections, bans and store errors, keeping the hooks a config already has. Recording does not allocate.
- `otelmoor` 0.1.0: `otelmoor.New(ins, cfg)` turns a moor server's events into connection gauges by transport and bounded platform, connections authenticating, a histogram of connection durations by close reason, counts of connection events and dropped cross-node messages. Recording does not allocate.

## [oteldove 0.2.0] - 2026-12-15

Released as `oteldove/v0.2.0`.

### Added

- `oteldove` 0.2.0: `oteldove.Requester(ins, requester)` traces dove request and reply. Each `Request` is a client span `request <subject>` (`messaging.operation.name` `request`, `messaging.operation.type` `send`) that injects its context into a copy of the request headers and records `messaging.client.operation.duration` in seconds. A failure sets `error.type` to the `errs` code, such as `DOVE_NO_RESPONDERS` or the code a responder answered with, the name of a context error, `panic` or `_OTHER`, and an error matching `dove.ErrRemote` also sets `dove.error.remote`. `messaging.system` comes from the requester's `System()` method, as for publishers, and the returned requester reports it too.
- `oteldove` 0.2.0: `oteldove.ResponderMiddleware(ins)`, for `dove.ResponderConfig.Middleware`, traces each answered request as a server span `process <subject>`, the child of the requester's client span, with the attributes and metrics of `oteldove.Middleware`, which records a consumer span instead.

### Dependencies

- `oteldove` requires dove v0.4.0, which adds request and reply.

## [telemetry 0.5.0] - 2026-12-14

Released as `telemetry/v0.5.0`, `otelcask/v0.1.1` and `oteldove/v0.1.1`.

### Added

- `telemetry.NewPrometheus` returns a metric reader that serves Prometheus scrapes as an `http.Handler`, without the Prometheus client library: the text format 0.0.4, or OpenMetrics 1.0.0 with exemplars when the `Accept` header prefers it, gzip when accepted. Names, units, labels, scopes and `target_info` follow the OpenTelemetry compatibility specification; the output matches the official exporter's.
- `telemetry.Config.Prometheus` (`prometheus`, `TELEMETRY_PROMETHEUS`) makes `Setup` add the Prometheus reader, with or without an OTLP endpoint, and `Instruments.PrometheusHandler` returns it.
- `Instruments.ProxyMetrics` records RED metrics for a gateway or reverse proxy, per route (`ProxyMetrics.Route`) and per upstream cluster and endpoint (`ProxyMetrics.Cluster`, `ProxyCluster.Endpoint`): `http.server.request.duration`, `http.server.active_requests`, `http.client.request.duration`, `http.client.active_requests`, `rpc.server.call.duration` and `rpc.client.call.duration` for gRPC calls ended with `EndRPC`, and `proxy.upstream.errors` and `proxy.upstream.retries` by `ProxyErrorType`. Handles cache their attribute sets, so recording does not allocate.

### Changed

- `telemetry` requires `sl` v0.3.0 and `veto` v0.3.0.

### Fixed

- `telemetry`, `otelcask` and `oteldove` require `golang.org/x/net` v0.64.0, which fixes GO-2026-7051.

## [oteltrans 0.1.1] - 2026-12-14

### Fixed

- Requires trans `rest` v0.2.1, so that a client stream the server rejects no longer makes the next request on the same HTTP/1 connection fail with 499 `CANCELLED`.
- Requires `golang.org/x/net` v0.64.0, which fixes GO-2026-7051.

## [telemetry 0.4.0] - 2026-12-14

Released as `v0.1.2`, `telemetry/v0.4.0`, `otelcask/v0.1.0`, `oteldove/v0.1.0` and `oteltrans/v0.1.0`.

### Added

- `telemetry.Setup` builds the OpenTelemetry SDK from a `telemetry.Config` (OTLP/gRPC endpoint, TLS, sample ratio and metric interval, with tags for conf and YAML), with the service name and version from the build unless `WithService` sets them, and `WithErrorLogger` for failed exports. `Instruments.Shutdown` stops what `Setup` built. A zero `Config` means the defaults its tags give: a nil `SampleRatio` records every new trace, and `new(0.0)` none; a zero `MetricInterval` exports every 30 seconds.
- The new module `github.com/luminyra/obs/oteltrans` instruments a trans `rest.Server`: `oteltrans.Instrumentation(ins)` traces HTTP requests by route and RPCs on both paths, and continues the HTTP trace in the RPC.
- `telemetry.Instruments.TracerProvider` and `Instruments.MeterProvider` return the configured providers, for instrumentation that lives in other modules.
- `otelcask` 0.1.0 and `oteldove` 0.1.0, released as `otelcask/v0.1.0` and `oteldove/v0.1.0` after `telemetry/v0.4.0`.

### Changed

- **Breaking (telemetry 0.4.0):** the cask and dove instrumentation moved out of `telemetry` into the new modules `github.com/luminyra/obs/otelcask` and `github.com/luminyra/obs/oteldove`, so that `telemetry` no longer depends on cask, dove or their database drivers. Migrate as follows:
  - `ins.CaskHook()` → `otelcask.Hook(ins)`
  - `ins.DovePublisher(p)` → `oteldove.Publisher(ins, p)`
  - `ins.DoveMiddleware()` → `oteldove.Middleware(ins)`

  Span names, attributes and metrics are unchanged apart from the `db.client.operation.duration` attributes below. The instrumentation scope names follow the modules: `github.com/luminyra/obs/otelcask` and `github.com/luminyra/obs/oteldove`.
- **Breaking for dashboards (otelcask 0.1.0):** the `db.client.operation.duration` histogram no longer carries `db.operation.batch.size`. Every distinct batch size started a new time series, multiplied by table and operation. The attribute stays on the span. Queries that filter or group the histogram by `db.operation.batch.size` must drop it; series now differ only by `db.system.name`, `db.operation.name`, `db.collection.name` and `error.type`.
- `oteldove.Publisher` takes `messaging.system` only from a `System() string` method of the publisher (dove's `SystemPublisher`), so a decorator around a NATS publisher reports `nats` instead of nothing. It no longer guesses from the publisher's Go type or package path: a publisher without the method, or that reports `""`, leaves `messaging.system` out. The publisher it returns implements `System()` too, so further decorators see the system. Requires the dove release in which the Memory and NATS publishers implement `System()`; with dove v0.1.0 their producer spans lose `messaging.system`.
- **Changed span attribute values (oteldove):** `error.type` on producer and consumer spans is now low-cardinality: `panic` for a recovered panic, the `errs` code (such as `DOVE_UNSUPPORTED`), `context.DeadlineExceeded` or `context.Canceled`, and otherwise `_OTHER`. It used to be the Go type of the error, such as `*errors.errorString`. Queries on the old values must change. Metrics are unaffected.
- The log middleware collects context attributes with a plain loop instead of an iterator pipeline: a record without context attributes no longer allocates, and one with them allocates half as often.

### Fixed

- `telemetry.Instruments.Shutdown` is idempotent. A second call, such as a deferred `Shutdown` after a container closed the Instruments, returned `reader is shutdown`; later calls now wait for the first and return nil.

## [telemetry 0.3.0] - 2026-12-09

Released as `telemetry/v0.3.0`.

### Added

- `Instruments.CaskHook` traces cask statements and records database operation duration using OpenTelemetry database semantic conventions. `error.type` is the cask error code or the driver's SQLSTATE, and a query that finds no row is not an error.

## [telemetry 0.2.0] - 2026-12-09

Released as `telemetry/v0.2.0`.

### Added

- `telemetry.Instruments.DovePublisher` propagates trace context to every message in a batch and preserves atomic publishing. `DoveMiddleware` continues the producer trace and measures handler duration and outcomes.

### Changed

- `telemetry.DoveMiddleware` reads the messaging system, consumer group and delivery attempt from `dove.FromContext`. Consumer spans include the one-based attempt. Memory producers and consumers report the system as `memory`.

## [0.1.1] - 2026-12-09

Released as `v0.1.1`. `telemetry` follows as `telemetry/v0.2.0`.

### Changed

- Use `coll` for context attributes internally. The public API and behavior are unchanged.

## [telemetry 0.1.1] - 2026-12-06

Released as `telemetry/v0.1.1`. The root module is unchanged.

### Changed

- `telemetry`: requires golang.org/x/net 0.63.0 and genproto 2026-12-02, the versions `trans` uses.

## [0.1.0] - 2026-12-06

First release.

### Added

- `obs.LogMiddleware`, `obs.NewHandler` and `obs.AttrFunc`: a standard-library
  `slog` middleware that adds attributes taken from the record's context.
  Attributes the caller sets at the top level win over context attributes with
  the same key, so records never contain duplicate keys.
- `telemetry.New` with configurable OpenTelemetry tracer, meter and propagator
  (W3C Trace Context and Baggage by default); the zero `Instruments` and nil
  options fall back to the same defaults.
- `telemetry.LogMiddleware` and `telemetry.TraceLogAttrs`, which record
  `trace_id` and `span_id` for valid span contexts, including unsampled traces.
- HTTP server and client instrumentation (`Instruments.HTTP`,
  `HTTPTransport`, `SetHTTPRoute`, which also works for routers mounted under a
  ServeMux prefix) and gRPC stats handlers and options
  (`GRPCServerOption`, `GRPCDialOption`).
- `Instruments.Propagator`, for libraries such as trans that carry the trace
  across their own boundary.
- Runnable tenant, trace-context and HTTP-to-gRPC examples, godoc examples, a
  `testing/slogtest` conformance test and benchmarks.
- Requires Go 1.27 or later.
