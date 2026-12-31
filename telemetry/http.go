package telemetry

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

// HTTP wraps a server handler with a span and HTTP server metrics per
// request, continuing a trace sent by the client. The span is named after
// the request method and, once known, its route, such as "GET /users/{id}".
//
// With [http.ServeMux], the route comes from the matched pattern, provided
// the handlers between HTTP and the mux pass the request on without copying
// it. Install access loggers inside HTTP so their records include the
// server span.
//
// The span carries server.address and server.port, which come from the Host
// header. The metrics do not: a client chooses the header, so each value it
// made up would add a time series. The span's url.query has the names of the
// query's parameters, but not their values, which may be credentials.
func (ins *Instruments) HTTP(next http.Handler) http.Handler {
	opts := append(ins.httpOptions(), otelhttp.WithSpanNameFormatter(spanName),
		otelhttp.WithMeterProvider(serverMeterProvider{ins.meterProvider()}))
	instrumented := otelhttp.NewHandler(restoreQuery(next), "http.server", opts...)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), routeKey{}, new(atomic.Pointer[string]))
		if r.URL == nil || r.URL.RawQuery == "" {
			instrumented.ServeHTTP(w, r.WithContext(context.WithValue(ctx, receivedURLKey{}, (*url.URL)(nil))))
			return
		}
		shown := r.WithContext(context.WithValue(ctx, receivedURLKey{}, r.URL))
		u := *r.URL
		u.RawQuery = redactQuery(u.RawQuery)
		shown.URL = &u
		instrumented.ServeHTTP(w, shown)
	})
}

// receivedURLKey is the context key of the URL that HTTP hides the query of
// from the instrumentation, a *url.URL, or nil without a query.
type receivedURLKey struct{}

// restoreQuery puts the real URL back before the request reaches next. The
// request is the instrumentation's copy, which has to stay the same one, as
// ServeMux sets its Pattern.
func restoreQuery(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, _ := r.Context().Value(receivedURLKey{}).(*url.URL); u != nil {
			r.URL = u
		}
		next.ServeHTTP(w, r)
	})
}

// spanMethod returns the method for a span name: a known method, or "HTTP"
// for any other, which a client could otherwise choose without bound.
func spanMethod(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodConnect, http.MethodOptions, http.MethodTrace:
		return method
	}
	return "HTTP"
}

// routeKey is the context key of the route that SetHTTPRoute records for
// the request, an *atomic.Pointer[string].
type routeKey struct{}

// spanName names a server span "METHOD route" following the HTTP semantic
// conventions: the route recorded by SetHTTPRoute, else the path of the
// matched ServeMux pattern, else the method alone.
func spanName(_ string, r *http.Request) string {
	method := spanMethod(r.Method)
	route := ""
	if p, ok := r.Context().Value(routeKey{}).(*atomic.Pointer[string]); ok {
		if set := p.Load(); set != nil {
			route = *set
		}
	}
	if route == "" {
		// A pattern is "[METHOD ][HOST]/[PATH]"; the route is its path.
		if i := strings.IndexByte(r.Pattern, '/'); i >= 0 {
			route = r.Pattern[i:]
		}
	}
	if route == "" {
		return method
	}
	return method + " " + route
}

// serverMeterProvider is a MeterProvider whose histograms leave out the
// attributes that otelhttp takes from the Host header.
type serverMeterProvider struct{ metric.MeterProvider }

func (p serverMeterProvider) Meter(name string, opts ...metric.MeterOption) metric.Meter {
	return serverMeter{p.MeterProvider.Meter(name, opts...)}
}

type serverMeter struct{ metric.Meter }

func (m serverMeter) Float64Histogram(name string, opts ...metric.Float64HistogramOption) (metric.Float64Histogram, error) {
	h, err := m.Meter.Float64Histogram(name, opts...)
	return serverFloat64Histogram{h}, err
}

func (m serverMeter) Int64Histogram(name string, opts ...metric.Int64HistogramOption) (metric.Int64Histogram, error) {
	h, err := m.Meter.Int64Histogram(name, opts...)
	return serverInt64Histogram{h}, err
}

type serverFloat64Histogram struct{ metric.Float64Histogram }

func (h serverFloat64Histogram) Record(ctx context.Context, v float64, opts ...metric.RecordOption) {
	h.Float64Histogram.Record(ctx, v, withoutHost(opts))
}

type serverInt64Histogram struct{ metric.Int64Histogram }

func (h serverInt64Histogram) Record(ctx context.Context, v int64, opts ...metric.RecordOption) {
	h.Int64Histogram.Record(ctx, v, withoutHost(opts))
}

// withoutHost returns the attributes of opts except server.address and
// server.port.
func withoutHost(opts []metric.RecordOption) metric.MeasurementOption {
	attrs := metric.NewRecordConfig(opts).Attributes()
	kept, _ := attrs.Filter(func(kv attribute.KeyValue) bool {
		return kv.Key != "server.address" && kv.Key != "server.port"
	})
	return metric.WithAttributeSet(kept)
}

// An HTTPTransportOption configures [Instruments.HTTPTransport].
type HTTPTransportOption func(*transport)

// WithRedactedPath also hides the path of each request in url.full, as in
// "https://hooks.example.com/REDACTED". Use it for a client whose URLs carry
// a credential in the path, such as the webhooks of Slack, Feishu and
// Discord.
func WithRedactedPath() HTTPTransportOption {
	return func(t *transport) { t.redactPath = true }
}

// HTTPTransport wraps an HTTP client transport with a client span and
// metrics per request, and propagates the trace context to the server.
// A nil base uses [http.DefaultTransport].
//
// The span's url.full attribute never carries the user information, the
// values of the query or the fragment, which may be credentials: a query is
// recorded as "?key=REDACTED&page=REDACTED". The path is recorded unless
// [WithRedactedPath] is given. The request itself is sent unchanged.
//
// The returned transport forwards CloseIdleConnections to base when base
// supports it, and its Unwrap method returns base.
func (ins *Instruments) HTTPTransport(base http.RoundTripper, opts ...HTTPTransportOption) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	t := &transport{
		instrumented: otelhttp.NewTransport(restoreURL{base}, ins.httpOptions()...),
		base:         base,
	}
	for _, opt := range opts {
		opt(t)
	}
	return t
}

// transport is the RoundTripper returned by HTTPTransport.
type transport struct {
	instrumented http.RoundTripper
	base         http.RoundTripper
	redactPath   bool
}

// RoundTrip shows the instrumentation, which records the URL as it is, a
// request with a redacted one. restoreURL puts the real URL back before the
// request reaches the base transport.
func (t *transport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL == nil {
		return t.instrumented.RoundTrip(r)
	}
	shown := r.WithContext(context.WithValue(r.Context(), urlKey{}, r.URL))
	shown.URL = redactURL(r.URL, t.redactPath)
	return t.instrumented.RoundTrip(shown)
}

// urlKey is the context key of the URL to send a request to, a *url.URL.
type urlKey struct{}

// restoreURL is the base transport as the instrumentation sees it.
type restoreURL struct{ base http.RoundTripper }

func (t restoreURL) RoundTrip(r *http.Request) (*http.Response, error) {
	if u, ok := r.Context().Value(urlKey{}).(*url.URL); ok {
		r = r.WithContext(r.Context()) // a copy: a RoundTripper must not change its request
		r.URL = u
	}
	return t.base.RoundTrip(r)
}

// redacted stands for a value left out of a URL, as the semantic conventions
// for url.full spell it.
const redacted = "REDACTED"

// redactURL returns u with the parts that may hold a credential hidden. The
// scheme and host, which the metrics are recorded with, are kept.
func redactURL(u *url.URL, path bool) *url.URL {
	shown := &url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path, RawPath: u.RawPath, RawQuery: redactQuery(u.RawQuery)}
	// Opaque replaces the host and path and may hold a query as well.
	if u.Opaque != "" || path && u.Path != "" && u.Path != "/" {
		shown.Path, shown.RawPath = "/"+redacted, ""
	}
	return shown
}

// redactQuery hides the values of a raw query and keeps the names. A
// parameter without a value is hidden as a whole, since it may be a token.
func redactQuery(query string) string {
	if query == "" {
		return ""
	}
	params := strings.Split(query, "&")
	for i, param := range params {
		name, _, ok := strings.Cut(param, "=")
		switch {
		case ok:
			params[i] = name + "=" + redacted
		case param != "":
			params[i] = redacted
		}
	}
	return strings.Join(params, "&")
}

// CloseIdleConnections closes the idle connections of the base transport,
// so that http.Client.CloseIdleConnections reaches it.
func (t *transport) CloseIdleConnections() {
	if closer, ok := t.base.(interface{ CloseIdleConnections() }); ok {
		closer.CloseIdleConnections()
	}
}

// Unwrap returns the base transport.
func (t *transport) Unwrap() http.RoundTripper { return t.base }

func (ins *Instruments) httpOptions() []otelhttp.Option {
	return []otelhttp.Option{
		otelhttp.WithTracerProvider(ins.tracerProvider()),
		otelhttp.WithMeterProvider(ins.meterProvider()),
		otelhttp.WithPropagators(ins.textMapPropagator()),
	}
}

// SetHTTPRoute records the route template that matched r, such as
// "/users/{id}". Call it in the matched handler, before it returns, when the
// route comes from a router other than [http.ServeMux], including a router
// mounted under a ServeMux prefix pattern such as "/api/". It names the
// server span "METHOD route", and adds http.route to the span and the
// request's metrics.
//
// The span keeps this name after the handler returns, even when routers
// copy the request on the way. SetHTTPRoute also replaces r.Pattern, so the
// request's metrics use route instead of the ServeMux prefix when r is the
// request that ServeMux received. A plain ServeMux route needs no call.
func SetHTTPRoute(r *http.Request, route string) {
	if route == "" {
		return
	}
	r.Pattern = route
	if p, ok := r.Context().Value(routeKey{}).(*atomic.Pointer[string]); ok {
		p.Store(&route)
	}
	attr := attribute.String("http.route", route)
	if labeler, ok := otelhttp.LabelerFromContext(r.Context()); ok {
		labeler.Add(attr)
	}
	span := trace.SpanFromContext(r.Context())
	span.SetName(spanMethod(r.Method) + " " + route)
	span.SetAttributes(attr)
}
