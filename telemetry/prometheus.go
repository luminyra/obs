package telemetry

import (
	"cmp"
	"compress/gzip"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/resource"
)

// Content types of the two exposition formats that [Prometheus] serves.
const (
	prometheusTextType  = "text/plain; version=0.0.4; charset=utf-8"
	openMetricsTextType = "application/openmetrics-text; version=1.0.0; charset=utf-8"
)

// Prometheus is a metric reader that serves the metrics of its meter
// provider for Prometheus to scrape. Register it with the provider and
// mount it as an HTTP handler:
//
//	prom := telemetry.NewPrometheus()
//	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(prom), sdkmetric.WithResource(res))
//	admin.Handle("GET /metrics", prom)
//
// Each request collects the metrics and renders them in the Prometheus
// text format 0.0.4, or in OpenMetrics 1.0.0 when the Accept header
// prefers it, compressed with gzip when the client accepts it. The
// translation follows the OpenTelemetry compatibility specification for
// Prometheus: names and label names are sanitized, the unit and, for
// counters, _total are appended, monotonic sums become counters, other sums
// and gauges become gauges, explicit-bucket histograms become histograms
// and the resource becomes target_info. Every sample carries the
// instrumentation scope as otel_scope_name and otel_scope_version.
// OpenMetrics responses also carry the trace exemplars of counters and
// histogram buckets. Exponential histograms and delta temporality have no
// representation in the text formats and are left out.
//
// A Prometheus is a [sdkmetric.Reader]; register it with one provider
// only. Scrapes are serialized, and safe for concurrent use.
type Prometheus struct {
	sdkmetric.Reader
	reader *sdkmetric.ManualReader

	mu       sync.Mutex // guards the fields below during a scrape
	data     metricdata.ResourceMetrics
	buf      []byte
	names    map[promNameKey]string
	labels   map[string]string // label names by attribute key
	families map[string]*promFamily
	order    []*promFamily
	dropped  map[string]bool
	pairs    []promPair
	keys     []string // the label names of the attributes being rendered
	lbuf     []byte   // the labels of the point being rendered
}

// NewPrometheus returns a reader that serves Prometheus scrapes.
func NewPrometheus() *Prometheus {
	reader := sdkmetric.NewManualReader()
	return &Prometheus{
		Reader:   reader,
		reader:   reader,
		names:    make(map[promNameKey]string),
		labels:   make(map[string]string),
		families: make(map[string]*promFamily),
		dropped:  make(map[string]bool),
	}
}

var gzipWriters = sync.Pool{New: func() any {
	w, _ := gzip.NewWriterLevel(nil, gzip.BestSpeed)
	return w
}}

// ServeHTTP collects the metrics and writes them in the format that the
// request's Accept header prefers. It responds 503 Service Unavailable
// when the reader is not registered with a provider or the provider was
// shut down. Errors that leave some metrics out, such as a failed
// asynchronous callback, go to the OpenTelemetry error handler and the
// other metrics are served.
func (p *Prometheus) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	openMetrics := prefersOpenMetrics(r.Header.Get("Accept"))
	body, err := p.snapshot(r.Context(), openMetrics)
	if err != nil {
		http.Error(w, "telemetry: "+err.Error(), http.StatusServiceUnavailable)
		return
	}
	h := w.Header()
	if openMetrics {
		h.Set("Content-Type", openMetricsTextType)
	} else {
		h.Set("Content-Type", prometheusTextType)
	}
	h.Add("Vary", "Accept, Accept-Encoding")
	if !acceptsGzip(r.Header.Get("Accept-Encoding")) {
		h.Set("Content-Length", strconv.Itoa(len(body)))
		_, _ = w.Write(body)
		return
	}
	h.Set("Content-Encoding", "gzip")
	gz := gzipWriters.Get().(*gzip.Writer)
	gz.Reset(w)
	_, _ = gz.Write(body)
	_ = gz.Close()
	gzipWriters.Put(gz)
}

func (p *Prometheus) snapshot(ctx context.Context, openMetrics bool) ([]byte, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.reader.Collect(ctx, &p.data); err != nil {
		if errors.Is(err, sdkmetric.ErrReaderNotRegistered) || errors.Is(err, sdkmetric.ErrReaderShutdown) {
			return nil, err
		}
		otel.Handle(fmt.Errorf("telemetry: prometheus collect: %w", err))
	}
	p.buf = p.render(p.buf[:0], &p.data, openMetrics)
	return slices.Clone(p.buf), nil
}

// prefersOpenMetrics reports whether an Accept header rates OpenMetrics
// above the Prometheus text format. Equal ratings keep the text format.
func prefersOpenMetrics(accept string) bool {
	var om, text float64
	for part := range strings.SplitSeq(accept, ",") {
		media, params, _ := strings.Cut(part, ";")
		media = strings.ToLower(strings.TrimSpace(media))
		q, version := 1.0, ""
		for param := range strings.SplitSeq(params, ";") {
			k, v, _ := strings.Cut(param, "=")
			switch strings.ToLower(strings.TrimSpace(k)) {
			case "q":
				if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
					q = f
				}
			case "version":
				version = strings.TrimSpace(v)
			}
		}
		switch media {
		case "application/openmetrics-text":
			if version == "" || version == "1.0.0" || version == "0.0.1" {
				om = max(om, q)
			}
		case "text/plain", "text/*", "*/*":
			text = max(text, q)
		}
	}
	return om > 0 && om > text
}

// acceptsGzip reports whether an Accept-Encoding header allows gzip.
func acceptsGzip(accept string) bool {
	for part := range strings.SplitSeq(accept, ",") {
		coding, params, _ := strings.Cut(part, ";")
		if !strings.EqualFold(strings.TrimSpace(coding), "gzip") {
			continue
		}
		k, v, _ := strings.Cut(params, "=")
		if strings.TrimSpace(k) == "q" {
			if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil && f == 0 {
				return false
			}
		}
		return true
	}
	return false
}

// promType is the Prometheus type of a metric family.
type promType uint8

const (
	promSkip promType = iota // no text representation
	promCounter
	promGauge
	promHistogram
	promSummary
)

func (t promType) String() string {
	return [...]string{"untyped", "counter", "gauge", "histogram", "summary"}[t]
}

// promNameKey identifies a cached metric name translation.
type promNameKey struct {
	name, unit string
	typ        promType
}

// promFamily gathers the metrics, from any scope, that share a name.
type promFamily struct {
	name    string // the sample name; a counter's ends in _total
	help    string
	unit    string // the Prometheus unit, such as "seconds"
	typ     promType
	metrics []promMetric
}

type promMetric struct {
	scope []byte // the rendered scope labels, ending in a comma
	data  metricdata.Aggregation
}

type promPair struct{ name, value string }

// render appends the exposition of rm to buf.
func (p *Prometheus) render(buf []byte, rm *metricdata.ResourceMetrics, openMetrics bool) []byte {
	buf = p.renderTarget(buf, rm.Resource, openMetrics)
	p.gather(rm)
	for _, f := range p.order {
		if len(f.metrics) > 0 {
			buf = p.renderFamily(buf, f, openMetrics)
		}
	}
	if openMetrics {
		buf = append(buf, "# EOF\n"...)
	}
	return buf
}

// gather groups the metrics of rm into families by Prometheus name. It
// sorts the scopes, which the SDK returns in random order, so that the
// samples of a family keep their order from scrape to scrape.
func (p *Prometheus) gather(rm *metricdata.ResourceMetrics) {
	slices.SortStableFunc(rm.ScopeMetrics, func(a, b metricdata.ScopeMetrics) int {
		return cmp.Or(strings.Compare(a.Scope.Name, b.Scope.Name), strings.Compare(a.Scope.Version, b.Scope.Version))
	})
	for _, f := range p.order {
		clear(f.metrics)
		f.metrics = f.metrics[:0]
	}
	added := false
	for i := range rm.ScopeMetrics {
		sm := &rm.ScopeMetrics[i]
		var scope []byte
		for _, m := range sm.Metrics {
			typ := promTypeOf(m.Data)
			if typ == promSkip {
				continue
			}
			if scope == nil {
				scope = p.scopeLabels(sm)
			}
			key := promNameKey{m.Name, m.Unit, typ}
			name, ok := p.names[key]
			if !ok {
				name = promMetricName(m.Name, m.Unit, typ)
				p.names[key] = name
			}
			f := p.families[name]
			if f == nil {
				f = &promFamily{name: name, help: m.Description, unit: promUnit(m.Unit, typ), typ: typ}
				p.families[name] = f
				p.order = append(p.order, f)
				added = true
			}
			if f.typ != typ {
				if !p.dropped[name] {
					p.dropped[name] = true
					otel.Handle(fmt.Errorf("telemetry: prometheus: dropped %s %q of scope %q: %s is a %s",
						typ, m.Name, sm.Scope.Name, name, f.typ))
				}
				continue
			}
			if len(f.metrics) == 0 {
				f.help = m.Description
			}
			f.metrics = append(f.metrics, promMetric{scope: scope, data: m.Data})
		}
	}
	if added {
		slices.SortFunc(p.order, func(a, b *promFamily) int { return strings.Compare(a.name, b.name) })
	}
}

// promTypeOf returns the Prometheus type of an aggregation, or promSkip.
func promTypeOf(data metricdata.Aggregation) promType {
	switch d := data.(type) {
	case metricdata.Sum[int64]:
		return sumType(d.Temporality, d.IsMonotonic)
	case metricdata.Sum[float64]:
		return sumType(d.Temporality, d.IsMonotonic)
	case metricdata.Gauge[int64], metricdata.Gauge[float64]:
		return promGauge
	case metricdata.Histogram[int64]:
		return histogramType(d.Temporality)
	case metricdata.Histogram[float64]:
		return histogramType(d.Temporality)
	case metricdata.Summary:
		return promSummary
	}
	return promSkip
}

func sumType(t metricdata.Temporality, monotonic bool) promType {
	switch {
	case t != metricdata.CumulativeTemporality:
		return promSkip
	case monotonic:
		return promCounter
	}
	return promGauge
}

func histogramType(t metricdata.Temporality) promType {
	if t != metricdata.CumulativeTemporality {
		return promSkip
	}
	return promHistogram
}

// scopeLabels renders the labels of an instrumentation scope, each
// followed by a comma.
func (p *Prometheus) scopeLabels(sm *metricdata.ScopeMetrics) []byte {
	var b []byte
	b = appendLabel(b, "otel_scope_name", sm.Scope.Name)
	if sm.Scope.Version != "" {
		b = appendLabel(b, "otel_scope_version", sm.Scope.Version)
	}
	if sm.Scope.SchemaURL != "" {
		b = appendLabel(b, "otel_scope_schema_url", sm.Scope.SchemaURL)
	}
	for _, kv := range sm.Scope.Attributes.ToSlice() {
		name := "otel_scope_" + p.label(string(kv.Key))
		if !reservedScopeLabel(name) {
			b = appendLabel(b, name, formatValue(kv.Value))
		}
	}
	return b
}

func reservedScopeLabel(name string) bool {
	return name == "otel_scope_name" || name == "otel_scope_version" || name == "otel_scope_schema_url"
}

func appendLabel(b []byte, name, value string) []byte {
	b = append(b, name...)
	b = append(b, '=', '"')
	b = appendEscaped(b, value, true)
	return append(b, '"', ',')
}

// formatValue formats an attribute value as appendValueLabel does, before
// escaping.
func formatValue(v attribute.Value) string {
	if v.Type() == attribute.FLOAT64 {
		return strconv.FormatFloat(v.AsFloat64(), 'g', -1, 64)
	}
	return v.String()
}

// appendValueLabel is appendLabel for an attribute value, which it
// formats without allocating unless it is a slice.
func appendValueLabel(b []byte, name string, v attribute.Value) []byte {
	b = append(b, name...)
	b = append(b, '=', '"')
	switch v.Type() {
	case attribute.STRING:
		b = appendEscaped(b, v.AsString(), true)
	case attribute.INT64:
		b = strconv.AppendInt(b, v.AsInt64(), 10)
	case attribute.FLOAT64:
		b = strconv.AppendFloat(b, v.AsFloat64(), 'g', -1, 64)
	case attribute.BOOL:
		b = strconv.AppendBool(b, v.AsBool())
	default:
		b = appendEscaped(b, v.String(), true)
	}
	return append(b, '"', ',')
}

func (p *Prometheus) renderTarget(buf []byte, res *resource.Resource, openMetrics bool) []byte {
	if res == nil || res.Len() == 0 {
		return buf
	}
	if openMetrics {
		buf = append(buf, "# HELP target Target metadata\n# TYPE target info\n"...)
	} else {
		buf = append(buf, "# HELP target_info Target metadata\n# TYPE target_info gauge\n"...)
	}
	buf = append(buf, "target_info{"...)
	buf = p.appendAttrs(buf, res.Set(), false, "")
	buf = trimComma(buf)
	return append(buf, "} 1\n"...)
}

func (p *Prometheus) renderFamily(buf []byte, f *promFamily, openMetrics bool) []byte {
	family := f.name
	if openMetrics && f.typ == promCounter {
		family = strings.TrimSuffix(family, "_total")
	}
	if f.help != "" {
		buf = append(buf, "# HELP "...)
		buf = append(buf, family...)
		buf = append(buf, ' ')
		buf = appendEscaped(buf, f.help, openMetrics)
		buf = append(buf, '\n')
	}
	buf = append(buf, "# TYPE "...)
	buf = append(buf, family...)
	buf = append(buf, ' ')
	buf = append(buf, f.typ.String()...)
	buf = append(buf, '\n')
	if openMetrics && f.unit != "" && strings.HasSuffix(family, "_"+f.unit) {
		buf = append(buf, "# UNIT "...)
		buf = append(buf, family...)
		buf = append(buf, ' ')
		buf = append(buf, f.unit...)
		buf = append(buf, '\n')
	}
	for _, m := range f.metrics {
		switch d := m.data.(type) {
		case metricdata.Sum[int64]:
			buf = renderNumbers(p, buf, f.name, m.scope, d.DataPoints, openMetrics && f.typ == promCounter)
		case metricdata.Sum[float64]:
			buf = renderNumbers(p, buf, f.name, m.scope, d.DataPoints, openMetrics && f.typ == promCounter)
		case metricdata.Gauge[int64]:
			buf = renderNumbers(p, buf, f.name, m.scope, d.DataPoints, false)
		case metricdata.Gauge[float64]:
			buf = renderNumbers(p, buf, f.name, m.scope, d.DataPoints, false)
		case metricdata.Histogram[int64]:
			buf = renderHistogram(p, buf, f.name, m.scope, d.DataPoints, openMetrics)
		case metricdata.Histogram[float64]:
			buf = renderHistogram(p, buf, f.name, m.scope, d.DataPoints, openMetrics)
		case metricdata.Summary:
			buf = p.renderSummary(buf, f.name, m.scope, d.DataPoints, openMetrics)
		}
	}
	return buf
}

// pointLabels renders the labels of attrs and scope, each followed by a
// comma, into a buffer that the next call reuses. An attribute named
// reserved, the le of a histogram bucket or the quantile of a summary, is
// dropped.
func (p *Prometheus) pointLabels(attrs *attribute.Set, scope []byte, reserved string) []byte {
	p.lbuf = append(p.appendAttrs(p.lbuf[:0], attrs, true, reserved), scope...)
	return p.lbuf
}

// sample appends the start of a sample line: name, suffix and the labels,
// followed by extra, which is a rendered label or empty.
func sample(buf []byte, name, suffix string, labels, extra []byte) []byte {
	buf = append(buf, name...)
	buf = append(buf, suffix...)
	buf = append(buf, '{')
	buf = append(buf, labels...)
	buf = append(buf, extra...)
	buf = trimComma(buf)
	return append(buf, '}', ' ')
}

func trimComma(buf []byte) []byte {
	if n := len(buf); n > 0 && buf[n-1] == ',' {
		return buf[:n-1]
	}
	return buf
}

// appendAttrs renders attributes as labels, each followed by a comma.
// Keys that sanitize to the same label name have their values joined with
// ";" in the order of the original keys. With scoped set, attributes that
// would hide a scope label are dropped, and so are attributes whose label
// name is empty or reserved, which Prometheus would reject.
func (p *Prometheus) appendAttrs(buf []byte, attrs *attribute.Set, scoped bool, reserved string) []byte {
	drop := func(name string) bool {
		return name == "" || name == reserved || scoped && reservedScopeLabel(name)
	}
	p.keys = p.keys[:0]
	collide := false
	for it := attrs.Iter(); it.Next(); {
		name := p.label(string(it.Attribute().Key))
		collide = collide || slices.Contains(p.keys, name)
		p.keys = append(p.keys, name)
	}
	if !collide {
		for i, it := 0, attrs.Iter(); it.Next(); i++ {
			if name := p.keys[i]; !drop(name) {
				buf = appendValueLabel(buf, name, it.Attribute().Value)
			}
		}
		return buf
	}
	p.pairs = p.pairs[:0]
	for i, it := 0, attrs.Iter(); it.Next(); i++ {
		name, value := p.keys[i], formatValue(it.Attribute().Value)
		if drop(name) {
			continue
		}
		if j := slices.IndexFunc(p.pairs, func(pr promPair) bool { return pr.name == name }); j >= 0 {
			p.pairs[j].value += ";" + value
			continue
		}
		p.pairs = append(p.pairs, promPair{name, value})
	}
	for _, pr := range p.pairs {
		buf = appendLabel(buf, pr.name, pr.value)
	}
	clear(p.pairs)
	return buf
}

// label returns the Prometheus label name of an attribute key.
func (p *Prometheus) label(key string) string {
	if name, ok := p.labels[key]; ok {
		return name
	}
	name := promLabelName(key)
	p.labels[key] = name
	return name
}

func renderNumbers[N int64 | float64](p *Prometheus, buf []byte, name string, scope []byte, points []metricdata.DataPoint[N], exemplars bool) []byte {
	for i := range points {
		dp := &points[i]
		buf = sample(buf, name, "", p.pointLabels(&dp.Attributes, scope, ""), nil)
		buf = appendNumber(buf, dp.Value)
		if exemplars {
			if j := latestExemplar(dp.Exemplars, -1, nil); j >= 0 {
				buf = appendExemplar(buf, &dp.Exemplars[j])
			}
		}
		buf = append(buf, '\n')
	}
	return buf
}

func renderHistogram[N int64 | float64](p *Prometheus, buf []byte, name string, scope []byte, points []metricdata.HistogramDataPoint[N], openMetrics bool) []byte {
	var le []byte
	for i := range points {
		dp := &points[i]
		labels := p.pointLabels(&dp.Attributes, scope, "le")
		var cumulative uint64
		for b, count := range dp.BucketCounts {
			cumulative += count
			le = append(le[:0], `le="`...)
			bound := math.Inf(1)
			if b < len(dp.Bounds) {
				bound = dp.Bounds[b]
			}
			le = appendCanonical(le, bound, openMetrics)
			le = append(le, '"')
			buf = sample(buf, name, "_bucket", labels, le)
			buf = strconv.AppendUint(buf, cumulative, 10)
			if openMetrics {
				if j := latestExemplar(dp.Exemplars, b, dp.Bounds); j >= 0 {
					buf = appendExemplar(buf, &dp.Exemplars[j])
				}
			}
			buf = append(buf, '\n')
		}
		buf = sample(buf, name, "_sum", labels, nil)
		buf = appendNumber(buf, dp.Sum)
		buf = append(buf, '\n')
		buf = sample(buf, name, "_count", labels, nil)
		buf = strconv.AppendUint(buf, dp.Count, 10)
		buf = append(buf, '\n')
	}
	return buf
}

func (p *Prometheus) renderSummary(buf []byte, name string, scope []byte, points []metricdata.SummaryDataPoint, openMetrics bool) []byte {
	var q []byte
	for i := range points {
		dp := &points[i]
		labels := p.pointLabels(&dp.Attributes, scope, "quantile")
		for _, qv := range dp.QuantileValues {
			q = append(q[:0], `quantile="`...)
			q = appendCanonical(q, qv.Quantile, openMetrics)
			q = append(q, '"')
			buf = sample(buf, name, "", labels, q)
			buf = appendFloat(buf, qv.Value)
			buf = append(buf, '\n')
		}
		buf = sample(buf, name, "_sum", labels, nil)
		buf = appendFloat(buf, dp.Sum)
		buf = append(buf, '\n')
		buf = sample(buf, name, "_count", labels, nil)
		buf = strconv.AppendUint(buf, dp.Count, 10)
		buf = append(buf, '\n')
	}
	return buf
}

// latestExemplar returns the index of the latest exemplar with a trace
// ID, among those in histogram bucket b when bounds is not nil, or -1.
func latestExemplar[N int64 | float64](exemplars []metricdata.Exemplar[N], b int, bounds []float64) int {
	best := -1
	for i := range exemplars {
		e := &exemplars[i]
		if len(e.TraceID) == 0 {
			continue
		}
		if bounds != nil {
			if bucket, _ := slices.BinarySearch(bounds, float64(e.Value)); bucket != b {
				continue
			}
		}
		if best < 0 || e.Time.After(exemplars[best].Time) {
			best = i
		}
	}
	return best
}

// appendExemplar appends an OpenMetrics exemplar with its trace and span.
func appendExemplar[N int64 | float64](buf []byte, e *metricdata.Exemplar[N]) []byte {
	buf = append(buf, ` # {trace_id="`...)
	buf = hex.AppendEncode(buf, e.TraceID)
	buf = append(buf, '"')
	if len(e.SpanID) > 0 {
		buf = append(buf, `,span_id="`...)
		buf = hex.AppendEncode(buf, e.SpanID)
		buf = append(buf, '"')
	}
	buf = append(buf, "} "...)
	buf = appendNumber(buf, e.Value)
	if !e.Time.IsZero() {
		buf = append(buf, ' ')
		buf = strconv.AppendFloat(buf, float64(e.Time.UnixMilli())/float64(time.Second/time.Millisecond), 'f', -1, 64)
	}
	return buf
}

func appendNumber[N int64 | float64](buf []byte, v N) []byte {
	switch v := any(v).(type) {
	case int64:
		return strconv.AppendInt(buf, v, 10)
	case float64:
		return appendFloat(buf, v)
	}
	return buf
}

func appendFloat(buf []byte, v float64) []byte {
	switch {
	case math.IsInf(v, 1):
		return append(buf, "+Inf"...)
	case math.IsInf(v, -1):
		return append(buf, "-Inf"...)
	case math.IsNaN(v):
		return append(buf, "NaN"...)
	}
	return strconv.AppendFloat(buf, v, 'g', -1, 64)
}

// appendCanonical appends a bucket bound or quantile; OpenMetrics wants
// integral values written as "1.0".
func appendCanonical(buf []byte, v float64, openMetrics bool) []byte {
	start := len(buf)
	buf = appendFloat(buf, v)
	if openMetrics && !math.IsInf(v, 0) && !math.IsNaN(v) && !strings.ContainsAny(string(buf[start:]), ".e") {
		buf = append(buf, ".0"...)
	}
	return buf
}

// appendEscaped escapes a label value, or HELP text: backslashes and line
// feeds, and double quotes in label values and OpenMetrics HELP text.
func appendEscaped(buf []byte, s string, quotes bool) []byte {
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c == '\\':
			buf = append(buf, `\\`...)
		case c == '\n':
			buf = append(buf, `\n`...)
		case c == '"' && quotes:
			buf = append(buf, `\"`...)
		default:
			buf = append(buf, c)
		}
	}
	return buf
}

// promMetricName translates an OpenTelemetry metric name: invalid
// characters become "_", runs of "_" collapse, a leading digit gets a "_"
// prefix, and the unit and, for counters, "_total" are appended unless the
// name already ends with them.
func promMetricName(name, unit string, typ promType) string {
	name = sanitizeName(name, true)
	if typ == promCounter {
		name = strings.TrimSuffix(name, "_total")
	}
	if u := promUnit(unit, typ); u != "" && !strings.HasSuffix(name, "_"+u) && name != u {
		name += "_" + u
	}
	if typ == promCounter {
		name += "_total"
	}
	return name
}

// promLabelName translates an attribute key to a label name: invalid
// characters become "_", runs of "_" collapse and a leading digit gets a
// "key_" prefix.
func promLabelName(key string) string {
	name := sanitizeName(key, false)
	if name != "" && name[0] >= '0' && name[0] <= '9' {
		return "key_" + name
	}
	return name
}

// sanitizeName replaces characters outside [a-zA-Z0-9_] (and ':' in
// metric names) with "_", collapses runs of "_" and, for metric names,
// prefixes a leading digit with "_".
func sanitizeName(s string, metric bool) string {
	valid := func(c byte) bool {
		return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == ':' && metric
	}
	clean := true
	for i := 0; i < len(s); i++ {
		if !valid(s[i]) || s[i] == '_' && i > 0 && s[i-1] == '_' {
			clean = false
			break
		}
	}
	if clean && s != "" && (!metric || s[0] < '0' || s[0] > '9') {
		return s
	}
	var b strings.Builder
	if metric && (s == "" || s[0] >= '0' && s[0] <= '9') {
		b.WriteByte('_')
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !valid(c) {
			c = '_'
		}
		if c == '_' && b.Len() > 0 && b.String()[b.Len()-1] == '_' {
			continue
		}
		b.WriteByte(c)
	}
	return b.String()
}

// promUnits translates UCUM units to Prometheus unit words.
var promUnits = map[string]string{
	"d": "days", "h": "hours", "min": "minutes", "s": "seconds", "ms": "milliseconds",
	"us": "microseconds", "ns": "nanoseconds",
	"By": "bytes", "KiBy": "kibibytes", "MiBy": "mebibytes", "GiBy": "gibibytes", "TiBy": "tibibytes",
	"KBy": "kilobytes", "MBy": "megabytes", "GBy": "gigabytes", "TBy": "terabytes",
	"m": "meters", "V": "volts", "A": "amperes", "J": "joules", "W": "watts", "g": "grams",
	"Cel": "celsius", "Hz": "hertz", "%": "percent",
}

// promPerUnits translates the denominators of rate units.
var promPerUnits = map[string]string{
	"s": "second", "m": "minute", "h": "hour", "d": "day", "w": "week", "mo": "month", "y": "year",
}

// promUnit translates a UCUM unit to the suffix of a metric name: parts
// in braces are dropped, "1" is "ratio" for gauges and nothing otherwise,
// and a rate such as "By/s" is "bytes_per_second".
func promUnit(unit string, typ promType) string {
	for {
		i := strings.IndexByte(unit, '{')
		j := strings.IndexByte(unit, '}')
		if i < 0 || j < i {
			break
		}
		unit = unit[:i] + unit[j+1:]
	}
	unit = strings.TrimSpace(unit)
	if unit == "1" {
		if typ == promGauge {
			return "ratio"
		}
		return ""
	}
	main, per, rate := strings.Cut(unit, "/")
	if w, ok := promUnits[main]; ok {
		main = w
	}
	out := sanitizeName(main, false)
	if rate {
		if w, ok := promPerUnits[per]; ok {
			per = w
		}
		if per = sanitizeName(per, false); per != "" {
			if out != "" {
				out += "_"
			}
			out += "per_" + per
		}
	}
	return strings.Trim(out, "_")
}
