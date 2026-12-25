package telemetry

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"path"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/luminyra/veto"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploggrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/resolver"
)

// Config says where a service sends its traces, metrics and logs. Its tags let
// github.com/luminyra/conf and TOML decoders fill it; nest it in a
// service's configuration under env:"TELEMETRY" to read
// TELEMETRY_OTLP_ENDPOINT and so on. Its zero values mean the defaults that
// its tags give, so a Config written in code behaves like one loaded with
// conf.
type Config struct {
	// Endpoint is the host:port of an OTLP/gRPC collector, or a gRPC target
	// such as dns:///collector:4317, without http://. Empty exports
	// nothing, yet requests are still traced, so the records they log share
	// a trace_id.
	Endpoint string `toml:"otlp_endpoint" json:"otlp_endpoint" env:"OTLP_ENDPOINT" usage:"OTLP/gRPC collector host:port; empty exports nothing"`
	// Insecure sends to the collector without TLS.
	Insecure bool `toml:"otlp_insecure" json:"otlp_insecure" env:"OTLP_INSECURE" usage:"send to the collector without TLS"`
	// SampleRatio is the share of new traces recorded, from 0 to 1, such as
	// new(0.1). Nil records them all. A request that arrives with a trace
	// context follows its decision.
	SampleRatio *float64 `toml:"trace_sample_ratio" json:"trace_sample_ratio" env:"TRACE_SAMPLE_RATIO" default:"1" usage:"share of new traces recorded, 0 to 1"`
	// MetricInterval is how often metrics are exported. Zero means 30
	// seconds.
	MetricInterval time.Duration `toml:"metric_interval" json:"metric_interval" env:"METRIC_INTERVAL" default:"30s" usage:"how often metrics are exported"`
	// Prometheus records metrics for Prometheus to scrape from
	// [Instruments.PrometheusHandler], with or without an Endpoint.
	Prometheus bool `toml:"prometheus" json:"prometheus" env:"PROMETHEUS" usage:"serve metrics for Prometheus to scrape"`
	// Logs sends the records of [Instruments.LogHandler] to the collector
	// as well, batched like spans. It has no effect without an Endpoint.
	Logs bool `toml:"otlp_logs" json:"otlp_logs" env:"OTLP_LOGS" usage:"also send log records to the collector"`
}

// Validate reports an endpoint that the exporters would not reach, a sample
// ratio outside 0 to 1 or a negative interval. No error quotes the endpoint.
func (cfg Config) Validate() error {
	return veto.All(
		veto.Field("otlp_endpoint", cfg.Endpoint, collector),
		veto.Field("trace_sample_ratio", cfg.SampleRatio, veto.Optional(veto.Between(0.0, 1.0))),
		veto.Field("metric_interval", cfg.MetricInterval, veto.Min[time.Duration](0)),
	)
}

// collector accepts the endpoints that the exporters reach: host:port, or a
// gRPC target. They take http://collector:4317 too, and never send anything.
// The error leaves out the endpoint, which may hold a password by mistake.
func collector(endpoint string) error {
	if endpoint == "" {
		return nil
	}
	invalid := veto.Fail("INVALID_ENDPOINT", "must be the host:port of an OTLP/gRPC collector, such as collector:4317, without http://")
	if strings.Contains(endpoint, "@") {
		return invalid
	}
	if scheme, _, _ := strings.Cut(endpoint, ":"); resolver.Get(scheme) == nil {
		_, port, err := net.SplitHostPort(endpoint)
		if err != nil || strings.ContainsAny(endpoint, "/?#") {
			return invalid
		}
		if _, err := strconv.ParseUint(port, 10, 16); err != nil {
			return invalid
		}
	}
	// The client connects only when it is first used.
	conn, err := grpc.NewClient(endpoint, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return invalid
	}
	return conn.Close()
}

const defaultMetricInterval = 30 * time.Second

// A SetupOption configures [Setup].
type SetupOption func(*setup)

type setup struct {
	name, version string
	logger        *slog.Logger
}

// WithService names the service in its resource, as service.name and
// service.version. The default name is the last element of the main
// package's import path, such as "orders" for example.com/orders/cmd/orders,
// and the default version is the main module's version. An empty argument
// keeps its default.
func WithService(name, version string) SetupOption {
	return func(s *setup) {
		if name != "" {
			s.name = name
		}
		if version != "" {
			s.version = version
		}
	}
}

// WithErrorLogger logs failed exports to logger at Warn. Setup then sets the
// global OpenTelemetry error handler, which is where the SDK reports them.
// Without it, they go to the SDK's default handler.
func WithErrorLogger(logger *slog.Logger) SetupOption {
	return func(s *setup) { s.logger = logger }
}

// Setup builds the OpenTelemetry SDK that cfg describes and returns
// Instruments that use it:
//
//	ins, err := telemetry.Setup(ctx, cfg.Telemetry, telemetry.WithErrorLogger(logger))
//	defer func() {
//	    stop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
//	    defer cancel()
//	    _ = ins.Shutdown(stop)
//	}()
//
// Spans are batched and sampled by trace ID, following the parent's
// decision; metrics are exported every MetricInterval and, with
// Prometheus set, collected on each scrape of [Instruments.PrometheusHandler];
// with Logs set, the records of [Instruments.LogHandler] are batched to the
// collector. Wherever metrics go, they include the Go runtime metrics of
// [RecordRuntime].
// The resource carries
// the service name and version, the SDK's attributes and those of
// OTEL_RESOURCE_ATTRIBUTES and OTEL_SERVICE_NAME, which win; entries of
// OTEL_RESOURCE_ATTRIBUTES that do not parse are dropped and reported to the
// WithErrorLogger logger, or the OpenTelemetry error handler. Setup does not
// connect to the collector; failed exports are reported later and dropped.
// Without an endpoint, spans are kept for log correlation only, and metrics
// are recorded only for Prometheus. Apart from WithErrorLogger, Setup changes no global
// state.
func Setup(ctx context.Context, cfg Config, opts ...SetupOption) (*Instruments, error) {
	return setupRuntime(ctx, cfg, RecordRuntime, opts...)
}

func setupRuntime(ctx context.Context, cfg Config, record func(metric.MeterProvider) error, opts ...SetupOption) (*Instruments, error) {
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("telemetry: %w", err)
	}
	s := defaultSetup()
	for _, opt := range opts {
		opt(s)
	}
	res, err := resource.New(ctx,
		resource.WithTelemetrySDK(),
		resource.WithAttributes(semconv.ServiceName(s.name), semconv.ServiceVersion(s.version)),
		resource.WithFromEnv(),
	)
	if errors.Is(err, resource.ErrPartialResource) {
		// A malformed OTEL_RESOURCE_ATTRIBUTES costs the attributes it
		// could not parse, not the service: keep the rest and report it.
		err = fmt.Errorf("telemetry: resource: %w", err)
		if s.logger != nil {
			s.logger.Warn("telemetry resource is incomplete", slog.Any("error", err))
		} else {
			otel.Handle(err)
		}
	} else if err != nil {
		return nil, fmt.Errorf("telemetry: resource: %w", err)
	}
	ratio := 1.0
	if cfg.SampleRatio != nil {
		ratio = *cfg.SampleRatio
	}
	sampler := sdktrace.ParentBased(sdktrace.TraceIDRatioBased(ratio))
	traceOpts := []sdktrace.TracerProviderOption{sdktrace.WithResource(res), sdktrace.WithSampler(sampler)}
	var meters metric.MeterProvider = noop.NewMeterProvider()
	var shutdowns []func(context.Context) error
	var readers []sdkmetric.Option
	var logs *sdklog.LoggerProvider
	if cfg.Endpoint != "" && cfg.Logs {
		records, err := otlploggrpc.New(ctx, logExporterOptions(cfg)...)
		if err != nil {
			return nil, fmt.Errorf("telemetry: log exporter: %w", err)
		}
		logs = sdklog.NewLoggerProvider(sdklog.WithResource(res), sdklog.WithProcessor(sdklog.NewBatchProcessor(records)))
		shutdowns = append(shutdowns, logs.Shutdown)
	}
	if cfg.Endpoint != "" {
		spans, err := otlptracegrpc.New(ctx, traceExporterOptions(cfg)...)
		if err != nil {
			return nil, errors.Join(fmt.Errorf("telemetry: trace exporter: %w", err), shutdownAll(ctx, shutdowns))
		}
		values, err := otlpmetricgrpc.New(ctx, metricExporterOptions(cfg)...)
		if err != nil {
			return nil, errors.Join(fmt.Errorf("telemetry: metric exporter: %w", err), spans.Shutdown(ctx), shutdownAll(ctx, shutdowns))
		}
		traceOpts = append(traceOpts, sdktrace.WithBatcher(spans))
		interval := cmp.Or(cfg.MetricInterval, defaultMetricInterval)
		readers = append(readers, sdkmetric.WithReader(sdkmetric.NewPeriodicReader(values, sdkmetric.WithInterval(interval))))
	}
	var prom *Prometheus
	if cfg.Prometheus {
		prom = NewPrometheus()
		readers = append(readers, sdkmetric.WithReader(prom))
	}
	traces := sdktrace.NewTracerProvider(traceOpts...)
	// Spans end before the logs and metrics about them are flushed.
	shutdowns = append([]func(context.Context) error{traces.Shutdown}, shutdowns...)
	if len(readers) > 0 {
		provider := sdkmetric.NewMeterProvider(append(readers, sdkmetric.WithResource(res))...)
		meters = provider
		shutdowns = append(shutdowns, provider.Shutdown)
		if err := record(provider); err != nil {
			return nil, errors.Join(fmt.Errorf("telemetry: runtime metrics: %w", err), shutdownAll(ctx, shutdowns))
		}
	}
	if len(readers) > 0 || logs != nil {
		if s.logger != nil {
			logger := s.logger
			otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) {
				logger.Warn("telemetry export failed", slog.Any("error", err))
			}))
		}
	}
	ins := New(WithTracerProvider(traces), WithMeterProvider(meters))
	if logs != nil {
		ins.logs = logs
	}
	ins.prometheus = prom
	var once sync.Once
	ins.shutdown = func(ctx context.Context) (err error) {
		once.Do(func() { err = shutdownAll(ctx, shutdowns) })
		return err
	}
	return ins, nil
}

// shutdownAll runs each shutdown in order and joins their errors.
func shutdownAll(ctx context.Context, shutdowns []func(context.Context) error) error {
	var errs []error
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(10 * time.Second)
	}
	for i, shutdown := range shutdowns {
		// Later providers inherit the time earlier providers did not use.
		now := time.Now()
		share := deadline.Sub(now) / time.Duration(len(shutdowns)-i)
		part, cancel := context.WithDeadline(ctx, now.Add(share))
		errs = append(errs, shutdown(part))
		cancel()
	}
	return errors.Join(errs...)
}

// Shutdown flushes what is left to export and stops the providers that
// [Setup] built. It does nothing for Instruments from [New], whose
// providers the application owns. A container such as
// github.com/luminyra/ioc calls it on close. Only the first call does the
// work; later calls wait for it to finish and return nil, so a deferred
// Shutdown and a container's may both run. The providers share the remaining
// deadline, defaulting to ten seconds when ctx has none.
func (ins *Instruments) Shutdown(ctx context.Context) error {
	if ins.shutdown == nil {
		return nil
	}
	return ins.shutdown(ctx)
}

// PrometheusHandler returns the handler that serves the metrics of
// [Setup] for Prometheus to scrape, when its Config sets Prometheus, and
// nil otherwise. Mount it on an internal listener:
//
//	admin.Handle("GET /metrics", ins.PrometheusHandler())
//
// See [Prometheus] for the format. Applications that build the SDK
// themselves register a [NewPrometheus] reader instead.
func (ins *Instruments) PrometheusHandler() http.Handler {
	if ins.prometheus == nil {
		return nil
	}
	return ins.prometheus
}

func defaultSetup() *setup {
	s := &setup{name: "unknown_service", version: "(devel)"}
	if info, ok := debug.ReadBuildInfo(); ok {
		if info.Path != "" {
			s.name = path.Base(info.Path)
		}
		if info.Main.Version != "" {
			s.version = info.Main.Version
		}
	}
	return s
}

func traceExporterOptions(cfg Config) []otlptracegrpc.Option {
	out := []otlptracegrpc.Option{otlptracegrpc.WithEndpoint(cfg.Endpoint)}
	if cfg.Insecure {
		out = append(out, otlptracegrpc.WithInsecure())
	}
	return out
}

func logExporterOptions(cfg Config) []otlploggrpc.Option {
	out := []otlploggrpc.Option{otlploggrpc.WithEndpoint(cfg.Endpoint)}
	if cfg.Insecure {
		out = append(out, otlploggrpc.WithInsecure())
	}
	return out
}

func metricExporterOptions(cfg Config) []otlpmetricgrpc.Option {
	out := []otlpmetricgrpc.Option{otlpmetricgrpc.WithEndpoint(cfg.Endpoint)}
	if cfg.Insecure {
		out = append(out, otlpmetricgrpc.WithInsecure())
	}
	return out
}
