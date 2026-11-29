package rules

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/job"
)

type fakeVisa map[string]int

func (f fakeVisa) VisaApprovals(_ context.Context, company string) (int, bool, error) {
	n, ok := f[job.CompanyKey(company)]
	return n, ok, nil
}

type fixedLang string

func (f fixedLang) Detect(string) string { return string(f) }

func engine(t *testing.T, lang string) (*Engine, time.Time) {
	t.Helper()
	r, err := config.LoadProfileRules(filepath.Join("..", "..", "config", "profile_rules.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 26, 15, 0, 0, 0, r.Freshness.Location())
	return &Engine{Rules: r, Visa: fakeVisa{"stripe": 300}, Lang: fixedLang(lang), Now: func() time.Time { return now }}, now
}

func posting(title, loc string, wp job.Workplace, published time.Time) *job.Posting {
	return &job.Posting{Source: "test", Company: "Acme", Title: title, Location: loc, Workplace: wp,
		Description: "We build iOS apps in Swift and SwiftUI.", PublishedAt: published}
}

func TestEvaluate(t *testing.T) {
	ctx := context.Background()
	e, now := engine(t, "en")
	cases := []struct {
		name   string
		p      *job.Posting
		accept bool
		region string
		reason string
	}{
		{"remote europe", posting("Senior iOS Engineer", "Remote - Europe", job.Remote, now.Add(-time.Hour)), true, "remote:Europe", ""},
		{"remote portugal", posting("iOS Engineer", "Lisbon, Portugal", job.Remote, now.Add(-time.Hour)), true, "remote:Europe", ""},
		{"onsite curitiba", posting("iOS Dev", "Curitiba, PR", job.OnSite, now.Add(-time.Hour)), true, "onsite:Curitiba", ""},
		{"onsite berlin", posting("iOS Dev", "Berlin, Germany", job.OnSite, now.Add(-time.Hour)), false, "", "not an allowed city"},
		{"yesterday", posting("iOS Dev", "Remote - Europe", job.Remote, now.Add(-30*time.Hour)), false, "", "freshness"},
		{"stack", &job.Posting{Title: "Accountant", Location: "Remote", Workplace: job.Remote, Description: "Excel.", PublishedAt: now}, false, "", "stack"},
		{"plain remote", posting("iOS Engineer", "Remote", job.Remote, now.Add(-time.Hour)), true, "remote:unspecified", ""},
		{"worldwide", posting("iOS Engineer", "Anywhere", job.Remote, now.Add(-time.Hour)), true, "remote:Worldwide", ""},
		{"latam not allowed", posting("iOS Engineer", "Remote - LATAM", job.Remote, now.Add(-time.Hour)), false, "", "outside the allowed regions"},
	}
	for _, c := range cases {
		d := e.Evaluate(ctx, c.p, now)
		if d.Accept != c.accept || d.Region != c.region || (c.reason != "" && !strings.Contains(d.Reason, c.reason)) {
			t.Errorf("%s: got accept=%v region=%q reason=%q", c.name, d.Accept, d.Region, d.Reason)
		}
	}
}

func TestOnsiteBlockTermsUnlessSponsorshipOffered(t *testing.T) {
	ctx := context.Background()
	e, now := engine(t, "en")
	sf := func(extra string) *job.Posting {
		p := posting("iOS Engineer", "San Francisco, CA", job.OnSite, now.Add(-time.Hour))
		p.Company = "Stripe"
		p.Description += extra
		return p
	}
	if d := e.Evaluate(ctx, sf(""), now); !d.Accept {
		t.Fatalf("baseline San Francisco job must pass: %+v", d)
	}
	if d := e.Evaluate(ctx, sf(" An active Security Clearance is required."), now); d.Accept || !strings.Contains(d.Reason, "Security Clearance") {
		t.Errorf("clearance without sponsorship: %+v", d)
	}
	if d := e.Evaluate(ctx, sf(" Security Clearance required. Visa sponsorship available."), now); !d.Accept {
		t.Errorf("clearance with sponsorship offered must pass: %+v", d)
	}
}

func TestSalaryFloorByWorkplace(t *testing.T) {
	ctx := context.Background()
	e, now := engine(t, "en")
	withSalary := func(loc string, wp job.Workplace, salary string) *job.Posting {
		p := posting("iOS Engineer", loc, wp, now.Add(-time.Hour))
		p.Company, p.Salary = "Stripe", salary
		return p
	}
	cases := []struct {
		name   string
		p      *job.Posting
		accept bool
	}{
		{"remote euro below", withSalary("Remote - Europe", job.Remote, "€50K - €80K"), false},
		{"remote euro above", withSalary("Remote - Europe", job.Remote, "€75K - €90K"), true},
		{"remote dollar above", withSalary("Remote, US", job.Remote, "$80K - $120K"), true},
		{"remote dollar below", withSalary("Remote, US", job.Remote, "$60K - $80K"), false},
		{"onsite dollar below", withSalary("San Francisco, CA", job.OnSite, "$180K - $250K"), false},
		{"onsite dollar above", withSalary("San Francisco, CA", job.OnSite, "$210K - $250K"), true},
		{"pound has no floor", withSalary("Remote - Europe", job.Remote, "£40K - £50K"), true},
		{"no salary", withSalary("Remote - Europe", job.Remote, ""), true},
	}
	for _, c := range cases {
		d := e.Evaluate(ctx, c.p, now)
		if d.Accept != c.accept || (!c.accept && !strings.Contains(d.Reason, "salary")) {
			t.Errorf("%s: %+v", c.name, d)
		}
	}
}

func TestUSRemoteBlockTermsAndBrazil(t *testing.T) {
	ctx := context.Background()
	e, now := engine(t, "en")
	p := posting("iOS Engineer", "Remote, US", job.Remote, now.Add(-time.Hour))
	p.Description += " Applicants must be U.S. citizens only due to contract requirements."
	if d := e.Evaluate(ctx, p, now); d.Accept || !strings.Contains(d.Reason, "US Citizen Only") {
		t.Errorf("US citizen block: %+v", d)
	}
	p = posting("iOS Engineer", "Remote, US", job.Remote, now.Add(-time.Hour))
	p.Description += " W2 only, no contractors."
	if d := e.Evaluate(ctx, p, now); d.Accept {
		t.Errorf("W-2 block: %+v", d)
	}
	br := posting("Desenvolvedor iOS", "Remoto - Brasil", job.Remote, now.Add(-time.Hour))
	if d := e.Evaluate(ctx, br, now); d.Accept || !strings.Contains(d.Reason, "large_company_whitelist") {
		t.Errorf("small Brazilian company: %+v", d)
	}
	br.Company = "Nubank"
	if d := e.Evaluate(ctx, br, now); !d.Accept || d.Region != "remote:Brazil" {
		t.Errorf("Nubank: %+v", d)
	}
}

func TestUnknownWorkplaceNamingOnlyACountryIsJudgedAsRemote(t *testing.T) {
	ctx := context.Background()
	e, now := engine(t, "pt")
	ifood := posting("iOS Software Engineer Sênior", "Brasil", job.WorkplaceUnknown, now.Add(-time.Hour))
	ifood.Company, ifood.Locations = "iFood", []string{"IFOOD "}
	if d := e.Evaluate(ctx, ifood, now); !d.Accept || d.Region != "remote:Brazil" {
		t.Errorf("country-only location: %+v", d)
	}
	small := posting("iOS Engineer", "Brasil", job.WorkplaceUnknown, now.Add(-time.Hour))
	if d := e.Evaluate(ctx, small, now); d.Accept || !strings.Contains(d.Reason, "large_company_whitelist") {
		t.Errorf("country-only location still follows the remote rules: %+v", d)
	}
	city := posting("iOS Engineer", "São Paulo, Brasil", job.WorkplaceUnknown, now.Add(-time.Hour))
	city.Company = "iFood"
	if d := e.Evaluate(ctx, city, now); d.Accept || !strings.Contains(d.Reason, "not an allowed city") {
		t.Errorf("a city keeps the on-site rules: %+v", d)
	}
}

// Pedro, 29/11/2026: any city of the United States is accepted on-site.
func TestOnsiteCountryWithoutCityAcceptsAnyCity(t *testing.T) {
	ctx := context.Background()
	e, now := engine(t, "en")
	e.Rules.WorkplaceRules.OnsiteOrHybrid.Allowed = append(e.Rules.WorkplaceRules.OnsiteOrHybrid.Allowed,
		config.OnsiteCity{Country: "United States", BlockTerms: []string{"Security Clearance"}})
	seattle := posting("iOS Engineer", "Seattle, WA", job.OnSite, now.Add(-time.Hour))
	if d := e.Evaluate(ctx, seattle, now); !d.Accept || d.Region != "onsite:United States" {
		t.Errorf("Seattle: %+v", d)
	}
	cleared := posting("iOS Engineer", "Austin, TX", job.OnSite, now.Add(-time.Hour))
	cleared.Description += " Active Security Clearance required."
	if d := e.Evaluate(ctx, cleared, now); d.Accept || !strings.Contains(d.Reason, "Security Clearance") {
		t.Errorf("block terms still apply: %+v", d)
	}
	toronto := posting("iOS Engineer", "Toronto, Ontario, Canada", job.OnSite, now.Add(-time.Hour))
	if d := e.Evaluate(ctx, toronto, now); d.Accept {
		t.Errorf("another country passed: %+v", d)
	}
}

func TestOnsiteEntryNeedsCityOrCountry(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "profile_rules.yaml")
	src, err := os.ReadFile(filepath.Join("..", "..", "config", "profile_rules.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	bad := strings.Replace(string(src), "    allowed:\n", "    allowed:\n      - require_visa_sponsorship: false\n", 1)
	if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := config.LoadProfileRules(path); err == nil || !strings.Contains(err.Error(), "city or a country") {
		t.Errorf("an entry without city and country loaded: %v", err)
	}
}

func TestLanguageRules(t *testing.T) {
	ctx := context.Background()
	e, now := engine(t, "de")
	if d := e.Evaluate(ctx, posting("iOS Entwickler", "Remote - Germany", job.Remote, now.Add(-time.Hour)), now); d.Accept {
		t.Errorf("German posting in Europe must be rejected: %+v", d)
	}
	e, _ = engine(t, "pt")
	if d := e.Evaluate(ctx, posting("Desenvolvedor iOS", "Remoto, Portugal", job.Remote, now.Add(-time.Hour)), now); !d.Accept || d.Region != "remote:Portugal" {
		t.Errorf("Portuguese posting in Portugal: %+v", d)
	}
}

func TestSanFranciscoVisa(t *testing.T) {
	ctx := context.Background()
	e, now := engine(t, "en")
	p := posting("iOS Engineer", "San Francisco, CA", job.OnSite, now.Add(-time.Hour))
	if d := e.Evaluate(ctx, p, now); d.Accept {
		t.Errorf("Acme without H-1B history: %+v", d)
	}
	p.Company = "Stripe, Inc."
	if d := e.Evaluate(ctx, p, now); !d.Accept || d.Region != "onsite:San Francisco" {
		t.Errorf("Stripe with H-1B history: %+v", d)
	}
	p.Company = "Acme"
	p.Description += " We offer visa sponsorship and relocation assistance."
	if d := e.Evaluate(ctx, p, now); !d.Accept {
		t.Errorf("JD mention: %+v", d)
	}
	p.Description = "iOS in Swift. Unfortunately we are unable to sponsor visas."
	p.Company = "Stripe"
	if d := e.Evaluate(ctx, p, now); d.Accept || !strings.Contains(d.Reason, "refuses") {
		t.Errorf("explicit refusal must win: %+v", d)
	}
}

func TestFreshness(t *testing.T) {
	ctx := context.Background()
	e, now := engine(t, "en")
	fresh := e.Evaluate(ctx, posting("iOS", "Remote - Europe", job.Remote, now.Add(-2*time.Hour)), now)
	stale := e.Evaluate(ctx, posting("iOS", "Remote - Europe", job.Remote, now.Add(-6*time.Hour)), now)
	if !fresh.Fresh || stale.Fresh || !stale.Accept {
		t.Errorf("fresh=%+v stale=%+v", fresh, stale)
	}
	// date-only posting: dated today, first seen 30 minutes ago -> fresh
	p := posting("iOS", "Remote - Europe", job.Remote, time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC))
	p.DateOnly = true
	if d := e.Evaluate(ctx, p, now.Add(-30*time.Minute)); !d.Accept || !d.Fresh {
		t.Errorf("date-only today: %+v", d)
	}
	p.PublishedAt = time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)
	if d := e.Evaluate(ctx, p, now); d.Accept {
		t.Errorf("date-only last week: %+v", d)
	}
}

// max_age_hours instead of same_day_only: boards that list postings a day
// late still pass, older ones do not.
func TestMaxAgeHours(t *testing.T) {
	ctx := context.Background()
	e, now := engine(t, "en")
	e.Rules.Freshness.SameDayOnly, e.Rules.Freshness.MaxAgeHours = false, 48
	if d := e.Evaluate(ctx, posting("iOS", "Remote - Europe", job.Remote, now.Add(-30*time.Hour)), now); !d.Accept || d.Fresh {
		t.Errorf("30h old within 48h: %+v", d)
	}
	if d := e.Evaluate(ctx, posting("iOS", "Remote - Europe", job.Remote, now.Add(-50*time.Hour)), now); d.Accept ||
		!strings.Contains(d.Reason, "older than 48h") {
		t.Errorf("50h old: %+v", d)
	}
	p := posting("iOS", "Remote - Europe", job.Remote, now.AddDate(0, 0, -2))
	p.DateOnly = true
	if d := e.Evaluate(ctx, p, now.Add(-time.Hour)); !d.Accept {
		t.Errorf("date-only two days ago, first seen an hour ago: %+v", d)
	}
}

// The title must be an iOS/mobile role: a description that merely mentions
// iOS does not make "Senior Android Engineer" or "Product Manager" one.
func TestTitleRules(t *testing.T) {
	ctx := context.Background()
	e, now := engine(t, "en")
	e.Rules.StackRules.TitleMustHaveAny = []string{"iOS", "Swift", "Mobile", "Flutter", "React Native"}
	e.Rules.StackRules.TitleRejectAny = []string{"Android", "Product Manager", "QA"}
	e.Rules.StackRules.TitleKeepAny = []string{"iOS", "Swift", "Cross-platform"}
	for title, keep := range map[string]bool{
		"Senior iOS Engineer":                   true,
		"Software Engineer, Mobile":             true,
		"Senior Mobile Engineer, (iOS/Android)": true,
		"Senior Android Engineer - AI Product":  false,
		"Senior Mobile Engineer (Android)":      false,
		"Senior Product Manager":                false,
		"Product Manager, Mobile":               false,
		"Mobile QA Engineer":                    false,
		"Senior Backend Engineer":               false,
	} {
		d := e.Evaluate(ctx, posting(title, "Remote - Europe", job.Remote, now.Add(-time.Hour)), now)
		if d.Accept != keep {
			t.Errorf("%q: accept=%v (%s), want %v", title, d.Accept, d.Reason, keep)
		}
	}
}

// A FAILED job sent again keeps its chance however long the fix took: every
// rule but the age still applies.
func TestEvaluateIgnoringAge(t *testing.T) {
	ctx := context.Background()
	e, now := engine(t, "en")
	e.Rules.StackRules.TitleMustHaveAny = []string{"iOS", "Swift", "Mobile"}
	e.Rules.StackRules.TitleRejectAny = []string{"Android"}
	lastMonth := now.AddDate(0, -1, 0)
	old := posting("Senior iOS Engineer", "Remote - Europe", job.Remote, lastMonth)
	if d := e.Evaluate(ctx, old, lastMonth); d.Accept || !strings.Contains(d.Reason, "freshness") {
		t.Fatalf("Evaluate keeps the age rule: %+v", d)
	}
	dateOnly := posting("Senior iOS Engineer", "Remote - Europe", job.Remote, lastMonth)
	dateOnly.DateOnly = true
	cases := []struct {
		name   string
		p      *job.Posting
		region string
		reason string
	}{
		{"a month old", old, "remote:Europe", ""},
		{"a month old, date only", dateOnly, "remote:Europe", ""},
		{"title", posting("Senior Android Engineer - AI Product", "Remote - Europe", job.Remote, lastMonth), "", "title"},
		{"city", posting("iOS Dev", "Berlin, Germany", job.OnSite, lastMonth), "", "not an allowed city"},
		{"stack", &job.Posting{Title: "Mobile Accountant", Location: "Remote", Workplace: job.Remote, Description: "Excel.",
			PublishedAt: lastMonth}, "", "stack"},
	}
	for _, c := range cases {
		d := e.EvaluateIgnoringAge(ctx, c.p)
		if d.Accept != (c.reason == "") || d.Region != c.region || !strings.Contains(d.Reason, c.reason) {
			t.Errorf("%s: got accept=%v region=%q reason=%q", c.name, d.Accept, d.Region, d.Reason)
		}
	}
}

func TestLingua(t *testing.T) {
	var l Lingua
	if got := l.Detect("We are looking for a senior iOS engineer to join our mobile team and build great products."); got != "en" {
		t.Errorf("english = %q", got)
	}
	if got := l.Detect("Estamos procurando uma pessoa desenvolvedora iOS para trabalhar com Swift no nosso time de produto."); got != "pt" {
		t.Errorf("portuguese = %q", got)
	}
}
