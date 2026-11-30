// Package job holds the domain model shared by every stage of the pipeline:
// postings as collected, jobs as stored, their lifecycle statuses, company
// keys and ATS URL parsing.
package job

import (
	"strings"
	"time"

	"github.com/httpepo/kalico/internal/textutil"
)

// Workplace is the work arrangement of a posting.
type Workplace string

const (
	WorkplaceUnknown Workplace = ""
	Remote           Workplace = "remote"
	Hybrid           Workplace = "hybrid"
	OnSite           Workplace = "onsite"
)

// ParseWorkplace maps the many spellings used by sources to a Workplace.
func ParseWorkplace(s string) Workplace {
	switch n := textutil.Normalize(s); {
	case n == "":
		return WorkplaceUnknown
	case strings.Contains(n, "hybrid"):
		return Hybrid
	case strings.Contains(n, "remote") || n == "fully" || n == "telecommute" || n == "anywhere":
		return Remote
	case strings.Contains(n, "on site") || strings.Contains(n, "onsite") || n == "office" || n == "in office" || n == "none":
		return OnSite
	}
	return WorkplaceUnknown
}

// Status is the lifecycle state of a stored job.
type Status string

const (
	StatusNew                  Status = "NEW" // passed the rules engine, waiting for match
	StatusSkippedRules         Status = "SKIPPED_RULES"
	StatusDuplicate            Status = "DUPLICATE"   // merged into CanonicalID
	StatusRejected             Status = "REJECTED"    // matcher gate/coverage or auditor REJEITADA
	StatusReviewGeo            Status = "REVIEW_GEO"  // auditor REVISAO_MANUAL_GEO
	StatusGapPartial           Status = "GAP_PARTIAL" // auditor GAP_PARCIAL
	StatusQueued               Status = "QUEUED"      // ALTA_ADERENCIA, or REVISAO_MANUAL_GEO in geo_review.apply_languages, + resume compiled
	StatusSubmitted            Status = "SUBMITTED"
	StatusConfirmed            Status = "CONFIRMED"
	StatusSkippedCooldown      Status = "SKIPPED_COOLDOWN"
	StatusSkippedDomain        Status = "SKIPPED_DOMAIN"
	StatusSkippedCaptcha       Status = "SKIPPED_CAPTCHA"
	StatusSkippedLogin         Status = "SKIPPED_LOGIN"
	StatusSkippedMedia         Status = "SKIPPED_MEDIA"
	StatusSkippedTextareas     Status = "SKIPPED_TEXTAREAS"
	StatusSkippedLowConfidence Status = "SKIPPED_LOW_CONFIDENCE"
	StatusSkippedClosed        Status = "SKIPPED_CLOSED"
	StatusSkippedFormat        Status = "SKIPPED_FORMAT" // the form needs a file the engine cannot send (Word-only without pandoc, or a required upload other than the resume)
	StatusFailed               Status = "FAILED"
)

// Posting is a job posting as returned by a source, before storage.
type Posting struct {
	Source      string // collector name, e.g. "greenhouse", "remoteok"
	ExternalID  string // stable id within the source
	ATS         string // ATS hosting the application form, when known
	CompanySlug string // board token / site slug on that ATS
	Company     string
	Title       string
	Location    string    // primary location as displayed
	Locations   []string  // additional raw locations
	Countries   []string  // ISO 3166-1 alpha-2 codes given structurally by the source
	Workplace   Workplace // as declared by the source (may be unknown)
	URL         string    // posting page
	ApplyURL    string    // direct application form, when known
	ApplyEmail  string    // direct application e-mail, when known
	// DescriptionHTML keeps the original markup when the source has it.
	DescriptionHTML string
	Description     string // plain text
	Requirements    string // plain-text requirements when the source structures them
	CompanyInfo     string // plain-text company description when structured
	PublishedAt     time.Time
	DateOnly        bool // PublishedAt only has day precision (YYYY-MM-DD)
	Salary          string
	Tags            []string
}

// Job is a stored posting plus pipeline state.
type Job struct {
	ID int64
	Posting
	CompanyKey    string
	Language      string // ISO 639-1 detected by the rules engine
	Region        string // label of the workplace rule that accepted it
	FirstSeenAt   time.Time
	LastSeenAt    time.Time
	Status        Status
	Reason        string
	CanonicalID   int64
	Score         float64
	AuditCategory string
	AuditJSON     string
	ResumePath    string
	UpdatedAt     time.Time
	Requeues      int // times `job-engine requeue` sent the job back to the queue (after FAILED, a review or saved answers)
	Reopens       int // times the job went back to matching after REJECTED (new master_cv.yaml or `requeue <id>`)
}

// AgeExempt reports a job sent again after FAILED, REJECTED, a review or saved
// answers: its age no longer turns it down, since the fix, the new skill or
// the answer may come days later.
func (j *Job) AgeExempt() bool { return j.Requeues > 0 || j.Reopens > 0 }

// PublishedTime returns the best known publication time of a posting: the
// precise timestamp when the source has one, otherwise firstSeen (the doc's
// "first-seen" rule for sources that only expose a date).
func (p *Posting) PublishedTime(firstSeen time.Time) time.Time {
	if !p.PublishedAt.IsZero() && !p.DateOnly {
		return p.PublishedAt
	}
	return firstSeen
}

// EffectivePublishedAt applies PublishedTime to a stored job.
func (j *Job) EffectivePublishedAt() time.Time { return j.PublishedTime(j.FirstSeenAt) }

// Age is the time elapsed since EffectivePublishedAt.
func (j *Job) Age(now time.Time) time.Duration { return now.Sub(j.EffectivePublishedAt()) }

// AllLocations returns Location followed by Locations, without blanks.
func (p *Posting) AllLocations() []string {
	out := make([]string, 0, 1+len(p.Locations))
	if strings.TrimSpace(p.Location) != "" {
		out = append(out, p.Location)
	}
	for _, l := range p.Locations {
		if strings.TrimSpace(l) != "" && l != p.Location {
			out = append(out, l)
		}
	}
	return out
}

// FullText is the text used for language detection and phrase rules.
func (p *Posting) FullText() string {
	parts := []string{p.Title, p.Requirements, p.Description}
	return strings.Join(parts, "\n")
}

var corporateSuffixes = map[string]bool{
	"inc": true, "incorporated": true, "llc": true, "ltd": true, "limited": true, "corp": true,
	"corporation": true, "co": true, "company": true, "plc": true, "gmbh": true, "ag": true, "sa": true,
	"sas": true, "srl": true, "bv": true, "nv": true, "oy": true, "ab": true, "aps": true, "as": true,
	"pty": true, "pte": true, "kk": true, "llp": true, "lp": true, "ltda": true, "me": true, "eireli": true,
	"spa": true, "sl": true, "sarl": true, "se": true, "the": true,
}

// NormalizeCompany lowercases, folds accents, drops punctuation and corporate
// suffixes: "Stripe, Inc." -> "stripe", "Itaú Unibanco S.A." -> "itau unibanco".
func NormalizeCompany(name string) string {
	f := strings.Fields(textutil.Normalize(strings.ReplaceAll(name, ".", "")))
	for len(f) > 1 && corporateSuffixes[f[len(f)-1]] {
		f = f[:len(f)-1]
	}
	if len(f) > 1 && f[0] == "the" {
		f = f[1:]
	}
	return strings.Join(f, " ")
}

// CompanyKey is the compact key used for cooldowns, visa lookups and
// whitelists: NormalizeCompany without spaces ("Mercado Livre" -> "mercadolivre").
func CompanyKey(name string) string {
	return strings.ReplaceAll(NormalizeCompany(name), " ", "")
}
