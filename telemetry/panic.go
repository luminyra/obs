package telemetry

import (
	"errors"
	"fmt"
)

// ErrPanic marks the error that [End] passes for a panic, so that end can
// tell one from an error the function returned.
var ErrPanic = errors.New("panic")

// End ends the span of the function that defers it, also when the function
// panics. It calls end with *err, or, for a panic, with an error that wraps
// ErrPanic and the panic's value, if that is an error, and then panics again
// with the same value. Defer it directly, so that it can recover:
//
//	func run(ctx context.Context) (err error) {
//		ctx, end := ins.StartJob(ctx, "catalog.sync")
//		defer telemetry.End(end, &err)
//		...
//	}
func End(end func(error), err *error) {
	v := recover()
	if v == nil {
		end(*err)
		return
	}
	if cause, ok := v.(error); ok {
		end(fmt.Errorf("%w: %w", ErrPanic, cause))
	} else {
		end(fmt.Errorf("%w: %v", ErrPanic, v))
	}
	panic(v)
}
