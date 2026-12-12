package ffmpeg

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"time"
)

// StderrTailBytes is how much of stderr Run keeps for logging.
const StderrTailBytes = 4096

// ErrTimeout is returned when a process exceeds its own timeout (as opposed to
// the caller's context being cancelled).
var ErrTimeout = errors.New("ffmpeg: timed out")

// ExitError is returned when the process ran and exited non-zero.
type ExitError struct{ Code int }

func (e *ExitError) Error() string { return fmt.Sprintf("ffmpeg: exit status %d", e.Code) }

// Runner runs ffmpeg/ffprobe with a cap on concurrent processes.
type Runner struct {
	sem chan struct{}
}

// NewRunner returns a Runner allowing at most concurrency processes at once.
func NewRunner(concurrency int) *Runner {
	if concurrency < 1 {
		concurrency = 1
	}
	return &Runner{sem: make(chan struct{}, concurrency)}
}

// Run executes bin with args (never through a shell), with stdin closed, and
// returns stdout and the last StderrTailBytes of stderr. Waiting for a slot does
// not count against timeout.
func (r *Runner) Run(ctx context.Context, bin string, args []string, timeout time.Duration) (stdout, stderrTail []byte, err error) {
	select {
	case r.sem <- struct{}{}:
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
	defer func() { <-r.sem }()

	tctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var out bytes.Buffer
	tail := &tailBuffer{max: StderrTailBytes}
	cmd := exec.CommandContext(tctx, bin, args...)
	cmd.Stdin = nil
	cmd.Stdout = &out
	cmd.Stderr = tail
	cmd.WaitDelay = 2 * time.Second

	runErr := cmd.Run()
	switch {
	case runErr == nil:
		return out.Bytes(), tail.Bytes(), nil
	case ctx.Err() != nil:
		return out.Bytes(), tail.Bytes(), ctx.Err()
	case errors.Is(tctx.Err(), context.DeadlineExceeded):
		return out.Bytes(), tail.Bytes(), ErrTimeout
	}
	var ee *exec.ExitError
	if errors.As(runErr, &ee) {
		return out.Bytes(), tail.Bytes(), &ExitError{Code: ee.ExitCode()}
	}
	return out.Bytes(), tail.Bytes(), runErr // could not start, etc.
}

// tailBuffer keeps only the last max bytes written to it.
type tailBuffer struct {
	max int
	buf []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if len(p) >= t.max {
		t.buf = append(t.buf[:0], p[len(p)-t.max:]...)
		return n, nil
	}
	if over := len(t.buf) + len(p) - t.max; over > 0 {
		t.buf = append(t.buf[:0], t.buf[over:]...)
	}
	t.buf = append(t.buf, p...)
	return n, nil
}

func (t *tailBuffer) Bytes() []byte { return t.buf }
