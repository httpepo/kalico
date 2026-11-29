package collector

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/httpepo/kalico/internal/job"
	"github.com/httpepo/kalico/internal/textutil"
)

// BoardFetcher fetches the postings of one company board on an ATS.
// titleRelevant lets two-phase fetchers download details only for relevant
// titles.
type BoardFetcher interface {
	Name() string
	FetchBoard(ctx context.Context, c *Client, slug string, titleRelevant func(string) bool) ([]job.Posting, error)
}

func titleCase(slug string) string {
	parts := strings.FieldsFunc(slug, func(r rune) bool { return r == '-' || r == '_' || r == '.' })
	for i, p := range parts {
		if p != "" {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return strings.Join(parts, " ")
}

// splitRequirements separates the requirements section from a description.
func splitRequirements(text string) (requirements, companyInfo string) {
	s := textutil.SplitSections(text)
	return textutil.Collect(s, textutil.SectionRequirements), textutil.Collect(s, textutil.SectionCompany)
}

// --- Greenhouse -------------------------------------------------------------

// Greenhouse reads boards-api.greenhouse.io. The list is fetched without
// content; descriptions are fetched per relevant job (or with ?content=true
// for the whole board when many are relevant), saving bandwidth on large
// boards. first_published is used for freshness, never updated_at.
type Greenhouse struct{ Base string }

func (g Greenhouse) Name() string { return job.ATSGreenhouse }

type ghJob struct {
	ID             int64  `json:"id"`
	Title          string `json:"title"`
	FirstPublished string `json:"first_published"`
	CompanyName    string `json:"company_name"`
	AbsoluteURL    string `json:"absolute_url"`
	Content        string `json:"content"`
	Location       struct {
		Name string `json:"name"`
	} `json:"location"`
	Offices []struct {
		Name     string `json:"name"`
		Location string `json:"location"`
	} `json:"offices"`
}

func (g Greenhouse) base() string {
	return strings.TrimSuffix(orDefault(g.Base, "https://boards-api.greenhouse.io"), "/")
}

func (g Greenhouse) FetchBoard(ctx context.Context, c *Client, slug string, relevant func(string) bool) ([]job.Posting, error) {
	var list struct {
		Jobs []ghJob `json:"jobs"`
	}
	boardURL := g.base() + "/v1/boards/" + url.PathEscape(slug) + "/jobs"
	if err := c.GetJSON(ctx, boardURL, &list); err != nil {
		return nil, err
	}
	var wanted []ghJob
	for _, j := range list.Jobs {
		if relevant(j.Title) {
			wanted = append(wanted, j)
		}
	}
	if len(wanted) == 0 {
		return nil, nil
	}
	var detailed []ghJob
	if len(wanted) > 8 {
		var full struct {
			Jobs []ghJob `json:"jobs"`
		}
		if err := c.GetJSON(ctx, boardURL+"?content=true", &full); err != nil {
			return nil, err
		}
		for _, j := range full.Jobs {
			if relevant(j.Title) {
				detailed = append(detailed, j)
			}
		}
	} else {
		for _, w := range wanted {
			var d ghJob
			if err := c.GetJSON(ctx, fmt.Sprintf("%s/%d", boardURL, w.ID), &d); err != nil {
				if errors.Is(err, ErrNotFound) {
					continue
				}
				return nil, err
			}
			detailed = append(detailed, d)
		}
	}
	company := ""
	for _, d := range detailed {
		if d.CompanyName != "" {
			company = d.CompanyName
			break
		}
	}
	if company == "" {
		var board struct {
			Name string `json:"name"`
		}
		if c.GetJSON(ctx, g.base()+"/v1/boards/"+url.PathEscape(slug), &board) == nil {
			company = board.Name
		}
	}
	if company == "" {
		company = titleCase(slug)
	}
	out := make([]job.Posting, 0, len(detailed))
	for _, d := range detailed {
		desc := textutil.UnescapedHTMLToText(d.Content)
		req, info := splitRequirements(desc)
		p := job.Posting{
			Source: job.ATSGreenhouse, ExternalID: slug + ":" + strconv.FormatInt(d.ID, 10),
			ATS: job.ATSGreenhouse, CompanySlug: slug, Company: company, Title: d.Title,
			Location: d.Location.Name, URL: d.AbsoluteURL,
			ApplyURL:        job.ATSRef{ATS: job.ATSGreenhouse, Slug: slug, JobID: strconv.FormatInt(d.ID, 10)}.FormURL(),
			DescriptionHTML: d.Content, Description: desc, Requirements: req, CompanyInfo: info,
		}
		for _, o := range d.Offices {
			p.Locations = append(p.Locations, orDefault(o.Location, o.Name))
		}
		p.PublishedAt, p.DateOnly = parseTime(d.FirstPublished)
		out = append(out, p)
	}
	return out, nil
}

func orDefault(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}

// --- Lever ------------------------------------------------------------------

// Lever reads api.lever.co (falling back to api.eu.lever.co for EU
// accounts). createdAt (ms) gives the exact age.
type Lever struct{ Base, EUBase string }

func (l Lever) Name() string { return job.ATSLever }

type leverPosting struct {
	ID         string `json:"id"`
	Text       string `json:"text"`
	Categories struct {
		Commitment   string   `json:"commitment"`
		Location     string   `json:"location"`
		Team         string   `json:"team"`
		AllLocations []string `json:"allLocations"`
	} `json:"categories"`
	Country          string `json:"country"`
	WorkplaceType    string `json:"workplaceType"`
	CreatedAt        int64  `json:"createdAt"`
	Description      string `json:"description"`
	DescriptionPlain string `json:"descriptionPlain"`
	Lists            []struct {
		Text    string `json:"text"`
		Content string `json:"content"`
	} `json:"lists"`
	Additional      string `json:"additional"`
	AdditionalPlain string `json:"additionalPlain"`
	HostedURL       string `json:"hostedUrl"`
	ApplyURL        string `json:"applyUrl"`
	SalaryRange     *struct {
		Min      float64 `json:"min"`
		Max      float64 `json:"max"`
		Currency string  `json:"currency"`
		Interval string  `json:"interval"`
	} `json:"salaryRange"`
}

var leverEU sync.Map // slug -> true when the account lives on the EU instance

func (l Lever) FetchBoard(ctx context.Context, c *Client, slug string, _ func(string) bool) ([]job.Posting, error) {
	us := strings.TrimSuffix(orDefault(l.Base, "https://api.lever.co"), "/")
	eu := strings.TrimSuffix(orDefault(l.EUBase, "https://api.eu.lever.co"), "/")
	path := "/v0/postings/" + url.PathEscape(slug) + "?mode=json"
	var postings []leverPosting
	_, isEU := leverEU.Load(slug)
	first, second := us, eu
	if isEU {
		first, second = eu, us
	}
	err := c.GetJSON(ctx, first+path, &postings)
	if errors.Is(err, ErrNotFound) {
		if err = c.GetJSON(ctx, second+path, &postings); err == nil && second == eu {
			leverEU.Store(slug, true)
		}
	}
	if err != nil {
		return nil, err
	}
	company := titleCase(slug)
	out := make([]job.Posting, 0, len(postings))
	for _, lp := range postings {
		var b strings.Builder
		b.WriteString(lp.Description)
		var reqs []string
		for _, list := range lp.Lists {
			b.WriteString("<h3>" + list.Text + "</h3><ul>" + list.Content + "</ul>")
			if textutil.ClassifyHeading(list.Text) == textutil.SectionRequirements {
				reqs = append(reqs, textutil.HTMLToText(list.Content))
			}
		}
		b.WriteString(lp.Additional)
		html := b.String()
		desc := textutil.HTMLToText(html)
		req, info := splitRequirements(desc)
		if len(reqs) > 0 {
			req = strings.Join(reqs, "\n")
		}
		p := job.Posting{
			Source: job.ATSLever, ExternalID: slug + ":" + lp.ID, ATS: job.ATSLever, CompanySlug: slug,
			Company: company, Title: lp.Text, Location: lp.Categories.Location, Locations: lp.Categories.AllLocations,
			Workplace: job.ParseWorkplace(lp.WorkplaceType), URL: lp.HostedURL,
			ApplyURL:        orDefault(lp.ApplyURL, lp.HostedURL+"/apply"),
			DescriptionHTML: html, Description: desc, Requirements: req, CompanyInfo: info,
			PublishedAt: unixSeconds(lp.CreatedAt),
		}
		if lp.Country != "" {
			p.Countries = []string{lp.Country}
		}
		if lp.SalaryRange != nil && lp.SalaryRange.Max > 0 {
			p.Salary = fmt.Sprintf("%s %.0f–%.0f %s", lp.SalaryRange.Currency, lp.SalaryRange.Min, lp.SalaryRange.Max, lp.SalaryRange.Interval)
		}
		out = append(out, p)
	}
	return out, nil
}

// --- Ashby ------------------------------------------------------------------

// Ashby reads the public posting API. An empty response is a temporary
// failure, never "all jobs closed".
type Ashby struct{ Base string }

func (a Ashby) Name() string { return job.ATSAshby }

type ashbyAddress struct {
	PostalAddress struct {
		AddressLocality string `json:"addressLocality"`
		AddressRegion   string `json:"addressRegion"`
		AddressCountry  string `json:"addressCountry"`
	} `json:"postalAddress"`
}

func (a ashbyAddress) String() string {
	p := a.PostalAddress
	var parts []string
	for _, s := range []string{p.AddressLocality, p.AddressRegion, p.AddressCountry} {
		if s != "" {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, ", ")
}

func (a Ashby) FetchBoard(ctx context.Context, c *Client, slug string, _ func(string) bool) ([]job.Posting, error) {
	var resp struct {
		Jobs []struct {
			ID                 string `json:"id"`
			Title              string `json:"title"`
			Location           string `json:"location"`
			SecondaryLocations []struct {
				Location string       `json:"location"`
				Address  ashbyAddress `json:"address"`
			} `json:"secondaryLocations"`
			IsListed         bool         `json:"isListed"`
			IsRemote         bool         `json:"isRemote"`
			WorkplaceType    string       `json:"workplaceType"`
			DescriptionHTML  string       `json:"descriptionHtml"`
			DescriptionPlain string       `json:"descriptionPlain"`
			PublishedAt      string       `json:"publishedAt"`
			Address          ashbyAddress `json:"address"`
			JobURL           string       `json:"jobUrl"`
			ApplyURL         string       `json:"applyUrl"`
			Compensation     *struct {
				Summary string `json:"compensationTierSummary"`
				Scraped string `json:"scrapeableCompensationSalarySummary"`
			} `json:"compensation"`
		} `json:"jobs"`
	}
	u := strings.TrimSuffix(orDefault(a.Base, "https://api.ashbyhq.com"), "/") + "/posting-api/job-board/" + url.PathEscape(slug) + "?includeCompensation=true"
	if err := c.GetJSON(ctx, u, &resp); err != nil {
		return nil, err
	}
	if len(resp.Jobs) == 0 {
		return nil, ErrEmptyBoard
	}
	company := titleCase(slug)
	var out []job.Posting
	for _, j := range resp.Jobs {
		if !j.IsListed {
			continue
		}
		id := j.ID
		if ref, ok := job.ParseATSURL(j.JobURL); ok {
			id = ref.JobID
		}
		if id == "" {
			continue
		}
		desc := textutil.HTMLToText(j.DescriptionHTML)
		if desc == "" {
			desc = textutil.CleanLines(j.DescriptionPlain)
		}
		req, info := splitRequirements(desc)
		p := job.Posting{
			Source: job.ATSAshby, ExternalID: slug + ":" + id, ATS: job.ATSAshby, CompanySlug: slug, Company: company,
			Title: j.Title, Location: j.Location, Workplace: job.ParseWorkplace(j.WorkplaceType), URL: j.JobURL,
			ApplyURL:        orDefault(j.ApplyURL, job.ATSRef{ATS: job.ATSAshby, Slug: slug, JobID: id}.FormURL()),
			DescriptionHTML: j.DescriptionHTML, Description: desc, Requirements: req, CompanyInfo: info,
		}
		if addr := j.Address.String(); addr != "" {
			p.Locations = append(p.Locations, addr)
		}
		for _, s := range j.SecondaryLocations {
			p.Locations = append(p.Locations, orDefault(s.Address.String(), s.Location))
		}
		if p.Workplace == job.WorkplaceUnknown && j.IsRemote {
			p.Workplace = job.Remote
		}
		if j.Compensation != nil {
			p.Salary = orDefault(j.Compensation.Scraped, j.Compensation.Summary)
		}
		p.PublishedAt, p.DateOnly = parseTime(j.PublishedAt)
		out = append(out, p)
	}
	return out, nil
}

// --- Workable ---------------------------------------------------------------

// Workable reads the public widget API. telecommuting marks remote jobs and
// published_on has day precision (first-seen supplies the time).
type Workable struct{ Base string }

func (w Workable) Name() string { return job.ATSWorkable }

func (w Workable) FetchBoard(ctx context.Context, c *Client, slug string, _ func(string) bool) ([]job.Posting, error) {
	var resp struct {
		Name string `json:"name"`
		Jobs []struct {
			Title         string `json:"title"`
			Shortcode     string `json:"shortcode"`
			Telecommuting bool   `json:"telecommuting"`
			WorkplaceType string `json:"workplace_type"`
			URL           string `json:"url"`
			Shortlink     string `json:"shortlink"`
			PublishedOn   string `json:"published_on"`
			Country       string `json:"country"`
			City          string `json:"city"`
			State         string `json:"state"`
			Description   string `json:"description"`
			Locations     []struct {
				Country     string `json:"country"`
				CountryCode string `json:"countryCode"`
				City        string `json:"city"`
				Region      string `json:"region"`
				Hidden      bool   `json:"hidden"`
			} `json:"locations"`
		} `json:"jobs"`
	}
	u := strings.TrimSuffix(orDefault(w.Base, "https://apply.workable.com"), "/") + "/api/v1/widget/accounts/" + url.PathEscape(slug) + "?details=true"
	if err := c.GetJSON(ctx, u, &resp); err != nil {
		return nil, err
	}
	if len(resp.Jobs) == 0 {
		return nil, ErrEmptyBoard
	}
	company := orDefault(resp.Name, titleCase(slug))
	out := make([]job.Posting, 0, len(resp.Jobs))
	for _, j := range resp.Jobs {
		desc := textutil.HTMLToText(j.Description)
		req, info := splitRequirements(desc)
		loc := strings.Join(nonEmpty(j.City, j.State, j.Country), ", ")
		p := job.Posting{
			Source: job.ATSWorkable, ExternalID: slug + ":" + j.Shortcode, ATS: job.ATSWorkable, CompanySlug: slug,
			Company: company, Title: j.Title, Location: loc, Workplace: job.ParseWorkplace(j.WorkplaceType),
			URL:             orDefault(j.Shortlink, j.URL),
			ApplyURL:        job.ATSRef{ATS: job.ATSWorkable, Slug: slug, JobID: j.Shortcode}.FormURL(),
			DescriptionHTML: j.Description, Description: desc, Requirements: req, CompanyInfo: info,
		}
		if p.Workplace == job.WorkplaceUnknown && j.Telecommuting {
			p.Workplace = job.Remote
		}
		for _, l := range j.Locations {
			if !l.Hidden {
				p.Locations = append(p.Locations, strings.Join(nonEmpty(l.City, l.Region, l.Country), ", "))
				if l.CountryCode != "" {
					p.Countries = append(p.Countries, l.CountryCode)
				}
			}
		}
		p.PublishedAt, p.DateOnly = parseTime(j.PublishedOn)
		out = append(out, p)
	}
	return out, nil
}

func nonEmpty(values ...string) []string {
	var out []string
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			out = append(out, strings.TrimSpace(v))
		}
	}
	return out
}

// --- SmartRecruiters -------------------------------------------------------

// SmartRecruiters pages through /postings (100 per page) and fetches details
// for relevant titles. Unknown slugs answer 200 with an empty list.
type SmartRecruiters struct{ Base string }

func (s SmartRecruiters) Name() string { return "smartrecruiters" }

func (s SmartRecruiters) FetchBoard(ctx context.Context, c *Client, slug string, relevant func(string) bool) ([]job.Posting, error) {
	base := strings.TrimSuffix(orDefault(s.Base, "https://api.smartrecruiters.com"), "/")
	type posting struct {
		ID           string `json:"id"`
		Name         string `json:"name"`
		ReleasedDate string `json:"releasedDate"`
		Ref          string `json:"ref"`
		Company      struct {
			Name string `json:"name"`
		} `json:"company"`
		Location struct {
			City    string `json:"city"`
			Region  string `json:"region"`
			Country string `json:"country"`
			Remote  bool   `json:"remote"`
			Hybrid  bool   `json:"hybrid"`
		} `json:"location"`
	}
	var wanted []posting
	for offset := 0; offset < 500; offset += 100 {
		var page struct {
			TotalFound int       `json:"totalFound"`
			Content    []posting `json:"content"`
		}
		u := fmt.Sprintf("%s/v1/companies/%s/postings?limit=100&offset=%d", base, url.PathEscape(slug), offset)
		if err := c.GetJSON(ctx, u, &page); err != nil {
			return nil, err
		}
		for _, p := range page.Content {
			if relevant(p.Name) {
				wanted = append(wanted, p)
			}
		}
		if offset+100 >= page.TotalFound {
			break
		}
	}
	var out []job.Posting
	for _, w := range wanted {
		var d struct {
			PostingURL string `json:"postingUrl"`
			ApplyURL   string `json:"applyUrl"`
			JobAd      struct {
				Sections map[string]struct {
					Title string `json:"title"`
					Text  string `json:"text"`
				} `json:"sections"`
			} `json:"jobAd"`
		}
		detailURL := orDefault(w.Ref, fmt.Sprintf("%s/v1/companies/%s/postings/%s", base, url.PathEscape(slug), w.ID))
		if s.Base != "" { // tests: keep requests on the fake server
			detailURL = fmt.Sprintf("%s/v1/companies/%s/postings/%s", base, url.PathEscape(slug), w.ID)
		}
		if err := c.GetJSON(ctx, detailURL, &d); err != nil {
			if errors.Is(err, ErrNotFound) {
				continue
			}
			return nil, err
		}
		sec := d.JobAd.Sections
		html := sec["companyDescription"].Text + sec["jobDescription"].Text + "<h3>Qualifications</h3>" +
			sec["qualifications"].Text + sec["additionalInformation"].Text
		p := job.Posting{
			Source: "smartrecruiters", ExternalID: slug + ":" + w.ID, CompanySlug: slug,
			Company: orDefault(w.Company.Name, titleCase(slug)), Title: w.Name,
			Location: strings.Join(nonEmpty(w.Location.City, w.Location.Region), ", "),
			URL:      d.PostingURL, ApplyURL: d.ApplyURL, DescriptionHTML: html,
			Description:  textutil.HTMLToText(html),
			Requirements: textutil.HTMLToText(sec["qualifications"].Text),
			CompanyInfo:  textutil.HTMLToText(sec["companyDescription"].Text),
		}
		if w.Location.Country != "" {
			p.Countries = []string{strings.ToUpper(w.Location.Country)}
		}
		switch {
		case w.Location.Hybrid:
			p.Workplace = job.Hybrid
		case w.Location.Remote:
			p.Workplace = job.Remote
		default:
			p.Workplace = job.OnSite
		}
		p.PublishedAt, p.DateOnly = parseTime(w.ReleasedDate)
		out = append(out, p)
	}
	return out, nil
}

// --- Recruitee --------------------------------------------------------------

// Recruitee reads {slug}.recruitee.com/api/offers/.
type Recruitee struct{ Base string } // Base replaces https://{slug}.recruitee.com in tests

func (r Recruitee) Name() string { return "recruitee" }

func (r Recruitee) FetchBoard(ctx context.Context, c *Client, slug string, _ func(string) bool) ([]job.Posting, error) {
	base := "https://" + slug + ".recruitee.com"
	if r.Base != "" {
		base = strings.TrimSuffix(r.Base, "/")
	}
	var resp struct {
		Offers []struct {
			ID              int64    `json:"id"`
			Title           string   `json:"title"`
			Description     string   `json:"description"`
			Requirements    string   `json:"requirements"`
			Location        string   `json:"location"`
			City            string   `json:"city"`
			Country         string   `json:"country"`
			CountryCode     string   `json:"country_code"`
			Remote          bool     `json:"remote"`
			Hybrid          bool     `json:"hybrid"`
			OnSite          bool     `json:"on_site"`
			CareersURL      string   `json:"careers_url"`
			CareersApplyURL string   `json:"careers_apply_url"`
			Slug            string   `json:"slug"`
			PublishedAt     string   `json:"published_at"`
			CompanyName     string   `json:"company_name"`
			Tags            []string `json:"tags"`
		} `json:"offers"`
	}
	if err := c.GetJSON(ctx, base+"/api/offers/", &resp); err != nil {
		return nil, err
	}
	var out []job.Posting
	for _, o := range resp.Offers {
		html := o.Description + "<h3>Requirements</h3>" + o.Requirements
		p := job.Posting{
			Source: "recruitee", ExternalID: slug + ":" + strconv.FormatInt(o.ID, 10), CompanySlug: slug,
			ATS:     job.ATSRecruitee,
			Company: orDefault(o.CompanyName, titleCase(slug)), Title: o.Title,
			Location: orDefault(o.Location, strings.Join(nonEmpty(o.City, o.Country), ", ")),
			URL:      o.CareersURL, ApplyURL: o.CareersApplyURL, DescriptionHTML: html,
			Description: textutil.HTMLToText(html), Requirements: textutil.HTMLToText(o.Requirements), Tags: o.Tags,
		}
		if o.Slug != "" {
			p.ApplyURL = job.ATSRef{ATS: job.ATSRecruitee, Slug: slug, JobID: o.Slug}.FormURL()
		}
		if o.CountryCode != "" {
			p.Countries = []string{o.CountryCode}
		}
		switch {
		case o.Hybrid:
			p.Workplace = job.Hybrid
		case o.Remote:
			p.Workplace = job.Remote
		case o.OnSite:
			p.Workplace = job.OnSite
		}
		p.PublishedAt, p.DateOnly = parseTime(o.PublishedAt)
		out = append(out, p)
	}
	return out, nil
}

// --- Personio (XML) ---------------------------------------------------------

// Personio reads {slug}.jobs.personio.de/xml?language=en.
type Personio struct{ Base string }

func (p Personio) Name() string { return "personio" }

func (p Personio) FetchBoard(ctx context.Context, c *Client, slug string, _ func(string) bool) ([]job.Posting, error) {
	base := "https://" + slug + ".jobs.personio.de"
	if p.Base != "" {
		base = strings.TrimSuffix(p.Base, "/")
	}
	body, err := c.Get(ctx, base+"/xml?language=en", "application/xml")
	if err != nil {
		return nil, err
	}
	var feed struct {
		Positions []struct {
			ID                string   `xml:"id"`
			Subcompany        string   `xml:"subcompany"`
			Office            string   `xml:"office"`
			AdditionalOffices []string `xml:"additionalOffices>office"`
			Name              string   `xml:"name"`
			CreatedAt         string   `xml:"createdAt"`
			Descriptions      []struct {
				Name  string `xml:"name"`
				Value string `xml:"value"`
			} `xml:"jobDescriptions>jobDescription"`
		} `xml:"position"`
	}
	if err := xml.Unmarshal(body, &feed); err != nil {
		return nil, fmt.Errorf("personio %s: %w", slug, err)
	}
	var out []job.Posting
	for _, pos := range feed.Positions {
		var b strings.Builder
		var reqs []string
		for _, d := range pos.Descriptions {
			b.WriteString("<h3>" + d.Name + "</h3>" + d.Value)
			if textutil.ClassifyHeading(d.Name) == textutil.SectionRequirements {
				reqs = append(reqs, textutil.HTMLToText(d.Value))
			}
		}
		html := b.String()
		post := job.Posting{
			Source: "personio", ExternalID: slug + ":" + pos.ID, CompanySlug: slug, ATS: job.ATSPersonio,
			Company: orDefault(pos.Subcompany, titleCase(slug)), Title: pos.Name, Location: pos.Office,
			Locations: pos.AdditionalOffices, URL: base + "/job/" + pos.ID,
			ApplyURL:        job.ATSRef{ATS: job.ATSPersonio, Slug: slug, JobID: pos.ID}.FormURL(),
			DescriptionHTML: html, Description: textutil.HTMLToText(html), Requirements: strings.Join(reqs, "\n"),
		}
		if job.ParseWorkplace(pos.Office) == job.Remote {
			post.Workplace = job.Remote
		}
		post.PublishedAt, post.DateOnly = parseTime(pos.CreatedAt)
		out = append(out, post)
	}
	return out, nil
}

// --- Teamtailor (RSS) -------------------------------------------------------

// Teamtailor reads {slug}.teamtailor.com/jobs.rss.
type Teamtailor struct{ Base string }

func (t Teamtailor) Name() string { return "teamtailor" }

func (t Teamtailor) FetchBoard(ctx context.Context, c *Client, slug string, _ func(string) bool) ([]job.Posting, error) {
	base := "https://" + slug + ".teamtailor.com"
	if t.Base != "" {
		base = strings.TrimSuffix(t.Base, "/")
	}
	body, err := c.Get(ctx, base+"/jobs.rss?per_page=100", "application/rss+xml")
	if err != nil {
		return nil, err
	}
	feed, err := parseRSS(body)
	if err != nil {
		return nil, fmt.Errorf("teamtailor %s: %w", slug, err)
	}
	company := strings.TrimSpace(strings.Split(strings.Split(feed.Title, " - ")[0], " | ")[0])
	company = orDefault(company, titleCase(slug))
	var out []job.Posting
	for _, it := range feed.Items {
		desc := textutil.HTMLToText(it.Get("description"))
		req, info := splitRequirements(desc)
		p := job.Posting{
			Source: "teamtailor", ExternalID: slug + ":" + orDefault(it.Get("guid"), it.Get("link")), CompanySlug: slug,
			Company: company, Title: it.Get("title"), URL: it.Get("link"), ApplyURL: it.Get("link"),
			DescriptionHTML: it.Get("description"), Description: desc, Requirements: req, CompanyInfo: info,
			Workplace: job.ParseWorkplace(orDefault(it.Get("remotestatus"), it.Get("remote-status"))),
		}
		cities, countries := it.All("city"), it.All("country")
		for i := range cities {
			loc := cities[i]
			if i < len(countries) {
				loc += ", " + countries[i]
			}
			p.Locations = append(p.Locations, loc)
		}
		if len(p.Locations) == 0 {
			p.Locations = it.All("name")
		}
		p.PublishedAt, p.DateOnly = parseTime(it.Get("pubdate"))
		out = append(out, withATS(p))
	}
	return out, nil
}

// decodeJSONLenient decodes JSON whose numbers may arrive as strings.
func decodeJSONLenient(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return strings.Trim(string(raw), `"`)
}
