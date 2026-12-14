// Package otelmemo records the counters of memo caches as OpenTelemetry
// metrics, using the meter provider of a [telemetry.Instruments]. It is a
// separate module so that services which use telemetry do not depend on
// memo.
//
//	users, err := memo.New(memo.Config[int, User]{Capacity: 10_000, Loader: loadUsers})
//	reg, err := otelmemo.Observe(ins, "users", users)
//
// The metrics are read from [memo.Cache.Stats] when they are collected, so
// recording adds nothing to a cache lookup.
package otelmemo
