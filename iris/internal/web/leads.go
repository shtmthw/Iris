package web

// The Leads tab (LEADS.md 9): its three pages and its API. With
// leads.enabled false none of it is registered.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/shtmthw/Iris/iris/internal/caps"
	"github.com/shtmthw/Iris/iris/internal/leads"
	"github.com/shtmthw/Iris/iris/internal/request"
)

// WithLeads adds the YouTube lead finder.
func (s *Server) WithLeads(sv *leads.Service) *Server {
	s.leads = sv
	return s
}

func (s *Server) leadRoutes(mux *http.ServeMux) {
	if s.leads == nil {
		return
	}
	mux.HandleFunc("GET /leads", s.orUI(s.leadsPage))
	mux.HandleFunc("GET /leads/runs/{id}", s.orUI(s.leadRunPage))
	mux.HandleFunc("GET /leads/niches/{id}", s.orUI(s.nichePage))
	mux.HandleFunc("POST /api/leads/runs", s.leadRunStart)
	mux.HandleFunc("GET /api/leads/runs", s.leadRunList)
	mux.HandleFunc("GET /api/leads/runs/{id}", s.leadRunJSON)
	mux.HandleFunc("POST /api/leads/runs/{id}/cancel", s.leadRunCancel)
	mux.HandleFunc("POST /api/leads/runs/{id}/more", s.leadRunMore)
	mux.HandleFunc("POST /api/leads/niches", s.nicheUpload)
	mux.HandleFunc("GET /api/leads/niches/{id}", s.nicheJSON)
	mux.HandleFunc("POST /api/leads/niches/{id}/rerun", s.nicheRerun)
	mux.HandleFunc("POST /api/leads/niches/{id}/cancel", s.nicheCancel)
	mux.HandleFunc("DELETE /api/leads/niches/{id}", s.nicheDelete)
	mux.HandleFunc("GET /api/leads", s.leadList)
	mux.HandleFunc("GET /follow-up", s.orUI(s.followPage))
	mux.HandleFunc("POST /api/leads/follow", s.followSet)
	mux.HandleFunc("POST /api/leads/mailed", s.mailedSet)
	s.uiLeadRoutes(mux)
}

// runWords are the run states as the dashboard shows them.
var runWords = map[leads.RunState]string{
	leads.Queued: "Waiting", leads.Searching: "Searching YouTube", leads.Qualifying: "Reading channels",
	leads.Scoring: "Scoring", leads.Watching: "Watching videos", leads.Extracting: "Reading contacts", leads.Done: "Done", leads.Failed: "Failed", leads.Cancelled: "Stopped",
}

func runWord(s leads.RunState) string {
	if w, ok := runWords[s]; ok {
		return w
	}
	return string(s)
}

var fileWords = map[leads.FileState]string{
	leads.FileQueued: "Waiting", leads.FileExtracting: "Reading the file", leads.FileFindingNiche: "Finding niches",
	leads.FileDone: "Done", leads.FileFailed: "Failed", leads.FileCancelled: "Cancelled",
}

func fileWord(s leads.FileState) string {
	if w, ok := fileWords[s]; ok {
		return w
	}
	return string(s)
}

var linkWords = map[string]string{
	leads.LinkWebsite: "Website", leads.LinkInstagram: "Instagram", leads.LinkX: "X", leads.LinkTikTok: "TikTok",
	leads.LinkFacebook: "Facebook", leads.LinkLinkedIn: "LinkedIn", leads.LinkTwitch: "Twitch", leads.LinkDiscord: "Discord",
	leads.LinkPatreon: "Patreon", leads.LinkThreads: "Threads", leads.LinkAggregator: "Link page",
}

// linkOrder puts the social profiles first and plain websites last.
var linkOrder = []string{leads.LinkInstagram, leads.LinkX, leads.LinkTikTok, leads.LinkFacebook, leads.LinkThreads,
	leads.LinkLinkedIn, leads.LinkTwitch, leads.LinkDiscord, leads.LinkPatreon, leads.LinkAggregator, leads.LinkWebsite}

// linksShown is how many links of one kind a row shows before "more".
const linksShown = 3

// linkGroup is one kind of link on a lead row.
type linkGroup struct {
	Kind, Name  string
	Links, More []leads.Link
}

// leadRow is one lead in a run's table: the channel and the contacts its
// descriptions publish.
type leadRow struct {
	leads.Lead
	URL, About string
	Groups     []linkGroup
	Class      string // email, links or nothing
	// Scored is false when the lead step has not scored the lead: its fit
	// shows as a dash, not 0.
	Scored bool
	// Mailed: a draft to it was opened from Follow up.
	Mailed bool
	// Shown are the links a card has room for; Hidden counts the emails
	// and links only Show all lists.
	Shown  []shownLink
	Hidden int
}

// linksOnCard is how many links a lead card shows: every card keeps the
// same height, whatever a channel publishes.
const linksOnCard = 3

// shownLink is one link row on a card.
type shownLink struct{ Name, URL, Text string }

// cardText is a link as a card shows it: a social profile's handle, or a
// website's address.
func cardText(l leads.Link) string {
	t := linkText(l.URL)
	if l.Kind == leads.LinkWebsite || l.Kind == leads.LinkAggregator {
		return t
	}
	if _, rest, ok := strings.Cut(t, "/"); ok && rest != "" {
		return rest
	}
	return t
}

// leadBatch is one search of a run and the leads it added.
type leadBatch struct {
	N    int
	Rows []leadRow // the confirmed ones first
}

// Confirmed are the rows that passed every check, and Open the others.
func (b leadBatch) Confirmed() []leadRow { return b.Rows[:b.sure()] }
func (b leadBatch) Open() []leadRow      { return b.Rows[b.sure():] }

func (b leadBatch) sure() int {
	if i := slices.IndexFunc(b.Rows, func(r leadRow) bool { return verdictRank(r) > 0 }); i >= 0 {
		return i
	}
	return len(b.Rows)
}

// subsWords is a subscriber count as "620K subscribers".
func subsWords(hidden bool, n int64) string {
	switch {
	case hidden:
		return "subscribers hidden"
	case n < 1000:
		return strconv.FormatInt(n, 10) + " subscribers"
	case n < 1_000_000:
		return strings.TrimSuffix(strconv.FormatFloat(float64(n)/1000, 'f', 1, 64), ".0") + "K subscribers"
	}
	return strings.TrimSuffix(strconv.FormatFloat(float64(n)/1_000_000, 'f', 1, 64), ".0") + "M subscribers"
}

func rowOf(l leads.Lead) leadRow {
	r := leadRow{Lead: l, URL: leads.ChannelURL(l.ChannelID), About: leads.AboutURL(l.ChannelID), Class: l.ContactClass(), Scored: l.Scored()}
	for _, k := range linkOrder {
		var g []leads.Link
		for _, ln := range l.Links {
			if ln.Kind == k && strings.HasPrefix(ln.URL, "https://") {
				g = append(g, ln)
			}
		}
		if len(g) > 0 {
			lg := linkGroup{Kind: k, Name: linkWords[k], Links: g}
			if len(g) > linksShown {
				lg.Links, lg.More = g[:linksShown], g[linksShown:]
			}
			r.Groups = append(r.Groups, lg)
		}
	}
	n := 0
	for _, g := range r.Groups {
		for _, ln := range append(slices.Clone(g.Links), g.More...) {
			n++
			if len(r.Shown) < linksOnCard {
				r.Shown = append(r.Shown, shownLink{Name: g.Name, URL: ln.URL, Text: cardText(ln)})
			}
		}
	}
	r.Hidden = n - len(r.Shown) + max(0, len(l.Emails)-1)
	return r
}

// linkText is a link as shown: no scheme, "www.", query or trailing slash.
// The href keeps the whole URL.
func linkText(raw string) string {
	t := strings.TrimPrefix(raw, "https://")
	t = strings.TrimPrefix(t, "www.")
	if i := strings.IndexAny(t, "?#"); i >= 0 {
		t = t[:i]
	}
	if t = strings.TrimSuffix(t, "/"); t == "" {
		return raw
	}
	return t
}

// runView is one run row.
type leadRunView struct {
	leads.Run
	Queries int
}

func runViews(rs []leads.Run) []leadRunView {
	out := make([]leadRunView, len(rs))
	for i, r := range rs {
		q := 0
		for _, n := range r.Niches {
			q += len(n.Queries)
		}
		out[i] = leadRunView{Run: r, Queries: q}
	}
	return out
}

func (s *Server) leadCommon() map[string]any {
	cfg := s.leads.Config()
	avail, why := s.leads.LLMAvailableNow()
	return map[string]any{
		"Keys":          s.keyReport(),
		"PagesPerQuery": cfg.PagesPerQuery, "SearchLeft": s.leads.SearchCallsLeft(), "MaxNiches": cfg.MaxNichesPerRun,
		"MinFit": cfg.MinFitShown, "Searches": typedSearches(cfg.MaxNichesPerRun), "LLMOK": avail, "LLMWhy": why,
		"RunCalls": runCalls(cfg.MaxNichesPerRun, cfg.PagesPerQuery, cfg.WantEmails),
	}
}

// typedSearches lists how many searches a page of a run with 0, 1, 2, ...
// niches takes, for the pages' search budgets.
func typedSearches(most int) []int {
	out := make([]int, most+1)
	for n := range out {
		out[n] = leads.TypedSearches(n)
	}
	return out
}

// runCalls lists the most search calls a run with 0, 1, 2, ... niches makes,
// with the pages it reads to find its emails.
func runCalls(most, pages, want int) []int {
	out := typedSearches(most)
	for n := range out {
		if out[n] *= max(1, pages); want > 0 && n > 0 {
			out[n] = max(out[n], leads.EmailSearchCalls)
		}
	}
	return out
}

// leadsPage is GET /leads.
func (s *Server) leadsPage(w http.ResponseWriter, r *http.Request) {
	data, err := s.leadsData()
	if err != nil {
		s.log.Error("leads: list failed", "err", err)
		http.Error(w, "The lead list could not be read.", http.StatusInternalServerError)
		return
	}
	s.page(w, "leads.html", data)
}

// leadsData is what the Leads page shows.
func (s *Server) leadsData() (map[string]any, error) {
	all, err := s.leads.Store().All()
	if err != nil {
		return nil, err
	}
	runs := runViews(s.leads.Runs())
	active := false
	for _, rv := range runs {
		active = active || !rv.State.Terminal()
	}
	data := s.leadCommon()
	data["Total"], data["Runs"], data["Active"] = leadsInRuns(all, runs), runs, active
	data["Files"] = s.leads.NicheFiles()
	data["Kinds"], data["AnyQueries"] = leads.KindNames(), leads.AnyQueries()
	data["AnyChannels"] = leads.DefaultAnyChannels // only without a number of emails
	data["WantEmails"], data["WantEmailsMax"], data["EmailSearchCalls"] = s.leads.Config().WantEmails, leads.MaxWantEmails, leads.EmailSearchCalls
	data["Accept"] = strings.Join(s.leads.Extensions(), ",")
	data["Exts"] = strings.Join(s.leads.Extensions(), " ")
	data["MaxMB"] = s.leads.MaxUploadBytes() >> 20
	return data, nil
}

// leadsInRuns counts the leads the listed runs show, each once. A lead
// outlives its runs in leads.json (a new run updates it, and Follow up picks
// live on it), so counting them all said "317 leads" above "No runs yet"
// after the runs were deleted.
func leadsInRuns(all []leads.Lead, runs []leadRunView) int {
	n := 0
	for _, l := range all {
		if slices.ContainsFunc(runs, func(rv leadRunView) bool { return l.Batch(rv.ID) > 0 }) {
			n++
		}
	}
	return n
}

func (s *Server) leadRunID(w http.ResponseWriter, r *http.Request) (leads.Run, bool) {
	id := r.PathValue("id")
	if !request.ValidID(id) || !strings.HasPrefix(id, "run_") {
		http.NotFound(w, r)
		return leads.Run{}, false
	}
	run, err := s.leads.LoadRun(id)
	if err != nil {
		http.NotFound(w, r)
		return leads.Run{}, false
	}
	return run, true
}

// leadRunPage is GET /leads/runs/{id}.
func (s *Server) leadRunPage(w http.ResponseWriter, r *http.Request) {
	run, ok := s.leadRunID(w, r)
	if !ok {
		return
	}
	s.page(w, "leadrun.html", s.leadRunData(run))
}

// leadRunData is what a lead run's page shows.
func (s *Server) leadRunData(run leads.Run) map[string]any {
	all, _ := s.leads.Store().All()
	mailed, _ := s.leads.Mailed()
	// Each search's leads come after the earlier searches', highest fit
	// first within a search: Search for more appends.
	var batches []leadBatch
	classes := map[string]int{}
	total := 0
	for _, l := range all {
		b := l.Batch(run.ID)
		if b == 0 {
			continue
		}
		i := slices.IndexFunc(batches, func(x leadBatch) bool { return x.N == b })
		if i < 0 {
			batches = append(batches, leadBatch{N: b})
			i = len(batches) - 1
		}
		r := rowOf(l)
		r.Mailed = !mailed.Lead(l.ChannelID, l.Emails).IsZero()
		batches[i].Rows = append(batches[i].Rows, r)
		classes[r.Class]++
		total++
	}
	slices.SortStableFunc(batches, func(a, b leadBatch) int { return a.N - b.N })
	// Channels that match the filter come before those it is unsure of.
	for _, b := range batches {
		slices.SortStableFunc(b.Rows, func(x, y leadRow) int { return verdictRank(x) - verdictRank(y) })
	}
	calls := leads.MoreCalls(run)
	data := s.leadCommon()
	data["R"], data["Batches"], data["Total"], data["Classes"], data["Terminal"] = leadRunViews1(run), batches, total, classes, run.State.Terminal()
	data["MoreCalls"] = calls
	if calls > 0 && run.WantEmails > run.Counts.WithEmail {
		data["MoreCalls"] = max(calls, leads.EmailSearchCalls) // it searches on
	}
	data["MorePending"] = min(run.Pending, run.MaxChannels) // read by the next Search for more, with no search call
	data["CanMore"] = run.State == leads.Done && (calls > 0 || run.Pending > 0) && !s.leads.Running(run.ID)
	data["Route"] = leadRoute(run)
	data["Dropped"] = droppedWords(run.Counts.Dropped)
	data["Notes"] = mergeNotes(run.Notes)
	return data
}

func verdictRank(r leadRow) int {
	switch {
	case !r.Scored:
		return 2
	case r.Verdict == leads.VerdictUnsure:
		return 1
	}
	return 0
}

func leadRunViews1(r leads.Run) leadRunView { return runViews([]leads.Run{r})[0] }

func droppedWords(m map[string]int) []string {
	words := map[string]string{leads.DropUnavailable: "unavailable", leads.DropInactive: "inactive", leads.DropFetchFailed: "not readable", leads.DropNoMatch: "not matching",
		leads.DropShort: "short videos only", leads.DropLanguage: "in another language", leads.DropGames: "video games", leads.DropOnCamera: "with someone on camera",
		leads.DropNoEmail: "with no public email", leads.DropMailed: "already mailed"}
	var out []string
	for _, k := range []string{leads.DropMailed, leads.DropNoEmail, leads.DropOnCamera, leads.DropGames, leads.DropNoMatch, leads.DropShort, leads.DropLanguage, leads.DropUnavailable, leads.DropInactive, leads.DropFetchFailed} {
		if n := m[k]; n > 0 {
			out = append(out, fmt.Sprintf("%d %s", n, words[k]))
		}
	}
	return out
}

// leadRoute is the route strip: Niches → Search YouTube → Qualify → Score
// → Watch → Contacts → Review (LEADS.md 9.1).
func leadRoute(r leads.Run) []step {
	names := []string{"Niches", "Search YouTube", "Qualify", "Score", "Watch", "Contacts", "Review"}
	cur := map[leads.RunState]int{leads.Queued: 1, leads.Searching: 1, leads.Qualifying: 2, leads.Scoring: 3, leads.Watching: 4, leads.Extracting: 5, leads.Done: 6}
	out := make([]step, len(names))
	c := r.Counts
	details := []string{
		itoa(len(r.Niches)) + " " + plural(len(r.Niches), "niche", "niches"),
		itoa(c.Queries) + " " + plural(c.Queries, "query", "queries") + ", " + itoa(c.Videos) + " videos",
		itoa(c.Channels) + " " + plural(c.Channels, "channel", "channels"),
		itoa(c.Scored) + " scored",
		itoa(c.Watched) + " watched",
		itoa(c.WithEmail) + " with email",
		itoa(c.New) + " new",
	}
	at, ok := cur[r.State]
	for i := range names {
		out[i] = step{Name: names[i]}
		switch {
		case !ok: // failed or cancelled
			out[i].State = "todo"
			if i == 0 {
				out[i].State = "done"
			}
		case i < at:
			out[i].State, out[i].Detail = "done", details[i]
		case i == at:
			out[i].State = "current"
			if r.State == leads.Done {
				out[i].Detail = details[i]
			}
		default:
			out[i].State = "todo"
		}
	}
	out[0].Detail = details[0]
	return out
}

// nichePage is GET /leads/niches/{id}.
func (s *Server) nichePage(w http.ResponseWriter, r *http.Request) {
	data, ok := s.nicheData(r.PathValue("id"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	s.page(w, "niches.html", data)
}

// nicheData is what a niche file's page shows; false when there is no
// such file.
func (s *Server) nicheData(id string) (map[string]any, bool) {
	if !request.ValidID(id) || !s.leads.NicheFileExists(id) {
		return nil, false
	}
	nf, err := s.leads.NicheFile(id)
	if err != nil {
		return nil, false
	}
	data := s.leadCommon()
	data["F"], data["St"], data["Terminal"], data["Busy"] = nf, nf.Status, nf.Status.State.Terminal(), s.leads.NicheBusy(id)
	data["Notes"] = mergeNotes(nf.Status.Notes)
	return data, true
}

// nicheCheckTimeout is how long a run's start waits for the niche check,
// which only informs.
const nicheCheckTimeout = 30 * time.Second

// leadRunStart is POST /api/leads/runs. Typed niches outside the agency's
// are searched too; the answer names them (out_of_niche) so the page can
// tell the person, or says that they weren't checked (niche_unchecked).
func (s *Server) leadRunStart(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Niches      []leads.Niche `json:"niches"`
		NicheFileID string        `json:"niche_file_id"`
		Any         bool          `json:"any"`          // Search any: every niche, nothing typed
		WantEmails  *int          `json:"want_emails"`  // emails to look for, 0 = list every channel; absent = leads.want_emails
		MaxChannels *int          `json:"max_channels"` // with any: the most channels the AI checks; absent = no cap, or the default when want_emails is 0
	}
	if err := decodeStrict(r, &body); err != nil {
		fieldErrs(w, http.StatusBadRequest, map[string]string{"form": "The request could not be read."})
		return
	}
	if body.NicheFileID != "" && !request.ValidID(body.NicheFileID) {
		fieldErrs(w, http.StatusBadRequest, map[string]string{"niche_file_id": "Unknown niche file."})
		return
	}
	if !body.Any && body.MaxChannels != nil {
		fieldErrs(w, http.StatusBadRequest, map[string]string{"form": "Only Search any takes a number of channels."})
		return
	}
	if body.Any && (len(body.Niches) > 0 || body.NicheFileID != "") {
		fieldErrs(w, http.StatusBadRequest, map[string]string{"form": "Search any takes no niches."})
		return
	}
	if !s.takeCap(w, caps.LeadRuns) {
		return
	}
	var (
		id    string
		ferrs request.FieldErrors
		err   error
	)
	res := map[string]any{}
	want := s.leads.Config().WantEmails
	if body.WantEmails != nil {
		want = *body.WantEmails
	}
	if body.Any {
		n := 0
		if want == 0 {
			n = leads.DefaultAnyChannels
		}
		if body.MaxChannels != nil {
			n = *body.MaxChannels
		}
		id, ferrs, err = s.leads.StartAny(n, want)
		if m := ferrs["niches"]; m != "" { // its niches aren't typed: max_niches_per_run is under 7
			ferrs = request.FieldErrors{"form": m}
		}
	} else {
		var ns []leads.Niche
		var ck leads.NicheCheck
		ctx, cancel := context.WithTimeout(r.Context(), nicheCheckTimeout)
		ns, ck, ferrs = s.leads.CheckNiches(ctx, body.Niches)
		cancel()
		if r.Context().Err() != nil { // the person left: don't start it
			s.p.Caps().Return(caps.LeadRuns)
			return
		}
		if ferrs == nil {
			id, ferrs, err = s.leads.StartRun(ns, body.NicheFileID, want)
		}
		if len(ck.Outside) > 0 {
			res["out_of_niche"] = ck.Outside
		}
		if ck.Unchecked {
			res["niche_unchecked"] = true
		}
	}
	switch {
	case err != nil:
		s.p.Caps().Return(caps.LeadRuns)
		s.log.Error("leads: run start failed", "err", err)
		fieldErrs(w, http.StatusInternalServerError, map[string]string{"form": "Internal error."})
	case ferrs != nil:
		s.p.Caps().Return(caps.LeadRuns)
		fieldErrs(w, http.StatusBadRequest, ferrs)
	default:
		auditID(r, id)
		res["run_id"] = id
		writeJSON(w, http.StatusCreated, res)
	}
}

func (s *Server) leadRunList(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.leads.Runs())
}

func (s *Server) leadRunJSON(w http.ResponseWriter, r *http.Request) {
	run, ok := s.leadRunID(w, r)
	if !ok {
		return
	}
	writeJSON(w, http.StatusOK, run)
}

func (s *Server) leadRunCancel(w http.ResponseWriter, r *http.Request) {
	run, ok := s.leadRunID(w, r)
	if !ok {
		return
	}
	if err := s.leads.Cancel(run.ID); err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "not running"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "stopping"})
}

// leadRunMore is POST /api/leads/runs/{id}/more: Search for more.
func (s *Server) leadRunMore(w http.ResponseWriter, r *http.Request) {
	run, ok := s.leadRunID(w, r)
	if !ok {
		return
	}
	n, err := s.leads.SearchMore(run.ID)
	if err != nil {
		s.leadErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]int{"search": n})
}

func (s *Server) leadErr(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, leads.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, leads.ErrBusy):
		writeJSON(w, http.StatusConflict, map[string]any{"error": "It is still being worked on; cancel it first.", "errors": map[string]string{"form": "It is still being worked on; cancel it first."}})
	case errors.Is(err, leads.ErrNoText):
		fieldErrs(w, http.StatusConflict, map[string]string{"form": "The document's text was not read, so niches can't be found again. Upload it again."})
	case errors.Is(err, leads.ErrUnavailable):
		fieldErrs(w, http.StatusServiceUnavailable, map[string]string{"form": err.Error()})
	case errors.Is(err, leads.ErrNoMore):
		fieldErrs(w, http.StatusConflict, map[string]string{"form": "YouTube has no more results for these searches."})
	case errors.Is(err, leads.ErrNotDone):
		fieldErrs(w, http.StatusConflict, map[string]string{"form": "The run has to finish first."})
	default:
		s.log.Error("leads request failed", "path", r.URL.Path, "err", err)
		fieldErrs(w, http.StatusInternalServerError, map[string]string{"form": "Internal error."})
	}
}

// nicheUpload is POST /api/leads/niches, read part by part under
// MaxBytesReader as script uploads are.
func (s *Server) nicheUpload(w http.ResponseWriter, r *http.Request) {
	limit := s.leads.MaxUploadBytes()
	u, ok := readUpload(w, r, limit)
	if !ok {
		return
	}
	if !s.takeCap(w, caps.NicheFiles) {
		return
	}
	id, ferrs, err := s.leads.CreateNicheFile(leads.Upload{FileName: u.FileName, Data: u.Data, Pasted: u.Pasted, Title: u.Title, Focus: u.Focus})
	switch {
	case err != nil:
		s.p.Caps().Return(caps.NicheFiles)
		s.leadErr(w, r, err)
	case ferrs != nil:
		s.p.Caps().Return(caps.NicheFiles)
		fieldErrs(w, http.StatusBadRequest, ferrs)
	default:
		auditID(r, id)
		writeJSON(w, http.StatusCreated, map[string]string{"file_id": id})
	}
}

func (s *Server) nicheID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if !request.ValidID(id) || !s.leads.NicheFileExists(id) {
		http.NotFound(w, r)
		return "", false
	}
	return id, true
}

func (s *Server) nicheJSON(w http.ResponseWriter, r *http.Request) {
	id, ok := s.nicheID(w, r)
	if !ok {
		return
	}
	nf, err := s.leads.NicheFile(id)
	if err != nil {
		s.leadErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, nf)
}

func (s *Server) nicheRerun(w http.ResponseWriter, r *http.Request) {
	id, ok := s.nicheID(w, r)
	if !ok {
		return
	}
	var body struct {
		Focus *string `json:"focus"`
	}
	if err := decodeStrict(r, &body); err != nil {
		fieldErrs(w, http.StatusBadRequest, map[string]string{"form": "The request could not be read."})
		return
	}
	if !s.takeCap(w, caps.NicheFiles) {
		return
	}
	ferrs, err := s.leads.RerunNiches(id, body.Focus)
	switch {
	case err != nil:
		s.p.Caps().Return(caps.NicheFiles)
		s.leadErr(w, r, err)
	case ferrs != nil:
		s.p.Caps().Return(caps.NicheFiles)
		fieldErrs(w, http.StatusBadRequest, ferrs)
	default:
		writeJSON(w, http.StatusAccepted, map[string]string{"status": "queued"})
	}
}

func (s *Server) nicheCancel(w http.ResponseWriter, r *http.Request) {
	id, ok := s.nicheID(w, r)
	if !ok {
		return
	}
	if !s.leads.CancelNiches(id) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "not running"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "cancelling"})
}

func (s *Server) nicheDelete(w http.ResponseWriter, r *http.Request) {
	id, ok := s.nicheID(w, r)
	if !ok {
		return
	}
	if err := s.leads.DeleteNicheFile(id); err != nil {
		s.leadErr(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// LeadFilter is the Leads page's filters, as GET /api/leads takes them.
type LeadFilter struct {
	Niche, Contact, EmailType, Country, Name string
	MinFit                                   int
}

// ParseLeadFilter reads the filters; min_fit "" means
// leads.min_fit_shown.
func ParseLeadFilter(q url.Values, minFit int) LeadFilter {
	f := LeadFilter{Niche: q.Get("niche"), Contact: q.Get("contact"), EmailType: q.Get("email_type"),
		Country: q.Get("country"), Name: strings.ToLower(strings.TrimSpace(q.Get("name"))), MinFit: minFit}
	if v, err := strconv.Atoi(q.Get("min_fit")); err == nil && v >= 0 && v <= 100 {
		f.MinFit = v
	}
	return f
}

// Match reports whether a lead passes the filters.
func (f LeadFilter) Match(l leads.Lead) bool {
	if f.Niche != "" && !slices.Contains(l.Niches, f.Niche) {
		return false
	}
	if f.Contact != "" && l.ContactClass() != f.Contact {
		return false
	}
	if f.EmailType != "" && !slices.ContainsFunc(l.Emails, func(e leads.Email) bool { return e.Type == f.EmailType }) {
		return false
	}
	if f.Country != "" {
		c := l.Country
		if c == "" {
			c = "unknown"
		}
		if !strings.EqualFold(c, f.Country) {
			return false
		}
	}
	if l.Scored() && l.Fit < f.MinFit { // an unscored lead's fit is unknown, not low
		return false
	}
	if f.Name != "" && !strings.Contains(strings.ToLower(l.Title+" "+l.CustomURL), f.Name) {
		return false
	}
	return true
}

// leadList is GET /api/leads with the page's filters as query parameters.
func (s *Server) leadList(w http.ResponseWriter, r *http.Request) {
	all, err := s.leads.Store().All()
	if err != nil {
		s.leadErr(w, r, err)
		return
	}
	f := ParseLeadFilter(r.URL.Query(), s.leads.Config().MinFitShown)
	out := []leads.Lead{}
	for _, l := range all {
		if f.Match(l) {
			out = append(out, l)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"leads": out})
}

// upload is one multipart upload read under the size cap.
type upload struct {
	FileName, Title, Focus string
	Data                   []byte
	Pasted                 bool
}

// readUpload reads a file-or-text upload part by part under
// MaxBytesReader. It writes the error answer itself and reports false.
func readUpload(w http.ResponseWriter, r *http.Request, limit int64) (upload, bool) {
	tooBig := fmt.Sprintf("The file is larger than %d MB.", limit>>20)
	r.Body = http.MaxBytesReader(w, r.Body, limit+64<<10)
	mr, err := r.MultipartReader()
	if err != nil {
		fieldErrs(w, http.StatusBadRequest, map[string]string{"form": "The upload could not be read."})
		return upload{}, false
	}
	var u upload
	var file, text []byte
	gotFile := false
	fail := func(err error) {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			fieldErrs(w, http.StatusRequestEntityTooLarge, map[string]string{"file": tooBig})
			return
		}
		fieldErrs(w, http.StatusBadRequest, map[string]string{"form": "The upload could not be read."})
	}
	for {
		part, err := mr.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			fail(err)
			return upload{}, false
		}
		read := func(n int64) ([]byte, bool) {
			b, err := io.ReadAll(io.LimitReader(part, n+1))
			if err != nil {
				fail(err)
				return nil, false
			}
			return b, true
		}
		switch part.FormName() {
		case "file":
			b, ok := read(limit)
			if !ok {
				return upload{}, false
			}
			if int64(len(b)) > limit {
				fieldErrs(w, http.StatusRequestEntityTooLarge, map[string]string{"file": tooBig})
				return upload{}, false
			}
			file, u.FileName = b, part.FileName()
			gotFile = u.FileName != "" || len(file) > 0
		case "text":
			b, ok := read(limit)
			if !ok {
				return upload{}, false
			}
			if int64(len(b)) > limit {
				fieldErrs(w, http.StatusRequestEntityTooLarge, map[string]string{"text": fmt.Sprintf("The text is longer than %d MB.", limit>>20)})
				return upload{}, false
			}
			text = b
		case "title", "focus":
			n := int64(maxTitleBytes)
			if part.FormName() == "focus" {
				n = maxFocusBytes
			}
			b, ok := read(n)
			if !ok {
				return upload{}, false
			}
			if int64(len(b)) > n {
				b = b[:n]
			}
			if part.FormName() == "title" {
				u.Title = string(b)
			} else {
				u.Focus = string(b)
			}
		default:
			io.Copy(io.Discard, part)
		}
		part.Close()
	}
	hasText := strings.TrimSpace(string(text)) != ""
	switch {
	case gotFile && hasText:
		fieldErrs(w, http.StatusBadRequest, map[string]string{"form": "Upload a file or paste text, not both."})
		return upload{}, false
	case gotFile:
		u.Data = file
	case hasText:
		u.Data, u.Pasted = text, true
	default:
		fieldErrs(w, http.StatusBadRequest, map[string]string{"file": "Choose a file, or paste the text."})
		return upload{}, false
	}
	return u, true
}

// leadFuncs are the template helpers for the Leads pages.
var leadFuncs = map[string]any{
	"runword":  runWord,
	"fileword": fileWord,
	"linktext": linkText,
	"subs":     subsWords,
}
