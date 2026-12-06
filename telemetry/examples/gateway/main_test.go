package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

func TestGatewaySignals(t *testing.T) {
	t.Setenv("OTEL_SEMCONV_STABILITY_OPT_IN", "")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var output bytes.Buffer
	result, err := run(ctx, &output)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(result.responses, []int{http.StatusOK, http.StatusServiceUnavailable}) {
		t.Fatalf("unexpected HTTP responses: %+v", result.responses)
	}

	type record struct {
		Level   string `json:"level"`
		Message string `json:"msg"`
		TraceID string `json:"trace_id"`
		SpanID  string `json:"span_id"`
	}
	logs := make(map[string]map[string]record)
	decoder := json.NewDecoder(&output)
	for {
		var entry record
		if err := decoder.Decode(&entry); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if logs[entry.TraceID] == nil {
			logs[entry.TraceID] = make(map[string]record)
		}
		if _, duplicate := logs[entry.TraceID][entry.Message]; duplicate {
			t.Fatalf("duplicate log: %+v", entry)
		}
		logs[entry.TraceID][entry.Message] = entry
	}
	if len(logs) != 2 || len(result.spans) != 6 {
		t.Fatalf("got %d logged trace IDs and %d spans, want 2 and 6", len(logs), len(result.spans))
	}

	for _, tt := range []struct {
		message string
		level   string
		want    codes.Code
	}{
		{message: "health check passed", level: "INFO", want: codes.Unset},
		{message: "health check failed", level: "ERROR", want: codes.Error},
	} {
		t.Run(tt.message, func(t *testing.T) {
			var records map[string]record
			for _, group := range logs {
				if _, ok := group[tt.message]; ok {
					records = group
					break
				}
			}
			access, service := records["http request"], records[tt.message]
			if len(records) != 2 || access.Level != tt.level || service.Level != tt.level ||
				access.TraceID == "" || access.TraceID != service.TraceID {
				t.Fatalf("uncorrelated logs: %+v", records)
			}

			var edge, client, backend sdktrace.ReadOnlySpan
			for _, span := range result.spans {
				if span.SpanContext().TraceID().String() != access.TraceID {
					continue
				}
				if span.Status().Code != tt.want {
					t.Errorf("span %s status = %s, want %s", span.Name(), span.Status().Code, tt.want)
				}
				switch {
				case span.Name() == http.MethodGet+" "+healthRoute && span.SpanKind() == trace.SpanKindServer:
					edge = span
				case span.Name() == "grpc.health.v1.Health/Check" && span.SpanKind() == trace.SpanKindClient:
					client = span
				case span.Name() == "grpc.health.v1.Health/Check" && span.SpanKind() == trace.SpanKindServer:
					backend = span
				default:
					t.Errorf("unexpected span: %s %s", span.SpanKind(), span.Name())
				}
			}
			if edge == nil || client == nil || backend == nil {
				t.Fatal("missing HTTP server, gRPC client or gRPC server span")
			}
			if client.Parent().SpanID() != edge.SpanContext().SpanID() ||
				backend.Parent().SpanID() != client.SpanContext().SpanID() ||
				access.SpanID != edge.SpanContext().SpanID().String() ||
				service.SpanID != backend.SpanContext().SpanID().String() {
				t.Fatal("invalid span parents or log span IDs")
			}
			if tt.want == codes.Error {
				if access.TraceID != "4bf92f3577b34da6a3ce929d0e0e4736" ||
					edge.Parent().SpanID().String() != "00f067aa0ba902b7" || !edge.Parent().IsRemote() {
					t.Fatal("inbound traceparent was lost")
				}
			} else if edge.Parent().IsValid() {
				t.Fatal("request without traceparent had a parent span")
			}
		})
	}

	assertHTTPMetrics(t, result.metrics)
	assertRPCMetrics(t, result.metrics)
}

func histogramPoints(metrics metricdata.ResourceMetrics, name string) []metricdata.HistogramDataPoint[float64] {
	for _, scope := range metrics.ScopeMetrics {
		for _, metric := range scope.Metrics {
			if histogram, ok := metric.Data.(metricdata.Histogram[float64]); ok && metric.Name == name {
				return histogram.DataPoints
			}
		}
	}
	return nil
}

func assertHTTPMetrics(t *testing.T, metrics metricdata.ResourceMetrics) {
	t.Helper()
	statuses := make(map[int64]uint64)
	for _, point := range histogramPoints(metrics, "http.server.request.duration") {
		route, _ := point.Attributes.Value(attribute.Key("http.route"))
		if route.AsString() != healthRoute {
			t.Errorf("unexpected route label: %s", route.AsString())
		}
		for _, key := range []attribute.Key{"trace_id", "span_id", "url.path", "url.query"} {
			if point.Attributes.HasValue(key) {
				t.Errorf("high-cardinality label %s present", key)
			}
		}
		status, _ := point.Attributes.Value(attribute.Key("http.response.status_code"))
		statuses[status.AsInt64()] += point.Count
	}
	if len(statuses) != 2 || statuses[200] != 1 || statuses[503] != 1 {
		t.Errorf("HTTP counts = %v, want one success and one failure", statuses)
	}
}

func assertRPCMetrics(t *testing.T, metrics metricdata.ResourceMetrics) {
	t.Helper()
	for _, name := range []string{"rpc.client.call.duration", "rpc.server.call.duration"} {
		statuses := make(map[string]uint64)
		for _, point := range histogramPoints(metrics, name) {
			method, _ := point.Attributes.Value(attribute.Key("rpc.method"))
			if method.AsString() != "grpc.health.v1.Health/Check" {
				t.Errorf("unexpected RPC method label: %s", method.AsString())
			}
			status, _ := point.Attributes.Value(attribute.Key("rpc.response.status_code"))
			statuses[status.AsString()] += point.Count
		}
		if len(statuses) != 2 || statuses["OK"] != 1 || statuses["UNAVAILABLE"] != 1 {
			t.Errorf("%s counts = %v, want one success and one failure", name, statuses)
		}
	}
}
