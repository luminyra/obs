package telemetry

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/slogtest"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/log"
	"go.opentelemetry.io/otel/log/noop"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

// recorder keeps the records a logger provider emits.
type recorder struct {
	mu      sync.Mutex
	records []sdklog.Record
}

func (r *recorder) OnEmit(_ context.Context, rec *sdklog.Record) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.records = append(r.records, rec.Clone())
	return nil
}
func (r *recorder) Enabled(context.Context, sdklog.EnabledParameters) bool { return true }
func (r *recorder) Shutdown(context.Context) error                         { return nil }
func (r *recorder) ForceFlush(context.Context) error                       { return nil }

func recordedLogs(t *testing.T) (*sdklog.LoggerProvider, *recorder) {
	t.Helper()
	rec := &recorder{}
	p := sdklog.NewLoggerProvider(sdklog.WithProcessor(rec))
	t.Cleanup(func() { _ = p.Shutdown(context.Background()) })
	return p, rec
}

// attrMap flattens a record's attributes, with maps as nested Go maps.
func attrMap(r sdklog.Record) map[string]any {
	out := map[string]any{}
	r.WalkAttributes(func(kv attribute.KeyValue) bool {
		out[string(kv.Key)] = goValue(kv.Value)
		return true
	})
	return out
}

func goValue(v attribute.Value) any {
	switch v.Type() {
	case attribute.MAP:
		m := map[string]any{}
		for _, kv := range v.AsMap() {
			m[string(kv.Key)] = goValue(kv.Value)
		}
		return m
	case attribute.STRING:
		return v.AsString()
	case attribute.INT64:
		return v.AsInt64()
	case attribute.FLOAT64:
		return v.AsFloat64()
	case attribute.BOOL:
		return v.AsBool()
	}
	return v.String()
}

func TestLogHandlerRecord(t *testing.T) {
	p, rec := recordedLogs(t)
	tp := sdktrace.NewTracerProvider()
	ctx, span := tp.Tracer("test").Start(t.Context(), "request")
	defer span.End()

	fail := errors.New("disk full")
	logger := slog.New(NewLogHandler(p)).With("service", "orders").WithGroup("req").With("id", 7)
	logger.ErrorContext(ctx, "write failed", "err", fail, slog.Group("db", "table", "orders", "rows", uint64(3)),
		"took", 1500*time.Millisecond, "addr", net.IPv4(10, 0, 0, 1), "ok", false, "ratio", 0.5)

	if len(rec.records) != 1 {
		t.Fatalf("got %d records", len(rec.records))
	}
	r := rec.records[0]
	if r.Severity() != log.SeverityError || r.SeverityText() != "ERROR" || r.Body().AsString() != "write failed" {
		t.Errorf("severity %v %q, body %q", r.Severity(), r.SeverityText(), r.Body().AsString())
	}
	if r.TraceID() != span.SpanContext().TraceID() || r.SpanID() != span.SpanContext().SpanID() {
		t.Error("the record is not linked to the span")
	}
	got := attrMap(r)
	if got["exception.message"] != "disk full" { // derived by the SDK from the record's error
		t.Errorf("exception.message = %v", got["exception.message"])
	}
	delete(got, "exception.message")
	delete(got, "exception.type")
	want := map[string]any{
		"service": "orders",
		"req": map[string]any{
			"id": int64(7), "err": "disk full", "took": "1.5s", "addr": "10.0.0.1", "ok": false, "ratio": 0.5,
			"db": map[string]any{"table": "orders", "rows": int64(3)},
		},
	}
	if g, w := goValueString(got), goValueString(want); g != w {
		t.Errorf("attributes\n got %s\nwant %s", g, w)
	}
}

func goValueString(m map[string]any) string {
	var b strings.Builder
	var walk func(map[string]any)
	walk = func(m map[string]any) {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		slicesSort(keys)
		b.WriteString("{")
		for _, k := range keys {
			b.WriteString(k + ":")
			if sub, ok := m[k].(map[string]any); ok {
				walk(sub)
			} else {
				b.WriteString(strings.TrimSpace(fmtAny(m[k])))
			}
			b.WriteString(" ")
		}
		b.WriteString("}")
	}
	walk(m)
	return b.String()
}

func TestSeverity(t *testing.T) {
	for _, tc := range []struct {
		level slog.Level
		want  log.Severity
	}{
		{slog.LevelDebug, log.SeverityDebug}, {slog.LevelInfo, log.SeverityInfo}, {slog.LevelWarn, log.SeverityWarn},
		{slog.LevelError, log.SeverityError}, {slog.LevelInfo + 2, log.SeverityInfo3}, {-100, log.SeverityTrace1}, {100, log.SeverityFatal4},
	} {
		if got := severity(tc.level); got != tc.want {
			t.Errorf("severity(%v) = %v, want %v", tc.level, got, tc.want)
		}
	}
}

// The bridge follows the slog.Handler contract, checked against the
// records it emits.
func TestLogHandlerSlogtest(t *testing.T) {
	var rec *recorder
	slogtest.Run(t, func(t *testing.T) slog.Handler {
		var p *sdklog.LoggerProvider
		p, rec = recordedLogs(t)
		return NewLogHandler(p)
	}, func(t *testing.T) map[string]any {
		if len(rec.records) != 1 {
			t.Fatalf("got %d records", len(rec.records))
		}
		r := rec.records[0]
		m := attrMap(r)
		m[slog.MessageKey] = r.Body().AsString()
		m[slog.LevelKey] = r.SeverityText()
		if !r.Timestamp().IsZero() {
			m[slog.TimeKey] = r.Timestamp()
		}
		return m
	})
}

func TestLogHandlerNoopIsDisabled(t *testing.T) {
	if NewLogHandler(noop.NewLoggerProvider()).Enabled(t.Context(), slog.LevelError) {
		t.Error("a no-op provider is enabled")
	}
}

func TestInstrumentsLogHandler(t *testing.T) {
	var out bytes.Buffer
	next := slog.NewTextHandler(&out, &slog.HandlerOptions{Level: slog.LevelInfo})
	if h := New().LogHandler(next); h != slog.Handler(next) {
		t.Fatal("without a logger provider, LogHandler wraps the handler")
	}
	p, rec := recordedLogs(t)
	ins := New(WithLoggerProvider(p))
	if ins.LoggerProvider() != p {
		t.Fatal("LoggerProvider() is not the provider")
	}
	logger := slog.New(ins.LogHandler(next)).With("a", 1).WithGroup("g")
	logger.Debug("hidden")
	logger.Info("shown", "b", 2)
	if len(rec.records) != 1 || !strings.Contains(out.String(), "msg=shown a=1 g.b=2") {
		t.Fatalf("records %d, output %q", len(rec.records), out.String())
	}
	if got := attrMap(rec.records[0]); got["a"] != int64(1) {
		t.Errorf("attributes %v", got)
	}
}

func TestInstrumentsLogHandlerReturnsNextError(t *testing.T) {
	p, _ := recordedLogs(t)
	h := New(WithLoggerProvider(p)).LogHandler(failingHandler{})
	if err := h.Handle(t.Context(), slog.NewRecord(time.Now(), slog.LevelInfo, "m", 0)); err == nil {
		t.Fatal("the error of next is lost")
	}
}

type failingHandler struct{ slog.Handler }

func (failingHandler) Enabled(context.Context, slog.Level) bool  { return true }
func (failingHandler) Handle(context.Context, slog.Record) error { return errors.New("closed") }
func (h failingHandler) WithAttrs([]slog.Attr) slog.Handler      { return h }
func (h failingHandler) WithGroup(string) slog.Handler           { return h }

func slicesSort(s []string) { slices.Sort(s) }
func fmtAny(v any) string   { return fmt.Sprint(v) }

type textOnly struct{}

func (textOnly) MarshalText() ([]byte, error) { return []byte("text"), nil }

type point struct{ X, Y int }

func TestLogValue(t *testing.T) {
	at := time.Date(2026, 12, 15, 8, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		v    slog.Value
		want attribute.Value
	}{
		{slog.Uint64Value(1 << 63), attribute.StringValue("9223372036854775808")},
		{slog.TimeValue(at), attribute.StringValue("2026-12-15T08:00:00Z")},
		{slog.AnyValue([]byte("raw")), attribute.ByteSliceValue([]byte("raw"))},
		{slog.AnyValue([]string{"a", "b"}), attribute.StringSliceValue([]string{"a", "b"})},
		{slog.AnyValue(textOnly{}), attribute.StringValue("text")},
		{slog.AnyValue(point{1, 2}), attribute.StringValue("{X:1 Y:2}")},
	} {
		if got := value(tc.v); got != tc.want {
			t.Errorf("value(%v) = %v, want %v", tc.v, got.String(), tc.want.String())
		}
	}
}

// Empty groups and attributes are dropped, as slog does, and a handler
// without attributes or groups is returned as is.
func TestLogHandlerEmpty(t *testing.T) {
	p, rec := recordedLogs(t)
	h := NewLogHandler(p)
	if h.WithAttrs(nil) != h || h.WithGroup("") != h {
		t.Error("an empty WithAttrs or WithGroup returns a new handler")
	}
	slog.New(h).WithGroup("a").WithGroup("b").Info("m", slog.Group("empty"), slog.Attr{})
	slog.New(h.WithGroup("g")).Info("m", "k", 1)
	if got := attrMap(rec.records[0]); len(got) != 0 {
		t.Errorf("attributes of empty groups: %v", got)
	}
	if got := attrMap(rec.records[1]); fmt.Sprint(got) != "map[g:map[k:1]]" {
		t.Errorf("attributes %v", got)
	}
}

func BenchmarkLogHandler(b *testing.B) {
	p := sdklog.NewLoggerProvider(sdklog.WithProcessor(discard{}))
	logger := slog.New(New(WithLoggerProvider(p)).LogHandler(slog.NewJSONHandler(io.Discard, nil))).With("service", "orders")
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		logger.InfoContext(ctx, "order placed", "order_id", 42, "total", 19.99)
	}
}

type discard struct{}

func (discard) OnEmit(context.Context, *sdklog.Record) error           { return nil }
func (discard) Enabled(context.Context, sdklog.EnabledParameters) bool { return true }
func (discard) Shutdown(context.Context) error                         { return nil }
func (discard) ForceFlush(context.Context) error                       { return nil }

// The same records without LogHandler, for comparison.
func BenchmarkLogHandlerBaseline(b *testing.B) {
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil)).With("service", "orders")
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		logger.InfoContext(ctx, "order placed", "order_id", 42, "total", 19.99)
	}
}
