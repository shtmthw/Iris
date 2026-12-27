package llm

import (
	"context"
	"errors"

	"github.com/shtmthw/Iris/iris/internal/textx"
)

// Fallback is a Model over two backends (llm.fallback). A call goes to
// Primary; when Primary has no key ready it goes straight to Secondary
// rather than waiting, and when Primary fails (overloaded, rate limited,
// refused, out of credits) it is sent to Secondary once. A free tier's
// limits on one provider then neither stop nor stall a request.
type Fallback struct {
	Primary, Secondary Model
	// PrimaryReady and SecondaryReady report whether the backend has a key
	// it can use now (not cooling down). Nil means always.
	PrimaryReady, SecondaryReady func() bool
	// OnSwitch, when set, is called each time Secondary is used (for a log
	// line; err is Primary's failure, nil when Primary had no key ready).
	OnSwitch func(purpose string, err error)
}

// Name is Primary's model name for the purpose.
func (f *Fallback) Name(purpose string) string { return f.Primary.Name(purpose) }

// Vision is Primary's: requests are built for it. Images are left out of a
// call Secondary answers when Secondary's model does not take them.
func (f *Fallback) Vision(purpose string) bool { return f.Primary.Vision(purpose) }

// Prepare runs both checks and fails only when both do: one working backend
// is enough, since a call the other refuses moves over. It returns Primary's
// error.
func (f *Fallback) Prepare(ctx context.Context) error {
	var serr, perr error
	if p, ok := f.Secondary.(Preparer); ok {
		serr = p.Prepare(ctx)
	}
	if p, ok := f.Primary.(Preparer); ok {
		perr = p.Prepare(ctx)
	}
	if serr == nil {
		return nil
	}
	return perr
}

func ready(fn func() bool) bool { return fn == nil || fn() }

// Chat implements Model.
func (f *Fallback) Chat(ctx context.Context, r Request) (Response, error) {
	if !ready(f.PrimaryReady) && ready(f.SecondaryReady) {
		f.switched(r.Purpose, nil)
		resp, err := f.secondary(ctx, r)
		if err == nil || ctx.Err() != nil {
			return resp, err
		}
		// The secondary failed too: the primary, which waits for its key.
		return f.Primary.Chat(ctx, r)
	}
	resp, err := f.Primary.Chat(ctx, r)
	if err == nil || ctx.Err() != nil || !switchWorthy(err) {
		return resp, err
	}
	f.switched(r.Purpose, err)
	sresp, serr := f.secondary(ctx, r)
	if serr == nil {
		return sresp, nil
	}
	if ctx.Err() != nil {
		return Response{}, ctx.Err()
	}
	// Both failed: the primary's error, which decides what the request does
	// next (wait for its key, stop), with the fallback's words added.
	pe := asError(err)
	msg, until := pe.Message, pe.Until
	if se := asError(serr); se != nil {
		msg += "; fallback " + f.Secondary.Name(r.Purpose) + ": " + se.Message
		if !se.Until.IsZero() && se.Until.Before(until) {
			until = se.Until // whichever is back first will do
		}
	}
	return Response{}, &Error{Code: pe.Code, Status: pe.Status, Message: textx.Plain(msg, 600), Until: until}
}

func (f *Fallback) switched(purpose string, err error) {
	if f.OnSwitch != nil {
		f.OnSwitch(purpose, err)
	}
}

// secondary sends r to Secondary: without the key pin, which belongs to
// Primary's keys, and without images when Secondary does not take them.
func (f *Fallback) secondary(ctx context.Context, r Request) (Response, error) {
	r.Pin = nil
	if !f.Secondary.Vision(r.Purpose) {
		msgs := make([]Message, len(r.Messages))
		for i, m := range r.Messages {
			m.Images = nil
			msgs[i] = m
		}
		r.Messages = msgs
	}
	resp, err := f.Secondary.Chat(ctx, r)
	if err != nil {
		if le := FromKeys(err); le != nil {
			return resp, le
		}
		return resp, err
	}
	resp.FellBack = true
	return resp, nil
}

// switchWorthy reports a backend failure, as opposed to a cancelled call or
// a bug in the request: an *Error or a key error.
func switchWorthy(err error) bool {
	var le *Error
	return errors.As(err, &le) || FromKeys(err) != nil
}

// asError is err as an *Error (key errors converted), or nil.
func asError(err error) *Error {
	if le := FromKeys(err); le != nil {
		return le
	}
	var le *Error
	if errors.As(err, &le) {
		return le
	}
	return &Error{Code: CodeProvider, Message: textx.Plain(err.Error(), 300)}
}
