package telemetry

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"flag"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/sdk/instrumentation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/resource"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata")

// golden compares got with testdata/name, or rewrites it with -update.
func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs (run go test -update to accept):\n%s", name, got)
	}
}

// scrape requests the metrics with the given Accept header.
func scrape(t *testing.T, h http.Handler, accept string) (*http.Response, []byte) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	res := rec.Result()
	body, _ := io.ReadAll(res.Body)
	return res, body
}

// testResource is a fixed resource, so that golden files are stable.
var testResource = resource.NewSchemaless(
	attribute.String("service.name", "orders"),
	attribute.String("service.version", "v1.2.3"),
	attribute.String("deployment.environment.name", "prod"),
)

// recordSample records one of each instrument kind, with one attribute set
// each: the SDK returns the series of an instrument in random order.
func recordSample(t *testing.T, mp metric.MeterProvider) {
	t.Helper()
	ctx := context.Background()
	meter := mp.Meter("example.com/orders", metric.WithInstrumentationVersion("v0.1.0"))
	requests, _ := meter.Int64Counter("http.requests", metric.WithUnit("{request}"), metric.WithDescription("Requests served."))
	requests.Add(ctx, 3, metric.WithAttributes(attribute.String("http.route", "/orders"), attribute.Int("http.response.status_code", 200)))
	sent, _ := meter.Float64Counter("network.io", metric.WithUnit("By"), metric.WithDescription("Bytes sent.\nIncludes headers."))
	sent.Add(ctx, 1536.5, metric.WithAttributes(attribute.String("network.io.direction", "transmit")))
	active, _ := meter.Int64UpDownCounter("http.server.active_requests", metric.WithUnit("{request}"))
	active.Add(ctx, 2)
	duration, _ := meter.Float64Histogram("http.server.request.duration", metric.WithUnit("s"),
		metric.WithDescription("Duration of HTTP server requests."),
		metric.WithExplicitBucketBoundaries(0.01, 0.1, 1))
	for _, v := range []float64{0.004, 0.05, 0.05, 2.5} {
		duration.Record(ctx, v, metric.WithAttributes(attribute.String("http.request.method", "GET")))
	}
	sizes, _ := meter.Int64Histogram("rpc.server.request.size", metric.WithUnit("By"), metric.WithExplicitBucketBoundaries(100, 1000))
	sizes.Record(ctx, 512)
	_, _ = meter.Float64ObservableGauge("system.cpu.utilization", metric.WithUnit("1"),
		metric.WithFloat64Callback(func(_ context.Context, o metric.Float64Observer) error {
			o.Observe(0.25, metric.WithAttributes(attribute.String("cpu.mode", `user "fast"`)))
			return nil
		}))
	_, _ = meter.Int64ObservableGauge("process.threads", metric.WithUnit("{thread}"),
		metric.WithInt64Callback(func(_ context.Context, o metric.Int64Observer) error {
			o.Observe(12)
			return nil
		}))
	// A second scope adds to the family of the first.
	other, _ := mp.Meter("example.com/billing").Int64Counter("http.requests", metric.WithUnit("{request}"))
	other.Add(ctx, 5)
}

func newPrometheusProvider(t *testing.T) (*Prometheus, *sdkmetric.MeterProvider) {
	t.Helper()
	prom := NewPrometheus()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(prom), sdkmetric.WithResource(testResource))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })
	return prom, mp
}

func TestPrometheusGolden(t *testing.T) {
	prom, mp := newPrometheusProvider(t)
	recordSample(t, mp)
	for _, tc := range []struct {
		file, accept, contentType string
	}{
		{"prometheus.txt", "", prometheusTextType},
		{"openmetrics.txt", "application/openmetrics-text; version=1.0.0", openMetricsTextType},
	} {
		res, body := scrape(t, prom, tc.accept)
		if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != tc.contentType {
			t.Fatalf("%s: %s, Content-Type %q", tc.file, res.Status, res.Header.Get("Content-Type"))
		}
		golden(t, tc.file, body)
	}
}

// Data that the SDK does not produce by default: summaries, exemplars,
// special values, colliding labels, delta temporality and type conflicts.
func TestPrometheusRenderData(t *testing.T) {
	trace := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	span := []byte{1, 2, 3, 4, 5, 6, 7, 8}
	at := time.Unix(1_700_000_000, 123_000_000)
	scope := instrumentation.Scope{
		Name: "example.com/proxy", Version: "v2", SchemaURL: "https://opentelemetry.io/schemas/1.26.0",
		Attributes: attribute.NewSet(attribute.String("tier", "edge"), attribute.String("name", "dropped")),
	}
	rm := metricdata.ResourceMetrics{
		Resource: resource.NewSchemaless(attribute.String("service.name", "quay"), attribute.String("host-name", "a"), attribute.String("host.name", "b")),
		ScopeMetrics: []metricdata.ScopeMetrics{{
			Scope: scope,
			Metrics: []metricdata.Metrics{
				{Name: "proxy.upstream.errors", Unit: "{error}", Data: metricdata.Sum[int64]{
					Temporality: metricdata.CumulativeTemporality, IsMonotonic: true,
					DataPoints: []metricdata.DataPoint[int64]{{
						Attributes: attribute.NewSet(attribute.String("error.type", "timeout"), attribute.String("error-type", "x"), attribute.String("otel_scope_name", "hidden")),
						Value:      7,
						Exemplars: []metricdata.Exemplar[int64]{
							{Value: 1, Time: at.Add(-time.Second), TraceID: trace, SpanID: span},
							{Value: 1, Time: at, TraceID: trace, SpanID: span},
							{Value: 1, Time: at.Add(time.Second)}, // no trace: skipped
						},
					}},
				}},
				{Name: "queue.depth", Data: metricdata.Gauge[float64]{DataPoints: []metricdata.DataPoint[float64]{
					{Attributes: attribute.NewSet(attribute.Int("2xx", 1)), Value: math.Inf(1)},
					{Value: math.NaN()},
					{Attributes: attribute.NewSet(attribute.Bool("ok", false)), Value: math.Inf(-1)},
				}}},
				{Name: "proxy.latency", Unit: "ms", Description: `Latency, "quoted" \ escaped.`, Data: metricdata.Histogram[float64]{
					Temporality: metricdata.CumulativeTemporality,
					DataPoints: []metricdata.HistogramDataPoint[float64]{{
						Bounds: []float64{1, 2.5}, BucketCounts: []uint64{1, 0, 2}, Count: 3, Sum: 12.5,
						Exemplars: []metricdata.Exemplar[float64]{
							{Value: 0.5, Time: at, TraceID: trace, SpanID: span},
							{Value: 6, Time: at, TraceID: trace},
						},
					}},
				}},
				{Name: "rpc.duration", Unit: "s", Data: metricdata.Summary{DataPoints: []metricdata.SummaryDataPoint{{
					Count: 4, Sum: 2,
					QuantileValues: []metricdata.QuantileValue{{Quantile: 0.5, Value: 0.25}, {Quantile: 1, Value: 1}},
				}}}},
				{Name: "9lives_total", Unit: "1", Data: metricdata.Sum[float64]{
					Temporality: metricdata.CumulativeTemporality, IsMonotonic: true,
					DataPoints: []metricdata.DataPoint[float64]{{Value: 1.5}},
				}},
				{Name: "net.rate", Unit: "By/s", Data: metricdata.Gauge[int64]{DataPoints: []metricdata.DataPoint[int64]{{Value: 3}}}},
				// Left out: delta temporality and exponential histograms.
				{Name: "delta.sum", Data: metricdata.Sum[int64]{Temporality: metricdata.DeltaTemporality, IsMonotonic: true,
					DataPoints: []metricdata.DataPoint[int64]{{Value: 1}}}},
				{Name: "delta.histogram", Data: metricdata.Histogram[int64]{Temporality: metricdata.DeltaTemporality,
					DataPoints: []metricdata.HistogramDataPoint[int64]{{Count: 1}}}},
				{Name: "exp.histogram", Data: metricdata.ExponentialHistogram[float64]{Temporality: metricdata.CumulativeTemporality}},
				// Conflicts with the counter proxy_upstream_errors_total: dropped.
				{Name: "proxy.upstream.errors.total", Data: metricdata.Gauge[int64]{DataPoints: []metricdata.DataPoint[int64]{{Value: 1}}}},
			},
		}},
	}
	var handled []error
	defer otel.SetErrorHandler(otel.GetErrorHandler())
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) { handled = append(handled, err) }))
	p := NewPrometheus()
	golden(t, "data.txt", p.render(nil, &rm, false))
	golden(t, "data-openmetrics.txt", p.render(nil, &rm, true))
	if len(handled) != 1 || !strings.Contains(handled[0].Error(), "proxy_upstream_errors_total") {
		t.Fatalf("handled = %v", handled)
	}
}

func TestPrometheusNegotiation(t *testing.T) {
	for accept, om := range map[string]bool{
		"":                             false,
		"application/openmetrics-text": true,
		"text/plain;version=0.0.4":     false,
		"application/openmetrics-text;version=1.0.0;q=0.5,application/openmetrics-text;version=0.0.1;q=0.4,text/plain;version=0.0.4;q=0.3,*/*;q=0.2":        true,
		"application/vnd.google.protobuf;proto=io.prometheus.client.MetricFamily;encoding=delimited;q=0.7,application/openmetrics-text;version=1.0.0;q=0.6": true,
		"application/openmetrics-text;version=2.0.0":          false,
		"application/openmetrics-text;q=0.3,text/plain;q=0.5": false,
		"application/openmetrics-text;q=0.5,text/plain;q=0.5": false,
		"application/openmetrics-text;q=bad,text/plain;q=0.5": true,
		"application/openmetrics-text;q=0":                    false,
		"*/*":                                                 false,
	} {
		if got := prefersOpenMetrics(accept); got != om {
			t.Errorf("prefersOpenMetrics(%q) = %v", accept, got)
		}
	}
	for header, want := range map[string]bool{
		"": false, "gzip": true, "deflate, gzip;q=0.5": true, "GZIP": true, "gzip;q=0": false, "br": false,
	} {
		if got := acceptsGzip(header); got != want {
			t.Errorf("acceptsGzip(%q) = %v", header, got)
		}
	}
}

func TestPrometheusGzip(t *testing.T) {
	prom, mp := newPrometheusProvider(t)
	recordSample(t, mp)
	_, plain := scrape(t, prom, "")
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	prom.ServeHTTP(rec, req)
	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("Content-Encoding = %q", rec.Header().Get("Content-Encoding"))
	}
	zr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, plain) {
		t.Fatalf("gzip body differs:\n%s", got)
	}
}

func TestPrometheusUnavailable(t *testing.T) {
	prom := NewPrometheus()
	if res, _ := scrape(t, prom, ""); res.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("unregistered: %s", res.Status)
	}
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(prom))
	_ = mp.Shutdown(context.Background())
	if res, _ := scrape(t, prom, ""); res.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("shut down: %s", res.Status)
	}
}

// A failing callback is reported, and the other metrics are served.
func TestPrometheusPartialCollect(t *testing.T) {
	defer otel.SetErrorHandler(otel.GetErrorHandler())
	var handled []error
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) { handled = append(handled, err) }))
	prom, mp := newPrometheusProvider(t)
	meter := mp.Meter("test")
	counter, _ := meter.Int64Counter("served")
	counter.Add(t.Context(), 1)
	_, _ = meter.Int64ObservableGauge("broken", metric.WithInt64Callback(func(context.Context, metric.Int64Observer) error {
		return errors.New("callback failed")
	}))
	res, body := scrape(t, prom, "")
	if res.StatusCode != http.StatusOK || !strings.Contains(string(body), "served_total{otel_scope_name=\"test\"} 1") {
		t.Fatalf("%s:\n%s", res.Status, body)
	}
	if len(handled) == 0 {
		t.Fatal("collect error not reported")
	}
}

func TestPromMetricName(t *testing.T) {
	for _, tc := range []struct {
		name, unit string
		typ        promType
		want       string
	}{
		{"http.server.request.duration", "s", promHistogram, "http_server_request_duration_seconds"},
		{"http.server.active_requests", "{request}", promGauge, "http_server_active_requests"},
		{"requests", "{request}", promCounter, "requests_total"},
		{"requests_total", "", promCounter, "requests_total"},
		{"latency_seconds", "s", promHistogram, "latency_seconds"},
		{"io_total", "By", promCounter, "io_bytes_total"},
		{"cpu.utilization", "1", promGauge, "cpu_utilization_ratio"},
		{"hits", "1", promCounter, "hits_total"},
		{"throughput", "By/s", promGauge, "throughput_bytes_per_second"},
		{"events", "{event}/min", promGauge, "events_per_min"},
		{"distance", "km", promGauge, "distance_km"},
		{"temp", "Cel", promGauge, "temp_celsius"},
		{"a..b--c", "", promGauge, "a_b_c"},
		{"ns:metric", "", promGauge, "ns:metric"},
		{"1st", "", promGauge, "_1st"},
		{"", "", promGauge, "_"},
		{"x", "foo bar", promGauge, "x_foo_bar"},
		{"seconds", "s", promGauge, "seconds"},
	} {
		if got := promMetricName(tc.name, tc.unit, tc.typ); got != tc.want {
			t.Errorf("promMetricName(%q, %q, %v) = %q, want %q", tc.name, tc.unit, tc.typ, got, tc.want)
		}
	}
	for key, want := range map[string]string{
		"http.route": "http_route", "valid_name": "valid_name", "2xx": "key_2xx", "a:b": "a_b", "__x": "_x", "ünï": "_n_",
	} {
		if got := promLabelName(key); got != want {
			t.Errorf("promLabelName(%q) = %q, want %q", key, got, want)
		}
	}
	if promType(0).String() != "untyped" {
		t.Fatal("promSkip name")
	}
}

func TestPromLabelValue(t *testing.T) {
	for _, tc := range []struct {
		v    attribute.Value
		want string
	}{
		{attribute.StringValue("a"), "a"},
		{attribute.Int64Value(-3), "-3"},
		{attribute.Float64Value(math.Inf(-1)), "-Inf"},
		{attribute.Float64Value(1e21), "1e+21"},
		{attribute.BoolValue(true), "true"},
		{attribute.BoolSliceValue([]bool{true, false}), "[true,false]"},
		{attribute.Int64SliceValue([]int64{1, 2}), "[1,2]"},
		{attribute.Float64SliceValue([]float64{1.5, math.Inf(1)}), `[1.5,"Infinity"]`},
		{attribute.StringSliceValue([]string{"a<b"}), `["a<b"]`},
	} {
		if got := formatValue(tc.v); got != tc.want {
			t.Errorf("formatValue(%v) = %q, want %q", tc.v, got, tc.want)
		}
		want := `k="` + strings.ReplaceAll(tc.want, `"`, `\"`) + `",`
		if got := string(appendValueLabel(nil, "k", tc.v)); got != want {
			t.Errorf("appendValueLabel(%v) = %s, want %s", tc.v, got, want)
		}
	}
}

func TestSetupPrometheus(t *testing.T) {
	ins, err := Setup(t.Context(), Config{Prometheus: true}, WithService("orders", "v1"),
		WithErrorLogger(nil))
	if err != nil {
		t.Fatal(err)
	}
	defer ins.Shutdown(context.Background())
	counter, _ := ins.MeterProvider().Meter("test").Int64Counter("orders.placed")
	counter.Add(t.Context(), 2)
	res, body := scrape(t, ins.PrometheusHandler(), "")
	if res.StatusCode != http.StatusOK {
		t.Fatal(res.Status)
	}
	for _, want := range []string{`service_name="orders"`, `orders_placed_total{otel_scope_name="test"} 2`} {
		if !strings.Contains(string(body), want) {
			t.Errorf("missing %s in:\n%s", want, body)
		}
	}
	if New().PrometheusHandler() != nil {
		t.Fatal("PrometheusHandler of New is not nil")
	}
	if ins, _ := Setup(t.Context(), Config{}); ins.PrometheusHandler() != nil {
		t.Fatal("PrometheusHandler without Prometheus is not nil")
	}
}

func BenchmarkPrometheusScrape(b *testing.B) {
	prom := NewPrometheus()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(prom), sdkmetric.WithResource(testResource))
	defer mp.Shutdown(context.Background())
	pm := New(WithMeterProvider(mp)).ProxyMetrics()
	ctx := context.Background()
	// 50 routes with 3 status codes and 20 endpoints: about 500 series.
	for i := range 50 {
		route := pm.Route("/v1/resource" + string(rune('a'+i%26)) + "/{id}" + strings.Repeat("x", i/26))
		for _, status := range []int{200, 404, 503} {
			route.Start(ctx, http.MethodGet).End(ctx, status, ProxyOK)
		}
	}
	cluster := pm.Cluster("orders")
	for i := range 20 {
		cluster.Endpoint("10.0.0."+string(rune('0'+i%10)), 8080+i).Start(ctx, http.MethodPost).End(ctx, 200, ProxyOK)
	}
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	for _, bc := range []struct{ name, accept, encoding string }{
		{"text", "", ""},
		{"openmetrics", "application/openmetrics-text", ""},
		{"text/gzip", "", "gzip"},
	} {
		b.Run(bc.name, func(b *testing.B) {
			req.Header.Set("Accept", bc.accept)
			req.Header.Set("Accept-Encoding", bc.encoding)
			w := &discardWriter{header: http.Header{}}
			b.ReportAllocs()
			for b.Loop() {
				prom.ServeHTTP(w, req)
			}
		})
	}
}

// discardWriter is a ResponseWriter that discards the body.
type discardWriter struct{ header http.Header }

func (w *discardWriter) Header() http.Header         { clear(w.header); return w.header }
func (w *discardWriter) Write(b []byte) (int, error) { return len(b), nil }
func (w *discardWriter) WriteHeader(int)             {}

type lockCheckingWriter struct {
	*httptest.ResponseRecorder
	p *Prometheus
	t *testing.T
}

func (w lockCheckingWriter) Write(b []byte) (int, error) {
	if !w.p.mu.TryLock() {
		w.t.Error("scrape lock held during response write")
	} else {
		w.p.mu.Unlock()
	}
	return w.ResponseRecorder.Write(b)
}

func TestScrapeWriteUnlocked(t *testing.T) {
	p := NewPrometheus()
	serve := func() {
		p.ServeHTTP(lockCheckingWriter{httptest.NewRecorder(), p, t}, httptest.NewRequest("GET", "/", nil))
	}
	serve()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(p))
	defer mp.Shutdown(t.Context())
	serve()
}

// Attributes that would give a sample a reserved or empty label name are
// dropped: Prometheus rejects a whole scrape with one such label.
func TestPrometheusReservedLabels(t *testing.T) {
	attrs := attribute.NewSet(attribute.String("le", "x"), attribute.String("quantile", "y"), attribute.String("", "z"), attribute.String("route", "/"))
	rm := metricdata.ResourceMetrics{
		Resource: resource.NewSchemaless(attribute.String("", "empty")),
		ScopeMetrics: []metricdata.ScopeMetrics{{Metrics: []metricdata.Metrics{
			{Name: "latency", Unit: "s", Data: metricdata.Histogram[float64]{
				Temporality: metricdata.CumulativeTemporality,
				DataPoints:  []metricdata.HistogramDataPoint[float64]{{Attributes: attrs, Bounds: []float64{1}, BucketCounts: []uint64{1, 0}, Count: 1, Sum: 0.5}},
			}},
			{Name: "rpc.duration", Unit: "s", Data: metricdata.Summary{DataPoints: []metricdata.SummaryDataPoint{{
				Attributes: attrs, Count: 1, Sum: 1, QuantileValues: []metricdata.QuantileValue{{Quantile: 0.5, Value: 1}},
			}}}},
		}}},
	}
	out := string(NewPrometheus().render(nil, &rm, false))
	for _, want := range []string{
		`latency_seconds_bucket{quantile="y",route="/",otel_scope_name="",le="1"} 1`,
		`latency_seconds_sum{quantile="y",route="/",otel_scope_name=""} 0.5`,
		`rpc_duration_seconds{le="x",route="/",otel_scope_name="",quantile="0.5"} 1`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s in\n%s", want, out)
		}
	}
	if strings.Contains(out, `{="`) || strings.Contains(out, `,="`) {
		t.Errorf("reserved or empty label in\n%s", out)
	}
}
