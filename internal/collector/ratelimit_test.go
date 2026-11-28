package collector

import (
	"context"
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

func testCollector(t *testing.T, settings config.Sources, c *Client, boards ...BoardFetcher) (*Collector, *db.Store, *time.Time) {
	t.Helper()
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	r, err := config.LoadProfileRules(filepath.Join("..", "..", "config", "profile_rules.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 28, 15, 0, 0, 0, time.UTC)
	store.Now = func() time.Time { return now }
	off := false
	settings.Discovery.Enabled = &off
	col := &Collector{Store: store, Rules: &rules.Engine{Rules: r, Visa: store, Now: store.Now}, Settings: settings,
		Client: c, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Boards: boards, Feeds: []FeedFetcher{}}
	return col, store, &now
}

func statsOf(t *testing.T, stats Stats, source string) SourceStats {
	t.Helper()
	for _, s := range stats.Sources {
		if s.Source == source {
			return s
		}
	}
	t.Fatalf("no stats for %s: %+v", source, stats)
	return SourceStats{}
}

// A host that keeps refusing is left alone until the next run: the boards it
// did not answer keep their turn and the other ATS are polled as usual.
func TestRefusingATSPausedAndItsBoardsKeepTheirTurn(t *testing.T) {
	wk, hits := refusing(t, "")
	gh := serve(t, map[string]string{"/v1/boards/acme/jobs": `{"jobs":[{"id":1,"title":"Accountant"}]}`})
	settings := config.Sources{Concurrency: 1, MaxBoardsPerCycle: 10, ColdPollHours: 24,
		Greenhouse: config.ATSSource{Slugs: []string{"acme"}},
		Workable:   config.ATSSource{Slugs: []string{"w1", "w2", "w3", "w4", "w5"}, MaxBoardsPerCycle: 4}}
	col, store, _ := testCollector(t, settings, politeClient(2), Greenhouse{Base: gh.URL}, Workable{Base: wk.URL})
	ctx := context.Background()
	stats, err := col.Run(ctx, Options{})
	if err != nil {
		t.Fatal(err)
	}
	w := statsOf(t, stats, job.ATSWorkable)
	if !w.Paused || w.Deferred != 4 {
		t.Errorf("workable = %+v, want paused with its batch of 4 boards deferred", w)
	}
	if n := hits.Load(); n != 2 {
		t.Errorf("workable requests = %d, want 2 (paused at the second refusal)", n)
	}
	if g := statsOf(t, stats, job.ATSGreenhouse); g.Paused || g.Boards != 1 || g.Err != nil {
		t.Errorf("greenhouse = %+v, want polled as usual", g)
	}
	boards, _ := store.BoardsInRotation(ctx, job.ATSWorkable, 24*time.Hour, 10)
	for _, b := range boards {
		if !b.LastPolledAt.IsZero() {
			t.Errorf("%s marked polled at %s: an unread board must keep its turn", b.Slug, b.LastPolledAt)
		}
	}
	if polled, _ := store.BoardsToPoll(ctx, job.ATSGreenhouse, 24*time.Hour, 10); len(polled) != 1 || polled[0].LastPolledAt.IsZero() {
		t.Errorf("greenhouse boards = %+v, want acme marked polled", polled)
	}
}

// An ATS read in batches smaller than its hot boards takes the least
// recently polled boards first, so a cold board still gets its turn.
func TestBatchTakesTheLeastRecentlyPolledBoardsFirst(t *testing.T) {
	var mu sync.Mutex
	var asked []string
	wk := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, strings.TrimPrefix(r.URL.Path, "/api/v1/widget/accounts/"))
		mu.Unlock()
		io.WriteString(w, `{"name":"X","jobs":[]}`)
	}))
	t.Cleanup(wk.Close)
	settings := config.Sources{Concurrency: 1, MaxBoardsPerCycle: 10, ColdPollHours: 24,
		Workable: config.ATSSource{MaxBoardsPerCycle: 1}}
	col, store, now := testCollector(t, settings, politeClient(2), Workable{Base: wk.URL})
	ctx := context.Background()
	start := *now
	store.AddBoard(ctx, job.ATSWorkable, "cold", db.OriginCommonCrawl)
	store.AddBoard(ctx, job.ATSWorkable, "hot", db.OriginCommonCrawl)
	store.MarkBoardPolled(ctx, job.ATSWorkable, "cold", db.PollOK, false)
	*now = start.Add(20 * time.Hour)
	store.MarkBoardPolled(ctx, job.ATSWorkable, "hot", db.PollOK, true)
	*now = start.Add(25 * time.Hour)
	if _, err := col.Run(ctx, Options{}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(asked, ",") != "cold" {
		t.Errorf("asked %v, want the board polled 25h ago before the hot one polled 5h ago", asked)
	}
}

// Feeds are fetched before the board sources: a board source paced slowly
// (Workable, one request every 2 s) would otherwise hold the shared fetch
// slots while the feeds wait.
func TestFeedsGoBeforeTheBoards(t *testing.T) {
	var mu sync.Mutex
	var asked []string
	record := func(source, body string) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			asked = append(asked, source)
			mu.Unlock()
			io.WriteString(w, body)
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	wk := record("workable", `{"name":"X","jobs":[]}`)
	feed := record("remoteok", `[{"legal":"notice"}]`)
	settings := config.Sources{Concurrency: 1, MaxBoardsPerCycle: 10, ColdPollHours: 24,
		Workable: config.ATSSource{Slugs: []string{"w1", "w2"}}}
	col, _, _ := testCollector(t, settings, client(), Workable{Base: wk.URL})
	col.Feeds = []FeedFetcher{RemoteOK{Base: feed.URL}}
	if _, err := col.Run(context.Background(), Options{}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(asked, ","); got != "remoteok,workable,workable" {
		t.Errorf("fetch order = %s, want the feed first", got)
	}
}
