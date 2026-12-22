package gemini

import (
	"fmt"
	"net/url"
	"strconv"

	"github.com/shtmthw/Iris/iris/internal/llm"
)

// watchSeconds is how much of a video the model gets: single seconds spread
// from the start to the end, since a host can appear anywhere. Each costs
// about 100 tokens (a frame and its sound).
const watchSeconds = 5

// secondsAt are where they are, as parts of the length.
var secondsAt = [watchSeconds]float64{0.02, 0.25, 0.5, 0.75, 0.95}

// tooMany input tokens for one video mean that Google charged for the sound
// of the whole video with each clip, as was reported for YouTube links in
// August 2026 (discuss.ai.google.dev, topic 178970). A video costs some
// 1,100 otherwise.
const tooMany = 4000

type videoMetadata struct {
	StartOffset string  `json:"startOffset"`
	EndOffset   string  `json:"endOffset"`
	FPS         float64 `json:"fps"`
}

func clip(id string, from, to int) part {
	return part{FileData: &fileData{FileURI: "https://www.youtube.com/watch?v=" + url.QueryEscape(id)},
		VideoMetadata: &videoMetadata{StartOffset: strconv.Itoa(from) + "s", EndOffset: strconv.Itoa(to) + "s", FPS: 1}}
}

// moments are the parts that show r's video: the spread seconds or, with
// one, the same number of seconds in a single clip from the middle.
func moments(r llm.WatchRequest, one bool) []part {
	n := max(1, r.Seconds)
	if one {
		from := max(0, (n-watchSeconds)/2)
		return []part{{Text: "A clip from the middle of the video:"}, clip(r.VideoID, from, from+watchSeconds)}
	}
	out := []part{{Text: "Moments from the start to the end of the video:"}}
	for _, at := range secondsAt {
		from := int(at * float64(n))
		out = append(out, clip(r.VideoID, from, from+1))
	}
	return out
}

func (c *Client) oneClip() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.one
}

// useOneClip gives up the spread seconds until a restart.
func (c *Client) useOneClip(why string) {
	c.mu.Lock()
	first := !c.one
	c.one = true
	c.mu.Unlock()
	if first && c.o.OnPlan != nil {
		c.o.OnPlan("one clip from the middle", why)
	}
}

// worked notes an answer to spread seconds that cost in input tokens.
func (c *Client) worked(in int) {
	if in > tooMany {
		c.useOneClip(fmt.Sprintf("a video cost %d input tokens, so its whole sound was charged with each clip", in))
	}
	c.mu.Lock()
	c.proven = true
	c.mu.Unlock()
}

func (c *Client) untried() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.one && !c.proven
}
