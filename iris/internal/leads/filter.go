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
		[]string{"car reliability explained", "cars to avoid buying used", "car history documentary"}},
	{"Storytelling", "narrated stories with a beginning, a development and an ending.",
		[]string{"narrated true story documentary", "untold story explained", "mystery documentary narrated"}},
	{"Geopolitics", "countries, wars, borders, empires and political history.",
		[]string{"geopolitics explained", "history of empires documentary", "why countries explained"}},
	{"Nature", "animals, plants, wildlife and natural environments.",
		[]string{"wildlife facts documentary", "animals explained", "deep sea creatures documentary"}},
	{"Movie and web series", "film and TV breakdowns, story recaps, characters and the real history behind them.",
		[]string{"movie story explained", "tv series breakdown explained", "real story behind the movie"}},
	{"Business breakdown", "how companies and brands work, rise, fail, price or make their products.",
		[]string{"business breakdown documentary", "rise and fall of company", "how company makes money explained"}},
	{"Food", "the origins, types and ingredients of food, and how it is made or sold.",
		[]string{"food history explained", "how food is made documentary", "types of food explained"}},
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

// AnyQueries is how many searches a page of a Search any run takes.
func AnyQueries() int { return len(deepSearches(AnyNiches(), anySearches)) }

// filtered reports whether the run's channels go through the niche filter.
// Runs from before it have niches with no kind and are scored as they were.
func (r Run) filtered() bool {
	return len(r.Niches) > 0 && !slices.ContainsFunc(r.Niches, func(n Niche) bool { return n.Kind == "" })
}

// any reports a Search any run.
func (r Run) any() bool { return r.Any || r.MaxChannels > 0 }

// kindsOf are the kinds a channel of the run may have: every niche of the
// run, whichever one's query found it (a search for stories finds film
// channels, and the run wants both), and KindOther only when the topic
// outside the niches found it, since it is judged for that topic.
func (r Run) kindsOf(c WorkChannel) []string {
	var out []string
	for _, n := range r.Niches {
		if slices.Contains(out, n.Kind) || n.Kind == KindOther && !slices.ContainsFunc(c.FoundBy, func(f FoundBy) bool { return f.Niche == n.Label }) {
			continue
		}
		out = append(out, n.Kind)
	}
	return out
}

// Search any's cap on channels (Matt, 2026-12-22). The default was 30 until
// he asked for many more results the next day. Since then only a run that
// looks for no number of emails has it: the others read whatever they find,
// as typed niches do, since the channels without an email cost no tokens.
const (
	DefaultAnyChannels = 150
	MaxAnyChannels     = 500
)

// PendingFile holds the channels a capped run found and hasn't read, in the
// order Search for more takes them.
const PendingFile = "pending.json"

// StartAny queues a Search any run that has the AI check at most maxChannels
// channels and looks for wantEmails emails, 0 for none in particular. With
// emails to look for, maxChannels may be 0, for no cap.
func (s *Service) StartAny(maxChannels, wantEmails int) (string, request.FieldErrors, error) {
	if maxChannels < 0 || maxChannels > MaxAnyChannels || maxChannels == 0 && wantEmails == 0 {
		return "", request.FieldErrors{"max_channels": fmt.Sprintf("Choose 1 to %d channels.", MaxAnyChannels)}, nil
	}
	return s.startRun(AnyNiches(), "", true, maxChannels, wantEmails)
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
	if r.MaxChannels <= 0 {
		return nil
	}
	// A run that searched on for more emails has channels it is done with.
	var past, found []WorkChannel
	for _, c := range w.Channels {
		if c.Stage == stageFound {
			found = append(found, c)
		} else {
			past = append(past, c)
		}
	}
	room := max(0, r.MaxChannels-r.judged(&Work{Channels: past}))
	if len(found) <= room {
		return nil
	}
	cs := spread(found)
	if err := s.savePending(r, cs[room:]); err != nil {
		return err
	}
	w.Channels = append(past, cs[:room]...)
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

// maxRefill bounds the channels a capped search reads: this many times its
// cap.
const maxRefill = 5

// refill replaces the channels a capped search dropped before the AI was
// asked (Shorts only, another language) with the next ones from
// pending.json, so the cap counts channels worth judging: in a live run 28
// of 40 were dropped that way. It costs channel reads, no search call.
// work.json is written first: after a crash in between, pending.json still
// holds the moved channels, and they are recognised by id.
func (s *Service) refill(r *Run, w *Work) (bool, error) {
	if !r.any() || r.Pending == 0 {
		return false, nil
	}
	have := map[string]bool{}
	for _, c := range w.Channels {
		have[c.ID] = true
	}
	n := r.MaxChannels - r.judged(w)
	if r.WantEmails == 0 { // most channels publish no email: read all it found
		n = min(n, maxRefill*r.MaxChannels-len(w.Channels))
	}
	if n <= 0 {
		return false, nil
	}
	var p Work
	if err := atomicfile.ReadJSON(s.runPath(r.ID, PendingFile), &p); err != nil {
		s.log.Error("leads: pending read failed", "run", r.ID, "err", err)
		r.Pending = 0
		return false, nil
	}
	rest := slices.DeleteFunc(p.Channels, func(c WorkChannel) bool { return have[c.ID] })
	next := rest[:min(n, len(rest))]
	for i := range next {
		for j := range next[i].FoundBy {
			next[i].FoundBy[j].Batch = r.batch()
		}
	}
	w.Channels = append(w.Channels, next...)
	r.Counts.Channels = r.ChannelsBefore + len(w.Channels)
	s.saveWork(r.ID, w)
	err := s.savePending(r, rest[len(next):])
	s.saveRun(r)
	return len(next) > 0, err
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
	text = textx.Unfence(text)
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
}

// Verdicts on a lead. A rejected channel never becomes a lead.
const (
	VerdictMatch  = "match"
	VerdictUnsure = "unsure"
	VerdictReject = "reject"
)

// Verdict decides on a channel in kind with fit, searched for in the kinds
// want: reject when it is in none of them or a check is NO; match when every
// check is YES; else unsure, with what is unconfirmed. Only how the videos
// are built counts: clips with a voice over them and no face. Their style
// (hooks, numbered sections, text on screen) does not (Matt, 2026-12-23). A
// topic outside the niches (KindOther) takes a channel of any kind that fits
// the topic.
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
	if len(unconfirmed) > 0 {
		return VerdictUnsure, unconfirmed
	}
	return VerdictMatch, nil
}

// Video lengths, in seconds.
const (
	maxShort    = 180 // YouTube Shorts run up to 3 minutes
	minLongForm = 480
	// A channel whose uploads are mostly Shorts needs this many long videos
	// among the recent ones to count as making them.
	minLongAmongShorts = 3
)

// longForm answers whether most of a channel's recent videos are at least
// 8 minutes long, leaving out Shorts and videos of unknown length. A
// channel with only Shorts is NO; one or two long videos among mostly
// Shorts are too few to say, so UNKNOWN.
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
		if long < minLongAmongShorts && shorts > videos {
			return Unknown
		}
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

// What the filter's prompt shows of a channel. Every upload's title counts,
// but descriptions repeat the same links and credits from one video to the
// next: a few of them do for fewer tokens (33 matches instead of 34 on 80
// live channels, 2026-12-22).
const (
	filterDescRunes       = 700
	filterUploadDescs     = 3
	filterUploadDescRunes = 180
)

// FilterUser renders the user message for one batch, without Shorts. A
// niche with no label asks for the fit to the niche each channel is in, as
// Search any wants.
func FilterUser(n Niche, batch []ScoreInput) (string, error) {
	type upload struct {
		Title       string  `json:"title"`
		Description string  `json:"description,omitempty"`
		Minutes     float64 `json:"minutes,omitempty"`
		Chapters    int     `json:"chapters,omitempty"`
	}
	type channel struct {
		CID         string   `json:"cid"`
		Title       string   `json:"title"`
		Description string   `json:"description,omitempty"`
		Tags        []string `json:"tags,omitempty"`
		Production  []string `json:"production_notes,omitempty"`
		Uploads     []upload `json:"recent_uploads"`
	}
	safe := func(in []string) (out []string) {
		for _, s := range in {
			out = append(out, textx.NoAngles(s))
		}
		return out
	}
	chs := make([]channel, len(batch))
	for i, c := range batch {
		chs[i] = channel{CID: CID(i), Title: textx.NoAngles(c.Title), Description: textx.NoAngles(textx.Cut(c.Description, filterDescRunes)), Tags: safe(c.Tags), Production: safe(c.Production), Uploads: []upload{}}
		for _, u := range c.Uploads {
			if u.Seconds > 0 && u.Seconds <= maxShort {
				continue
			}
			desc := ""
			if len(chs[i].Uploads) < filterUploadDescs {
				desc = textx.Cut(u.Description, filterUploadDescRunes)
			}
			chs[i].Uploads = append(chs[i].Uploads, upload{Title: textx.NoAngles(u.Title), Description: textx.NoAngles(desc),
				Minutes: float64(int(u.Seconds/6+0.5)) / 10, Chapters: u.Chapters})
		}
	}
	cj, err := json.Marshal(chs)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	err = filterUserTmpl.Execute(&b, map[string]any{"Label": textx.NoAngles(n.Label), "Queries": textx.NoAngles(strings.Join(n.Queries, "; ")),
		"About": textx.NoAngles(n.About), "ChannelsJSON": string(cj)})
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
			LongForm: Unknown}
		for _, a := range []*Answer{&c.Faceless, &c.Voiceover, &c.Scripted, &c.EditedVisuals} {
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
