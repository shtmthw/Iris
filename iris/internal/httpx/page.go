package httpx

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"time"
)

// PageTimeout bounds one web page, start to finish.
const PageTimeout = 12 * time.Second

// Page is one answer from a website.
type Page struct {
	Status   int
	Type     string // the Content-Type header
	Location string // where a 3xx points
	Body     []byte // up to the cap; the rest is left out
}

// Page reads one page of any public website over https, behind the same
// guard against private addresses as downloads from unlisted hosts. It does
// not follow a redirect: the caller decides whether it may.
func (d *Downloader) Page(ctx context.Context, u *url.URL, max int64) (Page, error) {
	ctx, cancel := context.WithTimeout(ctx, PageTimeout)
	defer cancel()
	if p := u.Port(); p != "" && p != "443" {
		return Page{}, ErrHostNotAllowed
	}
	if err := d.checkURL(ctx, u, nil); err != nil {
		return Page{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return Page{}, ErrHostNotAllowed
	}
	req.Header.Set("User-Agent", d.ua)
	req.Header.Set("Accept", "text/html,text/plain;q=0.9")
	c := d.client(ctx, Target{}, u)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Do(req)
	if err != nil {
		return Page{}, unwrapURLErr(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, max))
	if err != nil {
		return Page{}, unwrapURLErr(err)
	}
	return Page{Status: resp.StatusCode, Type: resp.Header.Get("Content-Type"), Location: resp.Header.Get("Location"), Body: body}, nil
}
