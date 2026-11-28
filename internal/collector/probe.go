package collector

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/httpepo/kalico/internal/db"
	"github.com/httpepo/kalico/internal/job"
)

// Job boards rarely link to the employer's ATS, and some forbid replacing
// their link. The company of a relevant posting is looked up by name on the
// public APIs of the whitelisted ATS instead: a board found there is polled
// like any other, with the employer's own dates and application form.

const (
	maxLookupsPerRun = 10
	lookupMissTTL    = 30 * 24 * time.Hour
	lookupRetryTTL   = 24 * time.Hour
	minLookupSlugLen = 3
	lookupKeyPrefix  = "board-lookup:"
)

// lookupSources are the job boards whose companies are looked up. Himalayas
// is left out: its terms ask to keep its applicationLink instead of the
// employer's ATS link.
var lookupSources = map[string]bool{"remoteok": true, "jobicy": true, "hackernews": true, "weworkremotely": true,
	"workingnomads": true, "remotive": true, "arbeitnow": true}

// atsProbe is the public endpoint listing the jobs of a board.
type atsProbe struct {
	ats   string
	host  string
	path  func(slug string) string
	count func(body []byte) (int, error)
}

var atsProbes = []atsProbe{
	{job.ATSGreenhouse, "https://boards-api.greenhouse.io",
		func(s string) string { return "/v1/boards/" + url.PathEscape(s) + "/jobs" }, countJobsField},
	{job.ATSLever, "https://api.lever.co",
		func(s string) string { return "/v0/postings/" + url.PathEscape(s) + "?mode=json" }, countList},
	{job.ATSAshby, "https://api.ashbyhq.com",
		func(s string) string { return "/posting-api/job-board/" + url.PathEscape(s) }, countJobsField},
	{job.ATSWorkable, "https://apply.workable.com",
		func(s string) string { return "/api/v1/widget/accounts/" + url.PathEscape(s) }, countJobsField},
}

func countJobsField(body []byte) (int, error) {
	var v struct {
		Jobs []json.RawMessage `json:"jobs"`
	}
	err := json.Unmarshal(body, &v)
	return len(v.Jobs), err
}

func countList(body []byte) (int, error) {
	var v []json.RawMessage
	err := json.Unmarshal(body, &v)
	return len(v), err
}

// Prober looks a board slug up on the public APIs of the whitelisted ATS.
type Prober struct {
	Base string // replaces the API hosts in tests
}

// Find returns the first ATS whose board under slug lists at least one job,
// with one request per ATS. It returns "" and no error when no ATS has such a
// board; an error means some ATS gave no clear answer (network, throttling,
// 5xx), so the lookup is worth trying again later.
func (p Prober) Find(ctx context.Context, c *Client, slug string) (string, error) {
	var errs []error
	for _, a := range atsProbes {
		body, err := c.Get(ctx, orDefault(p.Base, a.host)+a.path(slug), "application/json")
		if err != nil {
			if !noBoard(err) {
				errs = append(errs, err)
			}
			continue
		}
		if n, err := a.count(body); err == nil && n > 0 {
			return a.ats, nil
		}
	}
	return "", errors.Join(errs...)
}

// noBoard reports answers that mean "no such board": 404 and the other
// refusals of the request itself, except 403, which public APIs use to
// throttle.
func noBoard(err error) bool {
	var se *StatusError
	return errors.Is(err, ErrNotFound) || errors.As(err, &se) && se.Code != http.StatusForbidden
}

// lookupSlug returns the slug under which the company of a job board posting
// is looked up, or "" when it is not: postings from lookupSources without an
// ATS link whose title passes the title rules.
func (col *Collector) lookupSlug(p *job.Posting) string {
	if !lookupSources[p.Source] || p.ATS != "" || col.Rules.TitleCheck(p.Title) != "" {
		return ""
	}
	name, _, _ := strings.Cut(p.Company, "(")
	if slug := normalizeSlug(job.CompanyKey(name)); len(slug) >= minLookupSlugLen {
		return slug
	}
	return ""
}

// learnBoardsByName looks the company slugs up on the ATS APIs, at most
// maxLookupsPerRun per collection: a board that lists jobs is polled from
// then on; a company without one is not looked up again for lookupMissTTL,
// and one some ATS gave no clear answer about, for lookupRetryTTL. It returns
// how many boards were learned.
func (col *Collector) learnBoardsByName(ctx context.Context, slugs []string) (int, error) {
	prober := col.Prober
	if prober == nil {
		prober = &Prober{}
	}
	learned, looked := 0, 0
	seen := map[string]bool{}
	for _, slug := range slugs {
		if looked == maxLookupsPerRun || ctx.Err() != nil {
			break
		}
		if seen[slug] {
			continue
		}
		seen[slug] = true
		due, err := col.lookupDue(ctx, slug)
		if err != nil {
			return learned, err
		}
		if !due {
			continue
		}
		looked++
		ats, err := prober.Find(ctx, col.Client, slug)
		if ctx.Err() != nil {
			return learned, ctx.Err()
		}
		if ats != "" {
			added, err := col.Store.AddBoard(ctx, ats, slug, db.OriginDerived)
			if err != nil {
				return learned, err
			}
			if added {
				learned++
			}
			continue
		}
		wait := lookupMissTTL
		if err != nil {
			wait = lookupRetryTTL
			col.Log.Debug("board lookup inconclusive", "slug", slug, "err", err)
		}
		next := col.Store.Now().Add(wait).Format(time.RFC3339)
		if err := col.Store.SetKV(ctx, lookupKeyPrefix+slug, next); err != nil {
			return learned, err
		}
	}
	return learned, nil
}

// lookupDue reports whether a company slug still needs a lookup: no board is
// known under it and the time set by its last lookup has passed.
func (col *Collector) lookupDue(ctx context.Context, slug string) (bool, error) {
	known, err := col.Store.BoardSlugKnown(ctx, slug)
	if err != nil || known {
		return false, err
	}
	v, ok, err := col.Store.GetKV(ctx, lookupKeyPrefix+slug)
	if err != nil || !ok {
		return err == nil, err
	}
	next, err := time.Parse(time.RFC3339, v)
	return err != nil || !col.Store.Now().Before(next), nil
}
