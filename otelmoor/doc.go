// Package otelmoor records the connections of a moor server as
// OpenTelemetry metrics, using the meter provider of a
// [telemetry.Instruments]: connections open and authenticating, how long
// they last, why they end or are refused, and messages dropped between
// nodes. It is a separate module so that services which use telemetry do
// not depend on moor.
//
//	var server *moor.Server
//	m := otelmoor.New(ins, otelmoor.Config{Stats: func() moor.Stats { return server.Stats() }})
//	server = &moor.Server{Observe: m.Observe /* , ... */}
//
// A program that also logs or tracks presence from moor's events calls
// m.Observe from its own Server.Observe function.
package otelmoor
