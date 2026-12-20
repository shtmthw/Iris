// Package anthropic is the Claude backend, through the official Go SDK
// (PIPELINE.md 7.4). Thinking stays adaptive (it can't be disabled on
// claude-opus-5-5); depth is set with output_config.effort. Server-side
// refusal fallbacks are on by default.
package anthropic

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strings"
	"time"

	sdk "github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"
	"github.com/anthropics/anthropic-sdk-go/v2/packages/param"
	"github.com/anthropics/anthropic-sdk-go/v2/shared/constant"

	"github.com/shtmthw/Iris/iris/internal/keys"
	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/textx"
)

// Defaults [DEFAULT].
const (
	DefaultModel        = "claude-opus-5-5"
	DefaultMaxTokens    = 16000
	DefaultScoreTimeout = 120 * time.Second
	DefaultSteerTimeout = 300 * time.Second
	DefaultMaxWait      = 60 * time.Second
	MaxRetries          = 3
)

// Options configure a Client.
type Options struct {
	// Keys is the key registry (the anthropic ring is used). Key is a
	// shortcut for a single fixed key (tests, tools).
	Keys         *keys.Registry
	Key          string
	MaxWait      time.Duration                              // wait when every key is cooling [DEFAULT 60 s]
	Sleep        func(context.Context, time.Duration) error // backoff; tests replace it
	Settings     llm.Settings
	BaseURL      string       // tests point this at an httptest server
	HTTPClient   *http.Client // optional
	NoFallbacks  bool         // turn off server-side refusal fallbacks
	ScoreTimeout time.Duration
	SteerTimeout time.Duration
}

// Client is an llm.Model backed by the Claude Messages API.
type Client struct {
	o   Options
	cli sdk.Client
}

// New returns a Client.
func New(o Options) *Client {
	if o.Settings.ScoreModel == "" {
		o.Settings.ScoreModel = DefaultModel
	}
	if o.Settings.SteerModel == "" {
		o.Settings.SteerModel = DefaultModel
	}
	if o.Settings.MaxTokens <= 0 {
		o.Settings.MaxTokens = DefaultMaxTokens
	}
	if o.ScoreTimeout <= 0 {
		o.ScoreTimeout = DefaultScoreTimeout
	}
	if o.SteerTimeout <= 0 {
		o.SteerTimeout = DefaultSteerTimeout
	}
	if o.Keys == nil {
		o.Keys = llm.SingleKey(keys.Anthropic, o.Key)
	}
	o.Key = ""
	if o.MaxWait <= 0 {
		o.MaxWait = DefaultMaxWait
	}
	if o.Sleep == nil {
		o.Sleep = sleepCtx
	}
	// No SDK retries: a 429 must reach the key ring, and 5xx/529 retries are
	// done here on the same key (KEY-ROUTING.md 7.4). The key is passed per
	// request with option.WithAPIKey; the SDK uses the last credential option.
	opts := []option.RequestOption{option.WithMaxRetries(0)}
	if o.BaseURL != "" {
		opts = append(opts, option.WithBaseURL(o.BaseURL))
	}
	if o.HTTPClient != nil {
		opts = append(opts, option.WithHTTPClient(o.HTTPClient))
	}
	return &Client{o: o, cli: sdk.NewClient(opts...)}
}

func (c *Client) Name(purpose string) string { return c.o.Settings.Model(purpose) }

// Vision: Claude Opus 5.5 takes images for both purposes.
func (c *Client) Vision(string) bool { return true }

// toolDef is the shape of tools.AnthropicTools().
type toolDef struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	InputSchema struct {
		Properties map[string]any `json:"properties"`
		Required   []string       `json:"required"`
		Extra      map[string]any `json:"-"`
	} `json:"input_schema"`
}

func buildTools(raw []byte) ([]sdk.BetaToolUnionParam, error) {
	var defs []json.RawMessage
	if err := json.Unmarshal(raw, &defs); err != nil {
		return nil, fmt.Errorf("anthropic: bad tool JSON: %w", err)
	}
	var out []sdk.BetaToolUnionParam
	for _, d := range defs {
		var td toolDef
		if err := json.Unmarshal(d, &td); err != nil {
			return nil, fmt.Errorf("anthropic: bad tool JSON: %w", err)
		}
		var schema map[string]any
		json.Unmarshal(d, &struct {
			S *map[string]any `json:"input_schema"`
		}{&schema})
		extra := map[string]any{}
		for k, v := range schema {
			if k != "type" && k != "properties" && k != "required" {
				extra[k] = v // additionalProperties: false, and anything else
			}
		}
		t := sdk.BetaToolParam{
			Name:        td.Name,
			Description: param.NewOpt(td.Description),
			InputSchema: sdk.BetaToolInputSchemaParam{
				Properties:  td.InputSchema.Properties,
				Required:    td.InputSchema.Required,
				ExtraFields: extra,
			},
			// Streaming request with client tools: stream inputs as they are
			// generated. clipcut validates every argument strictly anyway.
			EagerInputStreaming: param.NewOpt(true),
		}
		out = append(out, sdk.BetaToolUnionParam{OfTool: &t})
	}
	return out, nil
}

func imageBlock(img []byte) sdk.BetaImageBlockParam {
	mt := sdk.BetaBase64ImageSourceMediaTypeImageJPEG
	if bytes.HasPrefix(img, []byte("\x89PNG")) {
		mt = sdk.BetaBase64ImageSourceMediaTypeImagePNG
	}
	return sdk.BetaImageBlockParam{Source: sdk.BetaImageBlockParamSourceUnion{
		OfBase64: &sdk.BetaBase64ImageSourceParam{Data: base64.StdEncoding.EncodeToString(img), MediaType: mt},
	}}
}

func (c *Client) encodeMessages(msgs []llm.Message) ([]sdk.BetaMessageParam, error) {
	var out []sdk.BetaMessageParam
	for _, m := range msgs {
		switch m.Role {
		case llm.User:
			blocks := []sdk.BetaContentBlockParamUnion{}
			for _, img := range m.Images {
				ib := imageBlock(img)
				blocks = append(blocks, sdk.BetaContentBlockParamUnion{OfImage: &ib})
			}
			blocks = append(blocks, sdk.NewBetaTextBlock(m.Text))
			out = append(out, sdk.NewBetaUserMessage(blocks...))
		case llm.Assistant:
			if len(m.Raw) == 0 {
				return nil, errors.New("anthropic: assistant message without its content blocks")
			}
			// Re-send the original content blocks, thinking included.
			var bm sdk.BetaMessage
			if err := json.Unmarshal(m.Raw, &bm); err != nil {
				return nil, fmt.Errorf("anthropic: stored assistant message: %w", err)
			}
			out = append(out, bm.ToParam())
		case llm.Tool:
			// All tool results of a round go back in one user message.
			var blocks []sdk.BetaContentBlockParamUnion
			for _, tr := range m.ToolResults {
				content := []sdk.BetaToolResultBlockParamContentUnion{{OfText: &sdk.BetaTextBlockParam{Text: tr.JSON}}}
				for _, img := range tr.Images {
					ib := imageBlock(img)
					content = append(content, sdk.BetaToolResultBlockParamContentUnion{OfImage: &ib})
				}
				r := sdk.BetaToolResultBlockParam{ToolUseID: tr.CallID, Content: content}
				if tr.IsError {
					r.IsError = param.NewOpt(true)
				}
				blocks = append(blocks, sdk.BetaContentBlockParamUnion{OfToolResult: &r})
			}
			out = append(out, sdk.NewBetaUserMessage(blocks...))
		default:
			return nil, fmt.Errorf("anthropic: unknown role %q", m.Role)
		}
	}
	return out, nil
}

// BuildParams returns the request parameters for r. Exported for tests.
func (c *Client) BuildParams(r llm.Request) (sdk.BetaMessageNewParams, error) {
	msgs, err := c.encodeMessages(r.Messages)
	if err != nil {
		return sdk.BetaMessageNewParams{}, err
	}
	maxTok := r.MaxTokens
	if maxTok <= 0 {
		maxTok = c.o.Settings.MaxTokens
	}
	p := sdk.BetaMessageNewParams{
		Model:     sdk.Model(c.o.Settings.Model(r.Purpose)),
		MaxTokens: int64(maxTok),
		Messages:  msgs,
		Thinking:  sdk.BetaThinkingConfigParamUnion{OfAdaptive: &sdk.BetaThinkingConfigAdaptiveParam{}},
	}
	if r.System != "" {
		p.System = []sdk.BetaTextBlockParam{{Text: r.System}}
	}
	if e := c.o.Settings.Effort(r.Purpose); e != "" {
		p.OutputConfig.Effort = sdk.BetaOutputConfigEffort(e)
	}
	if r.JSONSchema != nil {
		var schema map[string]any
		if err := json.Unmarshal(r.JSONSchema, &schema); err != nil {
			return p, fmt.Errorf("anthropic: bad schema: %w", err)
		}
		p.OutputConfig.Format = sdk.BetaJSONOutputFormatParam{Schema: schema}
	}
	if r.Tools != nil {
		tools, err := buildTools(r.Tools.AnthropicJSON())
		if err != nil {
			return p, err
		}
		p.Tools = tools
		// Forced tool choice returns 400 on this model; auto only.
		p.ToolChoice = sdk.BetaToolChoiceUnionParam{OfAuto: &sdk.BetaToolChoiceAutoParam{}}
	}
	if !c.o.NoFallbacks {
		p.Fallbacks = sdk.BetaFallbacksParamUnion{OfDefault: constant.ValueOf[constant.Default]()}
		p.Betas = append(p.Betas, sdk.AnthropicBetaServerSideFallback2026_07_01)
	}
	return p, nil
}

// Chat implements llm.Model. It streams and accumulates the final message.
// Each attempt takes a key from the ring; rate limits, spend caps and
// rejected keys move to the next key, and 5xx/529 retry on the same key.
func (c *Client) Chat(ctx context.Context, r llm.Request) (llm.Response, error) {
	p, err := c.BuildParams(r)
	if err != nil {
		return llm.Response{}, err
	}
	timeout := c.o.SteerTimeout
	if llm.UsesScoreTimeout(r.Purpose) {
		timeout = c.o.ScoreTimeout
	}
	var lastErr error
	for attempt := 0; attempt <= MaxRetries; attempt++ {
		if attempt > 0 {
			wait := time.Second << (attempt - 1)
			wait += time.Duration(rand.Int64N(int64(wait / 4)))
			if err := c.o.Sleep(ctx, wait); err != nil {
				return llm.Response{}, err
			}
		}
		var resp llm.Response
		retry := false
		_, err := c.o.Keys.Call(ctx, keys.Anthropic, c.o.MaxWait, r.Pin, func(ctx context.Context, l keys.Lease) (keys.Verdict, error) {
			retry = false
			msg, err := c.stream(ctx, p, timeout, l.Key())
			if err == nil {
				resp, err = c.toResponse(msg)
				return keys.Verdict{Kind: keys.OK}, err
			}
			if ctx.Err() != nil && errors.Is(err, context.Canceled) {
				return keys.Verdict{Kind: keys.NotKey}, err
			}
			var apiErr *sdk.Error
			if errors.As(err, &apiErr) {
				ra := ""
				if apiErr.Response != nil {
					ra = apiErr.Response.Header.Get("retry-after")
				}
				v := keys.ClassifyAnthropic(apiErr.StatusCode, string(apiErr.Type()), ra, time.Now())
				st := apiErr.StatusCode
				retry = v.Kind == keys.NotKey && (st == 408 || st == 429 || st >= 500)
				return v, mapError(err)
			}
			return keys.Verdict{Kind: keys.NotKey}, mapError(err)
		})
		if err == nil {
			return resp, nil
		}
		if le := llm.FromKeys(err); le != nil {
			return llm.Response{}, le
		}
		if !retry || ctx.Err() != nil {
			return llm.Response{}, err
		}
		lastErr = err
	}
	return llm.Response{}, lastErr
}

// stream makes one streaming call with key.
func (c *Client) stream(ctx context.Context, p sdk.BetaMessageNewParams, timeout time.Duration, key string) (sdk.BetaMessage, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	stream := c.cli.Beta.Messages.NewStreaming(ctx, p, option.WithAPIKey(key))
	defer stream.Close()
	msg := sdk.BetaMessage{}
	for stream.Next() {
		if err := msg.Accumulate(stream.Current()); err != nil {
			return msg, &llm.Error{Code: llm.CodeBadResponse, Message: "could not read the stream"}
		}
	}
	return msg, stream.Err()
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *Client) toResponse(msg sdk.BetaMessage) (llm.Response, error) {
	raw, err := json.Marshal(msg)
	if err != nil {
		return llm.Response{}, err
	}
	resp := llm.Response{
		InputTokens:  int(msg.Usage.InputTokens),
		OutputTokens: int(msg.Usage.OutputTokens),
		Message:      llm.Message{Role: llm.Assistant, Raw: raw},
	}
	// Check stop_reason before reading content.
	switch msg.StopReason {
	case sdk.BetaStopReasonRefusal:
		resp.StopReason = llm.StopRefusal
		return resp, nil
	case sdk.BetaStopReasonEndTurn, sdk.BetaStopReasonStopSequence:
		resp.StopReason = llm.StopEnd
	case sdk.BetaStopReasonToolUse:
		resp.StopReason = llm.StopToolUse
	case sdk.BetaStopReasonMaxTokens, sdk.BetaStopReasonModelContextWindowExceeded:
		resp.StopReason = llm.StopMaxTokens
	default:
		resp.StopReason = llm.StopOther
	}
	var text strings.Builder
	for _, b := range msg.Content {
		switch v := b.AsAny().(type) {
		case sdk.BetaTextBlock:
			text.WriteString(v.Text)
		case sdk.BetaToolUseBlock:
			resp.Message.ToolCalls = append(resp.Message.ToolCalls, llm.ToolCall{ID: v.ID, Name: v.Name, Args: objectArgs(v.JSON.Input.Raw())})
		}
	}
	resp.Message.Text = text.String()
	return resp, nil
}

// objectArgs returns raw when it is a JSON object, else nil (answered with
// BAD_ARGUMENT by the caller; eager streaming does not validate inputs).
func objectArgs(raw string) json.RawMessage {
	b := bytes.TrimSpace([]byte(raw))
	if len(b) == 0 || b[0] != '{' || !json.Valid(b) {
		return nil
	}
	return json.RawMessage(b)
}

func mapError(err error) error {
	var le *llm.Error
	if errors.As(err, &le) {
		return le
	}
	var apiErr *sdk.Error
	if errors.As(err, &apiErr) {
		status := apiErr.StatusCode
		if code := llm.StatusCode(status); code != "" {
			return &llm.Error{Code: code, Status: status, Message: http.StatusText(status)}
		}
		if status == 408 || status == 429 || status >= 500 {
			return &llm.Error{Code: llm.CodeUnavailable, Status: status, Message: "backend unavailable"}
		}
		// The API's own words (such as "model: not found"), as the
		// OpenAI-format adapter keeps them; the status text otherwise.
		msg := textx.Plain(apiErr.Message, 240)
		if msg == "" {
			msg = textx.Plain(http.StatusText(status), 100)
		}
		return &llm.Error{Code: llm.CodeProvider, Status: status, Message: msg}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &llm.Error{Code: llm.CodeUnavailable, Message: "request timed out"}
	}
	// Errors sent as stream events (for example overloaded_error) and
	// connection failures.
	return &llm.Error{Code: llm.CodeProvider, Message: "stream failed"}
}
