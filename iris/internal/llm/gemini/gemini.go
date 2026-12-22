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
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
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
	// overloadRest is how long a model that answers 5xx is left alone while
	// another one takes its calls.
	overloadRest = 20 * time.Second
)

// Backups are the Gemini models that take over, in this order, while the
// configured one is rate limited or overloaded: Google counts requests and
// tokens for each model apart, so the same key goes on with the next. The
// cheapest comes first. Only Gemini models can open YouTube links, so no
// other provider can stand in.
var Backups = []string{"gemini-3.5-flash-lite", "gemini-3.1-flash-lite", "gemini-3.6-flash", "gemini-3.8-flash"}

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
	BaseURL string   // such as https://generativelanguage.googleapis.com/v1beta
	Models  []string // tried in order
	Keys    *keys.Registry
	Service keys.Service // the ring that holds the Google keys
	OnUsage func(purpose, model string, in, out int)
	OnPlan  func(plan, why string) // told when videos are shown another way
	// OnLimit is told of each 429, 5xx or missing model that sends calls to
	// the next key or model.
	OnLimit    func(model, why string, until time.Time)
	HTTPClient *http.Client
	Timeout    time.Duration
	Now        func() time.Time
	Sleep      func(context.Context, time.Duration) error // tests
}

// Client is an llm.Watcher.
type Client struct {
	o Options

	mu sync.Mutex
	// Limits on watching, by key fingerprint and model. They stay here and
	// are not reported to the key ring: the daily limit on YouTube videos
	// must not stop the same key from scoring and cutting.
	rest map[route]limit
	gone map[string]bool // models Google doesn't know
	// gap is the time between two calls that keeps a route under the
	// requests a minute Google named in a 429, and next when it is due.
	gap  map[route]time.Duration
	next map[route]time.Time
	// one: videos are shown as one clip; proven: spread seconds have worked.
	one, proven bool
}

// route is a key and a model to send a call to.
type route struct{ key, model string }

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
	return &Client{o: o, rest: map[route]limit{}, gone: map[string]bool{}, gap: map[route]time.Duration{}, next: map[route]time.Time{}}
}

type fileData struct {
	FileURI string `json:"fileUri"`
}

type part struct {
	Text          string         `json:"text,omitempty"`
	FileData      *fileData      `json:"fileData,omitempty"`
	VideoMetadata *videoMetadata `json:"videoMetadata,omitempty"`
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
	ThinkingConfig     *thinkingConfig `json:"thinkingConfig,omitempty"`
}

type thinkingConfig struct {
	ThinkingLevel string `json:"thinkingLevel"`
}

type request struct {
	SystemInstruction *content         `json:"systemInstruction,omitempty"`
	Contents          []content        `json:"contents"`
	GenerationConfig  generationConfig `json:"generationConfig"`
}

// build returns the JSON body for r sent to model. The bigger models think
// for longer unless told not to; the lite ones hardly do.
func build(r llm.WatchRequest, model string, one bool) ([]byte, error) {
	ps := append(moments(r, one), part{Text: r.Text})
	body := request{Contents: []content{{Role: "user", Parts: ps}},
		GenerationConfig: generationConfig{MaxOutputTokens: r.MaxTokens, MediaResolution: "MEDIA_RESOLUTION_LOW"}}
	if !strings.Contains(model, "lite") {
		body.GenerationConfig.ThinkingConfig = &thinkingConfig{"LOW"}
	}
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
	one := c.oneClip()
	resp, err := c.watch(ctx, r, one)
	if err == nil {
		if !one {
			c.worked(resp.InputTokens)
		}
		return resp, nil
	}
	// Before the spread seconds have ever worked, a refusal may be about
	// them and not the video.
	var le *llm.Error
	if errors.As(err, &le) && le.Status == http.StatusBadRequest && c.untried() {
		if resp, err2 := c.watch(ctx, r, true); err2 == nil {
			c.useOneClip("refused: " + le.Message)
			return resp, nil
		}
	}
	return resp, err
}

// watch sends r to the first key and model that can take it, and on to the
// next when they are limited or overloaded.
func (c *Client) watch(ctx context.Context, r llm.WatchRequest, one bool) (llm.Response, error) {
	failures := 0
	for {
		l, model, err := c.route(ctx)
		if err != nil {
			return llm.Response{}, err
		}
		body, err := build(r, model, one)
		if err != nil {
			return llm.Response{}, err
		}
		status, data, err := c.post(ctx, body, model, l.Key())
		if ctx.Err() != nil {
			return llm.Response{}, ctx.Err()
		}
		e := parseError(data)
		rt := route{l.Fingerprint(), model}
		switch {
		case err != nil || status == http.StatusRequestTimeout || status >= 500:
			msg := "no answer"
			if err == nil {
				msg = e.message()
			} else if errors.Is(err, context.DeadlineExceeded) {
				msg = "no answer within " + c.o.Timeout.String()
			}
			if failures++; failures > maxRetries+len(c.o.Models)-1 {
				return llm.Response{}, &llm.Error{Code: llm.CodeUnavailable, Status: status, Message: msg}
			}
			if status >= 500 && c.others(rt) {
				c.setRest(rt, limit{until: c.o.Now().Add(overloadRest)}, fmt.Sprintf("HTTP %d: %s", status, msg))
				continue
			}
			if err := c.o.Sleep(ctx, time.Second<<failures); err != nil {
				return llm.Response{}, err
			}
		case status == http.StatusTooManyRequests:
			c.limited(rt, e)
		case status == http.StatusNotFound && strings.Contains(e.Error.Message, "models/"):
			c.dropModel(model, e.message())
		case e.badKey(status):
			c.o.Keys.Report(l, keys.Verdict{Kind: keys.Rejected})
		case status != http.StatusOK:
			return llm.Response{}, &llm.Error{Code: llm.CodeProvider, Status: status, Message: e.message()}
		default:
			c.answered(rt)
			resp, err := parse(data)
			if err == nil {
				resp.Message.Model = model
				if c.o.OnUsage != nil {
					c.o.OnUsage("watch", model, resp.InputTokens, resp.OutputTokens)
				}
			}
			return resp, err
		}
	}
}

// route picks the first model with a key that may watch now: the preferred
// model on every key, then the next. With none it returns a *llm.BusyError,
// or the ring's own error when there is no key at all.
func (c *Client) route(ctx context.Context) (keys.Lease, string, error) {
	now := c.o.Now()
	ls := c.o.Keys.Usable(c.o.Service)
	c.mu.Lock()
	var busy *llm.BusyError
	var due time.Time // of the first route that is only paced
	for _, m := range c.o.Models {
		if c.gone[m] {
			continue
		}
		for _, l := range ls {
			rt := route{l.Fingerprint(), m}
			x := c.rest[rt]
			if !x.until.After(now) {
				if at := c.next[rt]; at.After(now) {
					if due.IsZero() || at.Before(due) {
						due = at
					}
					continue
				}
				if g := c.gap[rt]; g > 0 {
					c.next[rt] = now.Add(g)
				}
				c.mu.Unlock()
				return l, m, nil
			}
			if busy == nil || x.until.Before(busy.Until) {
				busy = &llm.BusyError{Until: x.until, Daily: x.daily}
			}
		}
	}
	none := len(ls) > 0 && busy == nil && due.IsZero()
	c.mu.Unlock()
	if !due.IsZero() {
		if err := c.o.Sleep(ctx, due.Sub(now)); err != nil {
			return keys.Lease{}, "", err
		}
		return c.route(ctx)
	}
	if none {
		return keys.Lease{}, "", &llm.Error{Code: llm.CodeProvider, Status: http.StatusNotFound, Message: "Google knows none of the models that watch videos"}
	}
	if busy != nil {
		return keys.Lease{}, "", busy
	}
	// Every key is cooling down for another step, or there is none.
	_, err := c.o.Keys.Acquire(ctx, c.o.Service, 0)
	var al *keys.AllLimitedError
	if errors.As(err, &al) {
		return keys.Lease{}, "", &llm.BusyError{Until: al.Until, Daily: al.Until.Sub(now) > maxShortRest}
	}
	if le := llm.FromKeys(err); le != nil {
		return keys.Lease{}, "", le
	}
	if err == nil { // a key came free in between
		return c.route(ctx)
	}
	return keys.Lease{}, "", err
}

// others reports whether another model could take a call now.
func (c *Client) others(rt route) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, m := range c.o.Models {
		if m != rt.model && !c.gone[m] && !c.rest[route{rt.key, m}].until.After(c.o.Now()) {
			return true
		}
	}
	return false
}

func (c *Client) setRest(rt route, x limit, why string) {
	c.mu.Lock()
	c.rest[rt] = x
	c.mu.Unlock()
	c.told(rt.model, why, x.until)
}

func (c *Client) told(model, why string, until time.Time) {
	if c.o.OnLimit != nil {
		c.o.OnLimit(model, why, until)
	}
}

func (c *Client) dropModel(model, why string) {
	c.mu.Lock()
	c.gone[model] = true
	c.mu.Unlock()
	c.told(model, why, time.Time{})
}

// limited records a 429 for a key and model.
func (c *Client) limited(rt route, e apiError) {
	now := c.o.Now()
	c.mu.Lock()
	x := c.rest[rt]
	if x.until.After(now) {
		c.mu.Unlock()
		return // a call that was under way when they were put to rest
	}
	x.strikes++
	if n := e.perMinute(); n > 0 {
		c.gap[rt] = time.Minute / time.Duration(n)
	}
	d := e.retryDelay()
	if x.daily = e.daily() || d > maxShortRest || x.strikes >= maxStrikes; x.daily {
		x.until, x.strikes = keys.NextPacificMidnight(now), 0
	} else {
		if d <= 0 {
			d = defaultRest
		}
		x.until = now.Add(d)
	}
	c.mu.Unlock()
	c.setRest(rt, x, e.quota())
}

func (c *Client) answered(rt route) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if x, ok := c.rest[rt]; ok && !x.until.After(c.o.Now()) {
		delete(c.rest, rt)
	}
}

func (c *Client) post(ctx context.Context, body []byte, model, key string) (int, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, c.o.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.o.BaseURL+"/models/"+url.PathEscape(model)+":generateContent", bytes.NewReader(body))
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
				QuotaID    string      `json:"quotaId"`
				QuotaValue json.Number `json:"quotaValue"` // "15"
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

// perMinute is the number of requests a minute a 429 says are allowed, 0
// when it is about something else.
func (e apiError) perMinute() int {
	for _, d := range e.Error.Details {
		for _, v := range d.Violations {
			if strings.Contains(v.QuotaID, "Requests") && strings.Contains(v.QuotaID, "PerMinute") {
				n, _ := strconv.Atoi(v.QuotaValue.String())
				return max(n, 0)
			}
		}
	}
	return 0
}

// quota says which limit a 429 was about: Google's quota ids and its words.
func (e apiError) quota() string {
	var ids []string
	for _, d := range e.Error.Details {
		for _, v := range d.Violations {
			ids = append(ids, v.QuotaID)
		}
	}
	return textx.Plain(strings.Join(append(ids, e.message()), " "), 400)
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

// limitZero is how Google says that a tier has no quota for a model.
var limitZero = regexp.MustCompile(`limit: 0\b`)

func (e apiError) daily() bool {
	for _, d := range e.Error.Details {
		for _, v := range d.Violations {
			if strings.Contains(v.QuotaID, "PerDay") {
				return true
			}
		}
	}
	m := strings.ToLower(e.Error.Message)
	return strings.Contains(m, "per day") || strings.Contains(m, "daily") || limitZero.MatchString(m)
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
