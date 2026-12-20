package telemetry

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/attribute"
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
func (ins *Instruments) HTTP(next http.Handler) http.Handler {
	opts := append(ins.httpOptions(), otelhttp.WithSpanNameFormatter(spanName))
	instrumented := otelhttp.NewHandler(next, "http.server", opts...)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), routeKey{}, new(atomic.Pointer[string]))
		instrumented.ServeHTTP(w, r.WithContext(ctx))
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

// HTTPTransport wraps an HTTP client transport with a client span and
// metrics per request, and propagates the trace context to the server.
// A nil base uses [http.DefaultTransport].
//
// The returned transport forwards CloseIdleConnections to base when base
// supports it, and its Unwrap method returns base.
func (ins *Instruments) HTTPTransport(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return &transport{
		RoundTripper: otelhttp.NewTransport(base, ins.httpOptions()...),
		base:         base,
	}
}

// transport is the RoundTripper returned by HTTPTransport.
type transport struct {
	http.RoundTripper // the instrumented transport
	base              http.RoundTripper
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
