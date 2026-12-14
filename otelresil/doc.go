// Package otelresil records what resil's building blocks do as
// OpenTelemetry metrics, using the meter provider of a
// [telemetry.Instruments]: calls by outcome and rejection reason, breaker
// states and transitions, retries, adaptive limits, CPU usage of a shedder,
// outlier ejections, bans and store errors. It is a separate module so that
// services which use telemetry do not depend on resil.
//
//	m := otelresil.New(ins)
//	breaker, err := m.NewBreaker("payments", resil.BreakerConfig{})
//	payments := m.Guard("payments", breaker)
//	err = payments.Do(ctx, charge) // counted as success, error, timeout or rejected
//
// Every metric carries resil.policy, the name given to the method, so name
// each policy after the dependency it protects. The New methods build the
// policy and observe it for as long as the meter provider lives; use them
// for policies that live as long as the program.
package otelresil
