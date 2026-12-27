// Package llm is the backend-neutral chat interface for the two LLM steps:
// scoring (structured JSON) and steering clipcut (tool calls). PIPELINE.md 7.
package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/shtmthw/Iris/iris/internal/keys"
)

// Role of a message.
type Role string

const (
	User      Role = "user"
	Assistant Role = "assistant"
	Tool      Role = "tool"
)

// Message is one entry of an append-only conversation.
type Message struct {
	Role        Role
	Text        string
	Images      [][]byte     // JPEG/PNG bytes, user messages only
	ToolCalls   []ToolCall   // assistant messages
	ToolResults []ToolResult // Role == Tool: one per call of the previous assistant message
	// Raw holds provider fields that must be re-sent unchanged (OpenRouter
	// reasoning_details, DeepSeek reasoning_content, Anthropic content blocks).
	Raw json.RawMessage
	// Model is the model that wrote an assistant message, when the backend
	// records it. A backend leaves out another model's reasoning when it
	// replays the message (a steering fallback model answered that round).
	Model string
}

// ToolCall is one tool call from the model. Args is always a JSON object; it
// is nil when the model sent arguments that are not a JSON object, and the
// caller answers that call with a BAD_ARGUMENT result without running it.
type ToolCall struct {
	ID, Name string
	Args     json.RawMessage
}

// ToolResult answers one ToolCall.
type ToolResult struct {
	CallID, Name, JSON string
	Images             [][]byte // JPEG frames
	Sheet              bool     // Images is one contact sheet of every frame
	IsError            bool
}

// ToolSet provides the tool definitions in each wire format.
type ToolSet interface {
	OpenAIJSON() []byte    // [{"type":"function","function":{...}}]
	AnthropicJSON() []byte // [{"name","description","input_schema"}]
}

// Purposes.
const (
	PurposeScore  = "score"
	PurposeSteer  = "steer"
	PurposeTopics = "topics" // finding topics in a script (TOPICS.md 4)
	PurposeNiches = "niches" // finding YouTube niches in an agency document (LEADS.md 5.3)
	PurposeLeads  = "leads"  // scoring YouTube channels against a niche (LEADS.md 6)
)

// UsesScoreTimeout reports whether a purpose's calls take the scoring
// timeout; the others take the steering timeout (topic and niche calls read
// long documents).
func UsesScoreTimeout(purpose string) bool { return purpose == PurposeScore || purpose == PurposeLeads }

// Request is one chat call.
type Request struct {
	Purpose    string
	System     string
	Messages   []Message
	Tools      ToolSet         // nil for scoring
	JSONSchema json.RawMessage // scoring schema; nil for steering
	SchemaName string          // e.g. "candidate_scores"
	MaxTokens  int
	// Pin keeps one key for a whole steering conversation (KEY-ROUTING.md
	// 5.5); nil for scoring, which takes a fresh key per call.
	Pin *keys.Pin
}

// Stop reasons.
const (
	StopEnd       = "end"
	StopToolUse   = "tool_use"
	StopMaxTokens = "max_tokens"
	StopRefusal   = "refusal"
	StopError     = "error"
	StopOther     = "other"
)

// Response is the model's reply.
type Response struct {
	Message                   Message
	StopReason                string
	InputTokens, OutputTokens int
	// FellBack: the primary model failed and Settings.SteerFallbackModel
	// answered (Message.Model names it).
	FellBack bool
}

// Model is one configured backend.
type Model interface {
	Chat(ctx context.Context, r Request) (Response, error)
	Name(purpose string) string
	Vision(purpose string) bool
}

// Error codes. They are also note codes on the request.
const (
	CodeAuth        = "llm_auth"
	CodeNoCredits   = "llm_no_credits"
	CodeForbidden   = "llm_forbidden"
	CodeUnavailable = "llm_unavailable"
	CodeBadResponse = "llm_bad_response"
	CodeProvider    = "llm_provider_error"
)

// Error is a backend failure. Fatal errors (bad key, no credits, forbidden)
// fail the request at once.
type Error struct {
	Code    string
	Status  int
	Message string // short, safe to show: no keys, no request bodies
	// Until is when the first key is back, for CodeRateLimited.
	Until time.Time
}

func (e *Error) Error() string {
	if e.Status != 0 {
		return fmt.Sprintf("%s (HTTP %d): %s", e.Code, e.Status, e.Message)
	}
	return e.Code + ": " + e.Message
}

// Fatal reports whether the request must fail at once.
func (e *Error) Fatal() bool {
	return e.Code == CodeAuth || e.Code == CodeNoCredits || e.Code == CodeForbidden || e.Code == CodeRateLimited
}

// IsFatal reports whether err is a fatal *Error.
func IsFatal(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Fatal()
}

// StatusCode maps HTTP auth failures to fatal codes.
func StatusCode(status int) string {
	switch status {
	case 401:
		return CodeAuth
	case 402:
		return CodeNoCredits
	case 403:
		return CodeForbidden
	}
	return ""
}

// Settings are the per-purpose model choices.
type Settings struct {
	ScoreModel, SteerModel   string
	ScoreEffort, SteerEffort string
	// SteerFallbackModel answers a steering round when SteerModel's call
	// fails as unavailable or with a provider error; empty means none
	// (OpenAI-format backends only).
	SteerFallbackModel       string
	ScoreVision, SteerVision bool // whether the models take images
	MaxTokens                int
	// TopicModel and TopicEffort are for PurposeTopics; an empty
	// TopicModel means ScoreModel (TOPICS.md 4.1).
	TopicModel, TopicEffort string
	// NicheModel and NicheEffort are for PurposeNiches; an empty NicheModel
	// means TopicModel, else ScoreModel (LEADS.md 5.3).
	NicheModel, NicheEffort string
	// LeadModel and LeadEffort are for PurposeLeads; empty means
	// ScoreModel and ScoreEffort (LEADS.md 6).
	LeadModel, LeadEffort string
}

// Model returns the model for a purpose.
func (s Settings) Model(purpose string) string {
	switch purpose {
	case PurposeScore:
		return s.ScoreModel
	case PurposeTopics:
		if s.TopicModel != "" {
			return s.TopicModel
		}
		return s.ScoreModel
	case PurposeNiches:
		if s.NicheModel != "" {
			return s.NicheModel
		}
		return s.Model(PurposeTopics)
	case PurposeLeads:
		if s.LeadModel != "" {
			return s.LeadModel
		}
		return s.ScoreModel
	}
	return s.SteerModel
}

// Effort returns the effort for a purpose.
func (s Settings) Effort(purpose string) string {
	switch purpose {
	case PurposeScore:
		return s.ScoreEffort
	case PurposeTopics:
		return s.TopicEffort
	case PurposeNiches:
		return s.NicheEffort
	case PurposeLeads:
		if s.LeadEffort != "" {
			return s.LeadEffort
		}
		return s.ScoreEffort
	}
	return s.SteerEffort
}
