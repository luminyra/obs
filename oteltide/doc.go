// Package oteltide records the transitions of tide processes with
// OpenTelemetry, using the providers of a [telemetry.Instruments]. It is a
// separate module so that services which use telemetry do not depend on
// tide.
//
//	engine, err := tide.New(store, tide.Config{Observe: oteltide.Observe(ins, nil)})
//
// Each committed transition is counted, by kind, event, states and trigger,
// and added as an event to the span of the context that made it, such as
// the span of the request that fired a signal. Trace the sweeper with
// github.com/luminyra/obs/oteltick, so that the transitions it fires on
// deadlines and expired leases land on a span too:
//
//	scheduler.Add(oteltick.Job(ins, engine.SweepJob(time.Second)))
package oteltide
