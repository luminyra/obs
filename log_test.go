package obs

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"reflect"
	"testing"
	"testing/slogtest"
	"time"
)

type tenantKey struct{}

// tenant reads the tenant ID that withTenant stores in a context.
func tenant(ctx context.Context) []slog.Attr {
	if id, ok := ctx.Value(tenantKey{}).(string); ok {
		return []slog.Attr{slog.String("tenant", id)}
	}
	return nil
}

func withTenant(parent context.Context, id string) context.Context {
	return context.WithValue(parent, tenantKey{}, id)
}

func decodeLines(t *testing.T, b *bytes.Buffer) []map[string]any {
	t.Helper()
	var records []map[string]any
	dec := json.NewDecoder(b)
	for dec.More() {
		var m map[string]any
		if err := dec.Decode(&m); err != nil {
			t.Fatal(err)
		}
		delete(m, slog.TimeKey)
		delete(m, slog.LevelKey)
		records = append(records, m)
	}
	return records
}

func TestLogMiddleware(t *testing.T) {
	component := func(context.Context) []slog.Attr { return []slog.Attr{slog.String("component", "orders")} }
	shadow := func(context.Context) []slog.Attr { return []slog.Attr{slog.String("tenant", "shadow")} }
	none := func(context.Context) []slog.Attr { return nil }
	ctx := withTenant(t.Context(), "acme")

	for _, tc := range []struct {
		name  string
		attrs []AttrFunc
		log   func(*slog.Logger)
		want  []map[string]any
	}{
		{
			name: "no attrs functions",
			log:  func(l *slog.Logger) { l.InfoContext(ctx, "a", "k", 1) },
			want: []map[string]any{{"msg": "a", "k": 1.0}},
		},
		{
			name:  "top level",
			attrs: []AttrFunc{tenant},
			log:   func(l *slog.Logger) { l.InfoContext(ctx, "a", "k", 1) },
			want:  []map[string]any{{"msg": "a", "k": 1.0, "tenant": "acme"}},
		},
		{
			name:  "no context attributes",
			attrs: []AttrFunc{none, tenant},
			log:   func(l *slog.Logger) { l.InfoContext(t.Context(), "a") },
			want:  []map[string]any{{"msg": "a"}},
		},
		{
			name:  "nil context",
			attrs: []AttrFunc{tenant, component},
			log: func(l *slog.Logger) {
				_ = l.Handler().Handle(nil, slog.NewRecord(time.Time{}, slog.LevelInfo, "a", 0))
			},
			want: []map[string]any{{"msg": "a", "component": "orders"}},
		},
		{
			name:  "attributes before a group stay outside it",
			attrs: []AttrFunc{tenant, component},
			log: func(l *slog.Logger) {
				l.With("region", "asia").WithGroup("op").With("kind", "create").InfoContext(ctx, "a", "n", 2)
			},
			want: []map[string]any{{
				"msg": "a", "region": "asia", "tenant": "acme", "component": "orders",
				"op": map[string]any{"kind": "create", "n": 2.0},
			}},
		},
		{
			name:  "nested groups",
			attrs: []AttrFunc{tenant},
			log: func(l *slog.Logger) {
				l.WithGroup("a").WithGroup("b").InfoContext(ctx, "x", "v", true)
				l.WithGroup("a").InfoContext(t.Context(), "y", "v", false)
			},
			want: []map[string]any{
				{"msg": "x", "tenant": "acme", "a": map[string]any{"b": map[string]any{"v": true}}},
				{"msg": "y", "a": map[string]any{"v": false}},
			},
		},
		{
			name:  "empty With and WithGroup",
			attrs: []AttrFunc{tenant},
			log: func(l *slog.Logger) {
				h := l.Handler().WithAttrs(nil).WithGroup("")
				slog.New(h).InfoContext(ctx, "a")
			},
			want: []map[string]any{{"msg": "a", "tenant": "acme"}},
		},
		{
			name:  "earlier function wins",
			attrs: []AttrFunc{tenant, shadow},
			log:   func(l *slog.Logger) { l.InfoContext(ctx, "a") },
			want:  []map[string]any{{"msg": "a", "tenant": "acme"}},
		},
		{
			name:  "record attribute wins",
			attrs: []AttrFunc{tenant},
			log:   func(l *slog.Logger) { l.InfoContext(ctx, "a", "tenant", "explicit") },
			want:  []map[string]any{{"msg": "a", "tenant": "explicit"}},
		},
		{
			name:  "bound attribute wins, also inside a group",
			attrs: []AttrFunc{tenant},
			log: func(l *slog.Logger) {
				l = l.With("tenant", "bound")
				l.InfoContext(ctx, "a")
				l.WithGroup("g").InfoContext(ctx, "b", "tenant", "grouped")
			},
			want: []map[string]any{
				{"msg": "a", "tenant": "bound"},
				{"msg": "b", "tenant": "bound", "g": map[string]any{"tenant": "grouped"}},
			},
		},
		{
			name:  "record attribute in a group does not shadow",
			attrs: []AttrFunc{tenant},
			log:   func(l *slog.Logger) { l.WithGroup("g").InfoContext(ctx, "a", "tenant", "inner") },
			want:  []map[string]any{{"msg": "a", "tenant": "acme", "g": map[string]any{"tenant": "inner"}}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			logger := slog.New(NewHandler(slog.NewJSONHandler(&buf, nil), tc.attrs...))
			tc.log(logger)
			if got := decodeLines(t, &buf); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got  %v\nwant %v", got, tc.want)
			}
		})
	}
}

// The attrs slice passed to LogMiddleware may be reused by the caller.
func TestLogMiddlewareCopiesAttrs(t *testing.T) {
	attrs := []AttrFunc{tenant}
	mw := LogMiddleware(attrs...)
	attrs[0] = func(context.Context) []slog.Attr { return []slog.Attr{slog.Bool("replaced", true)} }
	var buf bytes.Buffer
	slog.New(mw(slog.NewJSONHandler(&buf, nil))).InfoContext(withTenant(t.Context(), "acme"), "a")
	if got := decodeLines(t, &buf); !reflect.DeepEqual(got, []map[string]any{{"msg": "a", "tenant": "acme"}}) {
		t.Fatalf("records = %v", got)
	}
}

func TestLogMiddlewareLevel(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(NewHandler(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}), tenant))
	logger.InfoContext(withTenant(t.Context(), "acme"), "dropped")
	if buf.Len() != 0 {
		t.Fatalf("logged below the level: %s", &buf)
	}
}

type changingValue struct {
	value string
	calls int
}

func (v *changingValue) LogValue() slog.Value {
	v.calls++
	return slog.StringValue(v.value)
}

func TestLogMiddlewareBindsGroupedLogValuesOnce(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(NewHandler(slog.NewJSONHandler(&buf, nil), tenant))
	version := &changingValue{value: "initial"}
	logger = logger.WithGroup("app").With(slog.Group("build", slog.Any("version", version)))
	version.value = "changed"
	logger.InfoContext(t.Context(), "plain")
	logger.InfoContext(withTenant(t.Context(), "acme"), "correlated")
	build := map[string]any{"build": map[string]any{"version": "initial"}}
	want := []map[string]any{
		{"msg": "plain", "app": build},
		{"msg": "correlated", "app": build, "tenant": "acme"},
	}
	if got := decodeLines(t, &buf); version.calls != 1 || !reflect.DeepEqual(got, want) {
		t.Errorf("LogValue called %d times, records %v; want one call and %v", version.calls, got, want)
	}
}

// The middleware must not change a record that other handlers also receive.
func TestLogMiddlewareKeepsRecord(t *testing.T) {
	h := NewHandler(slog.NewJSONHandler(io.Discard, nil), tenant)
	r := slog.NewRecord(time.Time{}, slog.LevelInfo, "a", 0)
	r.AddAttrs(slog.Int("k", 1))
	if err := h.Handle(withTenant(t.Context(), "acme"), r); err != nil {
		t.Fatal(err)
	}
	if r.NumAttrs() != 1 {
		t.Fatalf("record has %d attributes, want 1", r.NumAttrs())
	}
}

// TestSlogConformance runs the standard handler test suite against the
// middleware, with and without a context attribute.
func TestSlogConformance(t *testing.T) {
	var buf bytes.Buffer
	newHandler := func(*testing.T) slog.Handler {
		buf.Reset()
		return NewHandler(slog.NewJSONHandler(&buf, nil), tenant)
	}
	result := func(t *testing.T) map[string]any {
		var m map[string]any
		if err := json.Unmarshal(buf.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	slogtest.Run(t, newHandler, result)
}

func BenchmarkLogMiddleware(b *testing.B) {
	ctx := withTenant(b.Context(), "acme")
	json := slog.NewJSONHandler(io.Discard, nil)
	bound := func(l *slog.Logger) *slog.Logger { return l.With("a", 1, "b", 2, "c", 3, "d", 4, "e", 5) }
	for _, bc := range []struct {
		name   string
		logger *slog.Logger
		ctx    context.Context
	}{
		{"nop/no attrs", slog.New(NewHandler(nopHandler{}, tenant)), b.Context()},
		{"nop/attrs", slog.New(NewHandler(nopHandler{}, tenant)), ctx},
		{"nop/attrs in group", slog.New(NewHandler(nopHandler{}, tenant)).WithGroup("op"), ctx},
		{"nop/level disabled", slog.New(NewHandler(slog.NewJSONHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelError}), tenant)), ctx},
		{"json/attrs", bound(slog.New(NewHandler(json, tenant))), ctx},
		{"json/attrs in group", bound(slog.New(NewHandler(json, tenant)).WithGroup("op")), ctx},
	} {
		b.Run(bc.name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				bc.logger.InfoContext(bc.ctx, "event", "k", 1)
			}
		})
	}
}

// nopHandler is enabled at every level and discards records, so benchmarks
// measure the middleware rather than the encoder.
type nopHandler struct{}

func (nopHandler) Enabled(context.Context, slog.Level) bool  { return true }
func (nopHandler) Handle(context.Context, slog.Record) error { return nil }
func (h nopHandler) WithAttrs([]slog.Attr) slog.Handler      { return h }
func (h nopHandler) WithGroup(string) slog.Handler           { return h }
