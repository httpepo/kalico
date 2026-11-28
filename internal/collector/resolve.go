package collector

import (
	"context"
	"html"
	"net/url"
	"regexp"
	"strings"

	xhtml "golang.org/x/net/html"

	"github.com/httpepo/kalico/internal/job"
	"github.com/httpepo/kalico/internal/textutil"
)

// Job boards (Himalayas, RemoteOK, We Work Remotely, Jobicy, Working Nomads,
// Arbeitnow, Remotive) link to their own job page; the employer's form is
// behind its "Apply" button. The engine only applies through whitelisted ATS
// forms or e-mail, so it looks for the direct ATS link — which the
// deduplication also prefers.

// atsURLRe finds whitelisted ATS job URLs anywhere in a page: anchors,
// JSON-LD and inline scripts (with JSON-escaped slashes).
var atsURLRe = regexp.MustCompile(`https?:(?://|\\/\\/)(?:boards|job-boards)(?:\.eu)?\.greenhouse\.io[^\s"'<>]+|https?:(?://|\\/\\/)jobs(?:\.eu)?\.lever\.co[^\s"'<>]+|https?:(?://|\\/\\/)jobs\.ashbyhq\.com[^\s"'<>]+|https?:(?://|\\/\\/)apply\.workable\.com[^\s"'<>]+`)

// himalayasHost answers its job pages with a Cloudflare challenge, and the
// Himalayas terms ask to pass applicationLink through unchanged: neither its
// pages nor the links of its postings are followed.
const himalayasHost = "himalayas.app"

func resolvable(j *job.Job) bool {
	u, err := url.Parse(j.ApplyURL)
	if err != nil || j.Source == (Himalayas{}).Name() {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	return host != himalayasHost && !strings.HasSuffix(host, "."+himalayasHost)
}

// applyTextRe recognizes the board's own apply button.
var applyTextRe = regexp.MustCompile(`(?i)\b(apply|candidatar|candidate-se|bewerben|postular|postuler)\b`)

// atsRefs returns the distinct ATS job references found in a page.
func atsRefs(body []byte) []job.ATSRef {
	seen := map[job.ATSRef]bool{}
	var out []job.ATSRef
	for _, m := range atsURLRe.FindAll(body, -1) {
		raw := strings.ReplaceAll(string(m), `\/`, "/")
		raw = html.UnescapeString(strings.ReplaceAll(raw, `&`, "&"))
		raw = strings.TrimRight(raw, `\.,;)`)
		if ref, ok := job.ParseATSURL(raw); ok && ref.Slug != "" && ref.JobID != "" && !seen[ref] {
			seen[ref] = true
			out = append(out, ref)
		}
	}
	return out
}

// pickRef chooses the employer's form among the references of a page: the
// only one, or the only one whose board slug matches the company.
func pickRef(refs []job.ATSRef, companyKey string) (job.ATSRef, bool) {
	switch len(refs) {
	case 0:
		return job.ATSRef{}, false
	case 1:
		return refs[0], true
	}
	var match []job.ATSRef
	for _, r := range refs {
		if slugMatches(r.Slug, companyKey) {
			match = append(match, r)
		}
	}
	if len(match) == 1 {
		return match[0], true
	}
	return job.ATSRef{}, false
}

// slugMatches compares a board slug with a company key ("acme-inc" ~ "acme").
func slugMatches(slug, companyKey string) bool {
	a, b := alnum(slug), alnum(companyKey)
	if len(a) < 3 || len(b) < 3 {
		return a != "" && a == b
	}
	return strings.Contains(a, b) || strings.Contains(b, a)
}

func alnum(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(textutil.Fold(s)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// applyLinks returns the page's own "Apply" links (redirectors such as
// /l/123 or /apply pages), absolute, in order, without the page itself.
func applyLinks(body []byte, base *url.URL) []string {
	z := xhtml.NewTokenizer(strings.NewReader(string(body)))
	var out []string
	seen := map[string]bool{base.String(): true}
	var href string
	var text strings.Builder
	inAnchor := false
	flush := func() {
		if href == "" {
			return
		}
		u, err := base.Parse(href)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
			return
		}
		u.Fragment = ""
		abs := u.String()
		if seen[abs] {
			return
		}
		p := strings.ToLower(u.Path)
		if applyTextRe.MatchString(text.String()) || strings.Contains(p, "/apply") || strings.HasPrefix(p, "/l/") ||
			strings.Contains(p, "/go/") {
			seen[abs] = true
			out = append(out, abs)
		}
	}
	for {
		switch z.Next() {
		case xhtml.ErrorToken:
			return out
		case xhtml.StartTagToken:
			name, hasAttr := z.TagName()
			if string(name) != "a" {
				continue
			}
			inAnchor, href = true, ""
			text.Reset()
			for hasAttr {
				var k, v []byte
				k, v, hasAttr = z.TagAttr()
				if string(k) == "href" {
					href = strings.TrimSpace(string(v))
				}
			}
		case xhtml.TextToken:
			if inAnchor {
				text.Write(z.Text())
			}
		case xhtml.EndTagToken:
			if name, _ := z.TagName(); string(name) == "a" && inAnchor {
				flush()
				inAnchor = false
			}
		}
	}
}

// findATS resolves a board's apply link to the employer's ATS form: the
// redirect target, an ATS link in the landing page, or — one hop further —
// the target of the board's own "Apply" button (at most two tried).
func (col *Collector) findATS(ctx context.Context, j *job.Job) (job.ATSRef, bool) {
	check := func(final string, body []byte) (job.ATSRef, bool) {
		if ref, ok := job.ParseATSURL(final); ok && ref.Slug != "" {
			return ref, true
		}
		return pickRef(atsRefs(body), j.CompanyKey)
	}
	final, body, err := col.Client.Page(ctx, j.ApplyURL)
	if ref, ok := check(final, body); ok || err != nil {
		return ref, ok
	}
	base, err := url.Parse(final)
	if err != nil {
		return job.ATSRef{}, false
	}
	links := applyLinks(body, base)
	for i, link := range links {
		if i == 2 || ctx.Err() != nil {
			break
		}
		f2, b2, _ := col.Client.Page(ctx, link)
		if ref, ok := check(f2, b2); ok {
			return ref, true
		}
	}
	return job.ATSRef{}, false
}

// applicationEmail finds the address a posting without ATS form asks
// candidates to write to: in the text, or a mailto: link of the HTML.
func applicationEmail(p *job.Posting) string {
	if e := textutil.ApplicationEmail(p.Description); e != "" {
		return e
	}
	var mailtos []string
	for _, link := range textutil.ExtractLinks(p.DescriptionHTML) {
		if addr, ok := strings.CutPrefix(strings.ToLower(link), "mailto:"); ok {
			addr, _, _ = strings.Cut(addr, "?")
			if addr, err := url.PathUnescape(addr); err == nil {
				mailtos = append(mailtos, "Apply: "+addr)
			}
		}
	}
	return textutil.ApplicationEmail(strings.Join(mailtos, "\n\n"))
}
