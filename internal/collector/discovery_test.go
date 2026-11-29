package collector

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/httpepo/kalico/internal/job"
)

// The Common Crawl index often times out on one page (504): the pages after
// it are still read, so slugs late in the alphabet are discovered too.
func TestDiscoveryReadsThePagesAfterAFailingOne(t *testing.T) {
	srv := serve(t, map[string]string{
		"/collinfo.json": `[{"id":"CC-MAIN-2026-47","cdx-api":"https://index.commoncrawl.org/CC-MAIN-2026-47-index"}]`,
	})
	mux := srv.Config.Handler
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/CC-MAIN-2026-47-index" {
			mux.ServeHTTP(w, r)
			return
		}
		q := r.URL.Query()
		switch {
		case q.Get("showNumPages") == "true":
			io.WriteString(w, `{"pages": 3, "pageSize": 1, "blocks": 3}`)
		case q.Get("url") != "job-boards.greenhouse.io/*":
			http.Error(w, "No Captures found", http.StatusNotFound)
		case q.Get("page") == "0":
			io.WriteString(w, "{\"url\": \"https://job-boards.greenhouse.io/acme/jobs/1\"}\n")
		case q.Get("page") == "1":
			w.Header().Set("Retry-After", "120")
			http.Error(w, "Gateway Time-out", http.StatusGatewayTimeout)
		case q.Get("page") == "2":
			io.WriteString(w, "{\"url\": \"https://job-boards.greenhouse.io/zeta/jobs/2\"}\n")
		}
	})
	found, err := Discovery{Base: srv.URL, MaxPages: 3}.Discover(context.Background(), client())
	if err == nil {
		t.Error("the failing page must be reported")
	}
	if gh := strings.Join(found[job.ATSGreenhouse], ","); !strings.Contains(gh, "acme") || !strings.Contains(gh, "zeta") {
		t.Errorf("discovered = %v", found)
	}
}

func TestSlugFromSubdomainATS(t *testing.T) {
	cases := []struct{ ats, url, want string }{
		{job.ATSRecruitee, "https://box8.recruitee.com/o/ios-developer", "box8"},
		{job.ATSRecruitee, "https://box8.recruitee.com/", "box8"},
		{job.ATSRecruitee, "https://www.recruitee.com/pricing", ""},
		{job.ATSPersonio, "https://sensorberg.jobs.personio.de/job/2538655?display=en", "sensorberg"},
		{job.ATSPersonio, "https://acme-gmbh.jobs.personio.com/", "acme-gmbh"},
		{job.ATSTeamtailor, "https://maersk.teamtailor.com/jobs/1764885-ios-developer", "maersk"},
		{job.ATSTeamtailor, "https://app.teamtailor.com/login", ""},
	}
	for _, c := range cases {
		if got := SlugFromURL(c.ats, c.url); got != c.want {
			t.Errorf("SlugFromURL(%s, %q) = %q, want %q", c.ats, c.url, got, c.want)
		}
	}
}

func TestDiscoveryFindsSubdomainATS(t *testing.T) {
	srv := serve(t, map[string]string{
		"/collinfo.json": `[{"id":"CC-MAIN-2026-47","cdx-api":"https://index.commoncrawl.org/CC-MAIN-2026-47-index"}]`,
	})
	mux := srv.Config.Handler
	captures := map[string]string{
		"*.recruitee.com":    "https://box8.recruitee.com/o/ios-developer",
		"*.jobs.personio.de": "https://sensorberg.jobs.personio.de/job/2538655",
		"*.teamtailor.com":   "https://maersk.teamtailor.com/jobs/1764885-ios-developer",
	}
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/CC-MAIN-2026-47-index" {
			mux.ServeHTTP(w, r)
			return
		}
		q := r.URL.Query()
		capture, ok := captures[q.Get("url")]
		switch {
		case !ok:
			http.Error(w, "No Captures found", http.StatusNotFound)
		case q.Get("showNumPages") == "true":
			io.WriteString(w, `{"pages": 1}`)
		default:
			io.WriteString(w, "{\"url\": \""+capture+"\"}\n")
		}
	})
	found, err := Discovery{Base: srv.URL, MaxPages: 1}.Discover(context.Background(), client())
	if err != nil {
		t.Fatal(err)
	}
	for ats, want := range map[string]string{job.ATSRecruitee: "box8", job.ATSPersonio: "sensorberg", job.ATSTeamtailor: "maersk"} {
		if got := strings.Join(found[ats], ","); got != want {
			t.Errorf("%s discovered %q, want %q", ats, got, want)
		}
	}
}
