// Package safe turns a panic in one piece of work into an error, so one
// broken file or answer costs that item and not the server with every other
// request in it.
package safe

import (
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
)

// ErrPanic is wrapped by the error of work that panicked.
var ErrPanic = errors.New("internal fault")

// Do runs f. A panic is logged with its stack and returned as an error.
func Do(log *slog.Logger, what string, f func() error) (err error) {
	defer func() {
		if v := recover(); v != nil {
			if log == nil {
				log = slog.Default()
			}
			log.Error("panic", "in", what, "panic", fmt.Sprint(v), "stack", string(debug.Stack()))
			err = fmt.Errorf("%s: %w", what, ErrPanic)
		}
	}()
	return f()
}
