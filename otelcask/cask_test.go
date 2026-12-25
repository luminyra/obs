package otelcask

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/luminyra/cask"
	"github.com/luminyra/errs"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/trace"
)

func TestCaskOperationComments(t *testing.T) {
	for _, tc := range []struct{ system, sql, want string }{
		{"postgresql", "/* outer /* inside */ done */SELECT 1", "SELECT"},
		{"postgresql", "/* outer /* inside */", "QUERY"},
		{"sqlite", "/* /* */SELECT 1", "SELECT"},
		{"mysql", "# comment\r\nUPDATE users SET name = ?", "UPDATE"},
	} {
		if got := keyword(cask.Statement{System: tc.system, Op: "QUERY", SQL: tc.sql}); got != tc.want {
			t.Errorf("%s %q: %s, want %s", tc.system, tc.sql, got, tc.want)
		}
	}
}

// A program that makes up table names must not grow the cache without bound,
// and its statements are still recorded under their own names.
func TestCallCacheIsBounded(t *testing.T) {
	calls := &callCache{calls: make(map[callKey]*call)}
	for i := range maxCalls + 10 {
		table := fmt.Sprint("t", i)
		if c := calls.get(callKey{system: "sqlite", keyword: "select", table: table}); c.name != "SELECT "+table {
			t.Fatalf("name = %q", c.name)
		}
	}
	if len(calls.calls) != maxCalls {
		t.Fatalf("%d entries", len(calls.calls))
	}
}

func TestCaskHook(t *testing.T) {
	ins, spans, reader := recorded(t)
	ctx, parent := ins.TracerProvider().Tracer("test").Start(t.Context(), "request")
	defer parent.End()
	hook := Hook(ins)
	query := "/* batch */ -- insert\ninsert INTO users (name) VALUES ($1), ($2)"
	conflict := errs.Wrap(errors.New("duplicate key"), "cask: users: insert", errs.Code.Attr("CASK_CONFLICT"))
	notFound := errs.Wrap(cask.ErrNotFound, "cask: users: get", errs.Code.Attr("CASK_NOT_FOUND"))
	for _, tc := range []struct {
		stmt     cask.Statement
		name     string
		err      error
		wantType string
	}{
		{cask.Statement{System: "postgresql", Op: "insert_all", Table: "users", SQL: query, Rows: 2}, "INSERT users", conflict, "CASK_CONFLICT"},
		{cask.Statement{System: "postgresql", Op: "query", Table: "users", SQL: "/* outer /* inner */ still comment */ -- line\rSELECT"}, "SELECT users", nil, ""},
		{cask.Statement{System: "postgresql", Op: "get", Table: "users", SQL: "SELECT 1"}, "SELECT users", notFound, ""},
		{cask.Statement{System: "postgresql", Op: "exec", SQL: "SELECT 1/0"}, "SELECT", sqlStateError("22012"), "22012"},
		{cask.Statement{System: "sqlite", Op: "begin", SQL: "BEGIN IMMEDIATE"}, "BEGIN", errors.New("busy"), "_OTHER"},
		{cask.Statement{System: "sqlite", Op: "commit"}, "COMMIT", nil, ""},
		{cask.Statement{System: "mysql", Op: "rollback"}, "ROLLBACK", nil, ""},
		{cask.Statement{System: "mysql", Op: "migrate", SQL: "1_create.sql"}, "MIGRATE", nil, ""},
		{cask.Statement{System: "mysql", Op: "exec", SQL: "# comment only"}, "EXEC", nil, ""},
		{cask.Statement{System: "sqlite", Op: "insert_all", Table: "users", SQL: "INSERT INTO users (name) VALUES (?)", Rows: 1}, "INSERT users", nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			callCtx, done := hook(ctx, tc.stmt)
			before := len(spans.Ended())
			done(tc.err)
			span := spans.Ended()[before]
			if span.Name() != tc.name || span.SpanKind() != trace.SpanKindClient ||
				!span.Parent().Equal(parent.SpanContext()) || !span.SpanContext().Equal(trace.SpanContextFromContext(callCtx)) {
				t.Fatalf("unexpected span %s %v", span.Name(), span.Parent())
			}
			attrs := attribute.NewSet(span.Attributes()...)
			if v, _ := attrs.Value("db.system.name"); v.AsString() != tc.stmt.System {
				t.Fatalf("system = %v", v)
			}
			if v, ok := attrs.Value("db.query.text"); ok != (tc.stmt.SQL != "") || v.AsString() != tc.stmt.SQL {
				t.Fatalf("query = %v", v)
			}
			// A batch of one is no batch: the conventions set the size from two.
			if got, ok := attrs.Value("db.operation.batch.size"); ok != (tc.stmt.Rows > 1) || ok && got.AsInt64() != int64(tc.stmt.Rows) {
				t.Fatalf("batch size = %v", got)
			}
			if tc.wantType != "" {
				if got, _ := attrs.Value("error.type"); got.AsString() != tc.wantType ||
					span.Status().Code != codes.Error || span.Status().Description != "" || len(span.Events()) != 0 {
					t.Fatalf("span error = %v %v", got, span.Status())
				}
			} else if span.Status().Code != codes.Unset {
				t.Fatalf("successful span status = %v", span.Status())
			}
		})
	}
	var metrics metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &metrics); err != nil {
		t.Fatal(err)
	}
	var count uint64
	errorTypes := make(map[string]bool)
	for _, scope := range metrics.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != "db.client.operation.duration" || m.Unit != "s" {
				t.Fatalf("unexpected metric %s (%s)", m.Name, m.Unit)
			}
			for _, point := range m.Data.(metricdata.Histogram[float64]).DataPoints {
				if !slices.Equal(point.Bounds, durationBuckets) {
					t.Fatalf("bounds = %v", point.Bounds)
				}
				count += point.Count
				if point.Attributes.HasValue("db.query.text") || point.Attributes.HasValue("db.operation.batch.size") || point.Sum < 0 {
					t.Fatalf("unexpected measurement %+v", point)
				}
				if kind, ok := point.Attributes.Value("error.type"); ok {
					errorTypes[kind.AsString()] = true
				}
			}
		}
	}
	if count != 10 || len(errorTypes) != 3 || !errorTypes["CASK_CONFLICT"] || !errorTypes["22012"] || !errorTypes["_OTHER"] {
		t.Fatalf("duration samples = %d, error types = %v", count, errorTypes)
	}
}

type sqlStateError string

func (e sqlStateError) Error() string    { return "SQLSTATE " + string(e) }
func (e sqlStateError) SQLState() string { return string(e) }
