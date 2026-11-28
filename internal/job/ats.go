package job

import (
	"net/url"
	"strings"
)

// ATS identifiers used for adapters, circuit breakers and source names.
const (
	ATSGreenhouse = "greenhouse"
	ATSLever      = "lever"
	ATSAshby      = "ashby"
	ATSWorkable   = "workable"
	ChannelEmail  = "email"
	ChannelManual = "manual" // applied by hand, recorded with `job-engine mark-applied`
)

// ATSRef identifies a posting on a supported ATS.
type ATSRef struct {
	ATS   string
	Slug  string // board token / site name
	JobID string // job id, posting uuid or shortcode
	EU    bool   // hosted on the EU data-residency instance (jobs.eu.lever.co, job-boards.eu.greenhouse.io)
}

// ParseATSURL recognizes application URLs on the whitelisted ATS hosts
// (Greenhouse, Lever, Ashby, Workable). ok is false for any other URL.
func ParseATSURL(raw string) (ref ATSRef, ok bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return ref, false
	}
	host := strings.ToLower(strings.TrimPrefix(u.Host, "www."))
	seg := splitPath(u.Path)
	eu := strings.Contains(host, ".eu.")
	switch host {
	case "boards.greenhouse.io", "job-boards.greenhouse.io", "job-boards.eu.greenhouse.io", "boards.eu.greenhouse.io":
		if len(seg) >= 1 && seg[0] == "embed" {
			q := u.Query()
			if q.Get("for") != "" && q.Get("token") != "" {
				return ATSRef{ATS: ATSGreenhouse, Slug: q.Get("for"), JobID: q.Get("token"), EU: eu}, true
			}
			return ref, false
		}
		if len(seg) >= 3 && seg[1] == "jobs" {
			return ATSRef{ATS: ATSGreenhouse, Slug: seg[0], JobID: seg[2], EU: eu}, true
		}
		if len(seg) >= 1 && u.Query().Get("gh_jid") != "" {
			return ATSRef{ATS: ATSGreenhouse, Slug: seg[0], JobID: u.Query().Get("gh_jid"), EU: eu}, true
		}
	case "jobs.lever.co", "jobs.eu.lever.co":
		if len(seg) >= 2 {
			return ATSRef{ATS: ATSLever, Slug: seg[0], JobID: seg[1], EU: eu}, true
		}
	case "jobs.ashbyhq.com":
		if len(seg) >= 2 {
			return ATSRef{ATS: ATSAshby, Slug: seg[0], JobID: seg[1]}, true
		}
	case "apply.workable.com":
		// apply.workable.com/{account}/j/{shortcode}/ or apply.workable.com/j/{shortcode}
		for i := 0; i+1 < len(seg); i++ {
			if seg[i] == "j" {
				slug := ""
				if i > 0 {
					slug = seg[0]
				}
				return ATSRef{ATS: ATSWorkable, Slug: slug, JobID: seg[i+1]}, true
			}
		}
	}
	return ref, false
}

func splitPath(p string) []string {
	var out []string
	for _, s := range strings.Split(p, "/") {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

// FormURL returns the URL of the application form for a reference.
func (r ATSRef) FormURL() string {
	switch r.ATS {
	case ATSGreenhouse:
		if r.EU {
			// EU boards show the form on the job page itself.
			return "https://job-boards.eu.greenhouse.io/" + r.Slug + "/jobs/" + r.JobID
		}
		// The embeddable form never redirects to the company's own careers
		// site, unlike the board page (absolute_url) of many companies.
		return "https://boards.greenhouse.io/embed/job_app?for=" + url.QueryEscape(r.Slug) + "&token=" + url.QueryEscape(r.JobID)
	case ATSLever:
		if r.EU {
			return "https://jobs.eu.lever.co/" + r.Slug + "/" + r.JobID + "/apply"
		}
		return "https://jobs.lever.co/" + r.Slug + "/" + r.JobID + "/apply"
	case ATSAshby:
		return "https://jobs.ashbyhq.com/" + r.Slug + "/" + r.JobID + "/application"
	case ATSWorkable:
		if r.Slug == "" {
			return "https://apply.workable.com/j/" + r.JobID + "/apply"
		}
		return "https://apply.workable.com/" + r.Slug + "/j/" + r.JobID + "/apply"
	}
	return ""
}

// WhitelistedHosts are the only domains the applicator opens in a browser
// (plus mailto: links, handled by the SMTP channel).
var WhitelistedHosts = []string{
	"boards.greenhouse.io", "job-boards.greenhouse.io", "job-boards.eu.greenhouse.io", "boards.eu.greenhouse.io",
	"jobs.lever.co", "jobs.eu.lever.co", "jobs.ashbyhq.com", "apply.workable.com",
}

// BlockedHosts are account walls, closed gardens and proprietary portals the
// engine never touches (doc §7, items 1–3), matched as host suffixes.
var BlockedHosts = map[string]string{
	"myworkdayjobs.com":        "account wall (Workday)",
	"myworkday.com":            "account wall (Workday)",
	"taleo.net":                "account wall (Taleo)",
	"icims.com":                "account wall (iCIMS)",
	"successfactors.com":       "account wall (SAP SuccessFactors)",
	"successfactors.eu":        "account wall (SAP SuccessFactors)",
	"brassring.com":            "account wall (BrassRing)",
	"linkedin.com":             "closed garden (LinkedIn)",
	"indeed.com":               "closed garden (Indeed)",
	"wellfound.com":            "closed garden (Wellfound)",
	"angel.co":                 "closed garden (Wellfound)",
	"gupy.io":                  "closed garden (Gupy)",
	"jobs.apple.com":           "proprietary portal (Apple)",
	"careers.google.com":       "proprietary portal (Google)",
	"google.com":               "proprietary portal (Google)",
	"metacareers.com":          "proprietary portal (Meta)",
	"amazon.jobs":              "proprietary portal (Amazon)",
	"typeform.com":             "custom form (Typeform)",
	"docs.google.com":          "custom form (Google Forms)",
	"forms.gle":                "custom form (Google Forms)",
	"oraclecloud.com":          "account wall (Oracle)",
	"smartrecruiters.com":      "multi-page form (SmartRecruiters)",
	"jobs.smartrecruiters.com": "multi-page form (SmartRecruiters)",
}

// HostStatus classifies an application URL: whitelisted, blocked (with the
// reason) or simply unsupported.
func HostStatus(raw string) (whitelisted bool, blockedReason string) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return false, "invalid URL"
	}
	host := strings.ToLower(strings.TrimPrefix(u.Host, "www."))
	for _, h := range WhitelistedHosts {
		if host == h {
			return true, ""
		}
	}
	for suffix, why := range BlockedHosts {
		if host == suffix || strings.HasSuffix(host, "."+suffix) {
			return false, why
		}
	}
	return false, "domain outside the whitelist"
}

// ApplyChannel applies the documented channel priority to a job: a direct
// e-mail address first (SMTP), then a deterministic ATS adapter on a
// whitelisted host. channel is "" when the engine cannot apply on its own;
// why then explains it ("account wall (Workday)", "domain outside the
// whitelist"...).
func ApplyChannel(j *Job) (channel string, ref ATSRef, why string) {
	if j.ApplyEmail != "" {
		return ChannelEmail, ATSRef{}, ""
	}
	for _, u := range []string{j.ApplyURL, j.URL} {
		if u == "" {
			continue
		}
		if r, ok := ParseATSURL(u); ok && r.Slug != "" {
			return r.ATS, r, ""
		}
	}
	target := j.ApplyURL
	if target == "" {
		target = j.URL
	}
	if target == "" {
		return "", ATSRef{}, "no application link or e-mail"
	}
	_, why = HostStatus(target)
	if why == "" {
		why = "no application channel"
	}
	return "", ATSRef{}, why + " (" + target + ")"
}
