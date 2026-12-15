// Package otelhail traces and measures hail webhook deliveries with
// OpenTelemetry, using the providers and propagator of a
// [telemetry.Instruments]. It is a separate module so that services which
// use telemetry do not depend on hail.
//
// Carry the trace context of the change that enqueued an event to its
// delivery, trace each attempt, and count what came of each event:
//
//	queue, err := hail.NewQueue(db, hail.QueueConfig{Inject: otelhail.Inject(ins)})
//	dispatcher, err := hail.NewDispatcher(queue, resolver, hail.DispatcherConfig{
//		Extract:    otelhail.Extract(ins),
//		Middleware: []hail.Middleware{otelhail.Middleware(ins)},
//		OnOutcome:  otelhail.OnOutcome(ins, nil),
//	})
//
// Tenants and event IDs go on spans only, never on metrics, which keeps
// the number of series independent of the number of tenants.
package otelhail
