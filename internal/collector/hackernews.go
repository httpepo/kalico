package collector

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/httpepo/kalico/internal/job"
	"github.com/httpepo/kalico/internal/textutil"
)

// HackerNews reads the latest "Ask HN: Who is hiring?" thread through the
// Algolia API. Every top-level comment is a posting; they often carry the
// founder's or CTO's e-mail (the SMTP channel, ~98% success).
type HackerNews struct{ Base string }

func (h HackerNews) Name() string { return "hackernews" }

var hiringTitle = regexp.MustCompile(`(?i)who is hiring\?`)

func (h HackerNews) Fetch(ctx context.Context, c *Client) ([]job.Posting, error) {
	base := strings.TrimSuffix(orDefault(h.Base, "https://hn.algolia.com"), "/")
	var search struct {
		Hits []struct {
			ObjectID  string `json:"objectID"`
			Title     string `json:"title"`
			CreatedAt int64  `json:"created_at_i"`
		} `json:"hits"`
	}
	if err := c.GetJSON(ctx, base+"/api/v1/search_by_date?tags=story,author_whoishiring&hitsPerPage=20", &search); err != nil {
		return nil, err
	}
	threadID := ""
	var newest int64
	for _, hit := range search.Hits {
		if hiringTitle.MatchString(hit.Title) && hit.CreatedAt > newest {
			threadID, newest = hit.ObjectID, hit.CreatedAt
		}
	}
	if threadID == "" {
		return nil, fmt.Errorf("hackernews: no \"Who is hiring?\" thread found")
	}
	var thread struct {
		Children []struct {
			ID        int64  `json:"id"`
			Author    string `json:"author"`
			Text      string `json:"text"`
			CreatedAt int64  `json:"created_at_i"`
		} `json:"children"`
	}
	if err := c.GetJSON(ctx, base+"/api/v1/items/"+threadID, &thread); err != nil {
		return nil, err
	}
	var out []job.Posting
	for _, ch := range thread.Children {
		if strings.TrimSpace(ch.Text) == "" {
			continue // deleted/flagged
		}
		p := parseHNPost(ch.Text)
		p.Source = "hackernews"
		p.ExternalID = strconv.FormatInt(ch.ID, 10)
		p.URL = "https://news.ycombinator.com/item?id=" + p.ExternalID
		p.PublishedAt = unixSeconds(ch.CreatedAt)
		out = append(out, p)
	}
	return out, nil
}

var roleWords = []string{"ios", "swift", "mobile", "engineer", "developer", "programmer", "macos", "apple"}

// parseHNPost reads the conventional header "Company | Role | Location |
// REMOTE | Salary | URL" plus e-mails and ATS links from the body.
func parseHNPost(htmlText string) job.Posting {
	text := textutil.HTMLToText(htmlText)
	header := strings.SplitN(text, "\n", 2)[0]
	parts := strings.Split(header, "|")
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	p := job.Posting{Company: parts[0], Title: textutil.Truncate(header, 120), DescriptionHTML: htmlText, Description: text}
	var locs []string
	for _, part := range parts[1:] {
		padded := textutil.Padded(part)
		if _, ok := textutil.ContainsAnyPhrase(padded, roleWords); ok && p.Title == textutil.Truncate(header, 120) {
			p.Title = part
			continue
		}
		upper := strings.ToUpper(part)
		switch {
		case strings.Contains(upper, "REMOTE"):
			p.Workplace = job.Remote
			locs = append(locs, part)
		case strings.Contains(upper, "ONSITE") || strings.Contains(upper, "ON-SITE") || strings.Contains(upper, "IN OFFICE"):
			if p.Workplace != job.Remote {
				p.Workplace = job.OnSite
			}
			locs = append(locs, part)
		case strings.HasPrefix(part, "http") || strings.Contains(part, "$") || strings.Contains(part, "€") || strings.Contains(strings.ToLower(part), "k-"):
			// URL or salary segment
		default:
			locs = append(locs, part)
		}
	}
	if strings.Contains(strings.ToUpper(header), "HYBRID") && p.Workplace == job.WorkplaceUnknown {
		p.Workplace = job.Hybrid
	}
	if len(locs) > 0 {
		p.Location = locs[0]
		p.Locations = locs[1:]
	}
	if emails := textutil.ExtractEmails(text); len(emails) > 0 {
		p.ApplyEmail = emails[0]
	}
	for _, link := range textutil.ExtractLinks(htmlText) {
		if ref, ok := job.ParseATSURL(link); ok {
			p.ATS, p.CompanySlug, p.ApplyURL = ref.ATS, ref.Slug, ref.FormURL()
			break
		}
	}
	p.Requirements, p.CompanyInfo = splitRequirements(text)
	return p
}
