package telemetry

import (
	"errors"
	"testing"

	"github.com/luminyra/cask"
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
		if got := databaseOperation(cask.Statement{System: tc.system, Op: "query", SQL: tc.sql}); got != tc.want {
			t.Errorf("%s %q: %s, want %s", tc.system, tc.sql, got, tc.want)
		}
	}
}

func TestCaskHook(t *testing.T) {
	ins, spans, reader := recorded(t)
	ctx, parent := ins.tracerProvider().Tracer("test").Start(t.Context(), "request")
	defer parent.End()
	hook := ins.CaskHook()
	query := "/* batch */ -- insert\ninsert INTO users (name) VALUES ($1), ($2)"
	for _, tc := range []struct {
		stmt cask.Statement
		name string
		err  error
	}{
		{cask.Statement{System: "postgresql", Op: "insert_all", Table: "users", SQL: query, Rows: 2}, "INSERT users", errors.New("query failed")},
		{cask.Statement{System: "postgresql", Op: "query", Table: "users", SQL: "/* outer /* inner */ still comment */ -- line\rSELECT"}, "SELECT users", nil},
		{cask.Statement{System: "sqlite", Op: "begin", SQL: "BEGIN IMMEDIATE"}, "BEGIN", nil},
		{cask.Statement{System: "sqlite", Op: "commit"}, "COMMIT", nil},
		{cask.Statement{System: "mysql", Op: "rollback"}, "ROLLBACK", nil},
		{cask.Statement{System: "mysql", Op: "migrate", SQL: "1_create.sql"}, "MIGRATE", nil},
		{cask.Statement{System: "mysql", Op: "exec", SQL: "# comment only"}, "EXEC", nil},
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
			if tc.err != nil {
				if got, _ := attrs.Value("db.operation.batch.size"); got.AsInt64() != 2 {
					t.Fatalf("batch size = %v", got)
				}
				if got, _ := attrs.Value("error.type"); got.AsString() != "*errors.errorString" ||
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
	var foundError bool
	for _, scope := range metrics.ScopeMetrics {
		for _, m := range scope.Metrics {
			if m.Name != "db.client.operation.duration" || m.Unit != "s" {
				t.Fatalf("unexpected metric %s (%s)", m.Name, m.Unit)
			}
			for _, point := range m.Data.(metricdata.Histogram[float64]).DataPoints {
				count += point.Count
				if point.Attributes.HasValue("db.query.text") || point.Sum < 0 {
					t.Fatalf("unexpected measurement %+v", point)
				}
				if point.Attributes.HasValue("error.type") {
					op, _ := point.Attributes.Value("db.operation.name")
					table, _ := point.Attributes.Value("db.collection.name")
					foundError = op.AsString() == "INSERT" && table.AsString() == "users"
				}
			}
		}
	}
	if count != 7 || !foundError {
		t.Fatalf("duration samples = %d, error sample found = %t", count, foundError)
	}
}
