package llm

import (
	"context"
	"errors"

	"github.com/shtmthw/Iris/iris/internal/keys"
)

// CodeRateLimited: every key of the backend is cooling down past the wait
// (KEY-ROUTING.md 7.5). Fatal: the request fails with the time a key frees up.
const CodeRateLimited = "llm_rate_limited"

// FromKeys turns a key-ring error into an *Error, or returns nil when err
// is not one.
func FromKeys(err error) *Error {
	var al *keys.AllLimitedError
	if errors.As(err, &al) {
		return &Error{Code: CodeRateLimited, Message: al.Error(), Until: al.Until}
	}
	var nk *keys.NoKeysError
	if errors.As(err, &nk) {
		switch {
		case nk.Spent > 0 && nk.Rejected == 0:
			return &Error{Code: CodeNoCredits, Message: nk.Error()}
		case nk.Spent == 0 && nk.Rejected == 0:
			return &Error{Code: CodeAuth, Message: nk.Error()}
		}
		return &Error{Code: CodeAuth, Message: nk.Error()}
	}
	return nil
}

// SingleKey returns a registry holding one key for svc, for callers (tests,
// tools) that have a plain key rather than a ring.
func SingleKey(svc keys.Service, key string) *keys.Registry {
	reg := keys.NewRegistry(keys.Options{})
	reg.Load(keys.Doc{Keys: map[keys.Service][]string{svc: {key}}}, keys.Origin{Kind: keys.OriginEnv})
	return reg
}

// Preparer is a Model that must run a check before its first call (the
// OpenRouter model check needs a key, which may load after startup).
type Preparer interface {
	Prepare(ctx context.Context) error
}

// CodeModelCheck: the backend's startup model check failed.
const CodeModelCheck = "llm_model_check"
