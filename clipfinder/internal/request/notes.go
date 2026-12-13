package request

import "fmt"

// Note levels.
const (
	Info  = "info"
	Warn  = "warn"
	Error = "error"
)

// Note is one line in status.json and results.json.
type Note struct {
	Level   string `json:"level"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Stable note codes. Messages are short and plain; they never carry paths,
// keys or raw upstream errors.
const (
	CodeSourceSkipped       = "source_skipped"
	CodeSourceFailed        = "source_failed"
	CodeSourceQuota         = "source_quota" // a source's daily or monthly quota is used up
	CodeSourceRateLimited   = "source_rate_limited"
	CodePexelsQuota         = "pexels_quota"
	CodeNoMatches           = "no_matches"
	CodeScoreBatchFailed    = "score_batch_failed"
	CodeLLMUnavailable      = "llm_unavailable"
	CodeLLMAuth             = "llm_auth"
	CodeLLMNoCredits        = "llm_no_credits"
	CodeLLMForbidden        = "llm_forbidden"
	CodeLLMRateLimited      = "llm_rate_limited"
	CodeCutKeySwitched      = "cut_key_switched"
	CodeCutKeySwitchFailed  = "cut_key_switch_failed"
	CodeAllSourcesFailed    = "all_sources_failed"
	CodeFetchFailed         = "fetch_failed"
	CodeProbeFailed         = "probe_failed"
	CodePostProbeFilter     = "post_probe_filter"
	CodeCutLoopStopped      = "cut_loop_stopped"
	CodeCutterInternalError = "cutter_internal_error"
	CodeLimitReached        = "limit_reached"
	CodeInterrupted         = "interrupted"
	CodeCancelled           = "cancelled"
	CodeInternalError       = "internal_error"
	CodeSearchTermsDerived  = "search_terms_derived"
	CodeDiscoveryOnly       = "discovery_only"
)

// Notef builds a note.
func Notef(level, code, format string, args ...any) Note {
	return Note{Level: level, Code: code, Message: fmt.Sprintf(format, args...)}
}
