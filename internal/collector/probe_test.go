package collector

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/db"
	"github.com/httpepo/kalico/internal/job"
	"github.com/httpepo/kalico/internal/rules"
)

// atsAPI fakes the public job APIs of the four whitelisted ATS. boards maps
// "ats:slug" to the body of an existing board, statuses maps "ats:slug" to an
// error status (a 5xx with a long Retry-After, so the client does not retry;
// a 429 without one, retried after the test client's short back-off),
// anything else is a 404. Requests are recorded as "ats:slug".
type atsAPI struct {
	srv      *httptest.Server
	mu       sync.Mutex
	requests []string
}

func newATSAPI(t *testing.T, boards map[string]string, statuses map[string]int) *atsAPI {
	t.Helper()
	api := &atsAPI{}
	api.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := apiKey(r.URL.Path)
		api.mu.Lock()
		api.requests = append(api.requests, key)
		api.mu.Unlock()
		if code, ok := statuses[key]; ok {
			if code >= http.StatusInternalServerError {
				w.Header().Set("Retry-After", "120")
			}
			http.Error(w, http.StatusText(code), code)
			return
		}
		if body, ok := boards[key]; ok {
			io.WriteString(w, body)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(api.srv.Close)
	return api
}

func apiKey(path string) string {
	for ats, prefix := range map[string]string{job.ATSGreenhouse: "/v1/boards/", job.ATSLever: "/v0/postings/",
		job.ATSAshby: "/posting-api/job-board/", job.ATSWorkable: "/api/v1/widget/accounts/"} {
		if slug, ok := strings.CutPrefix(path, prefix); ok {
			return ats + ":" + strings.TrimSuffix(slug, "/jobs")
		}
	}
	return path
}

func (a *atsAPI) taken() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := a.requests
	a.requests = nil
	return out
}

// onlyTo is a client that fails the test on any request outside srv.
func onlyTo(t *testing.T, srv *httptest.Server) *Client {
	c := client()
	host := strings.TrimPrefix(srv.URL, "http://")
	c.HTTP = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != host {
			t.Errorf("unexpected request to %s", r.URL)
			return nil, errors.New("no network in this test")
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
	return c
}

func tempStore(t *testing.T) (*db.Store, *time.Time) {
	t.Helper()
	store, err := db.Open(context.Background(), filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	now := time.Now().UTC().Truncate(24 * time.Hour).Add(15 * time.Hour)
	store.Now = func() time.Time { return now }
	return store, &now
}

func TestProberStopsAtTheFirstBoardWithJobs(t *testing.T) {
	ctx := context.Background()
	api := newATSAPI(t, map[string]string{
		"lever:raya":   `[{"id":"1","text":"Senior iOS Engineer"}]`,
		"ashby:raya":   `{"jobs":[{"id":"2","title":"iOS Engineer"}]}`,
		"ashby:fin":    `{"jobs":[]}`,
		"workable:fin": `{"name":"Fin","description":null,"jobs":[]}`,
	}, nil)
	p, c := Prober{Base: api.srv.URL}, onlyTo(t, api.srv)
	if ats, err := p.Find(ctx, c, "raya"); err != nil || ats != job.ATSLever {
		t.Errorf("Find(raya) = %q, %v; want lever", ats, err)
	}
	if got := strings.Join(api.taken(), ","); got != "greenhouse:raya,lever:raya" {
		t.Errorf("requests = %s", got)
	}
	if ats, err := p.Find(ctx, c, "fin"); err != nil || ats != "" {
		t.Errorf("Find(fin) = %q, %v; a board without jobs is not a hit", ats, err)
	}
}

// A refusal of the request itself (400, 401, 404) means "no board"; network
// errors, throttling (403, 429) and 5xx leave the answer open.
func TestProberTellsMissesFromUnclearAnswers(t *testing.T) {
	api := newATSAPI(t, nil, map[string]int{
		"greenhouse:bad": http.StatusBadRequest, "lever:bad": http.StatusUnauthorized,
		"workable:blocked": http.StatusForbidden, "greenhouse:busy": http.StatusTooManyRequests,
		"ashby:down": http.StatusInternalServerError,
	})
	p, c := Prober{Base: api.srv.URL}, onlyTo(t, api.srv)
	for slug, unclear := range map[string]bool{"none": false, "bad": false, "blocked": true, "busy": true, "down": true} {
		ats, err := p.Find(context.Background(), c, slug)
		if ats != "" || (err != nil) != unclear {
			t.Errorf("Find(%s) = %q, %v; want no board, unclear=%v", slug, ats, err, unclear)
		}
	}
}

func TestLookupSlug(t *testing.T) {
	col := &Collector{Rules: &rules.Engine{Rules: &config.ProfileRules{StackRules: config.StackRules{
		TitleMustHaveAny: []string{"iOS", "Mobile"}, TitleRejectAny: []string{"Android"}, TitleKeepAny: []string{"iOS"}}}}}
	for _, tc := range []struct {
		p    job.Posting
		want string
	}{
		{job.Posting{Source: "remoteok", Company: "Raya", Title: "Senior iOS Engineer"}, "raya"},
		{job.Posting{Source: "hackernews", Company: "MixRank (YC S11)", Title: "Mobile Engineer"}, "mixrank"},
		{job.Posting{Source: "jobicy", Company: "Fin", Title: "Mobile Engineer"}, "fin"},
		{job.Posting{Source: "jobicy", Company: "AI", Title: "iOS Engineer"}, ""},
		{job.Posting{Source: "remoteok", Company: "Raya", Title: "Android Engineer"}, ""},
		{job.Posting{Source: "remoteok", Company: "Raya", Title: "iOS Engineer", ATS: job.ATSLever}, ""},
		{job.Posting{Source: "himalayas", Company: "Bjak", Title: "iOS Developer"}, ""},
		{job.Posting{Source: "greenhouse", Company: "Coinbase", Title: "iOS Engineer"}, ""},
	} {
		if got := col.lookupSlug(&tc.p); got != tc.want {
			t.Errorf("lookupSlug(%s %q %q) = %q, want %q", tc.p.Source, tc.p.Company, tc.p.Title, got, tc.want)
		}
	}
}

func TestLearnBoardsByName(t *testing.T) {
	ctx := context.Background()
	store, now := tempStore(t)
	api := newATSAPI(t, map[string]string{"lever:raya": `[{"id":"1","text":"Senior iOS Engineer"}]`},
		map[string]int{"greenhouse:flaky": http.StatusServiceUnavailable})
	col := &Collector{Store: store, Client: onlyTo(t, api.srv), Prober: &Prober{Base: api.srv.URL},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if _, err := store.AddBoard(ctx, job.ATSAshby, "known", db.OriginConfig); err != nil {
		t.Fatal(err)
	}

	learned, err := col.learnBoardsByName(ctx, []string{"known", "raya", "bonapolia", "flaky", "raya"})
	if err != nil || learned != 1 {
		t.Fatalf("learned = %d, %v", learned, err)
	}
	if got := strings.Join(api.taken(), ","); got != "greenhouse:raya,lever:raya,greenhouse:bonapolia,lever:bonapolia,"+
		"ashby:bonapolia,workable:bonapolia,greenhouse:flaky,lever:flaky,ashby:flaky,workable:flaky" {
		t.Errorf("first run requests = %s", got)
	}
	boards, _ := store.BoardsToPoll(ctx, job.ATSLever, 24*time.Hour, 10)
	if len(boards) != 1 || boards[0].Slug != "raya" || boards[0].Origin != db.OriginDerived {
		t.Errorf("lever boards = %+v", boards)
	}

	all := []string{"known", "raya", "bonapolia", "flaky"}
	if _, err := col.learnBoardsByName(ctx, all); err != nil {
		t.Fatal(err)
	}
	if got := api.taken(); len(got) != 0 {
		t.Errorf("second run: %v; nothing is due yet", got)
	}

	*now = now.Add(25 * time.Hour)
	if _, err := col.learnBoardsByName(ctx, all); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(api.taken(), ","); got != "greenhouse:flaky,lever:flaky,ashby:flaky,workable:flaky" {
		t.Errorf("after a day only the inconclusive lookup is tried again, got %s", got)
	}

	*now = now.Add(30 * 24 * time.Hour)
	if _, err := col.learnBoardsByName(ctx, []string{"bonapolia"}); err != nil {
		t.Fatal(err)
	}
	if got := len(api.taken()); got != 4 {
		t.Errorf("after 30 days a company without board is looked up again: %d requests", got)
	}
}

// A lookup cut short by a cancelled run (the daemon restarting) is not
// remembered as inconclusive: the next run tries it again.
func TestLearnBoardsByNameForgetsCancelledLookups(t *testing.T) {
	store, _ := tempStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cancel()
		http.NotFound(w, r)
	}))
	defer srv.Close()
	col := &Collector{Store: store, Client: onlyTo(t, srv), Prober: &Prober{Base: srv.URL},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if _, err := col.learnBoardsByName(ctx, []string{"raya"}); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
	if _, ok, _ := store.GetKV(context.Background(), lookupKeyPrefix+"raya"); ok {
		t.Error("a cancelled lookup must not be remembered")
	}
}

func TestLearnBoardsByNameCapsTheLookupsPerRun(t *testing.T) {
	store, _ := tempStore(t)
	api := newATSAPI(t, nil, nil)
	col := &Collector{Store: store, Client: onlyTo(t, api.srv), Prober: &Prober{Base: api.srv.URL},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	slugs := strings.Fields("alpha bravo charlie delta echo foxtrot golf hotel india juliett kilo lima")
	if _, err := col.learnBoardsByName(context.Background(), slugs); err != nil {
		t.Fatal(err)
	}
	if got := len(api.taken()); got != maxLookupsPerRun*len(atsProbes) {
		t.Errorf("requests = %d, want %d", got, maxLookupsPerRun*len(atsProbes))
	}
}

type stubFeed struct {
	name     string
	postings []job.Posting
}

func (f stubFeed) Name() string { return f.name }

func (f stubFeed) Fetch(context.Context, *Client) ([]job.Posting, error) { return f.postings, nil }

// Job board postings teach the engine the employers' boards: a posting that
// links to an ATS registers that board even when it is not relevant, and the
// company of a relevant posting without ATS link is looked up on the ATS
// APIs, except for Himalayas, whose terms ask to keep its applicationLink.
func TestRunLearnsBoardsFromJobBoards(t *testing.T) {
	ctx := context.Background()
	store, now := tempStore(t)
	r, err := config.LoadProfileRules(filepath.Join("..", "..", "config", "profile_rules.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	api := newATSAPI(t, map[string]string{"lever:raya": `[{"id":"1","text":"Senior iOS Engineer"}]`}, nil)
	ios := "Native iOS app in Swift and SwiftUI."
	col := &Collector{Store: store, Rules: &rules.Engine{Rules: r, Visa: store, Now: store.Now}, Client: onlyTo(t, api.srv),
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Boards: []BoardFetcher{}, Prober: &Prober{Base: api.srv.URL},
		Feeds: []FeedFetcher{
			stubFeed{name: "hackernews", postings: []job.Posting{
				{Source: "hackernews", ExternalID: "1", Company: "Acme", Title: "Backend Engineer", Description: "Go and Postgres.",
					ATS: job.ATSAshby, CompanySlug: "acme", ApplyURL: "https://jobs.ashbyhq.com/acme/1/application"},
				{Source: "hackernews", ExternalID: "2", Company: "Widgets", Title: "Engineer", Description: "C++.",
					ATS: job.ATSGreenhouse, CompanySlug: "embed"},
			}},
			stubFeed{name: "remoteok", postings: []job.Posting{{Source: "remoteok", ExternalID: "3", Company: "Raya",
				Title: "Senior iOS Engineer, Foundations", Location: "Remote - Europe", Workplace: job.Remote, Description: ios,
				PublishedAt: now.Add(-time.Hour)}}},
			stubFeed{name: "himalayas", postings: []job.Posting{{Source: "himalayas", ExternalID: "4", Company: "Bjak",
				Title: "iOS Developer", Location: "Remote - Europe", Workplace: job.Remote, Description: ios,
				URL: "https://himalayas.app/companies/bjak/jobs/ios-developer", PublishedAt: now.Add(-time.Hour)}}},
		}}
	off := false
	col.Settings.Discovery.Enabled = &off

	stats, err := col.Run(ctx, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(api.taken(), ","); got != "greenhouse:raya,lever:raya" {
		t.Errorf("requests = %s (never one for the Himalayas company)", got)
	}
	for ats, want := range map[string]string{job.ATSAshby: "acme", job.ATSLever: "raya", job.ATSGreenhouse: ""} {
		var got []string
		boards, _ := store.BoardsToPoll(ctx, ats, 24*time.Hour, 10)
		for _, b := range boards {
			if b.Origin == db.OriginDerived {
				got = append(got, b.Slug)
			}
		}
		if strings.Join(got, ",") != want {
			t.Errorf("%s derived boards = %v, want %q", ats, got, want)
		}
	}
	if stats.Discovered != 2 {
		t.Errorf("boards discovered = %d, want 2", stats.Discovered)
	}
}
