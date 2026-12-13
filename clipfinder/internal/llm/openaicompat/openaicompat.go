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
	"time"

	"github.com/shtmthw/clipfinder/internal/httpx"
	"github.com/shtmthw/clipfinder/internal/llm"
	"github.com/shtmthw/clipfinder/internal/textx"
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

// Defaults [DEFAULT].
const (
	DefaultScoreTimeout = 120 * time.Second
	DefaultSteerTimeout = 300 * time.Second
	DefaultMaxTokens    = 16000
	MaxRetries          = 3
	maxResponse         = 32 << 20
)

// Options configure a Client.
type Options struct {
	Variant  Variant
	BaseURL  string // default per variant; ".../chat/completions" is appended
	Key      string
	Settings llm.Settings

	// OpenRouter only.
	AppTitle       string // X-OpenRouter-Title [DEFAULT "clipfinder"]
	Referer        string // HTTP-Referer
	DataCollection string // provider.data_collection [DEFAULT "deny"]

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
			o.AppTitle = "clipfinder"
		}
		if o.DataCollection == "" {
			o.DataCollection = "deny"
		}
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
	msgs, err := c.encodeMessages(r)
	if err != nil {
		return nil, err
	}
	body := chatRequest{Model: c.o.Settings.Model(r.Purpose), Messages: msgs}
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

func (c *Client) encodeMessages(r llm.Request) ([]json.RawMessage, error) {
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
				out = append(out, append(json.RawMessage(nil), m.Raw...))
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
	return id + " at " + strings.Join(ts, ", ")
}

type apiError struct {
	Code    json.RawMessage `json:"code"`
	Message string          `json:"message"`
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
	msg := textx.Plain(e.Message, 200)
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

// Chat implements llm.Model.
func (c *Client) Chat(ctx context.Context, r llm.Request) (llm.Response, error) {
	body, err := c.BuildRequest(r)
	if err != nil {
		return llm.Response{}, err
	}
	timeout := c.o.SteerTimeout
	if r.Purpose == llm.PurposeScore {
		timeout = c.o.ScoreTimeout
	}
	var lastErr error
	for attempt := 0; attempt <= MaxRetries; attempt++ {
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
		resp, retry, err := c.once(ctx, body, timeout)
		if err == nil || !retry {
			return resp, err
		}
		lastErr = err
		if ctx.Err() != nil {
			return llm.Response{}, ctx.Err()
		}
	}
	var re *retryErr
	if errors.As(lastErr, &re) {
		return llm.Response{}, &llm.Error{Code: llm.CodeUnavailable, Status: re.status, Message: "backend unavailable after retries"}
	}
	return llm.Response{}, &llm.Error{Code: llm.CodeUnavailable, Message: "backend unreachable after retries"}
}

type retryErr struct {
	status int
	after  time.Duration
}

func (e *retryErr) Error() string { return fmt.Sprintf("retryable HTTP %d", e.status) }

func (c *Client) once(ctx context.Context, body []byte, timeout time.Duration) (llm.Response, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.o.BaseURL+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return llm.Response{}, false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+c.o.Key)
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
		return llm.Response{}, true, &retryErr{}
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return llm.Response{}, true, &retryErr{status: resp.StatusCode}
	}
	if code := llm.StatusCode(resp.StatusCode); code != "" {
		return llm.Response{}, false, &llm.Error{Code: code, Status: resp.StatusCode, Message: errMessage(data)}
	}
	if resp.StatusCode == 408 || resp.StatusCode == 429 || resp.StatusCode >= 500 {
		return llm.Response{}, true, &retryErr{status: resp.StatusCode, after: httpx.ParseRetryAfter(resp.Header.Get("Retry-After"), time.Now())}
	}
	if resp.StatusCode != http.StatusOK {
		return llm.Response{}, false, &llm.Error{Code: llm.CodeProvider, Status: resp.StatusCode, Message: errMessage(data)}
	}
	out, err := c.ParseResponse(data)
	return out, false, err
}

func errMessage(body []byte) string {
	var e struct {
		Error apiError `json:"error"`
	}
	if json.Unmarshal(body, &e) == nil && e.Error.Message != "" {
		return textx.Plain(e.Error.Message, 200)
	}
	return "request rejected"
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
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.o.BaseURL+"/models", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.o.Key)
	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("openrouter: model list unreachable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("openrouter: model list returned HTTP %d", resp.StatusCode)
	}
	var list struct {
		Data []ModelInfo `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponse)).Decode(&list); err != nil {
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
	if len(problems) > 0 {
		return errors.New("openrouter: " + strings.Join(problems, "; "))
	}
	return nil
}
