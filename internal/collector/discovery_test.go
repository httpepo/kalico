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
