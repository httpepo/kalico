package rules

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/geo"
	"github.com/httpepo/kalico/internal/job"
	"github.com/httpepo/kalico/internal/textutil"
)

// VisaLookup answers whether an employer has USCIS H-1B approvals.
type VisaLookup interface {
	VisaApprovals(ctx context.Context, company string) (approvals int, found bool, err error)
}

// LanguageDetector returns the ISO 639-1 code of a text ("" when unsure).
type LanguageDetector interface {
	Detect(text string) string
}

// Engine evaluates profile_rules.yaml.
type Engine struct {
	Rules *config.ProfileRules
	Visa  VisaLookup
	Lang  LanguageDetector
	Now   func() time.Time
}

// Decision is the outcome of evaluating one posting.
type Decision struct {
	Accept    bool
	Reason    string // why it was rejected
	Region    string // label of the rule that accepted it
	Language  string
	Published time.Time // effective publication time
	Fresh     bool      // age <= ideal_max_age_hours (priority lane)
}

func reject(format string, args ...any) Decision {
	return Decision{Reason: fmt.Sprintf(format, args...)}
}

// StackRelevant is the cheap pre-filter: one of stack_rules.must_have_any
// appears in the title, tags or description. Irrelevant postings are not
// even stored.
func (e *Engine) StackRelevant(p *job.Posting) bool {
	padded := textutil.Padded(p.Title + " " + strings.Join(p.Tags, " ") + " " + p.Requirements + " " + p.Description)
	_, ok := textutil.ContainsAnyPhrase(padded, e.Rules.StackRules.MustHaveAny)
	return ok
}

// TitleCheck applies stack_rules.title_must_have_any / title_reject_any /
// title_keep_any to a job title and returns why it is out ("" = keep).
func (e *Engine) TitleCheck(title string) string {
	s := e.Rules.StackRules
	t := textutil.Padded(title)
	if len(s.TitleMustHaveAny) > 0 {
		if _, ok := textutil.ContainsAnyPhrase(t, s.TitleMustHaveAny); !ok {
			return "stack: the title mentions none of " + strings.Join(s.TitleMustHaveAny, ", ")
		}
	}
	if term, bad := textutil.ContainsAnyPhrase(t, s.TitleRejectAny); bad {
		if _, keep := textutil.ContainsAnyPhrase(t, s.TitleKeepAny); !keep {
			return fmt.Sprintf("stack: the title names %q", term)
		}
	}
	return ""
}

// Evaluate applies freshness, workplace/geography, language, visa and
// company-size rules to a posting first seen at firstSeen.
func (e *Engine) Evaluate(ctx context.Context, p *job.Posting, firstSeen time.Time) Decision {
	if why := e.stackCheck(p); why != "" {
		return reject("%s", why)
	}
	d := e.freshness(p, firstSeen)
	if d.Reason != "" {
		return d
	}
	return e.place(ctx, p, d)
}

// EvaluateIgnoringAge applies every rule of Evaluate but freshness: a FAILED
// job sent again after a fix keeps its chance however long the fix took.
func (e *Engine) EvaluateIgnoringAge(ctx context.Context, p *job.Posting) Decision {
	if why := e.stackCheck(p); why != "" {
		return reject("%s", why)
	}
	return e.place(ctx, p, Decision{})
}

// stackCheck returns why the stack and title rules turn a posting down ("" =
// keep).
func (e *Engine) stackCheck(p *job.Posting) string {
	if !e.StackRelevant(p) {
		return fmt.Sprintf("stack: none of %s mentioned", strings.Join(e.Rules.StackRules.MustHaveAny, ", "))
	}
	return e.TitleCheck(p.Title)
}

// place detects the language, then applies the workplace, geography, visa and
// company-size rules on top of d.
func (e *Engine) place(ctx context.Context, p *job.Posting, d Decision) Decision {
	text := p.Title + "\n" + p.Requirements + "\n" + p.Description
	if e.Lang != nil {
		d.Language = e.Lang.Detect(textutil.Truncate(text, 4000))
	}
	region, why := e.workplace(ctx, p, d.Language, text)
	if why == "" {
		why = e.salary(p, region)
	}
	if why != "" {
		d.Reason = why
		return d
	}
	d.Accept, d.Region = true, region
	return d
}

// salary rejects a posting whose annual pay floor is below salary_floor for
// its currency and workplace; postings without a readable salary pass.
func (e *Engine) salary(p *job.Posting, region string) string {
	floors := e.Rules.SalaryFloor.Onsite
	if strings.HasPrefix(region, "remote") {
		floors = e.Rules.SalaryFloor.Remote
	}
	s, ok := job.SalaryOf(p)
	if !ok {
		return ""
	}
	floor, ok := floors[s.Currency]
	if !ok || floor <= 0 {
		return ""
	}
	if got := s.AnnualLowerBound(); got < floor {
		return fmt.Sprintf("salary: %s %.0f/year is below the %s floor of %.0f/year", s.Currency, got, region, floor)
	}
	return ""
}

func (e *Engine) freshness(p *job.Posting, firstSeen time.Time) Decision {
	f := e.Rules.Freshness
	loc := f.Location()
	now := e.Now().In(loc)
	if firstSeen.IsZero() {
		firstSeen = now
	}
	pub := p.PublishedTime(firstSeen)
	d := Decision{Published: pub}
	today := dateOf(now)
	if p.DateOnly && !p.PublishedAt.IsZero() {
		// Day precision: the calendar date must be today, tolerating one day
		// of timezone difference; age then comes from first-seen.
		posted := time.Date(p.PublishedAt.Year(), p.PublishedAt.Month(), p.PublishedAt.Day(), 0, 0, 0, 0, loc)
		days := 1
		if !f.SameDayOnly && f.MaxAgeHours > 24 {
			days = int(math.Ceil(f.MaxAgeHours / 24))
		}
		if posted.Before(today.AddDate(0, 0, -days)) {
			return reject("freshness: posted on %s", posted.Format("2006-01-02"))
		}
	}
	if f.SameDayOnly && !dateOf(pub.In(loc)).Equal(today) {
		return reject("freshness: published %s, not today (%s)", pub.In(loc).Format("2006-01-02 15:04"), loc)
	}
	if f.MaxAgeHours > 0 && now.Sub(pub) > time.Duration(f.MaxAgeHours*float64(time.Hour)) {
		return reject("freshness: published %s, older than %gh", pub.In(loc).Format("2006-01-02 15:04"), f.MaxAgeHours)
	}
	age := now.Sub(pub)
	if age < 0 {
		age = 0
	}
	d.Fresh = age <= time.Duration(f.IdealMaxAgeHours*float64(time.Hour))
	return d
}

func dateOf(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}

// workplace returns the label of the accepting rule or a rejection reason.
func (e *Engine) workplace(ctx context.Context, p *job.Posting, lang, text string) (string, string) {
	locs := p.AllLocations()
	info := geo.Parse(locs, p.Countries)
	wp := p.Workplace
	if wp == job.WorkplaceUnknown {
		switch {
		case info.Remote || geo.HasRemoteWord(p.Title), namesOnlyCountries(locs):
			wp = job.Remote
		case !info.Unspecified():
			wp = job.OnSite
		case geo.HasRemoteWord(text):
			wp = job.Remote
		default:
			return "", "workplace: no location information"
		}
	}
	if wp == job.Remote {
		if info.Unspecified() {
			// "Remote - Lisbon" style titles carry the geography too.
			info = geo.Parse(append(locs, p.Title), p.Countries)
		}
		return e.remote(p, info, lang, text)
	}
	return e.onsite(ctx, p, info, text)
}

// inOnsiteEntry reports a job located in the city of the entry (not a
// homonymous city elsewhere), or anywhere in its country for a whole-country
// entry.
func inOnsiteEntry(city config.OnsiteCity, padded string, info geo.Info) bool {
	if city.WholeCountry() {
		return info.InCountry(city.Country)
	}
	if _, ok := textutil.ContainsAnyPhrase(padded, city.Names()); !ok {
		return false
	}
	return city.Country == "" || len(info.Countries) == 0 || info.InCountry(city.Country)
}

// namesOnlyCountries reports that the locations name a country but no city
// ("Brasil" next to an office label such as "IFOOD"): nothing says the job is
// on-site, so the remote rules of that country decide.
func namesOnlyCountries(locs []string) bool {
	hasCountry := false
	for _, l := range locs {
		if geo.CountryCode(l) != "" {
			hasCountry = true
			continue
		}
		if !geo.Parse([]string{l}, nil).Unspecified() {
			return false
		}
	}
	return hasCountry
}

func (e *Engine) onsite(ctx context.Context, p *job.Posting, info geo.Info, text string) (string, string) {
	padded := textutil.Padded(strings.Join(p.AllLocations(), " ; "))
	for _, city := range e.Rules.WorkplaceRules.OnsiteOrHybrid.Allowed {
		if !inOnsiteEntry(city, padded, info) {
			continue
		}
		label := "onsite:" + city.Label()
		if term, ok := blocked(termText(p.Title+"\n"+text), city.BlockTerms); ok && !offersSponsorship(text) {
			return "", fmt.Sprintf("%s: blocked term %q and the description offers no visa sponsorship", label, term)
		}
		if !city.RequireVisaSponsorship {
			return label, ""
		}
		if why := e.visa(ctx, p, city.VisaCheckMode, text); why != "" {
			return "", why
		}
		return label, ""
	}
	where := strings.Join(p.AllLocations(), " / ")
	if where == "" {
		where = "unknown location"
	}
	return "", fmt.Sprintf("onsite: %s is not an allowed city", where)
}

// Sponsorship phrases (documentation §2.1: "visa sponsorship", "relocation
// assistance", "H-1B/O-1"). Refusals win over everything else.
var (
	visaPositive = []string{"visa sponsorship", "sponsor visas", "sponsor your visa", "sponsorship available",
		"relocation assistance", "relocation support", "relocation package", "h 1b", "h1b", "o 1", "o1 visa",
		"visa support", "immigration support"}
	visaNegative = []string{"no visa sponsorship", "no sponsorship", "not sponsor", "unable to sponsor",
		"cannot sponsor", "can t sponsor", "can not sponsor", "do not sponsor", "does not sponsor",
		"will not sponsor", "won t sponsor", "not able to sponsor", "not offer visa", "not offer sponsorship",
		"without sponsorship", "sponsorship is not available", "sponsorship not available",
		"not eligible for sponsorship", "not provide sponsorship", "not provide visa", "no relocation"}
)

func offersSponsorship(text string) bool {
	padded := textutil.Padded(text)
	if _, refused := textutil.ContainsAnyPhrase(padded, visaNegative); refused {
		return false
	}
	_, offered := textutil.ContainsAnyPhrase(padded, visaPositive)
	return offered
}

func (e *Engine) visa(ctx context.Context, p *job.Posting, mode, text string) string {
	padded := textutil.Padded(text)
	if phrase, refused := textutil.ContainsAnyPhrase(padded, visaNegative); refused {
		return fmt.Sprintf("visa: the description refuses sponsorship (%q)", phrase)
	}
	if mode != config.VisaMentionOnly && e.Visa != nil {
		approvals, found, err := e.Visa.VisaApprovals(ctx, p.Company)
		if err == nil && found && approvals > 0 {
			return ""
		}
	}
	if mode != config.VisaUSCISOnly {
		if _, ok := textutil.ContainsAnyPhrase(padded, visaPositive); ok {
			return ""
		}
	}
	return fmt.Sprintf("visa: %s has no USCIS H-1B history and the description does not mention sponsorship", p.Company)
}

func (e *Engine) remote(p *job.Posting, info geo.Info, lang, text string) (string, string) {
	rules := e.Rules.WorkplaceRules.Remote.AllowedRegions
	padded := termText(p.Title + "\n" + text)
	var reasons []string
	for _, r := range rules {
		var in bool
		if r.Region != "" {
			in = info.InRegion(r.Region)
		} else {
			in = info.InCountry(r.Country)
		}
		if !in {
			continue
		}
		if why := checkRegion(r, p, lang, padded); why != "" {
			reasons = append(reasons, why)
			continue
		}
		return r.Label(), ""
	}
	if len(reasons) > 0 {
		return "", strings.Join(reasons, "; ")
	}
	if info.Unspecified() {
		// Plain "Remote": accepted for the auditor to judge eligibility
		// (it may answer REVISAO_MANUAL_GEO), if the language and the block
		// terms of every remote rule allow it.
		if lang != "" && lang != "en" && lang != "pt" {
			return "", fmt.Sprintf("remote: unspecified region and language %q", lang)
		}
		for _, r := range rules {
			if term, ok := blocked(padded, r.BlockTerms); ok {
				return "", fmt.Sprintf("remote: blocked term %q", term)
			}
		}
		return "remote:unspecified", ""
	}
	return "", fmt.Sprintf("remote: %s is outside the allowed regions", describe(info))
}

func checkRegion(r config.RemoteRegion, p *job.Posting, lang, padded string) string {
	if len(r.AllowedLanguages) > 0 && lang != "" {
		ok := false
		for _, l := range r.AllowedLanguages {
			if strings.EqualFold(l, lang) {
				ok = true
				break
			}
		}
		if !ok {
			return fmt.Sprintf("%s: language %q not in %v", r.Label(), lang, r.AllowedLanguages)
		}
	}
	if term, ok := blocked(padded, r.BlockTerms); ok {
		return fmt.Sprintf("%s: blocked term %q", r.Label(), term)
	}
	if r.OnlyLargeCompanies && !largeCompany(p, r.LargeCompanyWhitelist) {
		return fmt.Sprintf("%s: %s is not in large_company_whitelist", r.Label(), p.Company)
	}
	return ""
}

// termText normalizes text for block-term matching: "U.S. citizens" ->
// "us citizen".
func termText(s string) string {
	s = strings.NewReplacer("U.S.A.", "USA", "U.S.", "US", "u.s.", "us").Replace(s)
	padded := textutil.Padded(s)
	return strings.ReplaceAll(padded, " citizens ", " citizen ")
}

// blocked matches block terms, also without their parenthetical part and
// without hyphens ("W-2 only (no C2C/contractor)" also matches "W2 only").
func blocked(padded string, terms []string) (string, bool) {
	for _, t := range terms {
		variants := []string{t}
		if i := strings.Index(t, "("); i > 0 {
			variants = append(variants, strings.TrimSpace(t[:i]))
		}
		for _, v := range append([]string(nil), variants...) {
			variants = append(variants, strings.ReplaceAll(v, "-", ""))
		}
		for _, v := range variants {
			if textutil.ContainsPhrase(padded, strings.ReplaceAll(termText(v), " citizens ", " citizen ")) {
				return t, true
			}
		}
	}
	return "", false
}

func largeCompany(p *job.Posting, whitelist []string) bool {
	key := job.CompanyKey(p.Company)
	slug := job.CompanyKey(p.CompanySlug)
	for _, w := range whitelist {
		wk := job.CompanyKey(w)
		if wk == "" {
			continue
		}
		if key == wk || strings.HasPrefix(key, wk) || slug == wk {
			return true
		}
	}
	return false
}

func describe(info geo.Info) string {
	var parts []string
	for c := range info.Countries {
		parts = append(parts, c)
	}
	for r := range info.Regions {
		parts = append(parts, r)
	}
	return strings.Join(textutil.UniqueSorted(parts), "/")
}
