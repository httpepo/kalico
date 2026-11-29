package collector

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/db"
	"github.com/httpepo/kalico/internal/job"
	"github.com/httpepo/kalico/internal/rules"
	"github.com/httpepo/kalico/internal/textutil"
)

// Collector runs every enabled source, applies the rules engine and stores
// the results.
type Collector struct {
	Store    *db.Store
	Rules    *rules.Engine
	Settings config.Sources
	Client   *Client
	Log      *slog.Logger

	// Fetchers can be replaced in tests; nil means "build from Settings".
	Boards    []BoardFetcher
	Feeds     []FeedFetcher
	Discovery *Discovery
	Prober    *Prober
}

// Options tune one run.
type Options struct {
	ForceDiscovery bool
	Only           []string // restrict to these source names
}

// SourceStats summarizes one source in a run.
type SourceStats struct {
	Source   string
	Boards   int
	Fetched  int
	New      int
	Accepted int
	Err      error
	// RateLimited counts requests refused for volume (429, 403) and
	// FirstRateLimit is the first such error, for alerts.
	RateLimited    int
	FirstRateLimit string
	// Paused is set when the source's host was left alone until the next
	// run (Client.Refusals); Deferred counts the boards left unread because
	// of 429s, which keep their turn for the next run.
	Paused   bool
	Deferred int
}

// Stats summarizes a run.
type Stats struct {
	Sources    []SourceStats
	Discovered int
	Resolved   int
}

// Totals sums the per-source counters.
func (s Stats) Totals() (fetched, newJobs, accepted int) {
	for _, x := range s.Sources {
		fetched += x.Fetched
		newJobs += x.New
		accepted += x.Accepted
	}
	return
}

// New builds a collector with the real sources configured in settings.
func New(store *db.Store, engine *rules.Engine, settings config.Sources, log *slog.Logger) *Collector {
	c := NewClient(time.Duration(settings.TimeoutSeconds)*time.Second, settings.UserAgent)
	c.SetRate("jobicy.com", settings.Jobicy.RatePerSecond)
	c.SetRate("remotive.com", settings.Remotive.RatePerSecond)
	c.SetRate("himalayas.app", settings.Himalayas.RatePerSecond)
	c.SetRate("remoteok.com", settings.RemoteOK.RatePerSecond)
	c.SetRate("www.arbeitnow.com", settings.Arbeitnow.RatePerSecond)
	c.SetRate("www.workingnomads.com", settings.WorkingNomads.RatePerSecond)
	c.SetRate("weworkremotely.com", settings.WeWorkRemotely.RatePerSecond)
	c.SetRate("hn.algolia.com", settings.HackerNews.RatePerSecond)
	c.SetRate("index.commoncrawl.org", 1)
	c.SetRate("boards-api.greenhouse.io", settings.Greenhouse.RatePerSecond)
	c.SetRate("api.lever.co", settings.Lever.RatePerSecond)
	c.SetRate("api.eu.lever.co", settings.Lever.RatePerSecond)
	c.SetRate("api.ashbyhq.com", settings.Ashby.RatePerSecond)
	c.SetRate("apply.workable.com", settings.Workable.RatePerSecond)
	c.SetRate("api.smartrecruiters.com", settings.SmartRecruiters.RatePerSecond)
	if log == nil {
		log = slog.Default()
	}
	return &Collector{Store: store, Rules: engine, Settings: settings, Client: c, Log: log}
}

func (col *Collector) boardFetchers() []BoardFetcher {
	if col.Boards != nil {
		return col.Boards
	}
	s := col.Settings
	var out []BoardFetcher
	add := func(on bool, f BoardFetcher) {
		if on {
			out = append(out, f)
		}
	}
	add(s.Greenhouse.On(), Greenhouse{})
	add(s.Lever.On(), Lever{})
	add(s.Ashby.On(), Ashby{})
	add(s.Workable.On(), Workable{})
	add(s.SmartRecruiters.On(), SmartRecruiters{})
	add(s.Recruitee.On(), Recruitee{})
	add(s.Personio.On(), Personio{})
	add(s.Teamtailor.On(), Teamtailor{})
	return out
}

func (col *Collector) feedFetchers() []FeedFetcher {
	if col.Feeds != nil {
		return col.Feeds
	}
	s := col.Settings
	var out []FeedFetcher
	add := func(on bool, f FeedFetcher) {
		if on {
			out = append(out, f)
		}
	}
	add(s.Himalayas.On(), Himalayas{Queries: s.Himalayas.Queries, MaxPages: s.Himalayas.MaxPages})
	add(s.RemoteOK.On(), RemoteOK{})
	add(s.Jobicy.On(), Jobicy{Queries: s.Jobicy.Queries})
	add(s.Arbeitnow.On(), Arbeitnow{MaxPages: s.Arbeitnow.MaxPages})
	add(s.WorkingNomads.On(), WorkingNomads{})
	add(s.WeWorkRemotely.On(), WeWorkRemotely{Feeds: s.WeWorkRemotely.Feeds})
	add(s.HackerNews.On(), HackerNews{})
	add(s.Remotive.On(), Remotive{Queries: s.Remotive.Queries})
	return out
}

// boardsToPoll picks the boards of an ATS for this run: with a batch of its
// own (Workable), the least recently polled first; otherwise hot boards first.
func (col *Collector) boardsToPoll(ctx context.Context, ats string) ([]db.Board, error) {
	s := col.Settings
	coldEvery := time.Duration(s.ColdPollHours) * time.Hour
	if a, _ := s.ATS(ats); a.MaxBoardsPerCycle > 0 {
		return col.Store.BoardsInRotation(ctx, ats, coldEvery, s.BoardsPerCycle(a))
	}
	return col.Store.BoardsToPoll(ctx, ats, coldEvery, s.MaxBoardsPerCycle)
}

func selected(name string, only []string) bool {
	if len(only) == 0 {
		return true
	}
	for _, o := range only {
		if strings.EqualFold(o, name) {
			return true
		}
	}
	return false
}

// batch is what a fetch goroutine hands to the single writer.
type batch struct {
	source   string
	board    string // slug, empty for feeds
	postings []job.Posting
	err      error
}

// Run executes one collection cycle.
func (col *Collector) Run(ctx context.Context, opts Options) (Stats, error) {
	var stats Stats
	for _, f := range col.boardFetchers() {
		ats, _ := col.Settings.ATS(f.Name())
		for _, slug := range ats.Slugs {
			if slug = normalizeSlug(slug); slug != "" {
				if _, err := col.Store.AddBoard(ctx, f.Name(), slug, db.OriginConfig); err != nil {
					return stats, err
				}
			}
		}
	}
	if n, err := col.discover(ctx, opts.ForceDiscovery); err != nil {
		col.Log.Warn("slug discovery failed", "err", err)
	} else {
		stats.Discovered = n
	}

	type plan struct {
		runID  int64
		boards []db.Board
		feed   FeedFetcher
		board  BoardFetcher
	}
	plans := map[string]*plan{}
	// Feeds first: they take a few requests, while a board source paced
	// slowly (Workable) holds the shared fetch slots until its batch is done.
	var order []string
	for _, f := range col.feedFetchers() {
		if !selected(f.Name(), opts.Only) {
			continue
		}
		due, why, err := col.sourceDue(ctx, f.Name(), len(opts.Only) > 0)
		if err != nil {
			return stats, err
		}
		if !due {
			col.Log.Debug("source not due", "source", f.Name(), "why", why)
			continue
		}
		plans[f.Name()] = &plan{feed: f}
		order = append(order, f.Name())
	}
	for _, f := range col.boardFetchers() {
		if !selected(f.Name(), opts.Only) {
			continue
		}
		due, why, err := col.sourceDue(ctx, f.Name(), len(opts.Only) > 0)
		if err != nil {
			return stats, err
		}
		if !due {
			col.Log.Info("source not due", "source", f.Name(), "why", why)
			continue
		}
		boards, err := col.boardsToPoll(ctx, f.Name())
		if err != nil {
			return stats, err
		}
		if len(boards) == 0 {
			continue
		}
		plans[f.Name()] = &plan{boards: boards, board: f}
		order = append(order, f.Name())
	}
	for _, name := range order {
		id, err := col.Store.StartSourceRun(ctx, name)
		if err != nil {
			return stats, err
		}
		plans[name].runID = id
	}

	results := make(chan batch, 64)
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(max(col.Settings.Concurrency, 1))
	relevantTitle := col.titleRelevance()
	go func() {
		for _, name := range order {
			p := plans[name]
			if p.feed != nil {
				f := p.feed
				g.Go(func() error {
					postings, err := f.Fetch(gctx, col.Client)
					results <- batch{source: f.Name(), postings: postings, err: err}
					return nil
				})
				continue
			}
			for _, b := range p.boards {
				f, slug := p.board, b.Slug
				g.Go(func() error {
					postings, err := f.FetchBoard(gctx, col.Client, slug, relevantTitle)
					results <- batch{source: f.Name(), board: slug, postings: postings, err: err}
					return nil
				})
			}
		}
		g.Wait()
		close(results)
	}()

	// On an early return, let the fetchers finish instead of blocking.
	defer func() {
		go func() {
			for range results {
			}
		}()
	}()
	per := map[string]*SourceStats{}
	errs := map[string][]string{}
	var accepted []*job.Job
	var lookups []string
	for b := range results {
		st := per[b.source]
		if st == nil {
			st = &SourceStats{Source: b.source}
			per[b.source] = st
		}
		if b.board != "" {
			st.Boards++
		}
		paused, refused := errors.Is(b.err, ErrHostPaused), errors.Is(b.err, ErrRateLimited)
		if paused || refused {
			st.Paused = true
		}
		if b.err != nil && (refused || !paused) && !errors.Is(b.err, ErrEmptyBoard) && !errors.Is(b.err, ErrNotFound) {
			errs[b.source] = append(errs[b.source], b.err.Error())
		}
		relevant := false
		for i := range b.postings {
			st.Fetched++
			p := &b.postings[i]
			if b.board == "" {
				added, err := col.learnBoard(ctx, p)
				if err != nil {
					return stats, err
				}
				if added {
					stats.Discovered++
				}
			}
			j, isNew, err := col.store(ctx, p)
			if err != nil {
				return stats, err
			}
			if j != nil {
				relevant = true
				if slug := col.lookupSlug(p); slug != "" {
					lookups = append(lookups, slug)
				}
			}
			if isNew {
				st.New++
				if j.Status == job.StatusNew {
					st.Accepted++
					accepted = append(accepted, j)
				}
			}
		}
		if b.board != "" && (paused || refused) {
			st.Deferred++
		} else if b.board != "" {
			outcome := db.PollOK
			switch {
			case errors.Is(b.err, ErrNotFound):
				outcome = db.PollNotFound
			case b.err != nil:
				outcome = db.PollError
			}
			if err := col.Store.MarkBoardPolled(ctx, b.source, b.board, outcome, relevant); err != nil {
				return stats, err
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return stats, err
	}
	stats.Resolved = col.resolveApplyLinks(ctx, accepted)
	learned, err := col.learnBoardsByName(ctx, lookups)
	if err != nil {
		return stats, err
	}
	stats.Discovered += learned

	for _, name := range order {
		st := per[name]
		if st == nil {
			st = &SourceStats{Source: name}
		}
		var runErr error
		for _, e := range errs[name] {
			if RateLimitError(e) {
				if st.RateLimited == 0 {
					st.FirstRateLimit = e
				}
				st.RateLimited++
			}
		}
		if e := errs[name]; len(e) > 0 {
			runErr = fmt.Errorf("%d error(s), first: %s", len(e), e[0])
			// a feed failing is an error; a few boards failing is normal
			if plans[name].feed != nil || len(e) == st.Boards {
				st.Err = runErr
			}
		}
		if st.Paused {
			runErr = pausedRunError(st.Deferred, runErr)
		}
		if err := col.Store.FinishSourceRun(ctx, plans[name].runID, st.Fetched, st.New, runErr); err != nil {
			return stats, err
		}
		stats.Sources = append(stats.Sources, *st)
	}
	sort.Slice(stats.Sources, func(i, j int) bool { return stats.Sources[i].Source < stats.Sources[j].Source })
	return stats, nil
}

// pausedRunPrefix starts the error of a run whose host answered 429.
const pausedRunPrefix = "paused until the next run (429)"

// pausedRunError is the error recorded for the run of a source whose host was
// left alone until the next run.
func pausedRunError(deferred int, errs error) error {
	msg := fmt.Sprintf("%s, %d boards deferred", pausedRunPrefix, deferred)
	if errs != nil {
		msg += "; " + errs.Error()
	}
	return errors.New(msg)
}

// RateLimitError reports errors that mean "too many requests": the host is
// throttling or blocking this machine (429, or 403 on a public API).
func RateLimitError(msg string) bool {
	return strings.Contains(msg, "429") || strings.Contains(msg, "Too Many Requests") || strings.Contains(msg, "403 Forbidden")
}

// emailFor returns the application e-mail of a posting without an ATS form
// ("send your CV to jobs@..." beats any form, documentation §6).
func (col *Collector) emailFor(p *job.Posting) string {
	if p.ATS != "" || p.ApplyEmail != "" {
		return p.ApplyEmail
	}
	if ok, _ := job.HostStatus(p.ApplyURL); !ok {
		return applicationEmail(p)
	}
	return ""
}

// titleRelevance is the cheap title filter used by two-phase fetchers:
// must_have_any plus generic mobile titles.
func (col *Collector) titleRelevance() func(string) bool {
	terms := append([]string{"mobile", "apple"}, col.Rules.Rules.StackRules.MustHaveAny...)
	if t := col.Rules.Rules.StackRules.TitleMustHaveAny; len(t) > 0 {
		terms = t
	}
	return func(title string) bool {
		_, ok := textutil.ContainsAnyPhrase(textutil.Padded(title), terms)
		return ok && col.Rules.TitleCheck(title) == ""
	}
}

// learnBoard registers the employer's board behind a job board posting that
// links straight to a whitelisted ATS, so its next postings come from the ATS
// itself.
func (col *Collector) learnBoard(ctx context.Context, p *job.Posting) (bool, error) {
	slug := normalizeSlug(p.CompanySlug)
	if p.ATS == "" || slug == "" {
		return false, nil
	}
	return col.Store.AddBoard(ctx, p.ATS, slug, db.OriginDerived)
}

// staleReasonPrefix starts the reason of the jobs the matcher and the
// pre-flight skip for their stored age (application.max_age_hours): the
// rules engine does not decide those.
const staleReasonPrefix = "stale:"

// store inserts a new relevant posting (evaluating the rules) or touches an
// existing one, reopening it when the current profile_rules.yaml accepts a
// posting the rules had skipped. It returns nil for irrelevant postings,
// which are not kept.
func (col *Collector) store(ctx context.Context, p *job.Posting) (*job.Job, bool, error) {
	if p.ExternalID == "" || strings.TrimSpace(p.Title) == "" {
		return nil, false, nil
	}
	existing, err := col.Store.FindJob(ctx, p.Source, p.ExternalID)
	if err != nil {
		return nil, false, err
	}
	if existing != nil {
		if existing.Status == job.StatusSkippedRules && !strings.HasPrefix(existing.Reason, staleReasonPrefix) &&
			col.Rules.StackRelevant(p) {
			if d := col.Rules.Evaluate(ctx, p, existing.FirstSeenAt); d.Accept {
				existing.Language, existing.Region = d.Language, d.Region
				if existing.ApplyEmail == "" {
					existing.ApplyEmail = col.emailFor(p)
				}
				return existing, true, col.Store.Reopen(ctx, existing)
			}
		}
		return existing, false, col.Store.TouchJob(ctx, existing.ID)
	}
	if !col.Rules.StackRelevant(p) {
		return nil, false, nil
	}
	now := col.Store.Now()
	d := col.Rules.Evaluate(ctx, p, now)
	j := &job.Job{Posting: *p, FirstSeenAt: now, Language: d.Language, Region: d.Region,
		Status: job.StatusNew, CompanyKey: job.CompanyKey(p.Company)}
	if !d.Accept {
		j.Status, j.Reason = job.StatusSkippedRules, d.Reason
	} else {
		j.ApplyEmail = col.emailFor(p)
	}
	if j.CompanyKey == "" {
		j.CompanyKey = job.CompanyKey(p.CompanySlug)
	}
	return j, true, col.Store.InsertJob(ctx, j)
}

// sourceDue reports whether a source may run now: never within the 429
// cooldown, even when forced, and otherwise once its minimum interval since
// the last run has passed.
func (col *Collector) sourceDue(ctx context.Context, name string, forced bool) (bool, string, error) {
	now := col.Store.Now()
	if name == "remotive" {
		// Hard ceiling of 4 API calls per day: every run makes one call per query.
		s, _ := col.Settings.Board(name)
		n, err := col.Store.SourceRunsSince(ctx, name, now.Add(-24*time.Hour))
		if err != nil {
			return false, "", err
		}
		if calls := max(1, len(s.Queries)); (n+1)*calls > 4 {
			return false, "Remotive allows at most 4 calls per day", nil
		}
	}
	refused, ok, err := col.Store.LastSourceRunFailedWith(ctx, name, pausedRunPrefix)
	if err != nil {
		return false, "", err
	}
	if until := refused.Add(time.Duration(col.Settings.RateLimitCooldownMinutes) * time.Minute); ok && now.Before(until) {
		return false, "rate limited (429): left alone until " + until.Format(time.Kitchen), nil
	}
	if forced {
		return true, "", nil
	}
	last, ok, err := col.Store.LastSourceRun(ctx, name)
	if err != nil || !ok {
		return err == nil, "", err
	}
	next := last.Add(time.Duration(col.minInterval(name)) * time.Minute)
	if now.Before(next) {
		return false, "next run after " + next.Format(time.Kitchen), nil
	}
	return true, "", nil
}

func (col *Collector) minInterval(name string) int {
	if a, ok := col.Settings.ATS(name); ok {
		return a.MinIntervalMinutes
	}
	b, _ := col.Settings.Board(name)
	return b.MinIntervalMinutes
}

const discoveryKey = "discovery:last"

func (col *Collector) discover(ctx context.Context, force bool) (int, error) {
	d := col.Settings.Discovery
	if !d.On() && !force {
		return 0, nil
	}
	if !force {
		if v, ok, err := col.Store.GetKV(ctx, discoveryKey); err != nil {
			return 0, err
		} else if ok {
			if last, err := time.Parse(time.RFC3339, v); err == nil &&
				col.Store.Now().Sub(last) < time.Duration(d.IntervalDays)*24*time.Hour {
				return 0, nil
			}
		}
	}
	disc := col.Discovery
	if disc == nil {
		disc = &Discovery{MaxPages: d.MaxPagesPerPattern}
	}
	found, err := disc.Discover(ctx, col.Client)
	added, total := 0, 0
	for ats, slugs := range found {
		total += len(slugs)
		for _, s := range slugs {
			ok, aerr := col.Store.AddBoard(ctx, ats, s, db.OriginCommonCrawl)
			if aerr != nil {
				return added, aerr
			}
			if ok {
				added++
			}
		}
	}
	if err != nil && total == 0 {
		return 0, err // nothing learned: try again next cycle
	}
	// A partial run still waits for the next interval: retrying every hour
	// would stall each cycle on the same failing pattern.
	if err != nil {
		col.Log.Warn("slug discovery partly failed", "new_boards", added, "err", err)
	} else {
		col.Log.Info("slug discovery", "new_boards", added)
	}
	return added, col.Store.SetKV(ctx, discoveryKey, col.Store.Now().Format(time.RFC3339))
}

// resolveApplyLinks looks for the employer's ATS form behind the board links
// of newly accepted postings (see findATS); when found, the posting gets a
// direct apply URL and the company board is learned for future cycles.
func (col *Collector) resolveApplyLinks(ctx context.Context, jobs []*job.Job) int {
	var mu sync.Mutex
	resolved := 0
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(4)
	updates := map[int64]job.ATSRef{}
	for _, j := range jobs {
		if j.ATS != "" || j.ApplyEmail != "" {
			continue
		}
		if j.ApplyURL == "" {
			j.ApplyURL = j.URL
		}
		if j.ApplyURL == "" {
			continue
		}
		if ok, why := job.HostStatus(j.ApplyURL); ok || why != "domain outside the whitelist" {
			continue // already direct, or an account wall that never leads to a whitelisted form
		}
		if !resolvable(j) {
			continue
		}
		j := j
		g.Go(func() error {
			if ref, ok := col.findATS(gctx, j); ok {
				mu.Lock()
				updates[j.ID] = ref
				mu.Unlock()
			}
			return nil
		})
	}
	g.Wait()
	for id, ref := range updates {
		if _, err := col.Store.SQL().ExecContext(ctx, `UPDATE jobs SET ats = ?, company_slug = ?, apply_url = ? WHERE id = ?`,
			ref.ATS, ref.Slug, ref.FormURL(), id); err == nil {
			resolved++
		}
		col.Store.AddBoard(ctx, ref.ATS, ref.Slug, db.OriginDerived)
	}
	return resolved
}
