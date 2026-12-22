package llm_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/shtmthw/Iris/iris/internal/keys"
	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/llm/fake"
)

func answer(s string) *fake.Model {
	return &fake.Model{VisionOK: true, Func: func(context.Context, llm.Request) (llm.Response, error) { return fake.Text(s), nil }}
}

func failing(err error) *fake.Model {
	return &fake.Model{VisionOK: true, Func: func(context.Context, llm.Request) (llm.Response, error) { return llm.Response{}, err }}
}

func steer() llm.Request {
	return llm.Request{Purpose: llm.PurposeSteer, Pin: keys.NewPin(0), Messages: []llm.Message{{Role: llm.User, Text: "x", Images: [][]byte{{1}}}}}
}

func TestFallbackPrimaryAnswers(t *testing.T) {
	p, s := answer("p"), answer("s")
	resp, err := (&llm.Fallback{Primary: p, Secondary: s}).Chat(context.Background(), steer())
	if err != nil || resp.Message.Text != "p" || resp.FellBack || len(s.Calls()) != 0 {
		t.Fatal(resp, err)
	}
}

func TestFallbackOnFailure(t *testing.T) {
	for _, err := range []error{
		&llm.Error{Code: llm.CodeUnavailable, Status: 503, Message: "high demand"},
		&llm.Error{Code: llm.CodeRateLimited, Message: "every key cooling"},
		&llm.Error{Code: llm.CodeProvider, Status: 404, Message: "data policy"},
		&keys.AllLimitedError{},
	} {
		p, s := failing(err), answer("s")
		var switched error
		f := &llm.Fallback{Primary: p, Secondary: s, OnSwitch: func(_ string, e error) { switched = e }}
		resp, cerr := f.Chat(context.Background(), steer())
		if cerr != nil || resp.Message.Text != "s" || !resp.FellBack || switched == nil {
			t.Fatalf("%v: %+v %v", err, resp, cerr)
		}
		if c := s.Calls(); len(c) != 1 || c[0].Pin != nil || len(c[0].Messages[0].Images) != 1 {
			t.Fatalf("secondary gets no pin, keeps images: %+v", c)
		}
	}
}

func TestFallbackSkipsPrimaryWithNoKeyReady(t *testing.T) {
	p, s := answer("p"), answer("s")
	f := &llm.Fallback{Primary: p, Secondary: s, PrimaryReady: func() bool { return false }, SecondaryReady: func() bool { return true }}
	resp, err := f.Chat(context.Background(), steer())
	if err != nil || resp.Message.Text != "s" || len(p.Calls()) != 0 {
		t.Fatal(resp, err, len(p.Calls()))
	}
	// Neither ready: the primary, which waits for its key.
	f.SecondaryReady = func() bool { return false }
	if resp, _ := f.Chat(context.Background(), steer()); resp.Message.Text != "p" {
		t.Fatal(resp)
	}
}

func TestFallbackBothFail(t *testing.T) {
	p := failing(&llm.Error{Code: llm.CodeRateLimited, Message: "Gemini cooling"})
	s := failing(&llm.Error{Code: llm.CodeUnavailable, Status: 503, Message: "safety screening down"})
	_, err := (&llm.Fallback{Primary: p, Secondary: s}).Chat(context.Background(), steer())
	var le *llm.Error
	if !errors.As(err, &le) || le.Code != llm.CodeRateLimited || !strings.Contains(le.Message, "Gemini cooling") || !strings.Contains(le.Message, "safety screening down") {
		t.Fatal(err)
	}
}

func TestFallbackNoSwitch(t *testing.T) {
	// A bug in the request or a cancelled call is not a backend failure.
	p, s := failing(errors.New("bad request build")), answer("s")
	if _, err := (&llm.Fallback{Primary: p, Secondary: s}).Chat(context.Background(), steer()); err == nil || len(s.Calls()) != 0 {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p = failing(&llm.Error{Code: llm.CodeUnavailable})
	if _, err := (&llm.Fallback{Primary: p, Secondary: s}).Chat(ctx, steer()); err == nil || len(s.Calls()) != 0 {
		t.Fatal(err)
	}
}

func TestFallbackDropsImagesForTextOnlySecondary(t *testing.T) {
	p, s := failing(&llm.Error{Code: llm.CodeUnavailable}), answer("s")
	s.VisionOK = false
	r := steer()
	if _, err := (&llm.Fallback{Primary: p, Secondary: s}).Chat(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	if c := s.Calls(); len(c[0].Messages[0].Images) != 0 || len(r.Messages[0].Images) != 1 {
		t.Fatal("images left out of the secondary's call only")
	}
}

type checked struct {
	*fake.Model
	err error
}

func (c checked) Prepare(context.Context) error { return c.err }

// One backend that passes its check is enough.
func TestFallbackPrepare(t *testing.T) {
	bad := errors.New("model not found")
	for _, c := range []struct{ p, s, want error }{{nil, nil, nil}, {bad, nil, nil}, {nil, bad, nil}, {bad, errors.New("x"), bad}} {
		f := &llm.Fallback{Primary: checked{answer("p"), c.p}, Secondary: checked{answer("s"), c.s}}
		if err := f.Prepare(context.Background()); err != c.want {
			t.Errorf("%+v: %v", c, err)
		}
	}
}
