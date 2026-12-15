package otelhail

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"

	"github.com/luminyra/hail"
	"github.com/luminyra/obs/telemetry"
)

type refusingMeter struct{ noop.Meter }

func (refusingMeter) Int64Counter(string, ...metric.Int64CounterOption) (metric.Int64Counter, error) {
	return nil, errors.New("refused")
}

func (refusingMeter) Float64Histogram(string, ...metric.Float64HistogramOption) (metric.Float64Histogram, error) {
	return nil, errors.New("refused")
}

type refusingProvider struct{ noop.MeterProvider }

func (refusingProvider) Meter(string, ...metric.MeterOption) metric.Meter { return refusingMeter{} }

// refused counts the errors given to the global error handler while f runs.
func refused(t *testing.T, f func()) int {
	t.Helper()
	var n atomic.Int32
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(error) { n.Add(1) }))
	defer otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) { t.Log(err) }))
	f()
	return int(n.Load())
}

func TestOnOutcomeRefusedInstruments(t *testing.T) {
	ins := telemetry.New(telemetry.WithMeterProvider(refusingProvider{}))
	if n := refused(t, func() {
		OnOutcome(ins, nil)(t.Context(), hail.Outcome{Event: hail.Event{CreatedAt: time.Now()}, Result: hail.Delivered, Attempt: 1})
	}); n != 3 {
		t.Errorf("reported %d errors, want 3", n)
	}
}

func TestErrorTypeCanceled(t *testing.T) {
	if got := errorType(context.Canceled); got != "context.Canceled" {
		t.Errorf("errorType = %q", got)
	}
}
