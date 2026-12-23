package oteltick

import (
	"context"
	"time"

	"github.com/luminyra/obs/telemetry"
	"github.com/luminyra/tick"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"
)

const scope = "github.com/luminyra/obs/oteltick"

// Attribute keys of the metrics and spans.
const (
	// JobKey is the job's name, or for a stored entry its handler's name.
	JobKey = attribute.Key("tick.job")
	// OutcomeKey is what came of an occurrence: succeeded, failed,
	// timed_out, canceled, overlapped or claimed_elsewhere.
	OutcomeKey = attribute.Key("tick.outcome")
	// EntryKey is the ID of a stored entry. It is set on spans only: an
	// entry ID would give metrics a series per entry.
	EntryKey = attribute.Key("tick.entry")
	// ScheduledKey is the scheduled instant of the run, on spans, in
	// RFC 3339 with nanoseconds.
	ScheduledKey = attribute.Key("tick.scheduled")
)

var outcomes = [...]string{
	tick.Succeeded:        "succeeded",
	tick.Failed:           "failed",
	tick.TimedOut:         "timed_out",
	tick.Canceled:         "canceled",
	tick.Overlapped:       "overlapped",
	tick.ClaimedElsewhere: "claimed_elsewhere",
}

// OutcomeName returns the value of OutcomeKey for o, or "unknown".
func OutcomeName(o tick.Outcome) string {
	if o < 0 || int(o) >= len(outcomes) {
		return "unknown"
	}
	return outcomes[o]
}

// Boundaries of the duration histograms, in seconds: jobs run from
// milliseconds to an hour.
var buckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120, 300, 600, 1800, 3600}

// Observe returns a callback for [tick.Scheduler.Observe] that records each
// event with the meter provider of ins, then passes it to next unless next
// is nil:
//
//	tick.runs          {run}  counter, every occurrence, by tick.outcome
//	tick.run.duration  s      histogram, time spent in Run, by tick.outcome
//	tick.run.delay     s      histogram, from the scheduled instant to the start of Run
//
// Every metric carries tick.job. Only occurrences that started Run have a
// duration and a delay. A growing delay means the scheduler cannot keep up,
// such as with MaxConcurrent too low, or that a durable job is catching up.
// Like Scheduler.Observe, the callback is synchronous and cheap.
func Observe(ins *telemetry.Instruments, next func(tick.Event)) func(tick.Event) {
	m := ins.MeterProvider().Meter(scope)
	runs, err := m.Int64Counter("tick.runs", metric.WithUnit("{run}"),
		metric.WithDescription("Scheduled occurrences, by outcome."))
	if handle(err) {
		runs = noop.Int64Counter{}
	}
	duration, err := m.Float64Histogram("tick.run.duration", metric.WithUnit("s"),
		metric.WithDescription("Time spent in a job's Run, by outcome."), metric.WithExplicitBucketBoundaries(buckets...))
	if handle(err) {
		duration = noop.Float64Histogram{}
	}
	delay, err := m.Float64Histogram("tick.run.delay", metric.WithUnit("s"),
		metric.WithDescription("Time from an occurrence's scheduled instant to the start of its Run."), metric.WithExplicitBucketBoundaries(buckets...))
	if handle(err) {
		delay = noop.Float64Histogram{}
	}
	return func(e tick.Event) {
		ctx := context.Background()
		job := JobKey.String(e.Job)
		withOutcome := metric.WithAttributeSet(attribute.NewSet(job, OutcomeKey.String(OutcomeName(e.Outcome))))
		runs.Add(ctx, 1, withOutcome)
		if !e.Started.IsZero() {
			duration.Record(ctx, e.Duration.Seconds(), withOutcome)
			delay.Record(ctx, max(e.Started.Sub(e.Scheduled), 0).Seconds(), metric.WithAttributeSet(attribute.NewSet(job)))
		}
		if next != nil {
			next(e)
		}
	}
}

// handle reports an instrument that could not be created to the global
// error handler and reports whether there was one, so that the caller
// records nothing with it.
func handle(err error) bool {
	if err != nil {
		otel.Handle(err)
	}
	return err != nil
}

// Job returns job with its Run traced: each run is a span named after the
// job, the root of a trace of its own, as [telemetry.Instruments.StartJob]
// describes, with tick.job and tick.scheduled. An error that Run returns,
// or a panic in it, sets the span's status to Error. A job with a nil Run is
// returned as it is, so that Scheduler.Add reports it.
func Job(ins *telemetry.Instruments, job tick.Job) tick.Job {
	if job.Run == nil {
		return job
	}
	run, name := job.Run, job.Name
	job.Run = func(ctx context.Context) (err error) {
		ctx, end := ins.StartJob(ctx, name, attrs(ctx, name, "")...)
		defer telemetry.End(end, &err)
		return run(ctx)
	}
	return job
}

// Handler returns h with its Run traced as [Job] traces a job's, with the
// span named after the handler and carrying the entry's ID in tick.entry.
// Register it under the same name:
//
//	s.Handle("reminder", oteltick.Handler(ins, "reminder", h))
func Handler(ins *telemetry.Instruments, name string, h tick.Handler) tick.Handler {
	if h.Run == nil {
		return h
	}
	run := h.Run
	h.Run = func(ctx context.Context, f tick.Firing) (err error) {
		ctx, end := ins.StartJob(ctx, name, attrs(ctx, name, f.Entry.ID)...)
		defer telemetry.End(end, &err)
		return run(ctx, f)
	}
	return h
}

func attrs(ctx context.Context, job, entry string) []attribute.KeyValue {
	out := []attribute.KeyValue{JobKey.String(job)}
	if at, ok := tick.Scheduled(ctx); ok {
		out = append(out, ScheduledKey.String(at.UTC().Format(time.RFC3339Nano)))
	}
	if entry != "" {
		out = append(out, EntryKey.String(entry))
	}
	return out
}
