// Package gemini shows public YouTube videos to a Gemini model. It uses
// Google's own generateContent call, because the OpenAI-format endpoint Iris
// uses for everything else takes no videos. Google reads the video from its
// link; nothing is downloaded here.
package gemini

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/shtmthw/Iris/iris/internal/keys"
	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/textx"
)

const (
	// Host serves both the native and the OpenAI-format API.
	Host           = "generativelanguage.googleapis.com"
	defaultTimeout = 120 * time.Second
	maxRetries     = 2 // of a 408, a 5xx or a network failure
	maxResponse    = 8 << 20
	defaultRest    = time.Minute      // after a 429 that names no time
	maxShortRest   = 10 * time.Minute // a longer one is a day's limit
	// A key refused this many times in a row, each after resting, is over
	// a limit that the answer didn't name: it rests until the daily reset.
	maxStrikes = 5
)

// BaseURL is the native API's base for the OpenAI-format base URL of
// Google's API, false when u is another provider's.
func BaseURL(u string) (string, bool) {
	p, err := url.Parse(u)
	if err != nil || p.Host != Host {
		return "", false
	}
	return strings.TrimSuffix(strings.TrimRight(u, "/"), "/openai"), true
}

// Options configure a Client.
type Options struct {
	BaseURL    string // such as https://generativelanguage.googleapis.com/v1beta
	Model      string
	Keys       *keys.Registry
	Service    keys.Service // the ring that holds the Google keys
	OnUsage    func(purpose, model string, in, out int)
	OnPlan     func(plan, why string) // told when watching moves to another plan
	HTTPClient *http.Client
	Timeout    time.Duration
	Now        func() time.Time
	Sleep      func(context.Context, time.Duration) error // tests
}

// Client is an llm.Watcher.
type Client struct {
	o Options

	mu sync.Mutex
	// Limits on watching, by key fingerprint. They stay here and are not
	// reported to the key ring: the daily limit on YouTube videos must not
	// stop the same key from scoring and cutting.
	rest map[string]limit
	// plan is how videos are shown now, and proven that it has worked.
	plan   plan
	proven bool
}

type limit struct {
	until   time.Time
	daily   bool
	strikes int
}

// New returns a Client.
func New(o Options) *Client {
	if o.HTTPClient == nil {
		o.HTTPClient = &http.Client{}
	}
	if o.Timeout <= 0 {
		o.Timeout = defaultTimeout
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Sleep == nil {
		o.Sleep = func(ctx context.Context, d time.Duration) error {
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
	o.BaseURL = strings.TrimRight(o.BaseURL, "/")
	return &Client{o: o, rest: map[string]limit{}}
}

type fileData struct {
	FileURI string `json:"fileUri"`
}

type part struct {
	Text            string         `json:"text,omitempty"`
	FileData        *fileData      `json:"fileData,omitempty"`
	MediaProcessing string         `json:"mediaProcessing,omitempty"`
	VideoMetadata   *videoMetadata `json:"videoMetadata,omitempty"`
}

type content struct {
	Role  string `json:"role,omitempty"`
	Parts []part `json:"parts"`
}

type generationConfig struct {
	ResponseMIMEType   string          `json:"responseMimeType,omitempty"`
	ResponseJSONSchema json.RawMessage `json:"responseJsonSchema,omitempty"`
	MaxOutputTokens    int             `json:"maxOutputTokens,omitempty"`
	MediaResolution    string          `json:"mediaResolution"`
}

type request struct {
	SystemInstruction *content         `json:"systemInstruction,omitempty"`
	Contents          []content        `json:"contents"`
	GenerationConfig  generationConfig `json:"generationConfig"`
}

// build returns the JSON body for r under plan p.
func build(r llm.WatchRequest, p plan) ([]byte, error) {
	ps := append(p.parts(r), part{Text: r.Text})
	body := request{Contents: []content{{Role: "user", Parts: ps}},
		GenerationConfig: generationConfig{MaxOutputTokens: r.MaxTokens, MediaResolution: "MEDIA_RESOLUTION_LOW"}}
	if r.System != "" {
		body.SystemInstruction = &content{Parts: []part{{Text: r.System}}}
	}
	if r.JSONSchema != nil {
		body.GenerationConfig.ResponseMIMEType, body.GenerationConfig.ResponseJSONSchema = "application/json", r.JSONSchema
	}
	return json.Marshal(body)
}

// Watch implements llm.Watcher.
func (c *Client) Watch(ctx context.Context, r llm.WatchRequest) (llm.Response, error) {
	p := c.current()
	resp, err := c.watch(ctx, r, p)
	if err == nil {
		c.worked(p, resp.InputTokens)
		return resp, nil
	}
	// The plan may be what the model refuses, as long as it has never
	// worked. If the video works another way, that was it; if not, it is
	// the video.
	var le *llm.Error
	if errors.As(err, &le) && le.Status == http.StatusBadRequest && c.untried(p) {
		for next := max(p+1, seconds); next <= wholeVideo; next++ {
			if resp, err2 := c.watch(ctx, r, next); err2 == nil {
				c.moveOn(p, next, "refused: "+le.Message)
				c.worked(next, resp.InputTokens)
				return resp, nil
			}
		}
	}
	return resp, err
}

// watch makes the call for r under plan p.
func (c *Client) watch(ctx context.Context, r llm.WatchRequest, p plan) (llm.Response, error) {
	body, err := build(r, p)
	if err != nil {
		return llm.Response{}, err
	}
	retries := 0
	for {
		l, err := c.key(ctx)
		if err != nil {
			return llm.Response{}, err
		}
		status, data, err := c.post(ctx, body, l.Key())
		if ctx.Err() != nil {
			return llm.Response{}, ctx.Err()
		}
		e := parseError(data)
		switch {
		case err != nil || status == http.StatusRequestTimeout || status >= 500:
			if retries++; retries > maxRetries {
				msg := "no answer"
				if err == nil {
					msg = e.message()
				} else if errors.Is(err, context.DeadlineExceeded) {
					msg = "no answer within " + c.o.Timeout.String()
				}
				return llm.Response{}, &llm.Error{Code: llm.CodeUnavailable, Status: status, Message: msg}
			}
			if err := c.o.Sleep(ctx, time.Second<<retries); err != nil {
				return llm.Response{}, err
			}
		case status == http.StatusTooManyRequests:
			c.limited(l, e) // on to another key, or none is left
		case e.badKey(status):
			c.o.Keys.Report(l, keys.Verdict{Kind: keys.Rejected})
		case status != http.StatusOK:
			return llm.Response{}, &llm.Error{Code: llm.CodeProvider, Status: status, Message: e.message()}
		default:
			c.answered(l)
			resp, err := parse(data)
			if err == nil {
				resp.Message.Model = c.o.Model
				if c.o.OnUsage != nil {
					c.o.OnUsage("watch", c.o.Model, resp.InputTokens, resp.OutputTokens)
				}
			}
			return resp, err
		}
	}
}

// key returns a lease on a key that may watch now, or a *llm.BusyError, or
// the ring's own error when it has no key at all.
func (c *Client) key(ctx context.Context) (keys.Lease, error) {
	now := c.o.Now()
	ls := c.o.Keys.Usable(c.o.Service)
	c.mu.Lock()
	var busy *llm.BusyError
	for _, l := range ls {
		m := c.rest[l.Fingerprint()]
		if !m.until.After(now) {
			c.mu.Unlock()
			return l, nil
		}
		if busy == nil || m.until.Before(busy.Until) {
			busy = &llm.BusyError{Until: m.until, Daily: m.daily}
		}
	}
	c.mu.Unlock()
	if busy != nil {
		return keys.Lease{}, busy
	}
	// Every key is cooling down for another step, or there is none.
	l, err := c.o.Keys.Acquire(ctx, c.o.Service, 0)
	var al *keys.AllLimitedError
	if errors.As(err, &al) {
		return keys.Lease{}, &llm.BusyError{Until: al.Until, Daily: al.Until.Sub(now) > maxShortRest}
	}
	if le := llm.FromKeys(err); le != nil {
		return keys.Lease{}, le
	}
	return l, err
}

// limited records a 429 for l's key.
func (c *Client) limited(l keys.Lease, e apiError) {
	now := c.o.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.rest[l.Fingerprint()]
	if m.until.After(now) {
		return // a call that was under way when the key was put to rest
	}
	m.strikes++
	d := e.retryDelay()
	if m.daily = e.daily() || d > maxShortRest || m.strikes >= maxStrikes; m.daily {
		m.until, m.strikes = keys.NextPacificMidnight(now), 0
	} else {
		if d <= 0 {
			d = defaultRest
		}
		m.until = now.Add(d)
	}
	c.rest[l.Fingerprint()] = m
}

func (c *Client) answered(l keys.Lease) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if m, ok := c.rest[l.Fingerprint()]; ok && !m.until.After(c.o.Now()) {
		delete(c.rest, l.Fingerprint())
	}
}

func (c *Client) post(ctx context.Context, body []byte, key string) (int, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, c.o.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.o.BaseURL+"/models/"+url.PathEscape(c.o.Model)+":generateContent", bytes.NewReader(body))
	if err != nil {
		return 0, nil, errors.New("bad request URL")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-goog-api-key", key)
	resp, err := c.o.HTTPClient.Do(req)
	if err == nil {
		defer resp.Body.Close()
		var data []byte
		if data, err = io.ReadAll(io.LimitReader(resp.Body, maxResponse)); err == nil {
			return resp.StatusCode, data, nil
		}
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return 0, nil, context.DeadlineExceeded
	}
	return 0, nil, errors.New("network failure") // the error's own text holds the URL
}

// apiError is Google's error body.
type apiError struct {
	Error struct {
		Message string `json:"message"`
		Status  string `json:"status"`
		Details []struct {
			Reason     string `json:"reason"`     // ErrorInfo
			RetryDelay string `json:"retryDelay"` // RetryInfo, such as "34.07s"
			Violations []struct {
				QuotaID string `json:"quotaId"`
			} `json:"violations"` // QuotaFailure
		} `json:"details"`
	} `json:"error"`
}

func parseError(data []byte) (e apiError) {
	json.Unmarshal(data, &e) //nolint:errcheck // an unreadable body leaves e empty
	return e
}

func (e apiError) message() string {
	if m := textx.Plain(e.Error.Message, 240); m != "" {
		return m
	}
	return "no message"
}

// badKey reports an answer about the key. A video Google can't open is a
// 400 or 403 too, so the status alone doesn't say.
func (e apiError) badKey(status int) bool {
	for _, d := range e.Error.Details {
		if strings.HasPrefix(d.Reason, "API_KEY_") {
			return true
		}
	}
	return status == http.StatusUnauthorized || (status == 400 || status == 403) && strings.Contains(strings.ToLower(e.Error.Message), "api key")
}

func (e apiError) retryDelay() time.Duration {
	for _, d := range e.Error.Details {
		if t, err := time.ParseDuration(d.RetryDelay); err == nil {
			return t
		}
	}
	return 0
}

func (e apiError) daily() bool {
	for _, d := range e.Error.Details {
		for _, v := range d.Violations {
			if strings.Contains(v.QuotaID, "PerDay") {
				return true
			}
		}
	}
	m := strings.ToLower(e.Error.Message)
	return strings.Contains(m, "per day") || strings.Contains(m, "daily")
}

// parse reads a generateContent answer. One with no text at all (blocked)
// is a refusal of this request.
func parse(data []byte) (llm.Response, error) {
	var r struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text    string `json:"text"`
					Thought bool   `json:"thought"`
				} `json:"parts"`
			} `json:"content"`
			FinishReason string `json:"finishReason"`
		} `json:"candidates"`
		PromptFeedback struct {
			BlockReason string `json:"blockReason"`
		} `json:"promptFeedback"`
		Usage struct {
			Prompt     int `json:"promptTokenCount"`
			Candidates int `json:"candidatesTokenCount"`
			Thoughts   int `json:"thoughtsTokenCount"`
		} `json:"usageMetadata"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return llm.Response{}, &llm.Error{Code: llm.CodeBadResponse, Message: "the answer is not JSON"}
	}
	out := llm.Response{InputTokens: r.Usage.Prompt, OutputTokens: r.Usage.Candidates + r.Usage.Thoughts, StopReason: llm.StopOther}
	why := r.PromptFeedback.BlockReason
	if len(r.Candidates) > 0 {
		c := r.Candidates[0]
		for _, p := range c.Content.Parts {
			if !p.Thought {
				out.Message.Text += p.Text
			}
		}
		switch why = c.FinishReason; why {
		case "STOP":
			out.StopReason = llm.StopEnd
		case "MAX_TOKENS":
			out.StopReason = llm.StopMaxTokens
		}
	}
	out.Message.Role = llm.Assistant
	if strings.TrimSpace(out.Message.Text) == "" && out.StopReason != llm.StopMaxTokens {
		return out, &llm.Error{Code: llm.CodeProvider, Status: http.StatusOK, Message: "no answer (" + textx.Plain(cmpOr(why, "no reason given"), 60) + ")"}
	}
	return out, nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
