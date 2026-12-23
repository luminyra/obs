package telemetry_test

import (
	"errors"
	"testing"

	"github.com/luminyra/obs/telemetry"
)

func TestEnd(t *testing.T) {
	cause := errors.New("boom")
	for _, tt := range []struct {
		name     string
		run      func() error
		want     string
		panicked any
	}{
		{"success", func() error { return nil }, "", nil},
		{"error", func() error { return cause }, "boom", nil},
		{"panic with an error", func() error { panic(cause) }, "panic: boom", cause},
		{"panic with a value", func() error { panic("lost") }, "panic: lost", "lost"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var got []error
			defer func() {
				if v := recover(); v != tt.panicked {
					t.Errorf("recovered %v, want %v", v, tt.panicked)
				}
				if len(got) != 1 || tt.want == "" && got[0] != nil || tt.want != "" && (got[0] == nil || got[0].Error() != tt.want) {
					t.Fatalf("end got %v", got)
				}
				if errors.Is(got[0], telemetry.ErrPanic) != (tt.panicked != nil) || errors.Is(got[0], cause) != (tt.name == "error" || tt.panicked == cause) {
					t.Errorf("wrong chain in %v", got[0])
				}
			}()
			_ = func() (err error) {
				defer telemetry.End(func(err error) { got = append(got, err) }, &err)
				return tt.run()
			}()
		})
	}
}
