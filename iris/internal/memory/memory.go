// Package memory keeps Iris inside a small server's memory. The hosted VM
// has 944 MB and no swap, and on 2026-12-27 the kernel killed Iris twice in
// three minutes: decoding one 8192x5464 progressive JPEG took 418 MB, two
// were decoded at once, and ffmpeg was cutting beside them. In low-memory
// mode one heavy job runs at a time (Gate), pictures that decode to more
// than DecodeBudget are not decoded, ffmpeg runs in clipcut's low profile,
// and the Go runtime collects garbage before the machine runs out.
package memory

import (
	"context"
	"math"
	"os"
	"runtime/debug"
	"strconv"
	"strings"
)

const (
	// LowBelow is the total memory under which "auto" turns low-memory mode
	// on [DEFAULT 2 GiB].
	LowBelow = 2 << 30
	// DecodeBudget is the most memory one picture may take to decode in
	// low-memory mode [DEFAULT 96 MiB]: a 12-megapixel progressive JPEG, or
	// a 60-megapixel plain one.
	DecodeBudget = 96 << 20
)

// Total is the memory this process may use, in bytes: the machine's, or its
// cgroup's limit when that is lower. 0 when it can't be read (not Linux).
func Total() uint64 {
	return total(os.ReadFile)
}

func total(read func(string) ([]byte, error)) uint64 {
	var t uint64
	if b, err := read("/proc/meminfo"); err == nil {
		for _, line := range strings.Split(string(b), "\n") {
			if f := strings.Fields(line); len(f) >= 2 && f[0] == "MemTotal:" {
				if n, err := strconv.ParseUint(f[1], 10, 64); err == nil {
					t = n << 10
				}
			}
		}
	}
	if t == 0 {
		return 0
	}
	// cgroup v2: every group above this one may set a limit.
	b, err := read("/proc/self/cgroup")
	if err != nil {
		return t
	}
	for _, line := range strings.Split(string(b), "\n") {
		path, ok := strings.CutPrefix(line, "0::")
		if !ok {
			continue
		}
		for p := strings.TrimRight(path, "/"); p != ""; p = p[:strings.LastIndexByte(p, '/')] {
			if b, err := read("/sys/fs/cgroup" + p + "/memory.max"); err == nil {
				if n, err := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64); err == nil && n > 0 {
					t = min(t, n)
				}
			}
		}
	}
	return t
}

// Low reports whether low-memory mode is on for the config's low_memory:
// "on", "off" or "auto" (or "").
func Low(mode string, total uint64) bool {
	switch mode {
	case "on":
		return true
	case "off":
		return false
	}
	return total > 0 && total < LowBelow
}

// GoLimit is the soft limit of the Go heap in low-memory mode: a quarter of
// the machine, between 160 and 320 MiB, so ffmpeg gets the rest.
func GoLimit(total uint64) int64 {
	return int64(min(max(total/4, 160<<20), 320<<20))
}

// Tune sets the Go runtime's limit for low-memory mode, unless GOMEMLIMIT
// already does. Garbage is collected sooner, which costs little CPU here.
func Tune(total uint64) {
	if debug.SetMemoryLimit(-1) == math.MaxInt64 {
		debug.SetMemoryLimit(GoLimit(total))
	}
	debug.SetGCPercent(50)
}

// Gate lets one heavy job run at a time. A nil Gate lets everything run.
type Gate struct{ slot chan struct{} }

// NewGate returns an open Gate.
func NewGate() *Gate { return &Gate{slot: make(chan struct{}, 1)} }

// Enter waits for the gate and returns the function that leaves it.
func (g *Gate) Enter(ctx context.Context) (func(), error) {
	if g == nil {
		return func() {}, nil
	}
	select {
	case g.slot <- struct{}{}:
		return func() { <-g.slot }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
