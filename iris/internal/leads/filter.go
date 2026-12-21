package leads

// The niche filter (Matt, 2026-12-22): the agency works in seven niches. A
// typed topic is checked against them before a run starts (CheckNiches);
// one outside them is searched all the same, and the person is told.
// Search any searches all seven (AnyNiches), up to a number of channels.
// Each channel is judged against the agency's kind of video. The model
// only answers the checks; Verdict decides in Go.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/shtmthw/Iris/iris/internal/atomicfile"
	"github.com/shtmthw/Iris/iris/internal/llm"
	"github.com/shtmthw/Iris/iris/internal/request"
	"github.com/shtmthw/Iris/iris/internal/textx"
)

// Kind is one of the agency's niches. The names are also the enum in
// filter_schema.json and niche_check_schema.json (a test compares them).
type Kind struct {
	Name    string
	About   string
	Queries []string // what Search any searches
}

// KindOther is the kind of a typed topic outside Kinds, or one that could
// not be checked. The model never answers it.
const KindOther = "Outside your niches"

// minOtherFit is the least fit a channel needs for a topic outside the
// niches, where its niche can't tell that it is about the topic. The model
// is told that 50 is "partly or sometimes".
const minOtherFit = 50

// Kinds are the agency's niches.
var Kinds = []Kind{
	{"Car and vehicle", "road vehicles (cars, trucks, SUVs, vans, motorcycles): reliability, comparisons, model histories, buying advice, repair costs. Not aircraft, ships or trains.",
		[]string{"car reliability explained", "cars to avoid buying used"}},
	{"Storytelling", "narrated stories with a beginning, a development and an ending.",
		[]string{"narrated true story documentary", "untold story explained"}},
	{"Geopolitics", "countries, wars, borders, empires and political history.",
		[]string{"geopolitics explained", "history of empires documentary"}},
	{"Nature", "animals, plants, wildlife and natural environments.",
		[]string{"wildlife facts documentary", "animals explained"}},
	{"Movie and web series", "film and TV breakdowns, story recaps, characters and the real history behind them.",
		[]string{"movie story explained", "tv series breakdown explained"}},
	{"Business breakdown", "how companies and brands work, rise, fail, price or make their products.",
		[]string{"business breakdown documentary", "rise and fall of company"}},
	{"Food", "the origins, types and ingredients of food, and how it is made or sold.",
		[]string{"food history explained", "how food is made documentary"}},
}

// KindNames lists the niches' names.
func KindNames() []string {
	out := make([]string, len(Kinds))
	for i, k := range Kinds {
		out[i] = k.Name
	}
	return out
}

// kindNone is the model's answer for a topic or channel in no niche.
const kindNone = "none"

// kindByName is the niche a model or run.json names, "" for none; false
// when there is no such niche.
func kindByName(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if strings.EqualFold(s, kindNone) {
		return "", true
	}
	for _, k := range Kinds {
		if strings.EqualFold(s, k.Name) {
			return k.Name, true
		}
	}
	return "", false
}

// AnyNiches are the niches of a Search any run: every kind, with its own
// queries.
func AnyNiches() []Niche {
	out := make([]Niche, len(Kinds))
	for i, k := range Kinds {
		out[i] = Niche{Label: k.Name, Queries: slices.Clone(k.Queries), Kind: k.Name}
	}
	return out
}

// AnyQueries is how many queries a Search any run has.
func AnyQueries() int { return len(flatten(AnyNiches())) }

// filtered reports whether the run's channels go through the niche filter.
// Runs from before it have niches with no kind and are scored as they were.
func (r Run) filtered() bool {
	return len(r.Niches) > 0 && !slices.ContainsFunc(r.Niches, func(n Niche) bool { return n.Kind == "" })
}

// kindsOf are the kinds of the niches that found c.
func (r Run) kindsOf(c WorkChannel) []string {
	var out []string
	for _, f := range c.FoundBy {
		for _, n := range r.Niches {
			if n.Label == f.Niche && !slices.Contains(out, n.Kind) {
				out = append(out, n.Kind)
			}
		}
	}
	return out
}

// Search any's cap on channels (Matt, 2026-12-22).
const (
	DefaultAnyChannels = 30
	MaxAnyChannels     = 500
)

// PendingFile holds the channels a capped run found and hasn't read, in the
// order Search for more takes them.
const PendingFile = "pending.json"

// StartAny queues a Search any run that reads at most maxChannels channels.
func (s *Service) StartAny(maxChannels int) (string, request.FieldErrors, error) {
	if maxChannels < 1 || maxChannels > MaxAnyChannels {
		return "", request.FieldErrors{"max_channels": fmt.Sprintf("Choose 1 to %d channels.", MaxAnyChannels)}, nil
	}
	return s.startRun(AnyNiches(), "", maxChannels)
}

// spread orders channels so that every niche gets its turn: the first
// channel of each niche, then the second of each, and so on.
func spread(cs []WorkChannel) []WorkChannel {
	by := map[int][]WorkChannel{}
	var order []int
	for _, c := range cs {
		if _, ok := by[c.Niche]; !ok {
			order = append(order, c.Niche)
		}
		by[c.Niche] = append(by[c.Niche], c)
	}
	slices.Sort(order)
	out := make([]WorkChannel, 0, len(cs))
	for i := 0; len(out) < len(cs); i++ {
		for _, n := range order {
			if i < len(by[n]) {
				out = append(out, by[n][i])
			}
		}
	}
	return out
}

// capChannels keeps the first MaxChannels channels of a search and puts the
// rest in pending.json. The rest is written first: after a crash in between,
// work.json still holds every channel and the cap is applied again.
func (s *Service) capChannels(r *Run, w *Work) error {
	if r.MaxChannels <= 0 || len(w.Channels) <= r.MaxChannels {
		return nil
	}
	cs := spread(w.Channels)
	if err := s.savePending(r, cs[r.MaxChannels:]); err != nil {
		return err
	}
	w.Channels = cs[:r.MaxChannels]
	s.saveRun(r)
	s.saveWork(r.ID, w)
	return nil
}

func (s *Service) savePending(r *Run, cs []WorkChannel) error {
	s.fileMu.Lock()
	defer s.fileMu.Unlock()
	r.Pending = len(cs)
	return writePrivate(s.runPath(r.ID, PendingFile), Work{Channels: cs})
}

// takePending moves a capped run's next channels from pending.json to
// work.json as search number r.Batch. False when there are none.
func (s *Service) takePending(r *Run) (bool, error) {
	if r.Pending == 0 {
		return false, nil
	}
	var p Work
	if err := atomicfile.ReadJSON(s.runPath(r.ID, PendingFile), &p); err != nil || len(p.Channels) == 0 {
		s.log.Error("leads: pending read failed", "run", r.ID, "err", err)
		r.Pending = 0
		return false, nil
	}
	n := min(max(1, r.MaxChannels), len(p.Channels))
	next, rest := p.Channels[:n], p.Channels[n:]
	for i := range next {
		for j := range next[i].FoundBy {
			next[i].FoundBy[j].Batch = r.Batch
		}
	}
	s.saveWork(r.ID, &Work{Channels: next})
	return true, s.savePending(r, rest)
}

// ---- checking typed topics ----

var (
	nicheCheckSystemTmpl = mustTmpl("niche_check_system.txt")
	nicheCheckUserTmpl   = mustTmpl("niche_check_user.tmpl")
	// NicheCheckSchema is the niche check's output schema.
	NicheCheckSchema = mustSchema("niche_check_schema.json")
)

// NicheCheckSchemaName names the structured-output schema.
const NicheCheckSchemaName = "niche_check"

// NicheCheckSystem renders the niche check's system prompt.
func NicheCheckSystem() (string, error) {
	var b strings.Builder
	err := nicheCheckSystemTmpl.Execute(&b, map[string]any{"Kinds": Kinds, "SchemaJSON": string(NicheCheckSchema)})
	return b.String(), err
}

func topicID(i int) string { return fmt.Sprintf("t%d", i+1) }

// NicheCheckUser renders the user message for the niche check.
func NicheCheckUser(ns []Niche) (string, error) {
	type topic struct {
		ID      string   `json:"id"`
		Topic   string   `json:"topic"`
		Queries []string `json:"queries,omitempty"`
		About   string   `json:"about,omitempty"`
	}
	ts := make([]topic, len(ns))
	for i, n := range ns {
		ts[i] = topic{ID: topicID(i), Topic: textx.NoAngles(n.Label), About: textx.NoAngles(n.About)}
		if len(n.Queries) != 1 || n.Queries[0] != n.Label {
			for _, q := range n.Queries {
				ts[i].Queries = append(ts[i].Queries, textx.NoAngles(q))
			}
		}
	}
	tj, err := json.Marshal(ts)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	err = nicheCheckUserTmpl.Execute(&b, map[string]any{"TopicsJSON": string(tj)})
	return b.String(), err
}

// decodeOne reads one JSON object with no unknown fields and nothing after
// it.
func decodeOne(text string, v any) error {
	text = unfence(text)
	if text == "" {
		return errors.New("empty reply")
	}
	dec := json.NewDecoder(strings.NewReader(text))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("bad JSON: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("data after the JSON object")
	}
	return nil
}

// ValidateNicheCheck decodes the niche check's answer for n topics: every
// id exactly once, with a known niche or "none" ("" in the result).
func ValidateNicheCheck(text string, n int) ([]string, error) {
	var out struct {
		Answers []struct {
			ID    string `json:"id"`
			Niche string `json:"niche"`
		} `json:"answers"`
	}
	if err := decodeOne(text, &out); err != nil {
		return nil, err
	}
	kinds, seen := make([]string, n), make([]bool, n)
	for _, a := range out.Answers {
		i := -1
		for k := range n {
			if a.ID == topicID(k) {
				i = k
			}
		}
		if i < 0 {
			return nil, errors.New("unknown id")
		}
		if seen[i] {
			return nil, fmt.Errorf("duplicate id %s", topicID(i))
		}
		kind, ok := kindByName(a.Niche)
		if !ok {
			return nil, fmt.Errorf("%s: unknown niche", topicID(i))
		}
		kinds[i], seen[i] = kind, true
	}
	if i := slices.Index(seen, false); i >= 0 {
		return nil, fmt.Errorf("no answer for %s", topicID(i))
	}
	return kinds, nil
}

// NicheCheck is what CheckNiches found out about typed niches.
type NicheCheck struct {
	Outside   []string // the labels of those outside the agency's niches
	Unchecked bool     // the AI model couldn't answer, so none was checked
}

// CheckNiches cleans niches and names the kind of each: one of the agency's,
// or KindOther. It never refuses a topic for its niche, and when the AI
// model can't answer every topic is KindOther and the check says so.
func (s *Service) CheckNiches(ctx context.Context, in []Niche) ([]Niche, NicheCheck, request.FieldErrors) {
	ns, ferrs := s.CleanNiches(in)
	if ferrs != nil {
		return nil, NicheCheck{}, ferrs
	}
	kinds, err := s.nicheKinds(ctx, ns)
	var ck NicheCheck
	if err != nil {
		code := "unusable_answer"
		var le *llm.Error
		if fk := llm.FromKeys(err); fk != nil {
			code = fk.Code
		} else if errors.As(err, &le) {
			code = le.Code
		}
		s.log.Warn("lead niches not checked", "niches", len(ns), "code", code)
		ck.Unchecked, kinds = true, make([]string, len(ns))
	}
	for i := range ns {
		if ns[i].Kind = kinds[i]; ns[i].Kind == "" {
			ns[i].Kind = KindOther
			if !ck.Unchecked {
				ck.Outside = append(ck.Outside, ns[i].Label)
			}
		}
	}
	return ns, ck, nil
}

// nicheKinds asks the AI model for each niche's kind, "" for none.
func (s *Service) nicheKinds(ctx context.Context, ns []Niche) (kinds []string, err error) {
	if ok, _ := s.llmAvailable(); !ok {
		return nil, &llm.Error{Code: llm.CodeUnavailable, Message: "no AI model"}
	}
	if pr, ok := s.o.Model.(llm.Preparer); ok {
		if err := pr.Prepare(ctx); err != nil {
			return nil, err
		}
	}
	sys, err := NicheCheckSystem()
	if err != nil {
		return nil, err
	}
	user, err := NicheCheckUser(ns)
	if err != nil {
		return nil, err
	}
	sc := &Scorer{Model: s.o.Model, MaxTokens: s.o.MaxTokens}
	err = sc.ask(ctx, sys, user, NicheCheckSchema, NicheCheckSchemaName, func(text string) (err error) {
		kinds, err = ValidateNicheCheck(text, len(ns))
		return err
	})
	return kinds, err
}

// ---- judging channels ----

// Answer is a check's answer.
type Answer string

const (
	Yes     Answer = "YES"
	No      Answer = "NO"
	Unknown Answer = "UNKNOWN"
)

// Checks are the filter's answers for one channel. LongForm comes from
// YouTube's video lengths, the rest from the model.
type Checks struct {
	Faceless      Answer `json:"faceless"`
	Voiceover     Answer `json:"voiceover"`
	Scripted      Answer `json:"scripted"`
	EditedVisuals Answer `json:"edited_visuals"`
	LongForm      Answer `json:"long_form"`
	Hook          Answer `json:"hook"`
	Segments      Answer `json:"segments"`
	OnScreenText  Answer `json:"on_screen_text"`
}

// Verdicts on a lead. A rejected channel never becomes a lead.
const (
	VerdictMatch  = "match"
	VerdictUnsure = "unsure"
	VerdictReject = "reject"
)

// Verdict decides on a channel in kind with fit, searched for in the kinds
// want: reject when it is in none of them, a required check is NO or two
// style checks are; match when every required check and two style checks are
// YES; else unsure, with what is unconfirmed. A topic outside the niches
// (KindOther) takes a channel of any kind that fits the topic.
func (c Checks) Verdict(kind string, fit int, want []string) (verdict string, unconfirmed []string) {
	inNiche := kind != "" && slices.Contains(want, kind)
	if !inNiche && !(slices.Contains(want, KindOther) && fit >= minOtherFit) {
		return VerdictReject, nil
	}
	for _, r := range []struct {
		a    Answer
		name string
	}{{c.Faceless, "faceless"}, {c.Voiceover, "voiceover"}, {c.Scripted, "scripted"}, {c.EditedVisuals, "edited visuals"}, {c.LongForm, "8+ minute videos"}} {
		switch r.a {
		case No:
			return VerdictReject, nil
		case Yes:
		default:
			unconfirmed = append(unconfirmed, r.name)
		}
	}
	yes, no := 0, 0
	for _, a := range []Answer{c.Hook, c.Segments, c.OnScreenText} {
		switch a {
		case Yes:
			yes++
		case No:
			no++
		}
	}
	if no >= 2 {
		return VerdictReject, nil
	}
	if yes < 2 {
		unconfirmed = append(unconfirmed, "editing style")
	}
	if len(unconfirmed) > 0 {
		return VerdictUnsure, unconfirmed
	}
	return VerdictMatch, nil
}

// Video lengths, in seconds.
const (
	maxShort    = 180 // YouTube Shorts run up to 3 minutes
	minLongForm = 480
)

// longForm answers whether most of a channel's recent videos are at least
// 8 minutes long, leaving out Shorts and videos of unknown length. A
// channel with only Shorts is NO.
func longForm(secs []float64) Answer {
	long, videos, shorts := 0, 0, 0
	for _, s := range secs {
		switch {
		case s <= 0: // unknown, or a live stream that hasn't ended
		case s <= maxShort:
			shorts++
		default:
			videos++
			if s >= minLongForm {
				long++
			}
		}
	}
	switch {
	case videos == 0 && shorts == 0:
		return Unknown
	case long*2 > videos:
		return Yes
	}
	return No
}

var (
	filterSystemTmpl = mustTmpl("filter_system.txt")
	filterUserTmpl   = mustTmpl("filter_user.tmpl")
	// FilterSchema is the filter's output schema.
	FilterSchema = mustSchema("filter_schema.json")
)

// FilterSchemaName names the structured-output schema.
const FilterSchemaName = "lead_filter"

// FilterSystem renders the filter's system prompt.
func FilterSystem() (string, error) {
	var b strings.Builder
	err := filterSystemTmpl.Execute(&b, map[string]any{"Kinds": Kinds, "SchemaJSON": string(FilterSchema)})
	return b.String(), err
}

// FilterUser renders the user message for one batch, without Shorts.
func FilterUser(n Niche, batch []ScoreInput) (string, error) {
	type upload struct {
		Title       string  `json:"title"`
		Description string  `json:"description,omitempty"`
		Minutes     float64 `json:"minutes,omitempty"`
	}
	type channel struct {
		CID         string   `json:"cid"`
		Title       string   `json:"title"`
		Description string   `json:"description,omitempty"`
		Uploads     []upload `json:"recent_uploads"`
	}
	chs := make([]channel, len(batch))
	for i, c := range batch {
		chs[i] = channel{CID: CID(i), Title: textx.NoAngles(c.Title), Description: textx.NoAngles(c.Description), Uploads: []upload{}}
		for _, u := range c.Uploads {
			if u.Seconds > 0 && u.Seconds <= maxShort {
				continue
			}
			chs[i].Uploads = append(chs[i].Uploads, upload{Title: textx.NoAngles(u.Title), Description: textx.NoAngles(u.Description),
				Minutes: float64(int(u.Seconds/6+0.5)) / 10})
		}
	}
	cj, err := json.Marshal(chs)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	err = filterUserTmpl.Execute(&b, map[string]any{"Label": textx.NoAngles(n.Label), "Queries": textx.NoAngles(strings.Join(n.Queries, "; ")), "ChannelsJSON": string(cj)})
	return b.String(), err
}

// ValidateFilter decodes the filter's answer for a batch of n channels, as
// ValidateScores does the lead step's: every cid exactly once, a known
// niche, YES, NO or UNKNOWN for each check, and contact-like text blanked.
func ValidateFilter(text string, n int, niche string) (scores []Score, blanked int, err error) {
	var out struct {
		Channels []struct {
			CID           string   `json:"cid"`
			Niche         string   `json:"niche"`
			Faceless      Answer   `json:"faceless"`
			Voiceover     Answer   `json:"voiceover"`
			Scripted      Answer   `json:"scripted"`
			EditedVisuals Answer   `json:"edited_visuals"`
			Hook          Answer   `json:"hook"`
			Segments      Answer   `json:"segments"`
			OnScreenText  Answer   `json:"on_screen_text"`
			Fit           *float64 `json:"fit"`
			Style         *string  `json:"style"`
			Reason        *string  `json:"reason"`
		} `json:"channels"`
	}
	if err := decodeOne(text, &out); err != nil {
		return nil, 0, err
	}
	// The shared fields go through the lead step's own checks.
	base := struct {
		Channels []map[string]any `json:"channels"`
	}{Channels: []map[string]any{}}
	byCID := map[string]*Score{}
	for _, r := range out.Channels {
		base.Channels = append(base.Channels, map[string]any{"cid": r.CID, "fit": r.Fit, "style": r.Style, "reason": r.Reason})
		kind, ok := kindByName(r.Niche)
		if !ok {
			return nil, 0, errors.New("unknown niche")
		}
		c := &Checks{Faceless: r.Faceless, Voiceover: r.Voiceover, Scripted: r.Scripted, EditedVisuals: r.EditedVisuals,
			LongForm: Unknown, Hook: r.Hook, Segments: r.Segments, OnScreenText: r.OnScreenText}
		for _, a := range []*Answer{&c.Faceless, &c.Voiceover, &c.Scripted, &c.EditedVisuals, &c.Hook, &c.Segments, &c.OnScreenText} {
			*a = Answer(strings.ToUpper(strings.TrimSpace(string(*a))))
			if *a != Yes && *a != No && *a != Unknown {
				return nil, 0, errors.New("a check that is not YES, NO or UNKNOWN")
			}
		}
		byCID[r.CID] = &Score{Kind: kind, Checks: c}
	}
	bj, err := json.Marshal(base)
	if err != nil {
		return nil, 0, err
	}
	scores, blanked, err = ValidateScores(string(bj), n, niche)
	if err != nil {
		return nil, 0, err
	}
	for i := range scores {
		f := byCID[CID(i)]
		scores[i].Kind, scores[i].Checks = f.Kind, f.Checks
	}
	return scores, blanked, nil
}

// FilterBatch asks the filter's checks for one batch, with ScoreBatch's
// retry and errors.
func (sc *Scorer) FilterBatch(ctx context.Context, n Niche, batch []ScoreInput) (scores []Score, blanked int, err error) {
	sys, err := FilterSystem()
	if err != nil {
		return nil, 0, err
	}
	user, err := FilterUser(n, batch)
	if err != nil {
		return nil, 0, err
	}
	err = sc.ask(ctx, sys, user, FilterSchema, FilterSchemaName, func(text string) (err error) {
		scores, blanked, err = ValidateFilter(text, len(batch), n.Label)
		return err
	})
	return scores, blanked, err
}
