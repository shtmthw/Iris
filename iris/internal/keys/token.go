package keys

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
)

// The key server's bearer token (HOSTING.md 2.8). It is a secret: it comes
// from IRIS_KEYSERVER_TOKEN or the keys file's "server_token", never the
// config file, goes only on the key server fetch as Authorization: Bearer,
// and is redacted from logs.
const (
	EnvToken  = "IRIS_KEYSERVER_TOKEN"
	tokenJSON = "server_token"
)

// cleanToken returns t trimmed when it is a usable bearer token: 16 to
// 1024 printable ASCII characters with no spaces; otherwise "".
func cleanToken(t string) string {
	t = strings.TrimSpace(t)
	if len(t) < 16 || len(t) > 1024 {
		return ""
	}
	for i := 0; i < len(t); i++ {
		if t[i] <= 0x20 || t[i] >= 0x7f {
			return ""
		}
	}
	return t
}

// fileToken reads the keys file's "server_token".
func fileToken(path string) string {
	st, err := os.Stat(path)
	if err != nil || st.Size() > MaxDocBytes {
		return ""
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var top struct {
		Token string `json:"server_token"`
	}
	if json.Unmarshal(b, &top) != nil {
		return ""
	}
	return cleanToken(top.Token)
}

// ServerToken returns the bearer token for the key server fetch:
// IRIS_KEYSERVER_TOKEN when set, else the keys file's "server_token"; ""
// when there is none.
func (l *Loader) ServerToken() string {
	if t := cleanToken(l.o.Getenv(EnvToken)); t != "" {
		return t
	}
	return fileToken(l.o.File)
}

// TokenValues returns the token, for the redacting log handler.
func (l *Loader) TokenValues() []string {
	if t := l.ServerToken(); t != "" {
		return []string{t}
	}
	return nil
}

// TokenSet reports whether a key server token is configured (shown as
// "key server token: set" on the key status panel, never the value).
func (l *Loader) TokenSet() bool { return l.ServerToken() != "" }

// keepFileToken returns doc with the keys file's "server_token" added, so
// caching a fetched document never drops it. doc is returned unchanged when
// the file has none.
func (l *Loader) keepFileToken(doc []byte) []byte {
	t := fileToken(l.o.File)
	if t == "" {
		return doc
	}
	var top map[string]json.RawMessage
	if json.Unmarshal(doc, &top) != nil {
		return doc
	}
	tb, _ := json.Marshal(t)
	top[tokenJSON] = tb
	out, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		return doc
	}
	return append(out, '\n')
}

type tokenError string

func (e tokenError) Error() string { return string(e) }

// ErrBadToken: the token isn't 16 to 1024 printable ASCII characters.
const ErrBadToken = tokenError("the key server token must be 16 to 1024 printable characters with no spaces")

// SetServerToken writes t into the keys file's "server_token" (mode 0600),
// keeping everything else in it. The installers call it through
// "iris keyserver-token".
func SetServerToken(path, t string) error {
	t = cleanToken(t)
	if t == "" {
		return ErrBadToken
	}
	top := map[string]json.RawMessage{}
	if b, err := os.ReadFile(path); err == nil && len(bytes.TrimSpace(b)) > 0 {
		if err := json.Unmarshal(b, &top); err != nil {
			return err
		}
	} else if err := json.Unmarshal(Template(), &top); err != nil {
		return err
	}
	tb, _ := json.Marshal(t)
	top[tokenJSON] = tb
	out, err := json.MarshalIndent(top, "", "  ")
	if err != nil {
		return err
	}
	l := &Loader{o: LoaderOptions{File: path}}
	return l.writeFile(append(out, '\n'))
}
