package keys

import (
	"bytes"
	"encoding/json"
	"os"
	"regexp"
	"sort"
	"strings"
)

// The key server's Cloudflare Access service token (HOSTING.md 2.8). The
// values are secrets: they come from the environment or the keys file,
// never the config file, go only on the key server fetch, and are redacted
// from logs.
const (
	EnvClientID     = "IRIS_KEYSERVER_CLIENT_ID"
	EnvClientSecret = "IRIS_KEYSERVER_CLIENT_SECRET"
	HeaderClientID  = "CF-Access-Client-Id"
	HeaderSecret    = "CF-Access-Client-Secret"
)

var headerName = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)

// reservedHeaders may not be set from the keys file.
var reservedHeaders = map[string]bool{"host": true, "content-length": true, "transfer-encoding": true, "connection": true,
	"accept": true, "user-agent": true, "cookie": true}

// cleanHeaders keeps the well-formed entries: a header name of letters,
// digits and hyphens that Iris doesn't set itself, and a value of at most
// 1024 bytes with no control characters.
func cleanHeaders(in map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range in {
		v = strings.TrimSpace(v)
		if !headerName.MatchString(k) || reservedHeaders[strings.ToLower(k)] || v == "" || len(v) > 1024 ||
			strings.ContainsFunc(v, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			continue
		}
		out[k] = v
	}
	return out
}

// fileHeaders reads the keys file's "server_headers" object.
func fileHeaders(path string) map[string]string {
	st, err := os.Stat(path)
	if err != nil || st.Size() > MaxDocBytes {
		return nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var top struct {
		ServerHeaders map[string]string `json:"server_headers"`
	}
	if json.Unmarshal(b, &top) != nil {
		return nil
	}
	return cleanHeaders(top.ServerHeaders)
}

// ServerHeaders returns the headers sent on the key server fetch: the
// IRIS_KEYSERVER_CLIENT_ID and IRIS_KEYSERVER_CLIENT_SECRET environment
// variables when both are set, else the keys file's "server_headers".
func (l *Loader) ServerHeaders() map[string]string {
	id, secret := strings.TrimSpace(l.o.Getenv(EnvClientID)), strings.TrimSpace(l.o.Getenv(EnvClientSecret))
	if id != "" && secret != "" {
		return cleanHeaders(map[string]string{HeaderClientID: id, HeaderSecret: secret})
	}
	return fileHeaders(l.o.File)
}

// HeaderValues returns the header values, for the redacting log handler.
func (l *Loader) HeaderValues() []string {
	var out []string
	for _, v := range l.ServerHeaders() {
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

// TokenSet reports whether any key server header is configured (shown as
// "service token: set" on the key status panel, never the value).
func (l *Loader) TokenSet() bool { return len(l.ServerHeaders()) > 0 }

// keepFileHeaders returns doc with the keys file's "server_headers" added,
// so caching a fetched document never drops the token. doc is returned
// unchanged when the file has none.
func (l *Loader) keepFileHeaders(doc []byte) []byte {
	h := fileHeaders(l.o.File)
	if len(h) == 0 {
		return doc
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(doc, &top) != nil {
		return doc
	}
	hb, err := json.Marshal(h)
	if err != nil {
		return doc
	}
	top["server_headers"] = hb
	out, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		return doc
	}
	return append(out, '\n')
}

// SetServerHeaders writes the token into the keys file's "server_headers"
// (mode 0600), keeping everything else in it. The installers call it
// through "iris keyserver-token".
func SetServerHeaders(path string, h map[string]string) error {
	top := map[string]json.RawMessage{}
	if b, err := os.ReadFile(path); err == nil && len(bytes.TrimSpace(b)) > 0 {
		if err := json.Unmarshal(b, &top); err != nil {
			return err
		}
	} else {
		if err := json.Unmarshal(Template(), &top); err != nil {
			return err
		}
	}
	hb, err := json.Marshal(cleanHeaders(h))
	if err != nil {
		return err
	}
	top["server_headers"] = hb
	out, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		return err
	}
	l := &Loader{o: LoaderOptions{File: path}}
	return l.writeFile(append(out, '\n'))
}
