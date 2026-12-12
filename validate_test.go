package clipcut

import (
	"math"
	"strings"
	"testing"
)

func TestValidID(t *testing.T) {
	good := []string{"a", "A1_-", "-", strings.Repeat("x", 64)}
	bad := []string{"", strings.Repeat("x", 65), "a/b", "../x", "a b", "a.mp4", "é", "a\n", "a\x00"}
	for _, s := range good {
		if !ValidID(s) {
			t.Errorf("ValidID(%q) = false", s)
		}
	}
	for _, s := range bad {
		if ValidID(s) {
			t.Errorf("ValidID(%q) = true", s)
		}
	}
}

func TestValidateRange(t *testing.T) {
	const dur, fps, minC, maxC = 12.0, 25.0, 0.5, 120.0
	cases := []struct {
		name       string
		start, end float64
		wantS      float64
		wantE      float64
		code       string
	}{
		{"ok", 5, 7, 5, 7, ""},
		{"rounds to ms", 5.00049, 7.0004, 5, 7, ""},
		{"end exactly at duration", 10, 12, 10, 12, ""},
		{"end one frame past is clamped", 10, 12.04, 10, 12, ""},
		{"end two frames past", 10, 12.08, 0, 0, CodeRangePastEnd},
		{"start negative", -1, 2, 0, 0, CodeInvalidRange},
		{"start equals end", 3, 3, 0, 0, CodeInvalidRange},
		{"start after end", 4, 3, 0, 0, CodeInvalidRange},
		{"NaN start", math.NaN(), 3, 0, 0, CodeInvalidRange},
		{"Inf end", 1, math.Inf(1), 0, 0, CodeInvalidRange},
		{"-Inf start", math.Inf(-1), 1, 0, 0, CodeInvalidRange},
		{"too short", 1, 1.4, 0, 0, CodeClipTooShort},
		{"exactly min", 1, 1.5, 1, 1.5, ""},
		{"start past end of asset", 13, 14, 0, 0, CodeRangePastEnd},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, e, err := ValidateRange(c.start, c.end, dur, fps, minC, maxC)
			if c.code != "" {
				if err == nil || err.Code != c.code {
					t.Fatalf("got err %v, want %s", err, c.code)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error %v", err)
			}
			if s != c.wantS || e != c.wantE {
				t.Fatalf("got %v-%v, want %v-%v", s, e, c.wantS, c.wantE)
			}
		})
	}
	if _, _, err := ValidateRange(0, 130, 200, 25, minC, maxC); err == nil || err.Code != CodeClipTooLong {
		t.Fatalf("too long: got %v", err)
	}
	_, _, err := ValidateRange(10, 13, dur, fps, minC, maxC)
	if err == nil || err.Message != "end 13.0 is past the asset duration 12.0" {
		t.Fatalf("message: %v", err)
	}
	if !err.Retryable {
		t.Fatal("RANGE_PAST_END should be retryable")
	}
}

func ptr[T any](v T) *T { return &v }

func TestFrameTimes(t *testing.T) {
	const dur, fps = 12.0, 25.0
	cases := []struct {
		name string
		req  FrameRequest
		want []float64
		code string
	}{
		{"timestamps", FrameRequest{Timestamps: []float64{0, 5.5, 11.99}}, []float64{0, 5.5, 11.99}, ""},
		{"spread", FrameRequest{Start: ptr(0.0), End: ptr(12.0), Count: ptr(4)}, []float64{1.5, 4.5, 7.5, 10.5}, ""},
		{"spread one", FrameRequest{Start: ptr(4.0), End: ptr(6.0), Count: ptr(1)}, []float64{5}, ""},
		{"neither", FrameRequest{}, nil, CodeBadArgument},
		{"both", FrameRequest{Timestamps: []float64{1}, Start: ptr(0.0), End: ptr(1.0), Count: ptr(1)}, nil, CodeBadArgument},
		{"timestamps plus count", FrameRequest{Timestamps: []float64{1}, Count: ptr(1)}, nil, CodeBadArgument},
		{"partial spread", FrameRequest{Start: ptr(0.0), End: ptr(1.0)}, nil, CodeBadArgument},
		{"empty timestamps", FrameRequest{Timestamps: []float64{}}, nil, CodeBadArgument},
		{"nine timestamps", FrameRequest{Timestamps: make([]float64, 9)}, nil, CodeBadArgument},
		{"timestamp at duration", FrameRequest{Timestamps: []float64{12}}, nil, CodeRangePastEnd},
		{"negative timestamp", FrameRequest{Timestamps: []float64{-0.5}}, nil, CodeInvalidRange},
		{"NaN timestamp", FrameRequest{Timestamps: []float64{math.NaN()}}, nil, CodeInvalidRange},
		{"count zero", FrameRequest{Start: ptr(0.0), End: ptr(1.0), Count: ptr(0)}, nil, CodeBadArgument},
		{"count nine", FrameRequest{Start: ptr(0.0), End: ptr(1.0), Count: ptr(9)}, nil, CodeBadArgument},
		{"spread end past", FrameRequest{Start: ptr(0.0), End: ptr(13.0), Count: ptr(2)}, nil, CodeRangePastEnd},
		{"spread start >= end", FrameRequest{Start: ptr(5.0), End: ptr(5.0), Count: ptr(2)}, nil, CodeInvalidRange},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := FrameTimes(c.req, dur, fps)
			if c.code != "" {
				if err == nil || err.Code != c.code {
					t.Fatalf("got err %v, want %s", err, c.code)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error %v", err)
			}
			if len(got) != len(c.want) {
				t.Fatalf("got %v, want %v", got, c.want)
			}
			for i := range got {
				if got[i] != c.want[i] {
					t.Fatalf("got %v, want %v", got, c.want)
				}
			}
		})
	}
}

func TestValidateThresholdAndMode(t *testing.T) {
	for _, v := range []float64{1, 10, 50, 7.25} {
		if _, err := ValidateThreshold(v); err != nil {
			t.Errorf("threshold %v: %v", v, err)
		}
	}
	for _, v := range []float64{0, 0.99, 50.01, math.NaN(), math.Inf(1)} {
		if _, err := ValidateThreshold(v); err == nil {
			t.Errorf("threshold %v accepted", v)
		}
	}
	if ValidateMode("fast") != nil || ValidateMode("exact") != nil {
		t.Error("valid mode rejected")
	}
	for _, m := range []string{"", "FAST", "copy", "exact "} {
		if ValidateMode(m) == nil {
			t.Errorf("mode %q accepted", m)
		}
	}
}

func TestSanitizeLabel(t *testing.T) {
	cases := map[string]string{
		"harbour wide":              "harbour wide",
		"  padded  ":                "padded",
		"line1\nline2\r\n":          "line1 line2",
		"tab\there":                 "tab here",
		"bell\x07 esc\x1b[31m":      "bell  esc [31m",
		"bad utf8 \xff\xfe ok":      "bad utf8  ok",
		"sep para end":              "sep para end",
		strings.Repeat("é", 100):    strings.Repeat("é", 80),
		"del\x7fchar":               "del char",
		"zero\x00byte":              "zero byte",
		"; rm -rf / && $(echo pwn)": "; rm -rf / && $(echo pwn)", // stored only, never used in a command
	}
	for in, want := range cases {
		if got := SanitizeLabel(in); got != want {
			t.Errorf("SanitizeLabel(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestFmtNum(t *testing.T) {
	for in, want := range map[float64]string{13: "13.0", 12: "12.0", 7.104: "7.104", 0.5: "0.5"} {
		if got := fmtNum(in); got != want {
			t.Errorf("fmtNum(%v) = %q, want %q", in, got, want)
		}
	}
}
