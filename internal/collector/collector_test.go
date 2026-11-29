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
	"sync/atomic"
	"testing"
	"time"

	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/db"
	"github.com/httpepo/kalico/internal/job"
	"github.com/httpepo/kalico/internal/rules"
)

// serve answers fixed bodies keyed by path or "path?query"; unknown paths 404.
func serve(t *testing.T, routes map[string]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if body, ok := routes[r.URL.Path+"?"+r.URL.RawQuery]; ok {
			io.WriteString(w, body)
			return
		}
		if body, ok := routes[r.URL.Path]; ok {
			io.WriteString(w, body)
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func client() *Client {
	c := NewClient(5*time.Second, "test")
	c.HTTP = &http.Client{Timeout: 5 * time.Second}
	c.DefaultRate = 1000
	c.Refusals = RefusalPolicy{Backoff: time.Millisecond, MaxRefusals: maxRefusals, MaxPause: time.Second}
	return c
}

func all(string) bool { return true }

func TestGreenhouseTwoPhase(t *testing.T) {
	srv := serve(t, map[string]string{
		"/v1/boards/acme/jobs": `{"jobs":[{"id":1,"title":"Senior iOS Engineer"},{"id":2,"title":"Accountant"}]}`,
		"/v1/boards/acme/jobs/1": `{"id":1,"title":"Senior iOS Engineer","company_name":"Acme Inc","first_published":"2026-11-26T09:00:00-03:00",
			"absolute_url":"https://acme.com/careers?gh_jid=1","location":{"name":"Remote - Europe"},
			"content":"&lt;p&gt;Intro&lt;/p&gt;&lt;h3&gt;Requirements&lt;/h3&gt;&lt;ul&gt;&lt;li&gt;Swift&lt;/li&gt;&lt;/ul&gt;"}`,
	})
	relevant := func(title string) bool { return strings.Contains(title, "iOS") }
	got, err := Greenhouse{Base: srv.URL}.FetchBoard(context.Background(), client(), "acme", relevant)
	if err != nil || len(got) != 1 {
		t.Fatalf("FetchBoard = %d, %v", len(got), err)
	}
	p := got[0]
	if p.Company != "Acme Inc" || p.ExternalID != "acme:1" || p.Requirements != "- Swift" || p.DateOnly {
		t.Errorf("posting = %+v", p)
	}
	if !p.PublishedAt.Equal(time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)) {
		t.Errorf("published = %v", p.PublishedAt)
	}
	if p.ApplyURL != "https://boards.greenhouse.io/embed/job_app?for=acme&token=1" {
		t.Errorf("apply = %q", p.ApplyURL)
	}
	if _, err := (Greenhouse{Base: srv.URL}).FetchBoard(context.Background(), client(), "nope", all); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown board: %v", err)
	}
}

func TestLeverEUFallback(t *testing.T) {
	us := serve(t, map[string]string{})
	eu := serve(t, map[string]string{"/v0/postings/euco": `[{"id":"u1","text":"iOS Developer","country":"PT",
		"workplaceType":"remote","createdAt":1795700000000,"categories":{"location":"Lisbon","allLocations":["Lisbon","Porto"]},
		"descriptionPlain":"Hi","description":"<p>Hi</p>","lists":[{"text":"What you'll need","content":"<li>Swift</li>"}],
		"hostedUrl":"https://jobs.eu.lever.co/euco/u1","applyUrl":"https://jobs.eu.lever.co/euco/u1/apply"}]`})
	got, err := Lever{Base: us.URL, EUBase: eu.URL}.FetchBoard(context.Background(), client(), "euco", all)
	if err != nil || len(got) != 1 {
		t.Fatalf("lever = %d, %v", len(got), err)
	}
	p := got[0]
	if p.Requirements != "- Swift" || p.Workplace != job.Remote || p.Countries[0] != "PT" || p.PublishedAt.UnixMilli() != 1795700000000 {
		t.Errorf("posting = %+v", p)
	}
}

func TestAshbyAndWorkable(t *testing.T) {
	srv := serve(t, map[string]string{
		"/posting-api/job-board/ramp": `{"apiVersion":"1","jobs":[
			{"title":"iOS Engineer","location":"Remote","isListed":true,"isRemote":true,"workplaceType":"Remote",
			 "descriptionHtml":"<p>Swift</p>","publishedAt":"2026-11-26T10:00:00.000+00:00",
			 "address":{"postalAddress":{"addressCountry":"European Union"}},
			 "jobUrl":"https://jobs.ashbyhq.com/ramp/abc-123","applyUrl":"https://jobs.ashbyhq.com/ramp/abc-123/application"},
			{"title":"Hidden","isListed":false,"jobUrl":"https://jobs.ashbyhq.com/ramp/zzz"}]}`,
		"/posting-api/job-board/empty": `{"apiVersion":"1","jobs":[]}`,
		"/api/v1/widget/accounts/hf": `{"name":"Hugging Face","jobs":[{"title":"Swift Engineer","shortcode":"AB12",
			"telecommuting":true,"published_on":"2026-11-26","country":"France","city":"Paris","description":"<p>iOS</p>",
			"locations":[{"country":"France","countryCode":"FR","city":"Paris"}]}]}`,
	})
	ash, err := Ashby{Base: srv.URL}.FetchBoard(context.Background(), client(), "ramp", all)
	if err != nil || len(ash) != 1 || ash[0].ExternalID != "ramp:abc-123" || ash[0].Locations[0] != "European Union" {
		t.Fatalf("ashby = %+v, %v", ash, err)
	}
	if _, err := (Ashby{Base: srv.URL}).FetchBoard(context.Background(), client(), "empty", all); !errors.Is(err, ErrEmptyBoard) {
		t.Errorf("empty ashby = %v", err)
	}
	wk, err := Workable{Base: srv.URL}.FetchBoard(context.Background(), client(), "hf", all)
	if err != nil || len(wk) != 1 {
		t.Fatalf("workable = %v", err)
	}
	if w := wk[0]; !w.DateOnly || w.Workplace != job.Remote || w.Company != "Hugging Face" || w.Countries[0] != "FR" ||
		w.ApplyURL != "https://apply.workable.com/hf/j/AB12/apply" {
		t.Errorf("workable posting = %+v", w)
	}
}

func TestOtherATS(t *testing.T) {
	srv := serve(t, map[string]string{
		"/v1/companies/visa/postings": `{"totalFound":1,"content":[{"id":"9","name":"iOS Engineer","releasedDate":"2026-11-26T08:00:00.000Z",
			"company":{"name":"Visa"},"location":{"city":"Austin","region":"TX","country":"us","remote":true}}]}`,
		"/v1/companies/visa/postings/9": `{"postingUrl":"https://jobs.smartrecruiters.com/Visa/9","applyUrl":"https://jobs.smartrecruiters.com/Visa/9?apply",
			"jobAd":{"sections":{"jobDescription":{"text":"<p>Build iOS</p>"},"qualifications":{"text":"<ul><li>Swift</li></ul>"}}}}`,
		"/api/offers/": `{"offers":[{"id":5,"title":"iOS Dev","description":"<p>x</p>","requirements":"<ul><li>SwiftUI</li></ul>",
			"city":"Amsterdam","country_code":"NL","hybrid":true,"published_at":"2026-11-26 08:23:10 UTC","slug":"ios-dev","careers_apply_url":"https://x/c/new"}]}`,
		"/xml": `<?xml version="1.0" encoding="UTF-8"?><workzag-jobs><position><id>77</id><subcompany>Koro GmbH</subcompany>
			<office>Berlin</office><name>iOS Engineer</name><createdAt>2026-11-26T08:00:00+00:00</createdAt>
			<jobDescriptions><jobDescription><name>Your profile</name><value><![CDATA[<ul><li>Swift</li></ul>]]></value></jobDescription></jobDescriptions>
			</position></workzag-jobs>`,
		"/jobs.rss": `<?xml version="1.0"?><rss xmlns:tt="https://teamtailor.com/locations"><channel><title>Polestar - Jobs</title>
			<item><title>iOS Developer</title><description><![CDATA[<p>Swift</p>]]></description><link>https://p.teamtailor.com/jobs/1-ios</link>
			<guid>1</guid><pubDate>Thu, 26 Nov 2026 09:00:00 +0100</pubDate><remoteStatus>hybrid</remoteStatus>
			<tt:locations><tt:location><tt:city>Gothenburg</tt:city><tt:country>Sweden</tt:country></tt:location></tt:locations></item></channel></rss>`,
	})
	ctx := context.Background()
	sr, err := SmartRecruiters{Base: srv.URL}.FetchBoard(ctx, client(), "visa", all)
	if err != nil || len(sr) != 1 || sr[0].Requirements != "- Swift" || sr[0].Countries[0] != "US" || sr[0].Workplace != job.Remote {
		t.Errorf("smartrecruiters = %+v, %v", sr, err)
	}
	rc, err := Recruitee{Base: srv.URL}.FetchBoard(ctx, client(), "acme", all)
	if err != nil || len(rc) != 1 || rc[0].Workplace != job.Hybrid || rc[0].PublishedAt.IsZero() {
		t.Errorf("recruitee = %+v, %v", rc, err)
	}
	pe, err := Personio{Base: srv.URL}.FetchBoard(ctx, client(), "koro", all)
	if err != nil || len(pe) != 1 || pe[0].Company != "Koro GmbH" || pe[0].Requirements != "- Swift" {
		t.Errorf("personio = %+v, %v", pe, err)
	}
	tt, err := Teamtailor{Base: srv.URL}.FetchBoard(ctx, client(), "polestar", all)
	if err != nil || len(tt) != 1 || tt[0].Company != "Polestar" || tt[0].Locations[0] != "Gothenburg, Sweden" || tt[0].Workplace != job.Hybrid {
		t.Errorf("teamtailor = %+v, %v", tt, err)
	}
	for name, got := range map[string]job.Posting{"recruitee": rc[0], "personio": pe[0], "teamtailor": tt[0]} {
		want := map[string]string{
			"recruitee":  "https://acme.recruitee.com/o/ios-dev/c/new",
			"personio":   "https://koro.jobs.personio.de/job/77/apply?language=en&display=en",
			"teamtailor": "https://p.teamtailor.com/jobs/1/applications/new",
		}[name]
		if got.ATS != name || got.ApplyURL != want {
			t.Errorf("%s ATS = %q, ApplyURL = %q, want %q", name, got.ATS, got.ApplyURL, want)
		}
	}
}

func TestBoards(t *testing.T) {
	srv := serve(t, map[string]string{
		"/jobs/api/search?q=iOS&sort=recent&page=1": `{"jobs":[{"title":"iOS Engineer","companyName":"Acme","description":"<p>Swift</p>",
			"pubDate":1795700000,"applicationLink":"https://himalayas.app/companies/acme/jobs/ios","guid":"g1","locationRestrictions":[]},
			{"title":"Senior iOS Engineer","companyName":"Delta","description":"<p>Swift</p>","pubDate":1795700000,
			"applicationLink":"https://himalayas.app/companies/delta/jobs/ios","guid":"g2","locationRestrictions":["Portugal","Spain"],
			"timezoneRestrictions":[0,1]}]}`,
		"/api": `[{"legal":"notice"},{"id":"123","epoch":1795700000,"company":"Beta","position":"Swift Developer","location":"Worldwide",
			"description":"<p>iOS</p>","apply_url":"https://jobs.lever.co/beta/u-1","url":"https://remoteok.com/remote-jobs/123","tags":["swift"]}]`,
		"/api/v2/remote-jobs": `{"jobs":[{"id":42,"jobTitle":"iOS Dev","companyName":"Gamma","jobGeo":"Europe","jobDescription":"<p>x</p>","pubDate":"2026-11-26 10:00:00","url":"https://jobicy.com/x"}]}`,
		"/api/job-board-api": `{"data":[{"slug":"s1","company_name":"D","title":"iOS","remote":true,"location":"Berlin","created_at":1795700000,"url":"u"},
			{"slug":"s2","company_name":"E","title":"iOS","remote":false,"location":"Berlin","created_at":1795700000,"url":"u"}]}`,
		"/api/exposed_jobs/": `[{"url":"https://www.workingnomads.com/job/go/1/","title":"iOS Engineer","company_name":"F","category_name":"Development",
			"tags":"swift,ios","location":"Europe","pub_date":"2026-11-26T08:41:03-04:00","description":"<p>x</p>"}]`,
		"/api/remote-jobs": `{"jobs":[{"id":7,"url":"https://remotive.com/x","title":"iOS","company_name":"G","publication_date":"2026-11-26T10:23:26",
			"candidate_required_location":"Worldwide","description":"<p>Swift</p>"}]}`,
	})
	ctx := context.Background()
	h, err := Himalayas{Base: srv.URL, Queries: []string{"iOS"}, MaxPages: 1}.Fetch(ctx, client())
	if err != nil || len(h) != 2 || h[0].Location != "Anywhere" || strings.Join(h[1].Countries, ",") != "PT,ES" {
		t.Errorf("himalayas = %+v, %v", h, err)
	}
	r, err := RemoteOK{Base: srv.URL}.Fetch(ctx, client())
	if err != nil || len(r) != 1 || r[0].ATS != job.ATSLever || r[0].ApplyURL != "https://jobs.lever.co/beta/u-1/apply" {
		t.Errorf("remoteok = %+v, %v", r, err)
	}
	j, err := Jobicy{Base: srv.URL, Queries: []string{"ios"}}.Fetch(ctx, client())
	if err != nil || len(j) != 1 || j[0].ExternalID != "42" {
		t.Errorf("jobicy = %+v, %v", j, err)
	}
	a, err := Arbeitnow{Base: srv.URL, MaxPages: 1}.Fetch(ctx, client())
	if err != nil || len(a) != 1 || a[0].ExternalID != "s1" {
		t.Errorf("arbeitnow keeps only remote: %+v, %v", a, err)
	}
	w, err := WorkingNomads{Base: srv.URL}.Fetch(ctx, client())
	if err != nil || len(w) != 1 || len(w[0].Tags) != 3 {
		t.Errorf("workingnomads = %+v, %v", w, err)
	}
	rm, err := Remotive{Base: srv.URL, Queries: []string{"ios"}}.Fetch(ctx, client())
	if err != nil || len(rm) != 1 || rm[0].Location != "Worldwide" {
		t.Errorf("remotive = %+v, %v", rm, err)
	}
}

func TestWWRAndHackerNews(t *testing.T) {
	rss := `<?xml version="1.0"?><rss><channel><title>WWR</title><item><title>Acme: Senior iOS Engineer</title>
		<region>Anywhere in the World</region><description>&lt;p&gt;Swift&lt;/p&gt;</description>
		<pubDate>Thu, 26 Nov 2026 09:00:00 +0000</pubDate><link>https://weworkremotely.com/remote-jobs/acme-ios</link></item></channel></rss>`
	srv := serve(t, map[string]string{
		"/feed.rss": rss,
		"/api/v1/search_by_date": `{"hits":[{"objectID":"100","title":"Ask HN: Who is hiring? (November 2026)","created_at_i":1795000000},
			{"objectID":"99","title":"Ask HN: Who wants to be hired? (November 2026)","created_at_i":1795000001}]}`,
		"/api/v1/items/100": `{"children":[{"id":555,"created_at_i":1795700000,"text":"Zeta | Senior iOS Engineer | Lisbon, Portugal | REMOTE (EU) | €90k<p>We build with Swift and SwiftUI. Email jobs [at] zeta [dot] io or apply at <a href=\"https://jobs.ashbyhq.com/zeta/abc\">our board</a></p>"}]}`,
	})
	ctx := context.Background()
	w, err := WeWorkRemotely{Feeds: []string{srv.URL + "/feed.rss"}}.Fetch(ctx, client())
	if err != nil || len(w) != 1 || w[0].Company != "Acme" || w[0].Title != "Senior iOS Engineer" || w[0].Location != "Anywhere in the World" {
		t.Errorf("wwr = %+v, %v", w, err)
	}
	hn, err := HackerNews{Base: srv.URL}.Fetch(ctx, client())
	if err != nil || len(hn) != 1 {
		t.Fatalf("hn = %+v, %v", hn, err)
	}
	p := hn[0]
	if p.Company != "Zeta" || p.Title != "Senior iOS Engineer" || p.Workplace != job.Remote || p.ApplyEmail != "jobs@zeta.io" ||
		p.ATS != job.ATSAshby || p.Location != "Lisbon, Portugal" {
		t.Errorf("hn posting = %+v", p)
	}
}

func TestDiscovery(t *testing.T) {
	srv := serve(t, map[string]string{
		"/collinfo.json": `[{"id":"CC-MAIN-2026-47","cdx-api":"https://index.commoncrawl.org/CC-MAIN-2026-47-index"}]`,
	})
	mux := srv.Config.Handler
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/CC-MAIN-2026-47-index" {
			mux.ServeHTTP(w, r)
			return
		}
		if r.URL.Query().Get("showNumPages") == "true" {
			io.WriteString(w, `{"pages": 1, "pageSize": 5, "blocks": 1}`)
			return
		}
		switch r.URL.Query().Get("url") {
		case "boards.greenhouse.io/*":
			io.WriteString(w, "{\"url\": \"https://boards.greenhouse.io/acme/jobs/1\"}\n{\"url\": \"https://boards.greenhouse.io/embed/job_app?for=beta&token=2\"}\n{\"url\": \"https://boards.greenhouse.io/robots.txt\"}\n")
		case "jobs.lever.co/*":
			io.WriteString(w, "{\"url\": \"https://jobs.lever.co/gamma/uuid\"}\n")
		}
	})
	found, err := Discovery{Base: srv.URL, MaxPages: 1}.Discover(context.Background(), client())
	if err != nil {
		t.Fatal(err)
	}
	gh := strings.Join(found[job.ATSGreenhouse], ",")
	if !strings.Contains(gh, "acme") || !strings.Contains(gh, "beta") || strings.Contains(gh, "robots") || found[job.ATSLever][0] != "gamma" {
		t.Errorf("discovered = %v", found)
	}
}

// A pattern without status:200 captures answers 404 ("No Captures found"):
// it yields nothing and the other patterns are still queried.
func TestDiscoveryContinuesAfterEmptyPattern(t *testing.T) {
	srv := serve(t, map[string]string{
		"/collinfo.json": `[{"id":"CC-MAIN-2026-47","cdx-api":"https://index.commoncrawl.org/CC-MAIN-2026-47-index"}]`,
	})
	mux := srv.Config.Handler
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/CC-MAIN-2026-47-index" {
			mux.ServeHTTP(w, r)
			return
		}
		pattern, count := r.URL.Query().Get("url"), r.URL.Query().Get("showNumPages") == "true"
		switch {
		case pattern == "boards.greenhouse.io/*" && !count:
			http.Error(w, "No Captures found for: boards.greenhouse.io/*", http.StatusNotFound)
		case pattern == "apply.workable.com/*" && !count:
			http.Error(w, "Bad Request", http.StatusBadRequest)
		case count:
			io.WriteString(w, `{"pages": 1, "pageSize": 5, "blocks": 1}`)
		case pattern == "jobs.lever.co/*":
			io.WriteString(w, "{\"url\": \"https://jobs.lever.co/gamma/uuid\"}\n")
		}
	})
	found, err := Discovery{Base: srv.URL, MaxPages: 1}.Discover(context.Background(), client())
	if err != nil {
		t.Fatalf("an empty pattern must not fail discovery: %v", err)
	}
	if len(found[job.ATSLever]) != 1 || found[job.ATSLever][0] != "gamma" {
		t.Errorf("discovered = %v", found)
	}
}

// A posting skipped only for its age is looked at again when the freshness
// window widens (same_day_only -> max_age_hours).
func TestStoreReopensWhenFreshnessWidens(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	r, err := config.LoadProfileRules(filepath.Join("..", "..", "config", "profile_rules.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(24 * time.Hour).Add(15 * time.Hour)
	store.Now = func() time.Time { return now }
	col := &Collector{Store: store, Rules: &rules.Engine{Rules: r, Visa: store, Now: store.Now},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	p := job.Posting{Source: "remoteok", ExternalID: "raya-1", Company: "Raya", Title: "Senior iOS Engineer",
		Location: "Remote - Europe", Workplace: job.Remote, Description: "We build our iOS app in Swift and SwiftUI.",
		ApplyURL: "https://jobs.ashbyhq.com/raya/123", PublishedAt: now.Add(-25 * time.Hour)}
	j, isNew, err := col.store(ctx, &p)
	if err != nil || !isNew || j.Status != job.StatusSkippedRules {
		t.Fatalf("same day only: %+v %v %v", j, isNew, err)
	}
	if _, isNew, _ := col.store(ctx, &p); isNew {
		t.Fatal("unchanged rules must not reopen the posting")
	}
	r.Freshness.SameDayOnly, r.Freshness.MaxAgeHours = false, 48
	j, isNew, err = col.store(ctx, &p)
	if err != nil || !isNew || j.Status != job.StatusNew {
		t.Fatalf("48h window: %+v %v %v", j, isNew, err)
	}
	if got, _ := store.GetJob(ctx, j.ID); got.Status != job.StatusNew || got.Reason != "" {
		t.Errorf("stored = %s %q", got.Status, got.Reason)
	}
}

// A pattern failing for real (5xx) while others answer still counts as a
// run: discovery waits for the next interval instead of stalling every cycle.
func TestPartialDiscoveryWaitsForTheInterval(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	srv := serve(t, map[string]string{
		"/collinfo.json": `[{"id":"CC-MAIN-2026-47","cdx-api":"https://index.commoncrawl.org/CC-MAIN-2026-47-index"}]`,
	})
	mux := srv.Config.Handler
	var lever int
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/CC-MAIN-2026-47-index" {
			mux.ServeHTTP(w, r)
			return
		}
		pattern, count := r.URL.Query().Get("url"), r.URL.Query().Get("showNumPages") == "true"
		switch {
		case pattern == "jobs.ashbyhq.com/*":
			http.Error(w, "Gateway Time-out", http.StatusGatewayTimeout)
		case count:
			io.WriteString(w, `{"pages": 1}`)
		case pattern == "jobs.lever.co/*":
			lever++
			io.WriteString(w, "{\"url\": \"https://jobs.lever.co/gamma/uuid\"}\n")
		}
	})
	col := &Collector{Store: store, Client: client(), Discovery: &Discovery{Base: srv.URL, MaxPages: 1},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	col.Settings.Discovery.IntervalDays = 7
	if n, err := col.discover(ctx, false); n != 1 || err != nil {
		t.Fatalf("partial discovery = %d, %v; want 1 board and no error", n, err)
	}
	if n, err := col.discover(ctx, false); n != 0 || err != nil || lever != 1 {
		t.Errorf("second cycle must skip discovery: n=%d err=%v lever queries=%d", n, err, lever)
	}
}

func TestRateLimitError(t *testing.T) {
	for msg, want := range map[string]bool{
		"GET https://api.ashbyhq.com/x: 429 Too Many Requests":  true,
		"GET https://boards-api.greenhouse.io/x: 403 Forbidden": true,
		"GET https://api.lever.co/x: 500 Internal Server Error": false,
		"not found": false,
	} {
		if RateLimitError(msg) != want {
			t.Errorf("RateLimitError(%q) = %v", msg, !want)
		}
	}
}

func TestCollectorRun(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	r, err := config.LoadProfileRules(filepath.Join("..", "..", "config", "profile_rules.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	// Midday in São Paulo: "same day" must not depend on when the test runs
	// (between 00:00 and 01:00 there, a post from an hour ago is yesterday's).
	now := time.Now().UTC().Truncate(24 * time.Hour).Add(15 * time.Hour)
	store.Now = func() time.Time { return now }
	engine := &rules.Engine{Rules: r, Visa: store, Now: store.Now}
	published := now.Add(-time.Hour).UTC().Format(time.RFC3339)
	srv := serve(t, map[string]string{
		"/v1/boards/acme/jobs": `{"jobs":[{"id":1,"title":"iOS Engineer"},{"id":2,"title":"iOS Engineer Berlin"}]}`,
		"/v1/boards/acme/jobs/1": `{"id":1,"title":"iOS Engineer","company_name":"Acme","first_published":"` + published +
			`","location":{"name":"Remote - Europe"},"content":"&lt;p&gt;Swift&lt;/p&gt;"}`,
		"/v1/boards/acme/jobs/2": `{"id":2,"title":"iOS Engineer Berlin","company_name":"Acme","first_published":"` + published +
			`","location":{"name":"Berlin, Germany"},"content":"&lt;p&gt;Swift, on-site&lt;/p&gt;"}`,
		"/v1/boards/ghost/jobs": `{"jobs":[]}`,
	})
	settings := config.Sources{Concurrency: 4, MaxBoardsPerCycle: 10, ColdPollHours: 24,
		Greenhouse: config.ATSSource{Slugs: []string{"acme", "ghost"}}}
	col := &Collector{Store: store, Rules: engine, Settings: settings, Client: client(),
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Boards: []BoardFetcher{Greenhouse{Base: srv.URL}},
		Feeds: []FeedFetcher{}, Discovery: &Discovery{Base: srv.URL}}
	off := false
	col.Settings.Discovery.Enabled = &off
	stats, err := col.Run(ctx, Options{})
	if err != nil {
		t.Fatal(err)
	}
	fetched, newJobs, accepted := stats.Totals()
	if fetched != 2 || newJobs != 2 || accepted != 1 {
		t.Errorf("totals = %d/%d/%d, stats=%+v", fetched, newJobs, accepted, stats)
	}
	counts, _ := store.CountByStatus(ctx)
	if counts[job.StatusNew] != 1 || counts[job.StatusSkippedRules] != 1 {
		t.Errorf("counts = %v", counts)
	}
	// second cycle: nothing new, postings are only touched
	stats, _ = col.Run(ctx, Options{})
	if _, n, _ := stats.Totals(); n != 0 {
		t.Errorf("second run inserted %d", n)
	}
}

func TestOne429LeavesTheSourceAloneOnTheNextRuns(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now()
	store.Now = func() time.Time { return now }
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	off := false
	settings := config.Sources{Concurrency: 1, MaxBoardsPerCycle: 10, ColdPollHours: 24, RateLimitCooldownMinutes: 240,
		Greenhouse: config.ATSSource{Slugs: []string{"acme"}, MinIntervalMinutes: 5}, Discovery: config.Discovery{Enabled: &off}}
	r, err := config.LoadProfileRules(filepath.Join("..", "..", "config", "profile_rules.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	col := &Collector{Store: store, Rules: &rules.Engine{Rules: r, Visa: store, Now: store.Now}, Settings: settings,
		Client: client(), Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Boards: []BoardFetcher{Greenhouse{Base: srv.URL}},
		Feeds: []FeedFetcher{}, Discovery: &Discovery{Base: srv.URL}}
	if _, err := col.Run(ctx, Options{}); err != nil {
		t.Fatal(err)
	}
	first := requests.Load()
	if first == 0 {
		t.Fatal("the first run made no request")
	}
	now = now.Add(10 * time.Minute)
	if _, err := col.Run(ctx, Options{}); err != nil {
		t.Fatal(err)
	}
	if got := requests.Load(); got != first {
		t.Errorf("the run after a 429 sent %d more request(s)", got-first)
	}
}

func TestFindATS(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/jobs/anchor":
			io.WriteString(w, `<html><a href="/jobs">All jobs</a><a href="https://jobs.lever.co/acme/abc-123/apply">Apply now</a></html>`)
		case "/jobs/redirect":
			io.WriteString(w, `<html><a href="/companies/acme">Acme</a> <a class="btn" href="/l/42">Apply for this position</a></html>`)
		case "/l/42":
			http.Redirect(w, r, "https://jobs.ashbyhq.com/acme/0f5c-uuid", http.StatusFound)
		case "/jobs/script":
			io.WriteString(w, `<script type="application/ld+json">{"url":"https:\/\/boards.greenhouse.io\/acme\/jobs\/777"}</script>`)
		case "/jobs/multi":
			io.WriteString(w, `<a href="https://jobs.lever.co/other/x-1">Other</a><a href="https://jobs.lever.co/acme-inc/y-2">Apply</a>`)
		case "/jobs/ambiguous":
			io.WriteString(w, `<a href="https://jobs.lever.co/one/x-1">A</a><a href="https://jobs.lever.co/two/y-2">B</a>`)
		case "/go/9":
			http.Redirect(w, r, "/landing/9", http.StatusFound)
		case "/landing/9":
			io.WriteString(w, `<a href="https://apply.workable.com/acme/j/ABC123/">Apply</a>`)
		default:
			io.WriteString(w, `<html>nothing here</html>`)
		}
	}))
	defer srv.Close()
	col := &Collector{Client: client()}
	ctx := context.Background()
	for path, want := range map[string]job.ATSRef{
		"/jobs/anchor":    {ATS: job.ATSLever, Slug: "acme", JobID: "abc-123"},
		"/jobs/redirect":  {ATS: job.ATSAshby, Slug: "acme", JobID: "0f5c-uuid"},
		"/jobs/script":    {ATS: job.ATSGreenhouse, Slug: "acme", JobID: "777"},
		"/jobs/multi":     {ATS: job.ATSLever, Slug: "acme-inc", JobID: "y-2"},
		"/go/9":           {ATS: job.ATSWorkable, Slug: "acme", JobID: "ABC123"},
		"/jobs/ambiguous": {},
		"/jobs/none":      {},
	} {
		j := &job.Job{CompanyKey: "acme", Posting: job.Posting{ApplyURL: srv.URL + path}}
		got, ok := col.findATS(ctx, j)
		if ok != (want != job.ATSRef{}) || got != want {
			t.Errorf("findATS(%s) = %+v, %v; want %+v", path, got, ok, want)
		}
	}
}

func TestApplicationEmailFromPosting(t *testing.T) {
	p := &job.Posting{Description: "We build apps.\n\nInterested? Send your CV to jobs@acme.io"}
	if got := applicationEmail(p); got != "jobs@acme.io" {
		t.Errorf("text e-mail = %q", got)
	}
	p = &job.Posting{Description: "Apply here", DescriptionHTML: `<a href="mailto:Ana.Silva@acme.io?subject=iOS">Apply here</a> <a href="mailto:privacy@acme.io">privacy</a>`}
	if got := applicationEmail(p); got != "ana.silva@acme.io" {
		t.Errorf("mailto e-mail = %q", got)
	}
	p = &job.Posting{Description: "Questions about your data: privacy@acme.io"}
	if got := applicationEmail(p); got != "" {
		t.Errorf("privacy address taken: %q", got)
	}
}

func TestRemotiveDailyCallCeiling(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	t0 := time.Now().Add(-14 * time.Hour)
	store.Now = func() time.Time { return t0 }
	for i := 0; i < 2; i++ {
		id, _ := store.StartSourceRun(ctx, "remotive")
		store.FinishSourceRun(ctx, id, 1, 0, nil)
	}
	store.Now = func() time.Time { return t0.Add(7 * time.Hour) }
	col := &Collector{Store: store}
	col.Settings.Remotive = config.BoardSource{MinIntervalMinutes: 360, Queries: []string{"ios"}}
	if due, why, _ := col.sourceDue(ctx, "remotive", false); !due {
		t.Errorf("3rd single-query call of the day refused: %s", why)
	}
	col.Settings.Remotive.Queries = []string{"ios", "swift"}
	if due, _, _ := col.sourceDue(ctx, "remotive", true); due {
		t.Error("2 runs x 2 queries already made: a 3rd run would exceed 4 calls/day")
	}
}

func boardSourceStore(t *testing.T, t0 time.Time, runErr error) *db.Store {
	t.Helper()
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	store.Now = func() time.Time { return t0 }
	id, _ := store.StartSourceRun(ctx, "workable")
	store.FinishSourceRun(ctx, id, 40, 0, runErr)
	return store
}

func TestBoardSourceWaitsItsIntervalAcrossRestarts(t *testing.T) {
	ctx := context.Background()
	t0 := time.Now()
	store := boardSourceStore(t, t0, nil)
	col := &Collector{Store: store}
	col.Settings.Workable = config.ATSSource{MinIntervalMinutes: 25}
	col.Settings.RateLimitCooldownMinutes = 240
	store.Now = func() time.Time { return t0.Add(10 * time.Minute) }
	if due, _, _ := col.sourceDue(ctx, "workable", false); due {
		t.Error("a restart 10 minutes after the last run polled Workable again")
	}
	store.Now = func() time.Time { return t0.Add(26 * time.Minute) }
	if due, why, _ := col.sourceDue(ctx, "workable", false); !due {
		t.Errorf("the next cycle skipped Workable: %s", why)
	}
}

func TestRateLimitCooldownHoldsEvenWhenForced(t *testing.T) {
	ctx := context.Background()
	t0 := time.Now()
	store := boardSourceStore(t, t0, pausedRunError(2, nil))
	col := &Collector{Store: store}
	col.Settings.Workable = config.ATSSource{MinIntervalMinutes: 25}
	col.Settings.RateLimitCooldownMinutes = 240
	store.Now = func() time.Time { return t0.Add(2 * time.Hour) }
	if due, _, _ := col.sourceDue(ctx, "workable", true); due {
		t.Error("Workable polled again 2 hours after a 429")
	}
	store.Now = func() time.Time { return t0.Add(241 * time.Minute) }
	if due, why, _ := col.sourceDue(ctx, "workable", false); !due {
		t.Errorf("the cooldown never ends: %s", why)
	}
}

func TestRefusedBoardsWithoutPauseHaveNoCooldown(t *testing.T) {
	ctx := context.Background()
	t0 := time.Now()
	store := boardSourceStore(t, t0, errors.New("1 error(s), first: GET https://1daysooner.recruitee.com/api/offers: 403 Forbidden"))
	col := &Collector{Store: store}
	col.Settings.Workable = config.ATSSource{MinIntervalMinutes: 25}
	col.Settings.RateLimitCooldownMinutes = 240
	store.Now = func() time.Time { return t0.Add(30 * time.Minute) }
	if due, why, _ := col.sourceDue(ctx, "workable", false); !due {
		t.Errorf("a disabled board's 403 paused the whole source: %s", why)
	}
}
