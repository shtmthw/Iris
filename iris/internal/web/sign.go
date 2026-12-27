package web

import (
	"strconv"
	"strings"

	"github.com/shtmthw/Iris/iris/internal/request"
	"github.com/shtmthw/Iris/iris/internal/sources"
	"github.com/shtmthw/Iris/iris/internal/store"
)

// sign is the yellow overhead sign on the results page: where the request
// is, its headline number and the next step. It is built only from
// results.json, so it changes whenever the page reloads with new results.
type sign struct {
	Icon   string // pictogram name, see templates/icons.html
	Title  string
	Detail string
	Big    string // headline number, empty for none
	Unit   string // words after Big, such as "of 5" or "clips"
	Next   string // the step after this one, empty when there is none
	Href   string // where Next points on the page, if anywhere
	Closed bool   // failed or cancelled: the sign is drawn as a closed route
}

// step is one stop on the route strip under the sign.
type step struct {
	Name   string
	Detail string
	State  string // "done", "current", "todo", or "none" (finished with nothing)
}

// totals adds up the per-media-type counts.
type totals struct {
	Candidates, Dropped, Scored, Kept, Downloaded, Clips, Images int
	WantClips, WantImages                                        int // 0 = not known
	Video, Image                                                 bool
}

func sumCounts(r store.Results) totals {
	var t totals
	for mt, c := range r.Counts {
		t.Candidates += c.Candidates
		t.Dropped += c.Dropped
		t.Scored += c.Scored
		t.Kept += c.Kept
		t.Downloaded += c.Downloaded
		if c.Clips != nil {
			t.Clips += *c.Clips
			t.WantClips = c.Wanted
		}
		if mt == sources.Image {
			t.Images += c.Downloaded
			t.WantImages = c.Wanted
		}
	}
	for _, mt := range r.Request.MediaTypes {
		switch mt {
		case sources.Video:
			t.Video = true
		case sources.Image:
			t.Image = true
		}
	}
	return t
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// resultWords names what the request delivers: "clips", "images" or both.
func resultWords(t totals, n int) string {
	switch {
	case t.Video && t.Image:
		return plural(n, "result", "results")
	case t.Image:
		return plural(n, "image", "images")
	}
	return plural(n, "clip", "clips")
}

// ofWanted puts "of N" before the words for n results when that is fewer
// than the request asked for: 3 "of 4 clips".
func ofWanted(n, want int, words func(int) string) string {
	if n < want {
		return "of " + itoa(want) + " " + words(want)
	}
	return words(n)
}

func clipWords(n int) string { return plural(n, "clip", "clips") }

func itoa(n int) string { return strconv.Itoa(n) }

// signTitleMax caps the description quoted on the sign, so a long request
// does not fill the yellow band; the page title keeps the full text.
const signTitleMax = 80

func quote(desc string) string {
	if r := []rune(desc); len(r) > signTitleMax {
		desc = strings.TrimRight(string(r[:signTitleMax-1]), " ,.;:") + "…"
	}
	return "“" + desc + "”"
}

// signFor builds the sign for a request.
func signFor(r store.Results) sign {
	t := sumCounts(r)
	q := quote(r.Request.Description)
	after := "Finish images"
	if t.Video {
		after = "Cut clips"
	}
	delivered, wanted := t.Clips+t.Images, t.WantClips+t.WantImages
	switch r.State {
	case request.Queued:
		return sign{Icon: "queued", Title: "Waiting to start " + q, Detail: "It starts when the searches before it are done.", Next: "Search the sources"}
	case request.Searching:
		return sign{Icon: "search", Title: "Searching sources for " + q, Big: itoa(t.Candidates), Unit: "found", Next: "Check licences"}
	case request.Filtering:
		return sign{Icon: "licence", Title: "Checking licences and filters", Detail: q, Big: itoa(t.Candidates - t.Dropped), Unit: "of " + itoa(t.Candidates) + " pass", Next: "Score each match"}
	case request.Scoring:
		return sign{Icon: "score", Title: "Scoring matches against " + q, Big: itoa(t.Scored), Unit: "scored", Next: "Download the best"}
	case request.Fetching:
		return sign{Icon: "download", Title: "Downloading the best matches", Detail: q, Big: itoa(t.Downloaded), Unit: "downloaded", Next: after}
	case request.Cutting:
		// The numeral counts clips against the number asked for; how many
		// videos that has taken is in the detail.
		s := sign{Icon: "cut", Title: "Cutting clips for " + q, Next: "Review and download"}
		if t.WantClips > 0 {
			s.Big, s.Unit = itoa(t.Clips), "of "+itoa(t.WantClips)+" "+clipWords(t.WantClips)
			if r.Video != nil && len(r.Video.Sources) > 0 {
				done := 0
				for _, v := range r.Video.Sources {
					if v.Outcome != store.OutcomePending {
						done++
					}
				}
				s.Detail = itoa(done) + " " + plural(done, "video", "videos") + " checked so far."
			}
			return s
		}
		if r.Video != nil && len(r.Video.Sources) > 0 {
			done, n := 0, len(r.Video.Sources)
			for _, v := range r.Video.Sources {
				if v.Outcome != store.OutcomePending {
					done++
				}
			}
			s.Big, s.Unit = itoa(done), "of "+itoa(n)+" "+plural(n, "video", "videos")+" done"
		} else {
			s.Big, s.Unit = itoa(t.Clips), plural(t.Clips, "clip", "clips")+" so far"
		}
		return s
	case request.Finishing:
		return sign{Icon: "finish", Title: "Finishing " + q, Big: itoa(delivered), Unit: resultWords(t, delivered), Next: "Review and download"}
	case request.Done:
		if delivered == 0 {
			return sign{Icon: "done", Title: "Nothing usable found for " + q, Detail: "Try other words, or widen the sources or sizes."}
		}
		return sign{Icon: "done", Title: "Ready: " + q, Detail: "Download below. Every item carries its licence; the credits are at the end.", Big: itoa(delivered),
			Unit: ofWanted(delivered, wanted, func(n int) string { return resultWords(t, n) }), Next: "Copy the credits", Href: "#credits"}
	case request.Cancelled:
		return sign{Icon: "cancelled", Title: "Cancelled: " + q, Detail: "Anything finished before the cancel is below.", Big: itoa(delivered), Unit: resultWords(t, delivered), Closed: true}
	case request.Failed:
		return sign{Icon: "failed", Title: "This request failed", Detail: q + ". The notes below say why.", Closed: true}
	}
	return sign{Icon: "queued", Title: q}
}

// routeFor lists the pipeline stages with their counts and marks the
// current one.
func routeFor(r store.Results) []step {
	t := sumCounts(r)
	type stop struct {
		name, detail string
		at           request.State
	}
	stops := []stop{
		{"Search", itoa(t.Candidates) + " found", request.Searching},
		{"Licence check", itoa(t.Dropped) + " dropped", request.Filtering},
		{"Score", itoa(t.Scored) + " scored, " + itoa(t.Kept) + " kept", request.Scoring},
		{"Download", itoa(t.Downloaded) + " downloaded", request.Fetching},
	}
	if t.Video {
		stops = append(stops, stop{"Cut", itoa(t.Clips) + " " + ofWanted(t.Clips, t.WantClips, clipWords), request.Cutting})
	}
	stops = append(stops, stop{"Finish", "", request.Finishing})
	order := map[request.State]int{request.Queued: 0, request.Searching: 1, request.Filtering: 2, request.Scoring: 3, request.Fetching: 4, request.Cutting: 5, request.Finishing: 6}
	cur, running := order[r.State]
	out := make([]step, len(stops))
	for i, s := range stops {
		st := "todo"
		// A stage produced something: candidates found, some passed, some
		// scored, some downloaded, some clips cut.
		produced := s.at == request.Finishing || (s.at == request.Searching && t.Candidates > 0) || (s.at == request.Filtering && t.Candidates > 0 && t.Scored > 0) ||
			(s.at == request.Scoring && t.Scored > 0) || (s.at == request.Fetching && t.Downloaded > 0) || (s.at == request.Cutting && t.Clips > 0)
		switch {
		case r.State == request.Done:
			// A finished stage that produced nothing ("Cut 0 clips") gets no tick.
			st = "done"
			if !produced {
				st = "none"
			}
		case !running:
			// Failed or cancelled: a stage counts as passed once it produced something.
			if produced && s.at != request.Finishing {
				st = "done"
			}
		case order[s.at] < cur:
			st = "done"
		case order[s.at] == cur:
			st = "current"
		}
		if st == "todo" {
			s.detail = "" // counts for a stage that has not run are all zero
		}
		out[i] = step{Name: s.name, Detail: s.detail, State: st}
	}
	return out
}
