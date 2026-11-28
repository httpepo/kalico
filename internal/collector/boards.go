package collector

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/httpepo/kalico/internal/geo"
	"github.com/httpepo/kalico/internal/job"
	"github.com/httpepo/kalico/internal/textutil"
)

// FeedFetcher fetches an aggregated remote job board.
type FeedFetcher interface {
	Name() string
	Fetch(ctx context.Context, c *Client) ([]job.Posting, error)
}

// withATS fills ATS fields when a board links straight to a whitelisted ATS.
func withATS(p job.Posting) job.Posting {
	if ref, ok := job.ParseATSURL(p.ApplyURL); ok {
		p.ATS, p.CompanySlug, p.ApplyURL = ref.ATS, ref.Slug, ref.FormURL()
	}
	return p
}

// --- Himalayas --------------------------------------------------------------

// Himalayas uses the search endpoint (sorted by recency) instead of paging
// the whole feed; the upstream data refreshes once a day.
type Himalayas struct {
	Base     string
	Queries  []string
	MaxPages int
}

func (h Himalayas) Name() string { return "himalayas" }

func (h Himalayas) Fetch(ctx context.Context, c *Client) ([]job.Posting, error) {
	base := strings.TrimSuffix(orDefault(h.Base, "https://himalayas.app"), "/")
	seen := map[string]bool{}
	var out []job.Posting
	for _, q := range h.Queries {
		for page := 1; page <= max(h.MaxPages, 1); page++ {
			var resp struct {
				Jobs []struct {
					Title                string `json:"title"`
					Excerpt              string `json:"excerpt"`
					CompanyName          string `json:"companyName"`
					CompanySlug          string `json:"companySlug"`
					EmploymentType       string `json:"employmentType"`
					MinSalary            *float64
					MaxSalary            *float64
					Currency             string           `json:"currency"`
					LocationRestrictions []himalayasPlace `json:"locationRestrictions"`
					Categories           []string         `json:"categories"`
					Description          string           `json:"description"`
					PubDate              int64            `json:"pubDate"`
					ApplicationLink      string           `json:"applicationLink"`
					GUID                 string           `json:"guid"`
				} `json:"jobs"`
			}
			u := fmt.Sprintf("%s/jobs/api/search?q=%s&sort=recent&page=%d", base, url.QueryEscape(q), page)
			if err := c.GetJSON(ctx, u, &resp); err != nil {
				if len(out) > 0 {
					return out, nil
				}
				return nil, err
			}
			oldest := time.Now()
			for _, j := range resp.Jobs {
				id := orDefault(j.GUID, j.ApplicationLink)
				if seen[id] {
					continue
				}
				seen[id] = true
				desc := textutil.HTMLToText(j.Description)
				req, info := splitRequirements(desc)
				p := job.Posting{
					Source: "himalayas", ExternalID: id, Company: j.CompanyName, Title: j.Title, Workplace: job.Remote,
					URL: j.ApplicationLink, ApplyURL: j.ApplicationLink, DescriptionHTML: j.Description,
					Description: desc, Requirements: req, CompanyInfo: info, PublishedAt: unixSeconds(j.PubDate),
					Tags: j.Categories,
				}
				if len(j.LocationRestrictions) == 0 {
					p.Location = "Anywhere" // empty restrictions = worldwide
				}
				for _, l := range j.LocationRestrictions {
					p.Locations = append(p.Locations, l.Name)
					if code := orDefault(l.Alpha2, geo.CountryCode(l.Name)); code != "" {
						p.Countries = append(p.Countries, code)
					}
				}
				if j.MaxSalary != nil && *j.MaxSalary > 0 {
					p.Salary = fmt.Sprintf("%s %.0f–%.0f", j.Currency, deref(j.MinSalary), *j.MaxSalary)
				}
				if p.PublishedAt.Before(oldest) {
					oldest = p.PublishedAt
				}
				out = append(out, p)
			}
			// Pages may hold fewer jobs than the limit before the end: stop
			// on an empty page or once the results are older than 48h.
			if len(resp.Jobs) == 0 || time.Since(oldest) > 48*time.Hour {
				break
			}
		}
	}
	return out, nil
}

// himalayasPlace is an item of locationRestrictions: live responses send
// country names ("Brazil"), the published OpenAPI spec objects.
type himalayasPlace struct{ Name, Alpha2 string }

func (p *himalayasPlace) UnmarshalJSON(b []byte) error {
	var name string
	if err := json.Unmarshal(b, &name); err == nil {
		p.Name = name
		return nil
	}
	var o struct {
		Alpha2 string `json:"alpha2"`
		Name   string `json:"name"`
	}
	if err := json.Unmarshal(b, &o); err == nil {
		p.Name, p.Alpha2 = o.Name, o.Alpha2
	}
	return nil // an unknown shape must not fail the whole page
}

func deref(f *float64) float64 {
	if f == nil {
		return 0
	}
	return *f
}

// --- RemoteOK ---------------------------------------------------------------

// RemoteOK returns ~100 latest jobs; element [0] is the legal notice.
type RemoteOK struct{ Base string }

func (r RemoteOK) Name() string { return "remoteok" }

func (r RemoteOK) Fetch(ctx context.Context, c *Client) ([]job.Posting, error) {
	var items []map[string]json.RawMessage
	if err := c.GetJSON(ctx, strings.TrimSuffix(orDefault(r.Base, "https://remoteok.com"), "/")+"/api", &items); err != nil {
		return nil, err
	}
	str := func(m map[string]json.RawMessage, k string) string {
		if v, ok := m[k]; ok {
			return decodeJSONLenient(v)
		}
		return ""
	}
	var out []job.Posting
	for i, it := range items {
		if i == 0 || str(it, "id") == "" || str(it, "position") == "" {
			continue // legal notice
		}
		epoch, _ := strconv.ParseInt(str(it, "epoch"), 10, 64)
		var tags []string
		json.Unmarshal(it["tags"], &tags)
		desc := textutil.HTMLToText(str(it, "description"))
		req, info := splitRequirements(desc)
		p := withATS(job.Posting{
			Source: "remoteok", ExternalID: str(it, "id"), Company: str(it, "company"), Title: str(it, "position"),
			Location: str(it, "location"), Workplace: job.Remote, URL: str(it, "url"), ApplyURL: str(it, "apply_url"),
			DescriptionHTML: str(it, "description"), Description: desc, Requirements: req, CompanyInfo: info,
			PublishedAt: unixSeconds(epoch), Tags: tags,
		})
		if p.PublishedAt.IsZero() {
			p.PublishedAt, _ = parseTime(str(it, "date"))
		}
		out = append(out, p)
	}
	return out, nil
}

// --- Jobicy -----------------------------------------------------------------

// Jobicy: one request per tag, at most 1 req/s (enforced by the client).
type Jobicy struct {
	Base    string
	Queries []string
}

func (j Jobicy) Name() string { return "jobicy" }

func (j Jobicy) Fetch(ctx context.Context, c *Client) ([]job.Posting, error) {
	base := strings.TrimSuffix(orDefault(j.Base, "https://jobicy.com"), "/")
	seen := map[string]bool{}
	var out []job.Posting
	for _, tag := range j.Queries {
		var resp struct {
			Jobs []struct {
				ID             json.RawMessage `json:"id"`
				URL            string          `json:"url"`
				JobTitle       string          `json:"jobTitle"`
				CompanyName    string          `json:"companyName"`
				JobIndustry    []string        `json:"jobIndustry"`
				JobGeo         string          `json:"jobGeo"`
				JobDescription string          `json:"jobDescription"`
				PubDate        string          `json:"pubDate"`
			} `json:"jobs"`
		}
		u := base + "/api/v2/remote-jobs?count=100&tag=" + url.QueryEscape(tag)
		if err := c.GetJSON(ctx, u, &resp); err != nil {
			return out, err
		}
		for _, x := range resp.Jobs {
			id := decodeJSONLenient(x.ID)
			if seen[id] {
				continue
			}
			seen[id] = true
			desc := textutil.HTMLToText(x.JobDescription)
			req, info := splitRequirements(desc)
			p := job.Posting{Source: "jobicy", ExternalID: id, Company: x.CompanyName, Title: x.JobTitle,
				Location: x.JobGeo, Workplace: job.Remote, URL: x.URL, ApplyURL: x.URL, DescriptionHTML: x.JobDescription,
				Description: desc, Requirements: req, CompanyInfo: info, Tags: x.JobIndustry}
			p.PublishedAt, p.DateOnly = parseTime(x.PubDate)
			out = append(out, p)
		}
	}
	return out, nil
}

// --- Arbeitnow --------------------------------------------------------------

// Arbeitnow (Europe/UK): only remote == true postings, newest pages first.
type Arbeitnow struct {
	Base     string
	MaxPages int
}

func (a Arbeitnow) Name() string { return "arbeitnow" }

func (a Arbeitnow) Fetch(ctx context.Context, c *Client) ([]job.Posting, error) {
	base := strings.TrimSuffix(orDefault(a.Base, "https://www.arbeitnow.com"), "/")
	var out []job.Posting
	for page := 1; page <= max(a.MaxPages, 1); page++ {
		var resp struct {
			Data []struct {
				Slug        string   `json:"slug"`
				CompanyName string   `json:"company_name"`
				Title       string   `json:"title"`
				Description string   `json:"description"`
				Remote      bool     `json:"remote"`
				URL         string   `json:"url"`
				Tags        []string `json:"tags"`
				Location    string   `json:"location"`
				CreatedAt   int64    `json:"created_at"`
			} `json:"data"`
		}
		if err := c.GetJSON(ctx, fmt.Sprintf("%s/api/job-board-api?page=%d", base, page), &resp); err != nil {
			if len(out) > 0 {
				return out, nil
			}
			return nil, err
		}
		oldest := time.Now()
		for _, d := range resp.Data {
			created := unixSeconds(d.CreatedAt)
			if created.Before(oldest) {
				oldest = created
			}
			if !d.Remote {
				continue
			}
			desc := textutil.HTMLToText(d.Description)
			req, info := splitRequirements(desc)
			out = append(out, job.Posting{Source: "arbeitnow", ExternalID: d.Slug, Company: d.CompanyName, Title: d.Title,
				Location: d.Location, Workplace: job.Remote, URL: d.URL, ApplyURL: d.URL, DescriptionHTML: d.Description,
				Description: desc, Requirements: req, CompanyInfo: info, PublishedAt: created, Tags: d.Tags})
		}
		if len(resp.Data) == 0 || time.Since(oldest) > 48*time.Hour {
			break
		}
	}
	return out, nil
}

// --- Working Nomads ---------------------------------------------------------

// WorkingNomads reads the open exposed_jobs feed.
type WorkingNomads struct{ Base string }

func (w WorkingNomads) Name() string { return "workingnomads" }

func (w WorkingNomads) Fetch(ctx context.Context, c *Client) ([]job.Posting, error) {
	var items []struct {
		URL         string          `json:"url"`
		Title       string          `json:"title"`
		Description string          `json:"description"`
		CompanyName string          `json:"company_name"`
		Category    string          `json:"category_name"`
		Tags        json.RawMessage `json:"tags"`
		Location    string          `json:"location"`
		PubDate     string          `json:"pub_date"`
	}
	if err := c.GetJSON(ctx, strings.TrimSuffix(orDefault(w.Base, "https://www.workingnomads.com"), "/")+"/api/exposed_jobs/", &items); err != nil {
		return nil, err
	}
	var out []job.Posting
	for _, it := range items {
		var tags []string
		if json.Unmarshal(it.Tags, &tags) != nil {
			for _, t := range strings.Split(decodeJSONLenient(it.Tags), ",") {
				if t = strings.TrimSpace(t); t != "" {
					tags = append(tags, t)
				}
			}
		}
		desc := textutil.HTMLToText(it.Description)
		req, info := splitRequirements(desc)
		p := job.Posting{Source: "workingnomads", ExternalID: it.URL, Company: it.CompanyName, Title: it.Title,
			Location: it.Location, Workplace: job.Remote, URL: it.URL, ApplyURL: it.URL, DescriptionHTML: it.Description,
			Description: desc, Requirements: req, CompanyInfo: info, Tags: append(tags, it.Category)}
		p.PublishedAt, p.DateOnly = parseTime(it.PubDate)
		out = append(out, p)
	}
	return out, nil
}

// --- We Work Remotely (RSS) -------------------------------------------------

// WeWorkRemotely reads category RSS feeds; titles are "Company: Role".
type WeWorkRemotely struct{ Feeds []string }

func (w WeWorkRemotely) Name() string { return "weworkremotely" }

func (w WeWorkRemotely) Fetch(ctx context.Context, c *Client) ([]job.Posting, error) {
	var out []job.Posting
	for _, f := range w.Feeds {
		body, err := c.Get(ctx, f, "application/rss+xml")
		if err != nil {
			return out, err
		}
		feed, err := parseRSS(body)
		if err != nil {
			return out, fmt.Errorf("weworkremotely: %w", err)
		}
		for _, it := range feed.Items {
			company, title, ok := strings.Cut(it.Get("title"), ": ")
			if !ok {
				company, title = "", it.Get("title")
			}
			desc := textutil.HTMLToText(it.Get("description"))
			req, info := splitRequirements(desc)
			p := job.Posting{Source: "weworkremotely", ExternalID: orDefault(it.Get("guid"), it.Get("link")),
				Company: strings.TrimSpace(company), Title: strings.TrimSpace(title),
				Location:  strings.Join(nonEmpty(it.Get("region"), it.Get("country"), it.Get("state")), ", "),
				Workplace: job.Remote, URL: it.Get("link"), ApplyURL: it.Get("link"),
				DescriptionHTML: it.Get("description"), Description: desc, Requirements: req, CompanyInfo: info,
				Tags: nonEmpty(it.Get("category"), it.Get("skills"))}
			p.PublishedAt, p.DateOnly = parseTime(it.Get("pubdate"))
			out = append(out, p)
		}
	}
	return out, nil
}

// --- Remotive ---------------------------------------------------------------

// Remotive: the caller enforces the ceiling of 4 calls per day.
type Remotive struct {
	Base    string
	Queries []string
}

func (r Remotive) Name() string { return "remotive" }

func (r Remotive) Fetch(ctx context.Context, c *Client) ([]job.Posting, error) {
	base := strings.TrimSuffix(orDefault(r.Base, "https://remotive.com"), "/")
	var out []job.Posting
	seen := map[int64]bool{}
	for _, q := range r.Queries {
		var resp struct {
			Jobs []struct {
				ID          int64    `json:"id"`
				URL         string   `json:"url"`
				Title       string   `json:"title"`
				CompanyName string   `json:"company_name"`
				Tags        []string `json:"tags"`
				PubDate     string   `json:"publication_date"`
				Location    string   `json:"candidate_required_location"`
				Salary      string   `json:"salary"`
				Description string   `json:"description"`
			} `json:"jobs"`
		}
		if err := c.GetJSON(ctx, base+"/api/remote-jobs?limit=100&search="+url.QueryEscape(q), &resp); err != nil {
			return out, err
		}
		for _, j := range resp.Jobs {
			if seen[j.ID] {
				continue
			}
			seen[j.ID] = true
			desc := textutil.HTMLToText(j.Description)
			req, info := splitRequirements(desc)
			p := job.Posting{Source: "remotive", ExternalID: strconv.FormatInt(j.ID, 10), Company: j.CompanyName,
				Title: j.Title, Location: j.Location, Workplace: job.Remote, URL: j.URL, ApplyURL: j.URL,
				DescriptionHTML: j.Description, Description: desc, Requirements: req, CompanyInfo: info,
				Salary: j.Salary, Tags: j.Tags}
			p.PublishedAt, p.DateOnly = parseTime(j.PubDate)
			out = append(out, p)
		}
	}
	return out, nil
}
