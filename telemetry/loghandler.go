package telemetry

import (
	"context"
	"encoding"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/log"
)

// NewLogHandler returns a [slog.Handler] that emits each record as an
// OpenTelemetry log record with a logger of p, the bridge from log/slog to
// an OTLP backend. The span in the logging call's context becomes the
// record's trace and span ID, so a backend links the record to its trace
// without trace_id attributes. The message is the body; attributes keep
// their keys, and a group, from Logger.WithGroup or slog.Group, becomes a
// map value. Errors, [fmt.Stringer]s and [encoding.TextMarshaler]s are
// recorded as strings, and an error attribute also sets the record's error.
//
// Levels map to severities: Debug to DEBUG (5), Info to INFO (9), Warn to
// WARN (13) and Error to ERROR (17), with the levels in between to the
// numbers in between. The handler is enabled when p's logger is, so a
// no-op provider costs one call. Use [Instruments.LogHandler] to send
// records both to an existing handler and to the provider of [Setup].
func NewLogHandler(p log.LoggerProvider) slog.Handler {
	return &logHandler{logger: p.Logger(proxyScope)}
}

type logHandler struct {
	logger log.Logger
	// attrs are the attributes from WithAttrs and the groups from
	// WithGroup, outermost first. groups[i] is the attributes of the group
	// opened at level i, with level 0 the top level.
	groups []openGroup
}

type openGroup struct {
	name  string // empty at the top level
	attrs []attribute.KeyValue
}

func (h *logHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.logger.Enabled(ctx, log.EnabledParameters{Severity: severity(level)})
}

func (h *logHandler) Handle(ctx context.Context, r slog.Record) error {
	var rec log.Record
	rec.SetTimestamp(r.Time)
	rec.SetObservedTimestamp(time.Now())
	rec.SetSeverity(severity(r.Level))
	rec.SetSeverityText(r.Level.String())
	rec.SetBody(attribute.StringValue(r.Message))

	// The record's own attributes belong to the innermost open group.
	own := make([]attribute.KeyValue, 0, r.NumAttrs())
	r.Attrs(func(a slog.Attr) bool {
		own = appendAttr(own, a, &rec)
		return true
	})
	if len(h.groups) == 0 {
		rec.AddAttributes(own...)
	} else {
		rec.AddAttributes(h.nest(own)...)
	}
	h.logger.Emit(ctx, rec)
	return nil
}

// nest wraps own, the record's attributes, in the open groups and returns the
// top-level attributes.
func (h *logHandler) nest(own []attribute.KeyValue) []attribute.KeyValue {
	inner := own
	for _, g := range slices.Backward(h.groups) {
		kvs := append(slices.Clip(g.attrs), inner...)
		if g.name == "" {
			return kvs
		}
		if len(kvs) == 0 {
			inner = nil // slog drops an empty group
			continue
		}
		inner = []attribute.KeyValue{{Key: attribute.Key(g.name), Value: attribute.MapValue(kvs...)}}
	}
	return inner
}

func (h *logHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	groups := h.cloneGroups()
	if len(groups) == 0 {
		groups = []openGroup{{}}
	}
	last := &groups[len(groups)-1]
	for _, a := range attrs {
		last.attrs = appendAttr(last.attrs, a, nil)
	}
	return &logHandler{logger: h.logger, groups: groups}
}

func (h *logHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	groups := h.cloneGroups()
	if len(groups) == 0 {
		groups = []openGroup{{}}
	}
	return &logHandler{logger: h.logger, groups: append(groups, openGroup{name: name})}
}

// cloneGroups copies the groups so that handlers derived from h do not share
// the attribute slices they append to.
func (h *logHandler) cloneGroups() []openGroup {
	out := make([]openGroup, len(h.groups), len(h.groups)+1)
	for i, g := range h.groups {
		out[i] = openGroup{name: g.name, attrs: slices.Clip(g.attrs)}
	}
	return out
}

// severity maps a slog level to an OpenTelemetry severity number: Info is 9
// and each level step of 4 is a severity step of 4, from TRACE (1) to
// FATAL4 (24).
func severity(l slog.Level) log.Severity {
	return log.Severity(min(max(int(l)+9, 1), 24))
}

// appendAttr converts a and appends it to kvs. An error value also sets the
// record's error, when rec is not nil and has none.
func appendAttr(kvs []attribute.KeyValue, a slog.Attr, rec *log.Record) []attribute.KeyValue {
	a.Value = a.Value.Resolve()
	if a.Equal(slog.Attr{}) {
		return kvs // slog ignores empty attributes
	}
	if a.Value.Kind() == slog.KindGroup {
		group := a.Value.Group()
		if len(group) == 0 {
			return kvs
		}
		if a.Key == "" { // an inline group
			for _, g := range group {
				kvs = appendAttr(kvs, g, rec)
			}
			return kvs
		}
		inner := make([]attribute.KeyValue, 0, len(group))
		for _, g := range group {
			inner = appendAttr(inner, g, rec)
		}
		return append(kvs, attribute.KeyValue{Key: attribute.Key(a.Key), Value: attribute.MapValue(inner...)})
	}
	if rec != nil && rec.Err() == nil && a.Value.Kind() == slog.KindAny {
		if err, ok := a.Value.Any().(error); ok {
			rec.SetErr(err)
		}
	}
	return append(kvs, attribute.KeyValue{Key: attribute.Key(a.Key), Value: value(a.Value)})
}

func value(v slog.Value) attribute.Value {
	switch v.Kind() {
	case slog.KindString:
		return attribute.StringValue(v.String())
	case slog.KindInt64:
		return attribute.Int64Value(v.Int64())
	case slog.KindUint64:
		u := v.Uint64()
		if u > 1<<63-1 {
			return attribute.StringValue(fmt.Sprint(u))
		}
		return attribute.Int64Value(int64(u))
	case slog.KindFloat64:
		return attribute.Float64Value(v.Float64())
	case slog.KindBool:
		return attribute.BoolValue(v.Bool())
	case slog.KindDuration:
		return attribute.StringValue(v.Duration().String())
	case slog.KindTime:
		return attribute.StringValue(v.Time().Format(time.RFC3339Nano))
	}
	switch x := v.Any().(type) {
	case error:
		return attribute.StringValue(x.Error())
	case fmt.Stringer:
		return attribute.StringValue(x.String())
	case encoding.TextMarshaler:
		if b, err := x.MarshalText(); err == nil {
			return attribute.StringValue(string(b))
		}
	case []byte:
		return attribute.ByteSliceValue(x)
	case []string:
		return attribute.StringSliceValue(x)
	}
	return attribute.StringValue(fmt.Sprintf("%+v", v.Any()))
}

// LogHandler returns a handler that passes each record to next and also
// emits it with the logger provider of the instruments, when they have one:
// that of [Setup] with Config.Logs, or of [WithLoggerProvider]. Without one
// it returns next. next decides which levels are enabled for both.
//
//	logger := slog.New(ins.LogHandler(handler))
//
// Records reach the provider before any middleware inside next runs, so the
// trace_id and span_id that [LogMiddleware] adds for console output are not
// repeated as attributes: the provider takes the span from the context.
func (ins *Instruments) LogHandler(next slog.Handler) slog.Handler {
	if ins.logs == nil {
		return next
	}
	return &teeHandler{next: next, otel: NewLogHandler(ins.logs)}
}

type teeHandler struct {
	next, otel slog.Handler
}

func (h *teeHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h *teeHandler) Handle(ctx context.Context, r slog.Record) error {
	var err error
	if h.otel.Enabled(ctx, r.Level) {
		err = h.otel.Handle(ctx, r)
	}
	if e := h.next.Handle(ctx, r); e != nil {
		return e
	}
	return err
}

func (h *teeHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &teeHandler{next: h.next.WithAttrs(attrs), otel: h.otel.WithAttrs(attrs)}
}

func (h *teeHandler) WithGroup(name string) slog.Handler {
	return &teeHandler{next: h.next.WithGroup(name), otel: h.otel.WithGroup(name)}
}
