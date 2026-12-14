package telemetry

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

// proxySeries returns the series of a metric as "attrs=value" lines,
// where value is the sum or the histogram count.
func proxySeries(t *testing.T, reader *sdkmetric.ManualReader, name string) map[string]float64 {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	out := map[string]float64{}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != name {
				continue
			}
			switch d := m.Data.(type) {
			case metricdata.Sum[int64]:
				for _, dp := range d.DataPoints {
					out[attrString(dp.Attributes)] = float64(dp.Value)
				}
			case metricdata.Histogram[float64]:
				for _, dp := range d.DataPoints {
					out[attrString(dp.Attributes)] = float64(dp.Count)
				}
			}
		}
	}
	return out
}

func attrString(set attribute.Set) string {
	var parts []string
	for _, kv := range set.ToSlice() {
		parts = append(parts, string(kv.Key)+"="+kv.Value.Emit())
	}
	return strings.Join(parts, ",")
}

func newProxyMetrics(t *testing.T) (*ProxyMetrics, *sdkmetric.ManualReader) {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	t.Cleanup(func() { _ = mp.Shutdown(context.Background()) })
	return New(WithMeterProvider(mp)).ProxyMetrics(), reader
}

func TestProxyRoute(t *testing.T) {
	pm, reader := newProxyMetrics(t)
	ctx := t.Context()
	route := pm.Route("/v1/orders/{id}")
	inflight := route.Start(ctx, http.MethodGet)
	route.Start(ctx, http.MethodGet).End(ctx, 200, ProxyOK)
	route.Start(ctx, http.MethodGet).End(ctx, 200, ProxyOK)
	route.Start(ctx, "PURGE").End(ctx, 404, ProxyOK)
	route.Start(ctx, http.MethodPost).End(ctx, 503, ProxyOK)
	route.Start(ctx, http.MethodPost).End(ctx, 504, ProxyTimeout)
	route.Start(ctx, http.MethodPost).End(ctx, 0, ProxyCanceled)
	route.Start(ctx, http.MethodPost).End(ctx, 1000, ProxyOK) // invalid status: no response
	ProxyRequest{}.End(ctx, 200, ProxyOK)                     // records nothing

	want := map[string]float64{
		"http.request.method=GET,http.response.status_code=200,http.route=/v1/orders/{id}":                     2,
		"http.request.method=_OTHER,http.response.status_code=404,http.route=/v1/orders/{id}":                  1,
		"error.type=503,http.request.method=POST,http.response.status_code=503,http.route=/v1/orders/{id}":     1,
		"error.type=timeout,http.request.method=POST,http.response.status_code=504,http.route=/v1/orders/{id}": 1,
		"error.type=canceled,http.request.method=POST,http.route=/v1/orders/{id}":                              1,
		"http.request.method=POST,http.route=/v1/orders/{id}":                                                  1,
	}
	assertSeries(t, proxySeries(t, reader, "http.server.request.duration"), want)
	assertSeries(t, proxySeries(t, reader, "http.server.active_requests"), map[string]float64{
		"http.request.method=GET,http.route=/v1/orders/{id}":    1,
		"http.request.method=POST,http.route=/v1/orders/{id}":   0,
		"http.request.method=_OTHER,http.route=/v1/orders/{id}": 0,
	})
	inflight.End(ctx, 200, ProxyOK)
}

func TestProxyUpstream(t *testing.T) {
	pm, reader := newProxyMetrics(t)
	ctx := t.Context()
	cluster := pm.Cluster("orders")
	endpoint := cluster.Endpoint("10.0.3.7", 8080)
	endpoint.Start(ctx, http.MethodPost).End(ctx, 200, ProxyOK)
	endpoint.Start(ctx, http.MethodPost).End(ctx, 404, ProxyOK)
	endpoint.Start(ctx, http.MethodPost).End(ctx, 0, ProxyConnect)
	cluster.Retry(ctx, ProxyConnect)
	endpoint.Start(ctx, http.MethodPost).End(ctx, 503, ProxyOK)
	cluster.Retry(ctx, ProxyOK)
	cluster.Endpoint("", 0).Start(ctx, http.MethodGet).End(ctx, 0, ProxyReset)
	cluster.Error(ctx, ProxyNoUpstream)
	cluster.Error(ctx, ProxyOK) // counts nothing
	cluster.Error(ctx, ProxyErrorType(200))
	ProxyAttempt{}.End(ctx, 200, ProxyOK)

	ep := "proxy.upstream.cluster=orders,server.address=10.0.3.7,server.port=8080"
	assertSeries(t, proxySeries(t, reader, "http.client.request.duration"), map[string]float64{
		"http.request.method=POST,http.response.status_code=200," + ep:                1,
		"error.type=404,http.request.method=POST,http.response.status_code=404," + ep: 1,
		"error.type=connect,http.request.method=POST," + ep:                           1,
		"error.type=503,http.request.method=POST,http.response.status_code=503," + ep: 1,
		"error.type=reset,http.request.method=GET,proxy.upstream.cluster=orders":      1,
	})
	assertSeries(t, proxySeries(t, reader, "http.client.active_requests"), map[string]float64{
		ep:                              0,
		"proxy.upstream.cluster=orders": 0,
	})
	assertSeries(t, proxySeries(t, reader, "proxy.upstream.errors"), map[string]float64{
		"error.type=connect,proxy.upstream.cluster=orders":             1,
		"error.type=reset,proxy.upstream.cluster=orders":               1,
		"error.type=no_healthy_upstream,proxy.upstream.cluster=orders": 1,
		"error.type=_OTHER,proxy.upstream.cluster=orders":              1,
	})
	assertSeries(t, proxySeries(t, reader, "proxy.upstream.retries"), map[string]float64{
		"error.type=connect,proxy.upstream.cluster=orders": 1,
		"proxy.upstream.cluster=orders":                    1,
	})
}

func TestProxyRPC(t *testing.T) {
	pm, reader := newProxyMetrics(t)
	ctx := t.Context()
	route := pm.Route("orders.v1.Orders/Get")
	route.Start(ctx, http.MethodPost).EndRPC(ctx, 0, ProxyOK)
	route.Start(ctx, http.MethodPost).EndRPC(ctx, 5, ProxyOK)  // NOT_FOUND: no server fault
	route.Start(ctx, http.MethodPost).EndRPC(ctx, 14, ProxyOK) // UNAVAILABLE
	route.Start(ctx, http.MethodPost).EndRPC(ctx, -1, ProxyCanceled)
	route.Start(ctx, http.MethodPost).EndRPC(ctx, 99, ProxyOK) // no status
	ProxyRequest{}.EndRPC(ctx, 0, ProxyOK)
	cluster := pm.Cluster("orders")
	endpoint := cluster.Endpoint("10.0.3.7", 9090)
	endpoint.Start(ctx, http.MethodPost).EndRPC(ctx, 0, ProxyOK)
	endpoint.Start(ctx, http.MethodPost).EndRPC(ctx, 5, ProxyOK)
	endpoint.Start(ctx, http.MethodPost).EndRPC(ctx, 4, ProxyTimeout)
	ProxyAttempt{}.EndRPC(ctx, 0, ProxyOK)

	m := "rpc.method=orders.v1.Orders/Get"
	assertSeries(t, proxySeries(t, reader, "rpc.server.call.duration"), map[string]float64{
		m + ",rpc.response.status_code=OK,rpc.system.name=grpc":                                      1,
		m + ",rpc.response.status_code=NOT_FOUND,rpc.system.name=grpc":                               1,
		"error.type=UNAVAILABLE," + m + ",rpc.response.status_code=UNAVAILABLE,rpc.system.name=grpc": 1,
		"error.type=canceled," + m + ",rpc.system.name=grpc":                                         1,
		m + ",rpc.system.name=grpc":                                                                  1,
	})
	ep := "proxy.upstream.cluster=orders,rpc.response.status_code=%s,rpc.system.name=grpc,server.address=10.0.3.7,server.port=9090"
	assertSeries(t, proxySeries(t, reader, "rpc.client.call.duration"), map[string]float64{
		fmt.Sprintf(ep, "OK"): 1,
		"error.type=NOT_FOUND," + fmt.Sprintf(ep, "NOT_FOUND"):       1,
		"error.type=timeout," + fmt.Sprintf(ep, "DEADLINE_EXCEEDED"): 1,
	})
	assertSeries(t, proxySeries(t, reader, "proxy.upstream.errors"), map[string]float64{
		"error.type=timeout,proxy.upstream.cluster=orders": 1,
	})
	if len(proxySeries(t, reader, "http.server.request.duration")) != 0 {
		t.Fatal("RPCs recorded as HTTP requests")
	}
}

func assertSeries(t *testing.T, got, want map[string]float64) {
	t.Helper()
	for k, v := range want {
		if got[k] != v {
			t.Errorf("series %s = %v, want %v", k, got[k], v)
		}
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			t.Errorf("unexpected series %s = %v", k, got[k])
		}
	}
}

func TestProxyErrorType(t *testing.T) {
	for typ, want := range map[ProxyErrorType]string{
		ProxyOK: "", ProxyTimeout: "timeout", ProxyNoUpstream: "no_healthy_upstream", ProxyOther: "_OTHER", 99: "_OTHER",
	} {
		if got := typ.String(); got != want {
			t.Errorf("%d.String() = %q, want %q", typ, got, want)
		}
	}
	for _, m := range proxyMethods[:9] {
		if proxyMethods[methodIndex(m)] != m {
			t.Errorf("method %s", m)
		}
	}
}

// Concurrent first uses of a key store one attribute set.
func TestProxyConcurrentCache(t *testing.T) {
	pm, reader := newProxyMetrics(t)
	route := pm.Route("/r")
	endpoint := pm.Cluster("c").Endpoint("h", 1)
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			ctx := context.Background()
			route.Start(ctx, http.MethodGet).End(ctx, 200+i%4, ProxyOK)
			endpoint.Start(ctx, http.MethodGet).End(ctx, 200+i%4, ProxyOK)
		})
	}
	wg.Wait()
	var total float64
	for _, v := range proxySeries(t, reader, "http.server.request.duration") {
		total += v
	}
	if total != 16 {
		t.Fatalf("recorded %v requests", total)
	}
}

// failingMeter fails to create instruments.
type failingMeter struct{ noop.Meter }

func (failingMeter) Int64Counter(string, ...metric.Int64CounterOption) (metric.Int64Counter, error) {
	return noop.Int64Counter{}, errors.New("no counters")
}

type failingProvider struct{ noop.MeterProvider }

func (failingProvider) Meter(string, ...metric.MeterOption) metric.Meter { return failingMeter{} }

func TestProxyMetricsReportsErrors(t *testing.T) {
	defer otel.SetErrorHandler(otel.GetErrorHandler())
	var handled error
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) { handled = err }))
	pm := New(WithMeterProvider(failingProvider{})).ProxyMetrics()
	pm.Cluster("c").Error(t.Context(), ProxyTimeout)
	if handled == nil || !strings.Contains(handled.Error(), "no counters") {
		t.Fatalf("handled = %v", handled)
	}
}

func BenchmarkProxyMetrics(b *testing.B) {
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	defer mp.Shutdown(context.Background())
	pm := New(WithMeterProvider(mp)).ProxyMetrics()
	route := pm.Route("/v1/orders/{id}")
	cluster := pm.Cluster("orders")
	endpoint := cluster.Endpoint("10.0.3.7", 8080)
	ctx := context.Background()
	b.Run("route", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			route.Start(ctx, http.MethodGet).End(ctx, 200, ProxyOK)
		}
	})
	b.Run("upstream", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			endpoint.Start(ctx, http.MethodGet).End(ctx, 200, ProxyOK)
		}
	})
	b.Run("request with retry", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			req := route.Start(ctx, http.MethodPost)
			endpoint.Start(ctx, http.MethodPost).End(ctx, 0, ProxyConnect)
			cluster.Retry(ctx, ProxyConnect)
			endpoint.Start(ctx, http.MethodPost).End(ctx, 200, ProxyOK)
			req.End(ctx, 200, ProxyOK)
		}
	})
	b.Run("rpc", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			req := route.Start(ctx, http.MethodPost)
			endpoint.Start(ctx, http.MethodPost).EndRPC(ctx, 0, ProxyOK)
			req.EndRPC(ctx, 0, ProxyOK)
		}
	})
	b.Run("route/parallel", func(b *testing.B) {
		b.ReportAllocs()
		b.RunParallel(func(pb *testing.PB) {
			for pb.Next() {
				route.Start(ctx, http.MethodGet).End(ctx, 200, ProxyOK)
			}
		})
	})
	// For comparison: the same recording with attributes built per request.
	b.Run("route/uncached", func(b *testing.B) {
		meter := mp.Meter("bench")
		active, _ := meter.Int64UpDownCounter("a")
		hist, _ := meter.Float64Histogram("d")
		b.ReportAllocs()
		for b.Loop() {
			method, route := attribute.String("http.request.method", http.MethodGet), attribute.String("http.route", "/v1/orders/{id}")
			active.Add(ctx, 1, metric.WithAttributes(method, route))
			start := time.Now()
			active.Add(ctx, -1, metric.WithAttributes(method, route))
			hist.Record(ctx, time.Since(start).Seconds(), metric.WithAttributes(method, route,
				attribute.Int("http.response.status_code", 200)))
		}
	})
}
