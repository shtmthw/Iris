package ffmpeg

import (
	"os"
	"strconv"
	"syscall"
)

// oomScoreAdj makes the kernel pick a running ffmpeg over the program that
// started it when memory runs out: one lost ffmpeg run is retried, but a
// killed server loses everything in flight.
const oomScoreAdj = "900"

// yield lets the rest of the machine go before the process: it is the first
// to be killed when memory runs out, and it takes the CPU last, so a server
// keeps answering during a cut. Failures don't matter.
func yield(pid int) {
	os.WriteFile("/proc/"+strconv.Itoa(pid)+"/oom_score_adj", []byte(oomScoreAdj), 0o644)
	syscall.Setpriority(syscall.PRIO_PROCESS, pid, 10)
}
