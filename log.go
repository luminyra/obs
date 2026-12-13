package obs

import (
	"context"
	"log/slog"
	"slices"

	"github.com/luminyra/coll"
)

// An AttrFunc returns the attributes that ctx carries, such as a tenant or
// trace ID. It returns nil when ctx carries none. An AttrFunc must be safe
// for concurrent use.
type AttrFunc func(ctx context.Context) []slog.Attr

// LogMiddleware returns slog middleware that adds the attributes of each
// attrs function to every record, evaluated with the record's context. The
// middleware composes with [github.com/luminyra/sl.Chain].
//
// The attributes are added at the top level of the record even when the
// logger has open groups, so log backends can index them under one name.
// When two attributes share a key, the first wins: an attribute set by the
// caller at the top level, through Logger.With before any group or in the
// logging call outside groups, takes precedence over a context attribute,
// and an earlier attrs function takes precedence over a later one.
//
// A record with no context attributes passes through unchanged. Inside a
// group the middleware rebuilds the handler chain for each record that has
// context attributes, which costs a few allocations per bound attribute.
func LogMiddleware(attrs ...AttrFunc) func(slog.Handler) slog.Handler {
	attrs = slices.Clone(attrs)
	return func(next slog.Handler) slog.Handler {
		return &logHandler{root: next, next: next, attrs: attrs}
	}
}

// NewHandler wraps h with [LogMiddleware]. It is shorthand for
// obs.LogMiddleware(attrs...)(h).
func NewHandler(h slog.Handler, attrs ...AttrFunc) slog.Handler {
	return LogMiddleware(attrs...)(h)
}

// logHandler keeps the handler as it was before the first WithGroup and the
// calls made after it, so that context attributes can be added outside the
// groups by replaying those calls.
type logHandler struct {
	root   slog.Handler // next before the first WithGroup
	next   slog.Handler // root with every later call applied
	replay []func(slog.Handler) slog.Handler
	attrs  []AttrFunc
	keys   []string // top-level keys bound before the first WithGroup
}

func (h *logHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h *logHandler) Handle(ctx context.Context, record slog.Record) error {
	if len(h.attrs) == 0 {
		return h.next.Handle(ctx, record)
	}
	attrCtx := ctx
	if attrCtx == nil {
		// Logging methods without a context pass nil; attrs functions
		// always receive a usable context.
		attrCtx = context.Background()
	}
	// A plain loop: this runs for every record, and there are usually only
	// one or two attributes.
	var added []slog.Attr
	for _, fn := range h.attrs {
		for _, a := range fn(attrCtx) {
			if !slices.ContainsFunc(added, func(b slog.Attr) bool { return b.Key == a.Key }) && !h.taken(a.Key, record) {
				added = append(added, a)
			}
		}
	}
	if len(added) == 0 {
		return h.next.Handle(ctx, record)
	}
	if len(h.replay) == 0 {
		record = record.Clone()
		record.AddAttrs(added...)
		return h.next.Handle(ctx, record)
	}
	next := h.root.WithAttrs(added)
	for _, apply := range h.replay {
		next = apply(next)
	}
	return next.Handle(ctx, record)
}

// taken reports whether key is already used at the top level of the output.
func (h *logHandler) taken(key string, record slog.Record) bool {
	if slices.Contains(h.keys, key) {
		return true
	}
	if len(h.replay) != 0 {
		return false // the record's own attributes go into the open groups
	}
	found := false
	record.Attrs(func(a slog.Attr) bool {
		found = a.Key == key
		return !found
	})
	return found
}

func (h *logHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 {
		return h
	}
	c := *h
	if len(h.replay) == 0 {
		c.next = h.next.WithAttrs(attrs)
		c.root = c.next
		keys := coll.From(attrs).Map(func(a slog.Attr) string { return a.Key })
		c.keys = slices.AppendSeq(slices.Clip(h.keys), keys.Iter())
	} else {
		// Bind LogValuers once; replay must use the same values as c.next.
		bound := resolveAttrs(attrs)
		apply := func(next slog.Handler) slog.Handler { return next.WithAttrs(slices.Clone(bound)) }
		c.next = apply(h.next)
		c.replay = append(slices.Clip(h.replay), apply)
	}
	return &c
}

func (h *logHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	c := *h
	c.next = h.next.WithGroup(name)
	c.replay = append(slices.Clip(h.replay), func(next slog.Handler) slog.Handler { return next.WithGroup(name) })
	return &c
}

// resolveAttrs returns a copy of attrs with every LogValuer resolved,
// including those nested in groups.
func resolveAttrs(attrs []slog.Attr) []slog.Attr {
	bound := slices.Clone(attrs)
	for i, attr := range bound {
		v := attr.Value.Resolve()
		if v.Kind() == slog.KindGroup {
			v = slog.GroupValue(resolveAttrs(v.Group())...)
		}
		bound[i].Value = v
	}
	return bound
}
