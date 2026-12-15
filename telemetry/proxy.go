package telemetry

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
)

// proxyScope is the instrumentation scope of [ProxyMetrics].
const proxyScope = "github.com/luminyra/obs/telemetry"

// Attribute keys that the proxy metrics add to the HTTP semantic
// conventions.
const (
	// ProxyClusterKey names the upstream cluster, the group of endpoints a
	// route forwards to.
	ProxyClusterKey = attribute.Key("proxy.upstream.cluster")
)

// durationBuckets are the bucket boundaries, in seconds, that the HTTP
// semantic conventions advise for request durations.
var durationBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.075, 0.1, 0.25, 0.5, 0.75, 1, 2.5, 5, 7.5, 10}

// ProxyErrorType classifies why a proxied request failed. It is the
// error.type attribute of the proxy metrics. The zero value, ProxyOK, means
// no transport failure; the response status still decides whether the
// request counts as an error.
type ProxyErrorType uint8

const (
	ProxyOK         ProxyErrorType = iota // no failure
	ProxyTimeout                          // "timeout": the upstream did not answer in time
	ProxyConnect                          // "connect": no connection, such as refused or unresolvable
	ProxyReset                            // "reset": the connection broke during the exchange
	ProxyTLS                              // "tls": the TLS handshake or certificate check failed
	ProxyProtocol                         // "protocol": the upstream sent an invalid response
	ProxyNoUpstream                       // "no_healthy_upstream": no endpoint to send to
	ProxyOverflow                         // "overflow": a circuit breaker or limit refused the request
	ProxyCanceled                         // "canceled": the downstream client went away
	ProxyOther                            // "_OTHER": any other failure
	proxyErrorTypes                       // the number of error types
)

var proxyErrorNames = [proxyErrorTypes]string{
	"", "timeout", "connect", "reset", "tls", "protocol", "no_healthy_upstream", "overflow", "canceled", "_OTHER",
}

// String returns the error.type value, such as "timeout", or "" for
// ProxyOK. Values out of range are "_OTHER".
func (t ProxyErrorType) String() string {
	if t >= proxyErrorTypes {
		return "_OTHER"
	}
	return proxyErrorNames[t]
}

func (t ProxyErrorType) index() uint32 {
	return uint32(min(t, ProxyOther))
}

// proxyMethods are the request methods the semantic conventions know;
// others are recorded as "_OTHER".
var proxyMethods = [...]string{
	http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
	http.MethodDelete, http.MethodConnect, http.MethodOptions, http.MethodTrace, "_OTHER",
}

func methodIndex(method string) uint8 {
	switch method {
	case http.MethodGet:
		return 0
	case http.MethodHead:
		return 1
	case http.MethodPost:
		return 2
	case http.MethodPut:
		return 3
	case http.MethodPatch:
		return 4
	case http.MethodDelete:
		return 5
	case http.MethodConnect:
		return 6
	case http.MethodOptions:
		return 7
	case http.MethodTrace:
		return 8
	}
	return 9
}

// ProxyMetrics records request rate, errors and duration for a reverse
// proxy or API gateway: per route on the downstream side and per upstream
// cluster and endpoint on the upstream side. It is safe for concurrent use.
//
// Create one per process with [Instruments.ProxyMetrics], and a handle per
// route, cluster and endpoint when the configuration is loaded. Handles
// cache their attribute sets, so recording a request does not allocate.
// The metrics, their units and attributes are:
//
//	http.server.request.duration  s          http.request.method, http.route, http.response.status_code, error.type
//	http.server.active_requests   {request}  http.request.method, http.route
//	http.client.request.duration  s          proxy.upstream.cluster, http.request.method, server.address, server.port, http.response.status_code, error.type
//	http.client.active_requests   {request}  proxy.upstream.cluster, server.address, server.port
//	rpc.server.call.duration      s          rpc.system.name, rpc.method, rpc.response.status_code, error.type
//	rpc.client.call.duration      s          proxy.upstream.cluster, rpc.system.name, server.address, server.port, rpc.response.status_code, error.type
//	proxy.upstream.errors         {error}    proxy.upstream.cluster, error.type
//	proxy.upstream.retries        {retry}    proxy.upstream.cluster, error.type
//
// A request ended with End records the HTTP duration histogram; one
// ended with EndRPC, such as a proxied gRPC call, records the RPC one
// instead, with rpc.system.name "grpc", the route as rpc.method and the
// gRPC status code name, such as "UNAVAILABLE". Active requests are
// counted with the HTTP metrics either way. The request count of a route
// or endpoint is the count of its duration histogram.
//
// error.type is the [ProxyErrorType] of a failure or, without one, the
// status that the semantic conventions count as an error: an HTTP status
// of 500 or more downstream and 400 or more upstream; the gRPC codes
// UNKNOWN, DEADLINE_EXCEEDED, UNIMPLEMENTED, INTERNAL, UNAVAILABLE and
// DATA_LOSS downstream and any code but OK upstream. An HTTP status of 0,
// meaning no response, is left out, and so is a gRPC code below 0, for a
// call that ended without a status.
//
// [Instruments.HTTP], [Instruments.HTTPTransport] and the gRPC stats
// handlers record the same duration histograms; don't use them on the
// same requests, or each request is counted twice.
type ProxyMetrics struct {
	serverDuration metric.Float64Histogram
	serverActive   metric.Int64UpDownCounter
	clientDuration metric.Float64Histogram
	rpcServer      metric.Float64Histogram
	rpcClient      metric.Float64Histogram
	clientActive   metric.Int64UpDownCounter
	errors         metric.Int64Counter
	retries        metric.Int64Counter
}

// ProxyMetrics creates the proxy instruments with the meter provider of
// ins. Errors creating them go to the OpenTelemetry error handler; the
// instruments then record nothing.
func (ins *Instruments) ProxyMetrics() *ProxyMetrics {
	meter := ins.meterProvider().Meter(proxyScope)
	buckets := metric.WithExplicitBucketBoundaries(durationBuckets...)
	var m ProxyMetrics
	var errs [8]error
	m.serverDuration, errs[0] = meter.Float64Histogram("http.server.request.duration", metric.WithUnit("s"),
		metric.WithDescription("Duration of HTTP server requests."), buckets)
	m.serverActive, errs[1] = meter.Int64UpDownCounter("http.server.active_requests", metric.WithUnit("{request}"),
		metric.WithDescription("Number of active HTTP server requests."))
	m.clientDuration, errs[2] = meter.Float64Histogram("http.client.request.duration", metric.WithUnit("s"),
		metric.WithDescription("Duration of HTTP client requests."), buckets)
	m.clientActive, errs[3] = meter.Int64UpDownCounter("http.client.active_requests", metric.WithUnit("{request}"),
		metric.WithDescription("Number of active HTTP client requests."))
	m.errors, errs[4] = meter.Int64Counter("proxy.upstream.errors", metric.WithUnit("{error}"),
		metric.WithDescription("Number of failed attempts to reach an upstream cluster, by error type."))
	m.retries, errs[5] = meter.Int64Counter("proxy.upstream.retries", metric.WithUnit("{retry}"),
		metric.WithDescription("Number of retried upstream requests, by the error type that caused the retry."))
	m.rpcServer, errs[6] = meter.Float64Histogram("rpc.server.call.duration", metric.WithUnit("s"),
		metric.WithDescription("Measures the duration of inbound remote procedure calls."), buckets)
	m.rpcClient, errs[7] = meter.Float64Histogram("rpc.client.call.duration", metric.WithUnit("s"),
		metric.WithDescription("Measures the duration of outbound remote procedure calls."), buckets)
	if m.serverDuration == nil {
		m.serverDuration = noop.Float64Histogram{}
	}
	if m.serverActive == nil {
		m.serverActive = noop.Int64UpDownCounter{}
	}
	if m.clientDuration == nil {
		m.clientDuration = noop.Float64Histogram{}
	}
	if m.clientActive == nil {
		m.clientActive = noop.Int64UpDownCounter{}
	}
	if m.errors == nil {
		m.errors = noop.Int64Counter{}
	}
	if m.retries == nil {
		m.retries = noop.Int64Counter{}
	}
	if m.rpcServer == nil {
		m.rpcServer = noop.Float64Histogram{}
	}
	if m.rpcClient == nil {
		m.rpcClient = noop.Float64Histogram{}
	}
	if err := errors.Join(errs[:]...); err != nil {
		otel.Handle(err)
	}
	return &m
}

// attrCache maps a small key to the measurement options of an attribute
// set. Reads are lock-free; a miss copies the map, so the number of keys
// must stay small, as status codes and methods do.
type attrCache struct {
	m  atomic.Pointer[map[uint32]*proxyOpts]
	mu sync.Mutex
}

// proxyOpts holds one attribute set as the options of both instrument
// kinds, so that recording passes them without allocating.
type proxyOpts struct {
	record []metric.RecordOption
	add    []metric.AddOption
}

func newProxyOpts(attrs ...attribute.KeyValue) *proxyOpts {
	opt := metric.WithAttributeSet(attribute.NewSet(attrs...))
	return &proxyOpts{record: []metric.RecordOption{opt}, add: []metric.AddOption{opt}}
}

func (c *attrCache) load(key uint32) *proxyOpts {
	if m := c.m.Load(); m != nil {
		return (*m)[key]
	}
	return nil
}

func (c *attrCache) store(key uint32, opts *proxyOpts) *proxyOpts {
	c.mu.Lock()
	defer c.mu.Unlock()
	old := c.m.Load()
	if old != nil {
		if cached, ok := (*old)[key]; ok {
			return cached
		}
	}
	next := make(map[uint32]*proxyOpts, 1+len(deref(old)))
	maps.Copy(next, deref(old))
	next[key] = opts
	c.m.Store(&next)
	return opts
}

func deref(m *map[uint32]*proxyOpts) map[uint32]*proxyOpts {
	if m == nil {
		return nil
	}
	return *m
}

// resultKey packs a method, a status code and an error type into a cache
// key. HTTP status codes outside 100 to 999 count as no response.
func resultKey(method uint8, status int, errType ProxyErrorType) (uint32, int) {
	if status < 100 || status > 999 {
		status = 0
	}
	return uint32(method) | errType.index()<<4 | uint32(status)<<8, status
}

// rpcKey packs a gRPC code and an error type into a cache key, apart
// from the keys of resultKey. Codes outside 0 to 16 count as no status.
func rpcKey(code int, errType ProxyErrorType) (uint32, int) {
	if code < 0 || code >= len(grpcCodes) {
		code = -1
	}
	return 1<<31 | errType.index()<<4 | uint32(code+1)<<8, code
}

// grpcCodes are the names of the gRPC status codes, as the RPC semantic
// conventions spell them.
var grpcCodes = [...]string{
	"OK", "CANCELLED", "UNKNOWN", "INVALID_ARGUMENT", "DEADLINE_EXCEEDED", "NOT_FOUND", "ALREADY_EXISTS",
	"PERMISSION_DENIED", "RESOURCE_EXHAUSTED", "FAILED_PRECONDITION", "ABORTED", "OUT_OF_RANGE",
	"UNIMPLEMENTED", "INTERNAL", "UNAVAILABLE", "DATA_LOSS", "UNAUTHENTICATED",
}

// rpcAttrs appends the RPC attributes of a result. On the server side
// only the codes that indicate a server fault are errors.
func rpcAttrs(attrs []attribute.KeyValue, code int, errType ProxyErrorType, server bool) []attribute.KeyValue {
	attrs = append(attrs, attribute.String("rpc.system.name", "grpc"))
	if code >= 0 {
		attrs = append(attrs, attribute.String("rpc.response.status_code", grpcCodes[code]))
	}
	switch {
	case errType != ProxyOK:
		attrs = append(attrs, attribute.String("error.type", errType.String()))
	case code > 0 && (!server || grpcServerFault(code)):
		attrs = append(attrs, attribute.String("error.type", grpcCodes[code]))
	}
	return attrs
}

// grpcServerFault reports whether a code is a server error: UNKNOWN,
// DEADLINE_EXCEEDED, UNIMPLEMENTED, INTERNAL, UNAVAILABLE or DATA_LOSS.
func grpcServerFault(code int) bool {
	switch code {
	case 2, 4, 12, 13, 14, 15:
		return true
	}
	return false
}

// errorTypeAttr returns the error.type of a result, or "" for none.
func errorTypeAttr(status int, errType ProxyErrorType, errorStatus int) string {
	if errType != ProxyOK {
		return errType.String()
	}
	if status >= errorStatus {
		return strconv.Itoa(status)
	}
	return ""
}

// ProxyRoute records the downstream requests of one route. Create it
// with [ProxyMetrics.Route].
type ProxyRoute struct {
	m       *ProxyMetrics
	route   string
	active  [len(proxyMethods)]atomic.Pointer[proxyOpts]
	results attrCache
}

// Route returns the handle of a route template, such as
// "/v1/orders/{id}" or "/orders.v1.Orders/Get". Call it once per route,
// when the routing table is built, and keep the handle.
func (m *ProxyMetrics) Route(route string) *ProxyRoute {
	return &ProxyRoute{m: m, route: route}
}

// ProxyRequest is a downstream request in progress. End it exactly once,
// with End or EndRPC.
type ProxyRequest struct {
	route  *ProxyRoute
	start  time.Time
	method uint8
}

// Start counts a request as active and starts its clock. method is the
// request method; methods the semantic conventions don't know are
// recorded as "_OTHER".
func (r *ProxyRoute) Start(ctx context.Context, method string) ProxyRequest {
	i := methodIndex(method)
	r.m.serverActive.Add(ctx, 1, r.activeOpts(i).add...)
	return ProxyRequest{route: r, start: time.Now(), method: i}
}

func (r *ProxyRoute) activeOpts(i uint8) *proxyOpts {
	if opts := r.active[i].Load(); opts != nil {
		return opts
	}
	opts := newProxyOpts(attribute.String("http.request.method", proxyMethods[i]), attribute.String("http.route", r.route))
	if r.active[i].CompareAndSwap(nil, opts) {
		return opts
	}
	return r.active[i].Load()
}

// End records the request's duration with the status code sent to the
// client, 0 if none, and the failure that caused it, if any. The zero
// ProxyRequest records nothing.
func (q ProxyRequest) End(ctx context.Context, status int, errType ProxyErrorType) {
	r := q.route
	if r == nil {
		return
	}
	elapsed := time.Since(q.start).Seconds()
	r.m.serverActive.Add(ctx, -1, r.activeOpts(q.method).add...)
	key, status := resultKey(q.method, status, errType)
	opts := r.results.load(key)
	if opts == nil {
		opts = r.results.store(key, r.resultOpts(q.method, status, errType))
	}
	r.m.serverDuration.Record(ctx, elapsed, opts.record...)
}

// EndRPC is End for a gRPC call: it records rpc.server.call.duration
// with the gRPC status code sent to the client, such as 14 for
// UNAVAILABLE, or -1 if none, and the failure that caused it, if any.
// Name the route after the full method, such as
// "orders.v1.Orders/Get", which becomes rpc.method.
func (q ProxyRequest) EndRPC(ctx context.Context, code int, errType ProxyErrorType) {
	r := q.route
	if r == nil {
		return
	}
	elapsed := time.Since(q.start).Seconds()
	r.m.serverActive.Add(ctx, -1, r.activeOpts(q.method).add...)
	key, code := rpcKey(code, errType)
	opts := r.results.load(key)
	if opts == nil {
		attrs := rpcAttrs([]attribute.KeyValue{attribute.String("rpc.method", r.route)}, code, errType, true)
		opts = r.results.store(key, newProxyOpts(attrs...))
	}
	r.m.rpcServer.Record(ctx, elapsed, opts.record...)
}

func (r *ProxyRoute) resultOpts(method uint8, status int, errType ProxyErrorType) *proxyOpts {
	attrs := []attribute.KeyValue{
		attribute.String("http.request.method", proxyMethods[method]),
		attribute.String("http.route", r.route),
	}
	if status != 0 {
		attrs = append(attrs, attribute.Int("http.response.status_code", status))
	}
	if t := errorTypeAttr(status, errType, 500); t != "" {
		attrs = append(attrs, attribute.String("error.type", t))
	}
	return newProxyOpts(attrs...)
}

// ProxyCluster records the failures and retries of one upstream cluster.
// Create it with [ProxyMetrics.Cluster].
type ProxyCluster struct {
	m       *ProxyMetrics
	name    string
	errors  [proxyErrorTypes]*proxyOpts
	retries [proxyErrorTypes]*proxyOpts
}

// Cluster returns the handle of an upstream cluster. Call it once per
// cluster and keep the handle.
func (m *ProxyMetrics) Cluster(name string) *ProxyCluster {
	c := &ProxyCluster{m: m, name: name}
	cluster := ProxyClusterKey.String(name)
	for t := range proxyErrorTypes {
		if t == ProxyOK {
			c.retries[t] = newProxyOpts(cluster)
			continue
		}
		kind := attribute.String("error.type", t.String())
		c.errors[t] = newProxyOpts(cluster, kind)
		c.retries[t] = newProxyOpts(cluster, kind)
	}
	return c
}

// Error counts a failure to reach the cluster that no endpoint attempt
// recorded, such as [ProxyNoUpstream] or [ProxyOverflow]. ProxyOK counts
// nothing.
func (c *ProxyCluster) Error(ctx context.Context, errType ProxyErrorType) {
	if errType == ProxyOK {
		return
	}
	c.m.errors.Add(ctx, 1, c.errors[errType.index()].add...)
}

// Retry counts a retried request, with the failure that caused it, or
// ProxyOK for a retry on the response status.
func (c *ProxyCluster) Retry(ctx context.Context, errType ProxyErrorType) {
	c.m.retries.Add(ctx, 1, c.retries[errType.index()].add...)
}

// ProxyEndpoint records the requests sent to one endpoint of a cluster.
// Create it with [ProxyCluster.Endpoint].
type ProxyEndpoint struct {
	cluster *ProxyCluster
	address string
	port    int
	active  *proxyOpts
	results attrCache
}

// Endpoint returns the handle of an endpoint of the cluster, such as
// ("10.0.3.7", 8080). Endpoints come and go with deployments and each
// adds time series; to keep series per cluster only, use one endpoint
// with an empty address, which leaves server.address and server.port out.
func (c *ProxyCluster) Endpoint(address string, port int) *ProxyEndpoint {
	e := &ProxyEndpoint{cluster: c, address: address, port: port}
	e.active = newProxyOpts(e.attrs()...)
	return e
}

func (e *ProxyEndpoint) attrs() []attribute.KeyValue {
	attrs := make([]attribute.KeyValue, 0, 7)
	attrs = append(attrs, ProxyClusterKey.String(e.cluster.name))
	if e.address != "" {
		attrs = append(attrs, attribute.String("server.address", e.address), attribute.Int("server.port", e.port))
	}
	return attrs
}

// ProxyAttempt is a request to an upstream endpoint in progress. End it
// exactly once, with End or EndRPC.
type ProxyAttempt struct {
	endpoint *ProxyEndpoint
	start    time.Time
	method   uint8
}

// Start counts an attempt as active and starts its clock.
func (e *ProxyEndpoint) Start(ctx context.Context, method string) ProxyAttempt {
	e.cluster.m.clientActive.Add(ctx, 1, e.active.add...)
	return ProxyAttempt{endpoint: e, start: time.Now(), method: methodIndex(method)}
}

// End records the attempt's duration with the status code the upstream
// returned, 0 if none, and the failure, if any. A failure is also counted
// in proxy.upstream.errors of the cluster. The zero ProxyAttempt records
// nothing.
func (a ProxyAttempt) End(ctx context.Context, status int, errType ProxyErrorType) {
	e := a.endpoint
	if e == nil {
		return
	}
	elapsed := time.Since(a.start).Seconds()
	m := e.cluster.m
	m.clientActive.Add(ctx, -1, e.active.add...)
	key, status := resultKey(a.method, status, errType)
	opts := e.results.load(key)
	if opts == nil {
		opts = e.results.store(key, e.resultOpts(a.method, status, errType))
	}
	m.clientDuration.Record(ctx, elapsed, opts.record...)
	if errType != ProxyOK {
		e.cluster.Error(ctx, errType)
	}
}

// EndRPC is End for a gRPC call: it records rpc.client.call.duration
// with the gRPC status code the upstream returned, or -1 if none, and the
// failure, if any, which is also counted in proxy.upstream.errors.
func (a ProxyAttempt) EndRPC(ctx context.Context, code int, errType ProxyErrorType) {
	e := a.endpoint
	if e == nil {
		return
	}
	elapsed := time.Since(a.start).Seconds()
	m := e.cluster.m
	m.clientActive.Add(ctx, -1, e.active.add...)
	key, code := rpcKey(code, errType)
	opts := e.results.load(key)
	if opts == nil {
		opts = e.results.store(key, newProxyOpts(rpcAttrs(e.attrs(), code, errType, false)...))
	}
	m.rpcClient.Record(ctx, elapsed, opts.record...)
	if errType != ProxyOK {
		e.cluster.Error(ctx, errType)
	}
}

func (e *ProxyEndpoint) resultOpts(method uint8, status int, errType ProxyErrorType) *proxyOpts {
	attrs := append(e.attrs(), attribute.String("http.request.method", proxyMethods[method]))
	if status != 0 {
		attrs = append(attrs, attribute.Int("http.response.status_code", status))
	}
	if t := errorTypeAttr(status, errType, 400); t != "" {
		attrs = append(attrs, attribute.String("error.type", t))
	}
	return newProxyOpts(attrs...)
}
