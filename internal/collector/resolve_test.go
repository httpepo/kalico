package collector

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/httpepo/kalico/internal/job"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Himalayas answers every job page with a Cloudflare challenge (HTTP 403) and
// its terms ask to pass applicationLink through unchanged: neither its pages
// nor any link of its postings are requested.
func TestResolveApplyLinksSkipsHimalayas(t *testing.T) {
	c := client()
	c.HTTP = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		t.Errorf("unexpected request to %s", r.URL)
		return nil, errors.New("no network in this test")
	})}
	col := &Collector{Client: c}
	page := "https://himalayas.app/companies/bjak/jobs/ios-developer-ai-finance-agent-9611175083?utm_source=api"
	jobs := []*job.Job{
		{ID: 1, CompanyKey: "bjak", Posting: job.Posting{Source: "remoteok", URL: page, ApplyURL: page}},
		{ID: 2, CompanyKey: "bjak", Posting: job.Posting{Source: "himalayas", URL: "https://bjak.example/careers/ios"}},
		{ID: 3, CompanyKey: "bjak", Posting: job.Posting{Source: "jobicy", URL: "https://jobs.himalayas.app./bjak/ios"}},
	}
	if n := col.resolveApplyLinks(context.Background(), jobs); n != 0 {
		t.Errorf("resolved = %d", n)
	}
}
