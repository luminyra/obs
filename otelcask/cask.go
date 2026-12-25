package otelcask

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/luminyra/cask"
	"github.com/luminyra/errs"
	"github.com/luminyra/obs/telemetry"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.45.0"
	"go.opentelemetry.io/otel/semconv/v1.45.0/dbconv"
	"go.opentelemetry.io/otel/trace"
)

const caskScope = "github.com/luminyra/obs/otelcask"

// durationBuckets are the bucket boundaries, in seconds, that the database
// semantic conventions advise. The SDK's defaults are meant for milliseconds.
var durationBuckets = []float64{0.001, 0.005, 0.01, 0.05, 0.1, 0.5, 1, 5, 10}

// Hook traces and measures cask statements with the database semantic
// conventions with the providers of ins. The span includes SQL text as supplied by cask and the
// batch size. The duration histogram omits both, so that its time series stay
// bounded by system, operation, table and error type. A query that finds no row is not an error.
func Hook(ins *telemetry.Instruments) cask.Hook {
	tracer := ins.TracerProvider().Tracer(caskScope)
	duration, err := dbconv.NewClientOperationDuration(ins.MeterProvider().Meter(caskScope),
		metric.WithExplicitBucketBoundaries(durationBuckets...))
	if err != nil {
		otel.Handle(err)
	}
	calls := &callCache{calls: make(map[callKey]*call)}
	return func(ctx context.Context, stmt cask.Statement) (context.Context, func(error)) {
		key := callKey{system: stmt.System, keyword: keyword(stmt), table: stmt.Table}
		c := calls.get(key)
		opts := c.span
		// The batch size goes on the span only: every distinct value would
		// start a new duration time series.
		// Following the conventions, it is set only for a batch of two or more.
		if stmt.Rows > 1 {
			opts = append(opts, trace.WithAttributes(semconv.DBOperationBatchSize(stmt.Rows)))
		}
		ctx, span := tracer.Start(ctx, c.name, opts...)
		if stmt.SQL != "" && span.IsRecording() {
			span.SetAttributes(semconv.DBQueryText(stmt.SQL))
		}
		start := time.Now()
		return ctx, func(err error) {
			record := c.record
			if err != nil && !errors.Is(err, cask.ErrNotFound) {
				key.errorType = caskErrorType(err)
				record = calls.get(key).record
				span.SetStatus(codes.Error, "")
				span.SetAttributes(semconv.ErrorTypeKey.String(key.errorType))
			}
			duration.Float64Histogram.Record(ctx, time.Since(start).Seconds(), record...)
			span.End()
		}
	}
}

// callKey selects the attributes of a statement's metrics. errorType is
// empty for a statement that did not fail.
type callKey struct{ system, keyword, table, errorType string }

// call holds what every statement with the same callKey shares, so that
// tracing one does not build it again.
type call struct {
	name   string // of the span
	span   []trace.SpanStartOption
	record []metric.RecordOption
}

// maxCalls bounds a callCache. A program has far fewer tables; one that makes
// up table names builds the attributes of the others each time.
const maxCalls = 1024

type callCache struct {
	mu    sync.RWMutex
	calls map[callKey]*call
}

func (cc *callCache) get(key callKey) *call {
	cc.mu.RLock()
	c := cc.calls[key]
	cc.mu.RUnlock()
	if c != nil {
		return c
	}
	key.keyword = strings.Clone(key.keyword) // part of the SQL, which the cache must not keep
	c = newCall(key)
	cc.mu.Lock()
	defer cc.mu.Unlock()
	if len(cc.calls) < maxCalls {
		cc.calls[key] = c
	}
	return c
}

func newCall(key callKey) *call {
	op := strings.ToUpper(key.keyword)
	attrs := []attribute.KeyValue{semconv.DBSystemNameKey.String(key.system), semconv.DBOperationName(op)}
	if key.table != "" {
		attrs = append(attrs, semconv.DBCollectionName(key.table))
	}
	c := &call{name: operationName(op, key.table), span: slices.Clip([]trace.SpanStartOption{
		trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(slices.Clone(attrs)...),
	})}
	if key.errorType != "" {
		attrs = append(attrs, semconv.ErrorTypeKey.String(key.errorType))
	}
	c.record = []metric.RecordOption{metric.WithAttributeSet(attribute.NewSet(attrs...))}
	return c
}

// caskErrorType returns the cask error code, such as CASK_CONFLICT, or the
// SQLSTATE reported by PostgreSQL drivers, or _OTHER.
func caskErrorType(err error) string {
	if code, ok := errs.Code.From(err); ok {
		return code
	}
	if state, ok := errors.AsType[interface {
		error
		SQLState() string
	}](err); ok && state.SQLState() != "" {
		return state.SQLState()
	}
	return "_OTHER"
}

// keyword returns the first word of the SQL of stmt as it is written, or the
// operation of cask for a transaction, a migration or a statement without one.
func keyword(stmt cask.Statement) string {
	switch stmt.Op {
	case "begin", "commit", "rollback", "migrate":
		return stmt.Op
	}
	sql := strings.TrimSpace(stmt.SQL)
	for {
		switch {
		case strings.HasPrefix(sql, "--"), strings.HasPrefix(sql, "#"):
			if end := strings.IndexAny(sql, "\r\n"); end >= 0 {
				sql = sql[end:]
			} else {
				sql = ""
			}
		case strings.HasPrefix(sql, "/*"):
			sql = afterSQLComment(sql[2:], stmt.System == "postgresql")
		default:
			i := strings.IndexFunc(sql, func(r rune) bool {
				return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z')
			})
			if i > 0 {
				return sql[:i]
			}
			if i < 0 && sql != "" {
				return sql
			}
			return stmt.Op
		}
		sql = strings.TrimSpace(sql)
	}
}

func operationName(op, table string) string {
	if table == "" {
		return op
	}
	return op + " " + table
}

func afterSQLComment(sql string, nested bool) string {
	depth := 1
	for i := 0; i+1 < len(sql); i++ {
		switch sql[i : i+2] {
		case "/*":
			if nested {
				depth++
				i++
			}
		case "*/":
			depth--
			if depth == 0 {
				return sql[i+2:]
			}
			i++
		}
	}
	return ""
}
