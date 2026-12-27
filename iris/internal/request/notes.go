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
	CodeResumed             = "resumed"          // the server restarted and the request went on
	CodeSearchWidened       = "search_widened"   // too few matches, so other words were searched too
	CodeFewerThanAsked      = "fewer_than_asked" // finished with fewer clips or images than asked for
	CodeLLMWait             = "llm_wait"         // waited for a rate-limited key
	CodeCancelled           = "cancelled"
	CodeInternalError       = "internal_error"
	CodeSearchTermsDerived  = "search_terms_derived"
	CodeSearchTermsRelaxed  = "search_terms_relaxed" // a source found nothing for the derived terms; a shorter query was used
	CodeDiscoveryOnly       = "discovery_only"
	// SOURCES-US-GOV.md 8.3.
	CodeDVIDSRemoved       = "dvids_removed"        // DVIDS took a video down; its local files were deleted
	CodeDVIDSUpdated       = "dvids_updated"        // DVIDS changed a used video's title or credits
	CodeNARAUnexpectedHost = "nara_unexpected_host" // a NARA file is on a host not in DownloadHosts
	CodeSourceBusy         = "source_busy"          // a source had too much to do, for longer than the retries
	CodeSourceBadResponse  = "source_bad_response"  // a source answered with something other than its JSON
	CodeDiskLow            = "disk_low"             // a download skipped: the disk is below min_free_disk (HOSTING.md 2.6)
	// TOPICS.md 10: scripts share the note list.
	CodeUnsupportedFile      = "unsupported_file"       // upload type not readable, or bytes don't match the extension
	CodeUnreadableFile       = "unreadable_file"        // parser failed, ZIP or XML limits hit
	CodeUnreadableText       = "unreadable_text"        // more than 5% invalid characters
	CodeTextEncodingRepaired = "text_encoding_repaired" // some invalid UTF-8 replaced
	CodeTextTruncated        = "text_truncated"         // text or segment cap reached
	CodeEmptyScript          = "empty_script"           // no text left after extraction
	CodeTopicsChunkFailed    = "topics_chunk_failed"    // one chunk's topic call failed twice
	CodeNoTopics             = "no_topics"              // the model returned no usable topics
	// LEADS.md 7.4: lead runs and niche files share the note list.
	CodeLeadsQuotaWait      = "leads_quota_wait"      // waiting for YouTube's daily reset
	CodeLeadsLLMWait        = "leads_llm_wait"        // waiting for an LLM key
	CodeLeadsEmails         = "leads_emails"          // fewer emails than asked for
	CodeLeadsWebsites       = "leads_websites"        // emails looked for on creators' websites
	CodeLeadsNotWatched     = "leads_not_watched"     // no model watched these channels' videos
	CodeChannelUnavailable  = "channel_unavailable"   // channel missing from channels.list
	CodeLeadScoreFailed     = "lead_score_failed"     // a lead batch failed twice
	CodeLeadReasonBlanked   = "lead_reason_blanked"   // contact-like text removed from LLM output
	CodeNichesChunkFailed   = "niches_chunk_failed"   // a niche chunk failed twice
	CodeNicheDroppedContact = "niche_dropped_contact" // contact-like text in a niche
	CodeNoNiches            = "no_niches"             // a niche file gave no usable niches
	CodeNoLeads             = "no_leads"              // a run found no channels
)

// Notef builds a note.
func Notef(level, code, format string, args ...any) Note {
	return Note{Level: level, Code: code, Message: fmt.Sprintf(format, args...)}
}
