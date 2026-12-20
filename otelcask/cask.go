package otelcask

import (
	"context"
	"errors"
	"strings"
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

// Hook traces and measures cask statements with the database semantic
// conventions with the providers of ins. The span includes SQL text as supplied by cask and the
// batch size. The duration histogram omits both, so that its time series stay
// bounded by system, operation, table and error type. A query that finds no row is not an error.
func Hook(ins *telemetry.Instruments) cask.Hook {
	tracer := ins.TracerProvider().Tracer(caskScope)
	duration, err := dbconv.NewClientOperationDuration(ins.MeterProvider().Meter(caskScope))
	if err != nil {
		otel.Handle(err)
	}
	return func(ctx context.Context, stmt cask.Statement) (context.Context, func(error)) {
		op := databaseOperation(stmt)
		attrs := []attribute.KeyValue{semconv.DBSystemNameKey.String(stmt.System), semconv.DBOperationName(op)}
		if stmt.Table != "" {
			attrs = append(attrs, semconv.DBCollectionName(stmt.Table))
		}
		opts := []trace.SpanStartOption{trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(attrs...)}
		// The batch size goes on the span only: every distinct value would
		// start a new duration time series.
		// Following the conventions, it is set only for a batch of two or more.
		if stmt.Rows > 1 {
			opts = append(opts, trace.WithAttributes(semconv.DBOperationBatchSize(stmt.Rows)))
		}
		ctx, span := tracer.Start(ctx, operationName(op, stmt.Table), opts...)
		if stmt.SQL != "" {
			span.SetAttributes(semconv.DBQueryText(stmt.SQL))
		}
		start := time.Now()
		return ctx, func(err error) {
			if err != nil && !errors.Is(err, cask.ErrNotFound) {
				kind := semconv.ErrorTypeKey.String(caskErrorType(err))
				attrs = append(attrs, kind)
				span.SetStatus(codes.Error, "")
				span.SetAttributes(kind)
			}
			duration.Float64Histogram.Record(ctx, time.Since(start).Seconds(), metric.WithAttributes(attrs...))
			span.End()
		}
	}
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

func databaseOperation(stmt cask.Statement) string {
	switch stmt.Op {
	case "begin", "commit", "rollback", "migrate":
		return strings.ToUpper(stmt.Op)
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
				return strings.ToUpper(sql[:i])
			}
			if i < 0 && sql != "" {
				return strings.ToUpper(sql)
			}
			return strings.ToUpper(stmt.Op)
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
