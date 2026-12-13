package httpx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/shtmthw/clipfinder/internal/keys"
)

// ErrNoRegistry is returned for a keyed call on a Client without keys.
var ErrNoRegistry = errors.New("keyed call without a key registry")

// getKeyed is Get for a keyed call (KEY-ROUTING.md 7.1). Answers about the
// key (rate limit, quota, credits, rejection) move the call to the next key
// and don't count as attempts; other failures keep PIPELINE.md 8.3's rule:
// backoff, the same key, at most MaxRetries retries.
func (c *Client) getKeyed(ctx context.Context, call Call, maxBytes int64, red string) ([]byte, error) {
	reg := c.opts.Keys
	if reg == nil {
		return nil, ErrNoRegistry
	}
	ks := call.Key
	classify := ks.Classify
	if classify == nil {
		classify = keys.Classifiers[ks.Service]
	}
	maxWait := ks.MaxWait
	if maxWait == 0 {
		maxWait = c.opts.KeyWait
	}
	var lastErr error
	for attempt := 0; attempt <= MaxRetries; attempt++ {
		if attempt > 0 {
			if err := c.sleep(ctx, Backoff(attempt, lastErr)); err != nil {
				return nil, err
			}
		}
		var body []byte
		retry := false
		_, err := reg.Call(ctx, ks.Service, maxWait, nil, func(ctx context.Context, l keys.Lease) (keys.Verdict, error) {
			retry = false
			if ks.Before != nil {
				if v, err := ks.Before(l); v.Kind != keys.OK || err != nil {
					if v.Kind == keys.OK {
						v.Kind = keys.NotKey
					}
					return v, err
				}
			}
			if call.BeforeNetwork != nil {
				if err := call.BeforeNetwork(); err != nil {
					return keys.Verdict{Kind: keys.NotKey}, err
				}
			}
			status, h, b, err := c.send(ctx, call, maxBytes, red, &l)
			if err != nil {
				retry = ctx.Err() == nil
				return keys.Verdict{Kind: keys.NotKey}, err
			}
			v := classify(status, h, b, reg.Now())
			if v.Kind == keys.OK {
				if status < 200 || status > 299 {
					// A classifier must not accept an error status.
					v.Kind = keys.NotKey
				} else {
					// Some APIs echo the key back (Europeana puts it in guid,
					// link and apikey); mask it so it never reaches the
					// cache, results or credit lines.
					body = maskKey(b, l.Key())
					return v, nil
				}
			}
			se := &StatusError{Source: call.Source, Status: status, URL: red}
			if v.Kind == keys.NotKey && (status == 429 || status >= 500) {
				retry = true
				return v, &retryAfterError{se, ParseRetryAfter(h.Get("Retry-After"), time.Now())}
			}
			return v, se
		})
		if err == nil {
			return body, nil
		}
		lastErr = err
		var al *keys.AllLimitedError
		if errors.As(err, &al) || errors.Is(err, keys.ErrNoKeys) {
			return nil, err
		}
		if !retry || ctx.Err() != nil {
			break
		}
		c.log.Info("httpx: retrying", "source", call.Source, "url", red, "attempt", attempt+1, "err", err)
	}
	return nil, lastErr
}

// send makes one request and returns the status, headers and body, with
// error bodies capped at 64 KiB. With a lease, the key is applied and the
// lease's own rate-limit bucket is used.
func (c *Client) send(ctx context.Context, call Call, maxBytes int64, red string, l *keys.Lease) (int, http.Header, []byte, error) {
	slot := -1
	if l != nil {
		slot = l.Slot
	}
	release, err := c.acquire(ctx, call.Source, slot)
	if err != nil {
		return 0, nil, nil, err
	}
	defer release()
	method := call.Method
	if method == "" {
		method = http.MethodGet
	}
	req, err := http.NewRequestWithContext(ctx, method, call.URL, nil)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("%s: bad request URL %s", call.Source, red)
	}
	for k, vs := range call.Header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	if l != nil && call.Key.Apply != nil {
		call.Key.Apply(req, l.Key())
	}
	ua := c.ua
	if call.UAExtra != "" {
		ua += " " + call.UAExtra
	}
	req.Header.Set("User-Agent", ua)
	if req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return 0, nil, nil, fmt.Errorf("%s: request to %s failed: %s", call.Source, red, redactErr(err))
	}
	defer resp.Body.Close()
	limit := maxBytes
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		limit = 64 << 10
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return 0, nil, nil, fmt.Errorf("%s: reading %s: %s", call.Source, red, redactErr(err))
	}
	if int64(len(body)) > limit {
		if limit == maxBytes {
			return 0, nil, nil, fmt.Errorf("%s: response from %s is larger than %d bytes", call.Source, red, maxBytes)
		}
		body = body[:limit]
	}
	return resp.StatusCode, resp.Header, body, nil
}

// keyMask replaces a key echoed in a response body.
var keyMask = []byte("[REDACTED]")

func maskKey(body []byte, key string) []byte {
	if len(key) < 4 || !bytes.Contains(body, []byte(key)) {
		return body
	}
	return bytes.ReplaceAll(body, []byte(key), keyMask)
}
