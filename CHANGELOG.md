# Changelog

The root module and `telemetry` are versioned independently.

## [Unreleased]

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
