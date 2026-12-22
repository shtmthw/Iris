// Package openaicompat talks to OpenAI-format chat completion APIs:
// OpenRouter (the default backend), OpenAI and DeepSeek. Plain net/http with
// typed structs; each backend needs fields the others don't (PIPELINE.md 7.3).
package openaicompat

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shtmthw/Iris/iris/internal/httpx"
	"github.com/shtmthw/Iris/iris/internal/keys"
	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/textx"
)

// Variant selects the backend.
type Variant string

const (
	OpenRouter Variant = "openrouter"
	OpenAI     Variant = "openai"
	DeepSeek   Variant = "deepseek"
)

// Default endpoints.
var defaultBase = map[Variant]string{
	OpenRouter: "https://openrouter.ai/api/v1",
	OpenAI:     "https://api.openai.com/v1",
	DeepSeek:   "https://api.deepseek.com",
}

// Service is the key ring of the variant.
func (v Variant) Service() keys.Service {
	switch v {
	case OpenRouter:
		return keys.OpenRouter
	case DeepSeek:
		return keys.DeepSeek
	}
	return keys.OpenAI
}

// Defaults [DEFAULT].
const (
	DefaultMaxWait      = 60 * time.Second
	DefaultScoreTimeout = 120 * time.Second
	DefaultSteerTimeout = 300 * time.Second
	DefaultMaxTokens    = 16000
	MaxRetries          = 3
	maxResponse         = 32 << 20
)

// Options configure a Client.
type Options struct {
	Variant Variant
	BaseURL string // default per variant; ".../chat/completions" is appended
	// Keys is the key registry; the variant's ring is used. Key is a
	// shortcut for a single fixed key (tests, tools).
	Keys    *keys.Registry
	Key     string
	MaxWait time.Duration // wait when every key is cooling [DEFAULT 60 s]
	// Retries of a 408, 429 or 5xx on the same key: 0 means MaxRetries, a
	// negative number none. With llm.fallback the primary retries less, as
	// the fallback answers sooner than a backoff.
	Retries  int
	Settings llm.Settings

	// OpenRouter only.
	AppTitle       string // X-OpenRouter-Title [DEFAULT "Iris"]
	Referer        string // HTTP-Referer
	DataCollection string // provider.data_collection [DEFAULT "deny"]
	// ScoreWithThumbnails makes the model check require image input for
	// the scoring model.
	ScoreWithThumbnails bool

	// OnUsage, when set, is told the tokens of each answered call.
	OnUsage func(purpose, model string, in, out int)

	HTTPClient   *http.Client
	ScoreTimeout time.Duration
	SteerTimeout time.Duration
	Sleep        func(context.Context, time.Duration) error // tests
}

// Client is an llm.Model for one OpenAI-format backend.
type Client struct {
	o     Options
	hc    *http.Client
	sleep func(context.Context, time.Duration) error

	prepMu   sync.Mutex
	prepared bool
}

// Prepare runs OpenRouter's model check once it has a key and remembers a
// success; other variants need no check. Vision answers are only final
// after it returns nil.
func (c *Client) Prepare(ctx context.Context) error {
	if c.o.Variant != OpenRouter {
		return nil
	}
	c.prepMu.Lock()
	defer c.prepMu.Unlock()
	if c.prepared {
		return nil
	}
	if err := c.CheckModels(ctx, c.o.ScoreWithThumbnails); err != nil {
		return err
	}
	c.prepared = true
	return nil
}

// New returns a Client.
func New(o Options) *Client {
	if o.BaseURL == "" {
		o.BaseURL = defaultBase[o.Variant]
	}
	o.BaseURL = strings.TrimRight(o.BaseURL, "/")
	if o.Settings.MaxTokens <= 0 {
		o.Settings.MaxTokens = DefaultMaxTokens
	}
	if o.ScoreTimeout <= 0 {
		o.ScoreTimeout = DefaultScoreTimeout
	}
	if o.SteerTimeout <= 0 {
		o.SteerTimeout = DefaultSteerTimeout
	}
	if o.Variant == OpenRouter {
		if o.AppTitle == "" {
			o.AppTitle = "Iris"
		}
		if o.DataCollection == "" {
			o.DataCollection = "deny"
		}
	}
	if o.Keys == nil {
		o.Keys = llm.SingleKey(o.Variant.Service(), o.Key)
	}
	o.Key = ""
	if o.MaxWait <= 0 {
		o.MaxWait = DefaultMaxWait
	}
	c := &Client{o: o, hc: o.HTTPClient, sleep: o.Sleep}
	if c.hc == nil {
		c.hc = &http.Client{}
	}
	if c.sleep == nil {
		c.sleep = func(ctx context.Context, d time.Duration) error {
			t := time.NewTimer(d)
			defer t.Stop()
			select {
			case <-t.C:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return c
}

// Name returns the model for a purpose.
func (c *Client) Name(purpose string) string { return c.o.Settings.Model(purpose) }

// Vision reports whether the purpose's model takes images.
func (c *Client) Vision(purpose string) bool {
	if purpose == llm.PurposeScore {
		return c.o.Settings.ScoreVision
	}
	return c.o.Settings.SteerVision
}

// SetVision records image support found by the startup check.
func (c *Client) SetVision(purpose string, ok bool) {
	if purpose == llm.PurposeScore {
		c.o.Settings.ScoreVision = ok
	} else {
		c.o.Settings.SteerVision = ok
	}
}

// reasoningField is the assistant field each backend needs re-sent.
func (c *Client) reasoningField() string {
	switch c.o.Variant {
	case OpenRouter:
		return "reasoning_details"
	case DeepSeek:
		return "reasoning_content"
	}
	return ""
}

type provider struct {
	RequireParameters bool   `json:"require_parameters,omitempty"`
	DataCollection    string `json:"data_collection,omitempty"`
}

type reasoning struct {
	Effort string `json:"effort"`
}

type jsonSchemaFormat struct {
	Name   string          `json:"name"`
	Strict bool            `json:"strict"`
	Schema json.RawMessage `json:"schema"`
}

type responseFormat struct {
	Type       string            `json:"type"`
	JSONSchema *jsonSchemaFormat `json:"json_schema,omitempty"`
}

type chatRequest struct {
	Model               string            `json:"model"`
	Messages            []json.RawMessage `json:"messages"`
	MaxTokens           int               `json:"max_tokens,omitempty"`
	MaxCompletionTokens int               `json:"max_completion_tokens,omitempty"`
	Tools               json.RawMessage   `json:"tools,omitempty"`
	ToolChoice          string            `json:"tool_choice,omitempty"`
	ResponseFormat      *responseFormat   `json:"response_format,omitempty"`
	Stream              bool              `json:"stream"`
	Provider            *provider         `json:"provider,omitempty"`
	Reasoning           *reasoning        `json:"reasoning,omitempty"`
}

// BuildRequest returns the JSON body for r. Exported for tests.
func (c *Client) BuildRequest(r llm.Request) ([]byte, error) {
	return c.buildRequest(r, c.o.Settings.Model(r.Purpose))
}

// buildRequest returns the JSON body for r sent to model.
func (c *Client) buildRequest(r llm.Request, model string) ([]byte, error) {
	msgs, err := c.encodeMessages(r, model)
	if err != nil {
		return nil, err
	}
	body := chatRequest{Model: model, Messages: msgs}
	maxTok := r.MaxTokens
	if maxTok <= 0 {
		maxTok = c.o.Settings.MaxTokens
	}
	if c.o.Variant == OpenAI {
		body.MaxCompletionTokens = maxTok // OpenAI reasoning models reject max_tokens
	} else {
		body.MaxTokens = maxTok
	}
	if r.Tools != nil {
		body.Tools = r.Tools.OpenAIJSON()
		body.ToolChoice = "auto"
	}
	if r.JSONSchema != nil {
		name := r.SchemaName
		if name == "" {
			name = "result"
		}
		if c.o.Variant == DeepSeek {
			body.ResponseFormat = &responseFormat{Type: "json_object"}
		} else {
			body.ResponseFormat = &responseFormat{Type: "json_schema", JSONSchema: &jsonSchemaFormat{Name: name, Strict: true, Schema: r.JSONSchema}}
		}
	}
	if c.o.Variant == OpenRouter {
		body.Provider = &provider{RequireParameters: r.JSONSchema != nil, DataCollection: c.o.DataCollection}
		if e := c.o.Settings.Effort(r.Purpose); e != "" {
			body.Reasoning = &reasoning{Effort: e}
		}
	}
	return json.Marshal(body)
}

type textPart struct {
	Type     string    `json:"type"`
	Text     string    `json:"text,omitempty"`
	ImageURL *imageURL `json:"image_url,omitempty"`
}

type imageURL struct {
	URL string `json:"url"`
}

func dataURL(img []byte) string {
	mime := "image/jpeg"
	if bytes.HasPrefix(img, []byte("\x89PNG")) {
		mime = "image/png"
	}
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(img)
}

func userMessage(text string, images [][]byte) (json.RawMessage, error) {
	if len(images) == 0 {
		return json.Marshal(map[string]string{"role": "user", "content": text})
	}
	parts := []textPart{{Type: "text", Text: text}}
	for _, img := range images {
		parts = append(parts, textPart{Type: "image_url", ImageURL: &imageURL{URL: dataURL(img)}})
	}
	return json.Marshal(struct {
		Role    string     `json:"role"`
		Content []textPart `json:"content"`
	}{"user", parts})
}

type wireToolCall struct {
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

func (c *Client) encodeMessages(r llm.Request, model string) ([]json.RawMessage, error) {
	var out []json.RawMessage
	add := func(v any) error {
		b, err := json.Marshal(v)
		if err == nil {
			out = append(out, b)
		}
		return err
	}
	if r.System != "" {
		if err := add(map[string]string{"role": "system", "content": r.System}); err != nil {
			return nil, err
		}
	}
	for _, m := range r.Messages {
		switch m.Role {
		case llm.User:
			b, err := userMessage(m.Text, m.Images)
			if err != nil {
				return nil, err
			}
			out = append(out, b)
		case llm.Assistant:
			if len(m.Raw) > 0 {
				raw := append(json.RawMessage(nil), m.Raw...)
				if f := c.reasoningField(); f != "" && m.Model != "" && m.Model != model {
					// Another model's reasoning: the API may reject it.
					raw = dropField(raw, f)
				}
				out = append(out, raw)
				continue
			}
			msg := map[string]any{"role": "assistant", "content": m.Text}
			if len(m.ToolCalls) > 0 {
				var tcs []wireToolCall
				for _, tc := range m.ToolCalls {
					w := wireToolCall{ID: tc.ID, Type: "function"}
					w.Function.Name = tc.Name
					w.Function.Arguments = string(tc.Args)
					tcs = append(tcs, w)
				}
				msg["tool_calls"] = tcs
			}
			if err := add(msg); err != nil {
				return nil, err
			}
		case llm.Tool:
			var frames [][]byte
			var captions []string
			for _, tr := range m.ToolResults {
				if err := add(map[string]string{"role": "tool", "tool_call_id": tr.CallID, "name": tr.Name, "content": tr.JSON}); err != nil {
					return nil, err
				}
				if len(tr.Images) > 0 {
					frames = append(frames, tr.Images...)
					captions = append(captions, frameCaption(tr, len(tr.Images)))
				}
			}
			// OpenRouter allows image parts only in user messages, so frames
			// follow the tool messages as one user message.
			if len(frames) > 0 {
				b, err := userMessage("Frames returned by sample_frames, in order: "+strings.Join(captions, "; "), frames)
				if err != nil {
					return nil, err
				}
				out = append(out, b)
			}
		default:
			return nil, fmt.Errorf("openaicompat: unknown role %q", m.Role)
		}
	}
	return out, nil
}

// frameCaption reads the asset id and frame times from a sample_frames result.
func frameCaption(tr llm.ToolResult, n int) string {
	var res struct {
		AssetID string `json:"asset_id"`
		Frames  []struct {
			Time float64 `json:"time"`
		} `json:"frames"`
	}
	json.NewDecoder(strings.NewReader(tr.JSON)).Decode(&res) // first value only; a budget note may follow
	var ts []string
	for i, f := range res.Frames {
		if i == n {
			break
		}
		ts = append(ts, strconv.FormatFloat(f.Time, 'f', -1, 64))
	}
	id := res.AssetID
	if id == "" {
		id = "asset"
	}
	if tr.Sheet {
		return id + ": one picture of all its frames, each labelled with its time"
	}
	return id + " at " + strings.Join(ts, ", ")
}

// dropField returns the JSON object raw without key; raw unchanged when it
// is not an object or lacks the key.
func dropField(raw json.RawMessage, key string) json.RawMessage {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return raw
	}
	if _, ok := fields[key]; !ok {
		return raw
	}
	delete(fields, key)
	b, err := json.Marshal(fields)
	if err != nil {
		return raw
	}
	return b
}

type apiError struct {
	Code    json.RawMessage `json:"code"`
	Message string          `json:"message"`
	// Metadata is OpenRouter's optional detail: provider_name and raw (the
	// upstream provider's own error) on "Provider returned error" answers.
	Metadata struct {
		ProviderName string          `json:"provider_name"`
		Raw          json.RawMessage `json:"raw"`
	} `json:"metadata"`
}

// text is the message plus OpenRouter's provider detail, cleaned and cut:
// safe to log and show (no keys, no request bodies).
func (e *apiError) text() string {
	msg := e.Message
	var extra []string
	if e.Metadata.ProviderName != "" {
		extra = append(extra, "provider "+e.Metadata.ProviderName)
	}
	if raw := rawText(e.Metadata.Raw); raw != "" {
		extra = append(extra, "provider said: "+raw)
	}
	if len(extra) > 0 {
		msg += " (" + strings.Join(extra, "; ") + ")"
	}
	return textx.Plain(msg, 400)
}

// rawText turns metadata.raw (a string, or any JSON value) into text.
func rawText(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var b bytes.Buffer
	if json.Compact(&b, raw) == nil {
		return b.String()
	}
	return ""
}

func (e *apiError) status() int {
	if e == nil {
		return 0
	}
	var n int
	if json.Unmarshal(e.Code, &n) == nil {
		return n
	}
	var s string
	if json.Unmarshal(e.Code, &s) == nil {
		n, _ = strconv.Atoi(s)
	}
	return n
}

type chatResponse struct {
	Choices []struct {
		Message      json.RawMessage `json:"message"`
		FinishReason string          `json:"finish_reason"`
		Error        *apiError       `json:"error"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int `json:"prompt_tokens"`
		CompletionTokens int `json:"completion_tokens"`
	} `json:"usage"`
	Error *apiError `json:"error"`
}

type wireMessage struct {
	Content   json.RawMessage `json:"content"`
	Refusal   *string         `json:"refusal"`
	ToolCalls []struct {
		ID       string `json:"id"`
		Function struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		} `json:"function"`
	} `json:"tool_calls"`
}

func contentText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) == nil {
		var b strings.Builder
		for _, p := range parts {
			if p.Type == "text" || p.Type == "output_text" {
				b.WriteString(p.Text)
			}
		}
		return b.String()
	}
	return ""
}

// DecodeArgs turns function.arguments (a JSON string in this format) into a
// JSON object, or nil when it isn't one.
func DecodeArgs(raw json.RawMessage) json.RawMessage {
	raw = bytes.TrimSpace(raw)
	if len(raw) > 0 && raw[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return nil
		}
		raw = bytes.TrimSpace([]byte(s))
	}
	if len(raw) == 0 || raw[0] != '{' || !json.Valid(raw) {
		return nil
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return nil
	}
	return append(json.RawMessage(nil), raw...)
}

// ParseResponse turns a response body into an llm.Response. Exported for tests.
func (c *Client) ParseResponse(body []byte) (llm.Response, error) {
	var cr chatResponse
	if err := json.Unmarshal(body, &cr); err != nil {
		return llm.Response{}, &llm.Error{Code: llm.CodeBadResponse, Message: "response was not JSON"}
	}
	// OpenRouter reports errors during generation inside an HTTP 200 body.
	if cr.Error != nil {
		return errorResponse(cr.Error)
	}
	if len(cr.Choices) == 0 {
		return llm.Response{}, &llm.Error{Code: llm.CodeBadResponse, Message: "response had no choices"}
	}
	ch := cr.Choices[0]
	if ch.Error != nil {
		return errorResponse(ch.Error)
	}
	var wm wireMessage
	if err := json.Unmarshal(ch.Message, &wm); err != nil {
		return llm.Response{}, &llm.Error{Code: llm.CodeBadResponse, Message: "bad message"}
	}
	resp := llm.Response{InputTokens: cr.Usage.PromptTokens, OutputTokens: cr.Usage.CompletionTokens}
	msg := llm.Message{Role: llm.Assistant, Text: contentText(wm.Content)}
	for _, tc := range wm.ToolCalls {
		msg.ToolCalls = append(msg.ToolCalls, llm.ToolCall{ID: tc.ID, Name: tc.Function.Name, Args: DecodeArgs(tc.Function.Arguments)})
	}
	raw, err := c.rawAssistant(ch.Message)
	if err != nil {
		return llm.Response{}, err
	}
	msg.Raw = raw
	resp.Message = msg
	switch ch.FinishReason {
	case "stop":
		resp.StopReason = llm.StopEnd
	case "tool_calls", "function_call":
		resp.StopReason = llm.StopToolUse
	case "length":
		resp.StopReason = llm.StopMaxTokens
	case "content_filter":
		resp.StopReason = llm.StopRefusal
	case "error":
		resp.StopReason = llm.StopError
	default:
		resp.StopReason = llm.StopOther
		if len(msg.ToolCalls) > 0 {
			resp.StopReason = llm.StopToolUse
		}
	}
	if wm.Refusal != nil && strings.TrimSpace(*wm.Refusal) != "" {
		resp.StopReason = llm.StopRefusal
	}
	return resp, nil
}

func errorResponse(e *apiError) (llm.Response, error) {
	status := e.status()
	msg := e.text()
	if code := llm.StatusCode(status); code != "" {
		return llm.Response{}, &llm.Error{Code: code, Status: status, Message: msg}
	}
	return llm.Response{StopReason: llm.StopError, Message: llm.Message{Role: llm.Assistant}}, &llm.Error{Code: llm.CodeProvider, Status: status, Message: msg}
}

// rawAssistant keeps role, content, tool_calls and the backend's reasoning
// field byte for byte, dropping other response-only fields.
func (c *Client) rawAssistant(msg json.RawMessage) (json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(msg, &fields); err != nil {
		return nil, &llm.Error{Code: llm.CodeBadResponse, Message: "bad message"}
	}
	keys := []string{"role", "content"}
	if f := c.reasoningField(); f != "" {
		keys = append(keys, f)
	}
	keys = append(keys, "tool_calls")
	var b bytes.Buffer
	b.WriteByte('{')
	first := true
	for _, k := range keys {
		v, ok := fields[k]
		if k == "role" {
			v, ok = json.RawMessage(`"assistant"`), true
		}
		if !ok || (k != "content" && string(v) == "null") {
			continue
		}
		if !first {
			b.WriteByte(',')
		}
		first = false
		kb, _ := json.Marshal(k)
		b.Write(kb)
		b.WriteByte(':')
		b.Write(v)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// Chat implements llm.Model. Each attempt takes a key from the ring: a
// rate limit, a spent account or a rejected key moves the call to the next
// key; network failures, 408 and 5xx retry on the same key with backoff.
// A steering call that still fails as unavailable or with a provider error
// is sent once more to Settings.SteerFallbackModel, when one is set.
func (c *Client) Chat(ctx context.Context, r llm.Request) (llm.Response, error) {
	model := c.o.Settings.Model(r.Purpose)
	resp, err := c.chatModel(ctx, r, model)
	fb := c.o.Settings.SteerFallbackModel
	if err == nil || r.Purpose != llm.PurposeSteer || fb == "" || fb == model || ctx.Err() != nil || !fallbackWorthy(err) {
		return resp, err
	}
	fresp, ferr := c.chatModel(ctx, r, fb)
	if ferr != nil {
		var le *llm.Error
		if errors.As(ferr, &le) && !le.Fatal() {
			// Report both: the primary's failure is the one to fix.
			return llm.Response{}, &llm.Error{Code: le.Code, Status: le.Status,
				Message: textx.Plain(err.Error()+"; fallback "+fb+": "+le.Message, 600)}
		}
		return fresp, ferr
	}
	fresp.FellBack = true
	return fresp, nil
}

// fallbackWorthy reports whether a primary failure may go to the fallback
// model: the backend was unavailable or the provider refused the request,
// but the key and account are fine.
func fallbackWorthy(err error) bool {
	var le *llm.Error
	if !errors.As(err, &le) || le.Fatal() {
		return false
	}
	return le.Code == llm.CodeUnavailable || le.Code == llm.CodeProvider
}

// chatModel runs one call to model with retries.
func (c *Client) chatModel(ctx context.Context, r llm.Request, model string) (llm.Response, error) {
	body, err := c.buildRequest(r, model)
	if err != nil {
		return llm.Response{}, err
	}
	timeout := c.o.SteerTimeout
	if llm.UsesScoreTimeout(r.Purpose) {
		timeout = c.o.ScoreTimeout
	}
	svc := c.o.Variant.Service()
	var lastErr error
	retries := c.o.Retries
	if retries == 0 {
		retries = MaxRetries
	}
	timeouts := 0
	for attempt := 0; attempt <= retries; attempt++ {
		if attempt > 0 {
			wait := time.Second << (attempt - 1)
			wait += time.Duration(rand.Int64N(int64(wait / 4)))
			var re *retryErr
			if errors.As(lastErr, &re) && re.after > 0 {
				wait = re.after
			}
			if err := c.sleep(ctx, wait); err != nil {
				return llm.Response{}, err
			}
		}
		var resp llm.Response
		retry := false
		_, err := c.o.Keys.Call(ctx, svc, c.o.MaxWait, r.Pin, func(ctx context.Context, l keys.Lease) (keys.Verdict, error) {
			retry = false
			status, h, data, err := c.post(ctx, "/chat/completions", body, timeout, l.Key())
			if err != nil {
				retry = ctx.Err() == nil
				if retry && errors.Is(err, context.DeadlineExceeded) {
					// A model that hangs once tends to hang again: at most
					// one more try, and none when the caller asked for few.
					timeouts++
					retry = timeouts < 2 && retries > 1
					err = &llm.Error{Code: llm.CodeUnavailable, Message: fmt.Sprintf("%s did not answer within %v", model, timeout)}
				}
				return keys.Verdict{Kind: keys.NotKey}, err
			}
			v := c.classify(status, h, data)
			if v.Kind == keys.Cooldown && c.o.Variant == OpenRouter && strings.HasSuffix(model, ":free") {
				if until, ok := c.freeDailyUsedUp(ctx, l.Key()); ok {
					v = keys.Verdict{Kind: keys.Exhausted, Until: until}
				}
			}
			switch {
			case v.Kind == keys.OK:
				resp, err = c.ParseResponse(data)
				if err == nil && c.o.OnUsage != nil {
					c.o.OnUsage(r.Purpose, model, resp.InputTokens, resp.OutputTokens)
				}
				return v, err
			case v.Kind.AboutKey():
				return v, &llm.Error{Code: keyCode(v.Kind), Status: status, Message: errMessage(data)}
			case status == 408 || status == 429 || status >= 500:
				retry = true
				return v, &retryErr{status: status, after: httpx.ParseRetryAfter(h.Get("Retry-After"), time.Now()), msg: errDetail(data)}
			case status != http.StatusOK:
				if code := llm.StatusCode(status); code != "" {
					return v, &llm.Error{Code: code, Status: status, Message: errMessage(data)}
				}
				return v, &llm.Error{Code: llm.CodeProvider, Status: status, Message: errMessage(data)}
			}
			resp, err = c.ParseResponse(data) // an error object inside a 200
			return v, err
		})
		if err == nil {
			resp.Message.Model = model
			return resp, nil
		}
		if le := llm.FromKeys(err); le != nil {
			return llm.Response{}, le
		}
		if !retry {
			return resp, err
		}
		lastErr = err
		if ctx.Err() != nil {
			return llm.Response{}, ctx.Err()
		}
	}
	var re *retryErr
	if errors.As(lastErr, &re) {
		msg := "backend unavailable after retries"
		if re.msg != "" {
			// The last answer's own words, e.g. OpenRouter's 503 "no
			// available model provider that meets your routing requirements".
			msg += ": " + re.msg
		}
		return llm.Response{}, &llm.Error{Code: llm.CodeUnavailable, Status: re.status, Message: msg}
	}
	return llm.Response{}, &llm.Error{Code: llm.CodeUnavailable, Message: "backend unreachable after retries"}
}

// keyCode is the error code a key verdict leaves when it is the last word.
func keyCode(k keys.Kind) string {
	switch k {
	case keys.Spent:
		return llm.CodeNoCredits
	case keys.Rejected:
		return llm.CodeAuth
	}
	return llm.CodeUnavailable
}

func (c *Client) classify(status int, h http.Header, data []byte) keys.Verdict {
	switch c.o.Variant {
	case OpenRouter:
		return keys.ClassifyOpenRouter(status, h, data, time.Now())
	case DeepSeek:
		return keys.ClassifyDeepSeek(status, h, data, time.Now())
	}
	return keys.ClassifyOpenAI(status, h, data, time.Now())
}

type retryErr struct {
	status int
	after  time.Duration
	msg    string // the answer's error text, "" when there was none
}

func (e *retryErr) Error() string { return fmt.Sprintf("retryable HTTP %d", e.status) }

// post sends one request with key and returns the answer.
func (c *Client) post(ctx context.Context, path string, body []byte, timeout time.Duration, key string) (int, http.Header, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	method := http.MethodPost
	var rd io.Reader = bytes.NewReader(body)
	if body == nil {
		method, rd = http.MethodGet, nil
	}
	req, err := http.NewRequestWithContext(ctx, method, c.o.BaseURL+path, rd)
	if err != nil {
		return 0, nil, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Authorization", "Bearer "+key)
	if c.o.Variant == OpenRouter {
		if c.o.AppTitle != "" {
			req.Header.Set("X-OpenRouter-Title", c.o.AppTitle)
		}
		if c.o.Referer != "" {
			req.Header.Set("HTTP-Referer", c.o.Referer)
		}
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return 0, nil, nil, context.DeadlineExceeded // the URL is left out
		}
		return 0, nil, nil, &retryErr{}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return 0, nil, nil, context.DeadlineExceeded
		}
		return 0, nil, nil, &retryErr{status: resp.StatusCode}
	}
	return resp.StatusCode, resp.Header, data, nil
}

// freeDailyUsedUp asks OpenRouter whether the key's account has used up
// its daily free-model requests; if so the key is exhausted until the next
// 00:00 UTC (KEY-ROUTING.md 6). [CONFIRM] the field path
// data.free_model_daily_requests.remaining of GET /api/v1/key.
func (c *Client) freeDailyUsedUp(ctx context.Context, key string) (time.Time, bool) {
	status, _, data, err := c.post(ctx, "/key", nil, 10*time.Second, key)
	if err != nil || status != http.StatusOK {
		return time.Time{}, false
	}
	var r struct {
		Data struct {
			FreeDaily *struct {
				Remaining *int `json:"remaining"`
			} `json:"free_model_daily_requests"`
		} `json:"data"`
	}
	if json.Unmarshal(data, &r) != nil || r.Data.FreeDaily == nil || r.Data.FreeDaily.Remaining == nil {
		return time.Time{}, false
	}
	if *r.Data.FreeDaily.Remaining > 0 {
		return time.Time{}, false
	}
	return keys.NextUTCMidnight(time.Now()), true
}

func errMessage(body []byte) string {
	if d := errDetail(body); d != "" {
		return d
	}
	return "request rejected"
}

// errDetail is the error text of an error answer (with OpenRouter's
// provider detail), or "" when the body holds none. A non-JSON body (a
// proxy's HTML page) gives its first words.
func errDetail(body []byte) string {
	var e struct {
		Error *apiError `json:"error"`
	}
	if json.Unmarshal(body, &e) == nil {
		if e.Error != nil && (e.Error.Message != "" || len(e.Error.Metadata.Raw) > 0) {
			return e.Error.text()
		}
		return ""
	}
	return textx.Plain(string(body), 120)
}

// ModelInfo is the part of OpenRouter's /models entry the startup check uses.
// PIPELINE.md 7.3. Field paths confirmed live 2026-12-13 (the startup check
// passed against the real /models list).
type ModelInfo struct {
	ID                  string   `json:"id"`
	SupportedParameters []string `json:"supported_parameters"`
	Architecture        struct {
		InputModalities []string `json:"input_modalities"`
	} `json:"architecture"`
}

// CheckModels is OpenRouter's startup check: the steering model must list
// tools and image input, the scoring model response_format (and image input
// when thumbnails are scored).
func (c *Client) CheckModels(ctx context.Context, scoreWithThumbnails bool) error {
	if c.o.Variant != OpenRouter {
		return nil
	}
	// Run with the first usable key; a 401 marks that key rejected and the
	// next one is tried (KEY-ROUTING.md 7.4).
	var data []byte
	_, err := c.o.Keys.Call(ctx, keys.OpenRouter, c.o.MaxWait, nil, func(ctx context.Context, l keys.Lease) (keys.Verdict, error) {
		status, h, b, err := c.post(ctx, "/models", nil, 60*time.Second, l.Key())
		if err != nil {
			return keys.Verdict{Kind: keys.NotKey}, fmt.Errorf("openrouter: model list unreachable")
		}
		v := keys.ClassifyOpenRouter(status, h, b, time.Now())
		if status != http.StatusOK {
			return v, fmt.Errorf("openrouter: model list returned HTTP %d", status)
		}
		data = b
		return v, nil
	})
	if err != nil {
		if le := llm.FromKeys(err); le != nil {
			return fmt.Errorf("openrouter: model list: %s", le.Message)
		}
		return err
	}
	var list struct {
		Data []ModelInfo `json:"data"`
	}
	if err := json.Unmarshal(data, &list); err != nil {
		return fmt.Errorf("openrouter: bad model list")
	}
	find := func(id string) *ModelInfo {
		for i := range list.Data {
			if list.Data[i].ID == id {
				return &list.Data[i]
			}
		}
		return nil
	}
	has := func(xs []string, x string) bool {
		for _, v := range xs {
			if v == x {
				return true
			}
		}
		return false
	}
	var problems []string
	steer := find(c.o.Settings.SteerModel)
	switch {
	case steer == nil:
		problems = append(problems, fmt.Sprintf("steering model %q not found", c.o.Settings.SteerModel))
	default:
		if !has(steer.SupportedParameters, "tools") {
			problems = append(problems, fmt.Sprintf("steering model %q does not support tools", steer.ID))
		}
		if !has(steer.Architecture.InputModalities, "image") {
			problems = append(problems, fmt.Sprintf("steering model %q does not take images", steer.ID))
		}
		c.SetVision(llm.PurposeSteer, has(steer.Architecture.InputModalities, "image"))
	}
	if fb := c.o.Settings.SteerFallbackModel; fb != "" {
		switch m := find(fb); {
		case m == nil:
			problems = append(problems, fmt.Sprintf("steering fallback model %q not found", fb))
		case !has(m.SupportedParameters, "tools"):
			problems = append(problems, fmt.Sprintf("steering fallback model %q does not support tools", fb))
		case !has(m.Architecture.InputModalities, "image"):
			problems = append(problems, fmt.Sprintf("steering fallback model %q does not take images", fb))
		}
	}
	score := find(c.o.Settings.ScoreModel)
	switch {
	case score == nil:
		problems = append(problems, fmt.Sprintf("scoring model %q not found", c.o.Settings.ScoreModel))
	default:
		if !has(score.SupportedParameters, "response_format") {
			problems = append(problems, fmt.Sprintf("scoring model %q does not support response_format", score.ID))
		}
		img := has(score.Architecture.InputModalities, "image")
		if scoreWithThumbnails && !img {
			problems = append(problems, fmt.Sprintf("scoring model %q does not take images (ScoreWithThumbnails is on)", score.ID))
		}
		c.SetVision(llm.PurposeScore, img)
	}
	// The topic, niche and lead models (TOPICS.md 4.1, LEADS.md 5.3 and 6)
	// need structured output, like scoring.
	checked := map[string]bool{c.o.Settings.ScoreModel: true}
	for _, pm := range []struct{ purpose, what string }{{llm.PurposeTopics, "topic"}, {llm.PurposeNiches, "niche"}, {llm.PurposeLeads, "lead"}} {
		m := c.o.Settings.Model(pm.purpose)
		if checked[m] {
			continue
		}
		checked[m] = true
		switch found := find(m); {
		case found == nil:
			problems = append(problems, fmt.Sprintf("%s model %q not found", pm.what, m))
		case !has(found.SupportedParameters, "response_format"):
			problems = append(problems, fmt.Sprintf("%s model %q does not support response_format", pm.what, found.ID))
		}
	}
	if len(problems) > 0 {
		return errors.New("openrouter: " + strings.Join(problems, "; "))
	}
	return nil
}
