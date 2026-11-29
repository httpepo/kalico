package collector

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/httpepo/kalico/internal/job"
)

// Discovery finds company slugs in the free Common Crawl URL index
// (index.commoncrawl.org), filtering status:200 captures of the public ATS
// hosts. It returns ats -> slugs.
type Discovery struct {
	Base     string // index server, default https://index.commoncrawl.org
	MaxPages int    // index pages per URL pattern
}

var discoveryPatterns = []struct {
	ats     string
	pattern string
}{
	{job.ATSGreenhouse, "boards.greenhouse.io/*"},
	{job.ATSGreenhouse, "job-boards.greenhouse.io/*"},
	{job.ATSLever, "jobs.lever.co/*"},
	{job.ATSAshby, "jobs.ashbyhq.com/*"},
	{job.ATSWorkable, "apply.workable.com/*"},
	{job.ATSRecruitee, "*.recruitee.com"},
	{job.ATSPersonio, "*.jobs.personio.de"},
	{job.ATSPersonio, "*.jobs.personio.com"},
	{job.ATSTeamtailor, "*.teamtailor.com"},
}

var (
	slugRe        = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{1,62}$`)
	reservedSlugs = map[string]bool{"embed": true, "api": true, "j": true, "jobs": true, "v1": true, "static": true,
		"assets": true, "favicon.ico": true, "robots.txt": true, "sitemap.xml": true, "careers": true, "apply": true,
		"oauth": true, "login": true, "signin": true, "users": true, "board": true, "dashboard": true}
)

// SlugFromURL extracts the company slug of an ATS URL.
func SlugFromURL(ats, raw string) string {
	if ref, ok := job.ParseATSURL(raw); ok && ref.ATS == ats && ref.Slug != "" {
		return normalizeSlug(ref.Slug)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if isSubdomainATS(ats) {
		sub, slug, ok := job.SubdomainATS(u.Hostname())
		if !ok || sub != ats {
			return ""
		}
		return normalizeSlug(slug)
	}
	seg := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(seg) == 0 {
		return ""
	}
	if ats == job.ATSGreenhouse && seg[0] == "embed" {
		return normalizeSlug(u.Query().Get("for"))
	}
	return normalizeSlug(seg[0])
}

func isSubdomainATS(ats string) bool {
	return ats == job.ATSRecruitee || ats == job.ATSPersonio || ats == job.ATSTeamtailor
}

func normalizeSlug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if !slugRe.MatchString(s) || reservedSlugs[s] {
		return ""
	}
	return s
}

// Discover queries the latest crawl and returns new slug candidates.
func (d Discovery) Discover(ctx context.Context, c *Client) (map[string][]string, error) {
	base := strings.TrimSuffix(orDefault(d.Base, "https://index.commoncrawl.org"), "/")
	var crawls []struct {
		ID     string `json:"id"`
		CDXAPI string `json:"cdx-api"`
	}
	if err := c.GetJSON(ctx, base+"/collinfo.json", &crawls); err != nil {
		return nil, err
	}
	if len(crawls) == 0 {
		return nil, fmt.Errorf("common crawl: no crawls listed")
	}
	cdx := crawls[0].CDXAPI
	if d.Base != "" { // tests: keep the fake server
		cdx = base + "/" + crawls[0].ID + "-index"
	}
	found := map[string]map[string]bool{}
	var errs []error
	for _, p := range discoveryPatterns {
		q := url.Values{"url": {p.pattern}, "output": {"json"}, "fl": {"url"}, "filter": {"status:200"}}
		var info struct {
			Pages int `json:"pages"`
		}
		if err := c.GetJSON(ctx, cdx+"?"+q.Encode()+"&showNumPages=true", &info); err != nil {
			if !emptyPattern(err) {
				errs = append(errs, fmt.Errorf("common crawl %s: %w", p.pattern, err))
			}
			continue
		}
		pages := min(info.Pages, max(d.MaxPages, 1))
		for page := 0; page < pages; page++ {
			body, err := c.Get(ctx, fmt.Sprintf("%s?%s&page=%d", cdx, q.Encode(), page), "application/json")
			if emptyPattern(err) {
				// "No Captures found" (404) when the status:200 filter leaves
				// nothing, e.g. boards.greenhouse.io, which now redirects to
				// job-boards.greenhouse.io; the index may also refuse the
				// page outright (400).
				break
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("common crawl %s page %d: %w", p.pattern, page, err))
				continue
			}
			sc := bufio.NewScanner(bytes.NewReader(body))
			sc.Buffer(make([]byte, 64*1024), 1<<20)
			for sc.Scan() {
				var line struct {
					URL string `json:"url"`
				}
				if json.Unmarshal(sc.Bytes(), &line) != nil {
					continue
				}
				if slug := SlugFromURL(p.ats, line.URL); slug != "" {
					if found[p.ats] == nil {
						found[p.ats] = map[string]bool{}
					}
					found[p.ats][slug] = true
				}
			}
		}
	}
	return toLists(found), errors.Join(errs...)
}

// emptyPattern reports answers that mean "nothing to read for this pattern"
// rather than a failure worth retrying: 404 and other refusals (4xx).
func emptyPattern(err error) bool {
	var se *StatusError
	return errors.Is(err, ErrNotFound) || errors.As(err, &se) && se.Code < 500 && se.Code != http.StatusTooManyRequests
}

func toLists(m map[string]map[string]bool) map[string][]string {
	out := map[string][]string{}
	for ats, set := range m {
		for s := range set {
			out[ats] = append(out[ats], s)
		}
	}
	return out
}
