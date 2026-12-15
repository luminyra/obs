// Package oteltick traces and measures the jobs of a tick scheduler with
// OpenTelemetry, using the providers of a [telemetry.Instruments]. It is a
// separate module so that services which use telemetry do not depend on
// tick.
//
//	s := &tick.Scheduler{Observe: oteltick.Observe(ins, nil)}
//	s.Add(oteltick.Job(ins, tick.Job{Name: "catalog.sync", Schedule: tick.Every(time.Minute), Run: sync}))
//
// Observe records every occurrence, including those skipped by the overlap
// policy or claimed by another replica, as metrics. Job and Handler give
// each run a span of its own, the root of its own trace, so that a log
// record written during the run carries its trace ID.
package oteltick
