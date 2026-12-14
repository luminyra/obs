package telemetry

import (
	"context"
	"errors"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

func TestStartJobStartsARootSpan(t *testing.T) {
	ins, spans, _ := recorded(t)
	ctx, end := ins.StartJob(context.Background(), "catalog.sync", attribute.Int("records", 3))
	if !trace.SpanFromContext(ctx).IsRecording() {
		t.Fatal("the context does not carry the job's span")
	}
	end(nil)

	ended := spans.Ended()
	if len(ended) != 1 {
		t.Fatalf("spans = %d, want 1", len(ended))
	}
	s := ended[0]
	if s.Name() != "catalog.sync" || s.Parent().IsValid() || len(s.Links()) != 0 {
		t.Errorf("span %q, parent %v, links %d; want a root without links", s.Name(), s.Parent(), len(s.Links()))
	}
	if s.Status().Code != codes.Unset || len(s.Events()) != 0 {
		t.Errorf("status %v, events %d; want unset and none", s.Status(), len(s.Events()))
	}
	if got := s.Attributes(); len(got) != 1 || got[0] != attribute.Int("records", 3) {
		t.Errorf("attributes = %v", got)
	}
	if s.InstrumentationScope().Name != "github.com/luminyra/obs/telemetry" {
		t.Errorf("scope = %q", s.InstrumentationScope().Name)
	}
}

func TestStartJobLinksTheSpanOfTheCaller(t *testing.T) {
	ins, spans, _ := recorded(t)
	ctx, caller := ins.tracerProvider().Tracer("test").Start(context.Background(), "POST /reload")
	_, end := ins.StartJob(ctx, "config.reload")
	end(errors.New("bad config"))
	caller.End()

	s := spans.Ended()[0]
	if s.Name() != "config.reload" {
		t.Fatalf("first ended span = %q", s.Name())
	}
	if s.Parent().IsValid() || s.SpanContext().TraceID() == caller.SpanContext().TraceID() {
		t.Error("the job's span continues the caller's trace")
	}
	if links := s.Links(); len(links) != 1 || links[0].SpanContext.SpanID() != caller.SpanContext().SpanID() {
		t.Errorf("links = %v, want the caller's span", links)
	}
	if s.Status() != (sdktrace.Status{Code: codes.Error, Description: "bad config"}) {
		t.Errorf("status = %v", s.Status())
	}
	if ev := s.Events(); len(ev) != 1 || ev[0].Name != "exception" {
		t.Errorf("events = %v, want the recorded error", ev)
	}
}
