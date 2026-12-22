package gemini

import (
	"fmt"
	"math"
	"net/url"
	"strconv"

	"github.com/shtmthw/Iris/iris/internal/llm"
)

// A plan is which moments of a video the model gets. A host can appear
// anywhere, so every plan spreads them from the start to the end; the plans
// differ in what Google charges for them. The sound is the danger: it costs
// about 32 tokens a second against 70 for a frame, and in August 2026
// YouTube links were reported to be charged for the sound of the whole video
// whatever stretch was asked for (discuss.ai.google.dev, topic 178970; no
// fix is recorded there). Leaving the sound out needs contentLayers, which
// not every model takes. Neither could be tried here, so the client starts
// with the best plan and moves on by what the answers say: a plan the model
// refuses, or one that costs too much, is followed by the next.
type plan int

const (
	framesAndSound plan = iota // frames of the whole video, a few seconds of sound
	framesOnly                 // the frames alone: the narrator is judged by text
	seconds                    // single seconds with their sound, for models without contentLayers
	wholeVideo                 // the same frames with all the sound: the sound is charged for anyway, once
)

func (p plan) String() string {
	return [...]string{"frames and 5 s of sound", "frames only", "5 single seconds", "frames with the whole sound"}[p]
}

const (
	frames       = 10 // of a video, evenly spread: some 700 tokens
	soundSeconds = 5  // from the middle
	// tooMany input tokens for one video mean that the whole sound was
	// charged. Every plan but wholeVideo stays under 2,000.
	tooMany = 4000
)

// secondsAt are where the single seconds are, as parts of the length.
var secondsAt = []float64{0.02, 0.25, 0.5, 0.75, 0.95}

type videoMetadata struct {
	StartOffset   string   `json:"startOffset"`
	EndOffset     string   `json:"endOffset"`
	FPS           float64  `json:"fps,omitempty"`
	ContentLayers []string `json:"contentLayers,omitempty"`
}

func stretch(id string, from, to int, fps float64, layers ...string) part {
	return part{FileData: &fileData{FileURI: "https://www.youtube.com/watch?v=" + url.QueryEscape(id)}, MediaProcessing: "STATIC",
		VideoMetadata: &videoMetadata{StartOffset: strconv.Itoa(from) + "s", EndOffset: strconv.Itoa(to) + "s", FPS: fps, ContentLayers: layers}}
}

// parts are the moments of r's video under p.
func (p plan) parts(r llm.WatchRequest) []part {
	n := max(1, r.Seconds)
	spread := math.Ceil(frames/float64(n)*1e5) / 1e5
	switch p {
	case framesAndSound:
		mid := max(0, (n-soundSeconds)/2)
		return []part{{Text: "Moments from the start to the end of the video:"}, stretch(r.VideoID, 0, n, spread, "FRAMES"),
			{Text: "A few seconds of its sound, from the middle:"}, stretch(r.VideoID, mid, mid+soundSeconds, 0, "AUDIO")}
	case framesOnly:
		return []part{{Text: "Moments from the start to the end of the video, without sound:"}, stretch(r.VideoID, 0, n, spread, "FRAMES")}
	case seconds:
		var out []part
		for _, at := range secondsAt {
			from := int(at * float64(n))
			out = append(out, part{Text: fmt.Sprintf("At %d:%02d:", from/60, from%60)}, stretch(r.VideoID, from, from+1, 1))
		}
		return out
	}
	return []part{{Text: "Moments from the start to the end of the video, with its sound:"}, stretch(r.VideoID, 0, n, spread)}
}

// current is the plan calls use now.
func (c *Client) current() plan {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.plan
}

// moveOn leaves plan p for next, unless another call did already.
func (c *Client) moveOn(p, next plan, why string) {
	c.mu.Lock()
	moved := c.plan == p
	if moved {
		c.plan, c.proven = next, false
	}
	c.mu.Unlock()
	if moved && c.o.OnPlan != nil {
		c.o.OnPlan(next.String(), why)
	}
}

// worked notes an answer under plan p that used in input tokens.
func (c *Client) worked(p plan, in int) {
	if in > tooMany && p != wholeVideo {
		c.moveOn(p, p+1, fmt.Sprintf("a video cost %d input tokens, so its whole sound was charged", in))
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.plan == p {
		c.proven = true
	}
}

// untried reports that p has never had an answer, so a refusal may be about
// the plan and not the video. The last plan has nothing after it.
func (c *Client) untried(p plan) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return p < wholeVideo && c.plan == p && !c.proven
}
