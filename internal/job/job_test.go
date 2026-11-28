package job

import (
	"strings"
	"testing"
	"time"
)

func TestParseATSURL(t *testing.T) {
	cases := []struct {
		in   string
		want ATSRef
		ok   bool
	}{
		{"https://boards.greenhouse.io/stripe/jobs/123456", ATSRef{ATS: ATSGreenhouse, Slug: "stripe", JobID: "123456"}, true},
		{"https://job-boards.greenhouse.io/figma/jobs/987?gh_src=x", ATSRef{ATS: ATSGreenhouse, Slug: "figma", JobID: "987"}, true},
		{"https://boards.greenhouse.io/embed/job_app?for=acme&token=42", ATSRef{ATS: ATSGreenhouse, Slug: "acme", JobID: "42"}, true},
		{"https://jobs.lever.co/spotify/0b1c-uuid/apply", ATSRef{ATS: ATSLever, Slug: "spotify", JobID: "0b1c-uuid"}, true},
		{"https://jobs.eu.lever.co/acme/uuid", ATSRef{ATS: ATSLever, Slug: "acme", JobID: "uuid", EU: true}, true},
		{"https://job-boards.eu.greenhouse.io/acme/jobs/77", ATSRef{ATS: ATSGreenhouse, Slug: "acme", JobID: "77", EU: true}, true},
		{"https://jobs.ashbyhq.com/ramp/7458d4e9/application", ATSRef{ATS: ATSAshby, Slug: "ramp", JobID: "7458d4e9"}, true},
		{"https://apply.workable.com/huggingface/j/ABC123/", ATSRef{ATS: ATSWorkable, Slug: "huggingface", JobID: "ABC123"}, true},
		{"https://apply.workable.com/j/2EB3D29E9B", ATSRef{ATS: ATSWorkable, Slug: "", JobID: "2EB3D29E9B"}, true},
		{"https://acme.myworkdayjobs.com/en-US/careers/job/123", ATSRef{}, false},
		{"not a url", ATSRef{}, false},
	}
	for _, c := range cases {
		got, ok := ParseATSURL(c.in)
		if ok != c.ok || got != c.want {
			t.Errorf("ParseATSURL(%q) = %+v, %v; want %+v, %v", c.in, got, ok, c.want, c.ok)
		}
	}
	if u := (ATSRef{ATS: ATSLever, Slug: "acme", JobID: "id"}).FormURL(); u != "https://jobs.lever.co/acme/id/apply" {
		t.Errorf("lever FormURL = %q", u)
	}
	if u := (ATSRef{ATS: ATSLever, Slug: "acme", JobID: "id", EU: true}).FormURL(); u != "https://jobs.eu.lever.co/acme/id/apply" {
		t.Errorf("lever EU FormURL = %q", u)
	}
	if u := (ATSRef{ATS: ATSGreenhouse, Slug: "acme", JobID: "7", EU: true}).FormURL(); u != "https://job-boards.eu.greenhouse.io/acme/jobs/7" {
		t.Errorf("greenhouse EU FormURL = %q", u)
	}
}

func TestHostStatus(t *testing.T) {
	if ok, _ := HostStatus("https://jobs.ashbyhq.com/x/y"); !ok {
		t.Error("ashby should be whitelisted")
	}
	if ok, why := HostStatus("https://acme.wd5.myworkdayjobs.com/x"); ok || why != "account wall (Workday)" {
		t.Errorf("workday = %v %q", ok, why)
	}
	if ok, why := HostStatus("https://careers.acme.com/apply"); ok || why != "domain outside the whitelist" {
		t.Errorf("custom = %v %q", ok, why)
	}
}

func TestCompanyNormalization(t *testing.T) {
	cases := map[string]string{
		"Stripe, Inc.":        "stripe",
		"Itaú Unibanco S.A.":  "itauunibanco",
		"Mercado Livre":       "mercadolivre",
		"GOOGLE LLC":          "google",
		"The Walt Disney Co.": "waltdisney",
		"BTG Pactual":         "btgpactual",
		"Nu Pagamentos S.A.":  "nupagamentos",
	}
	for in, want := range cases {
		if got := CompanyKey(in); got != want {
			t.Errorf("CompanyKey(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestParseWorkplace(t *testing.T) {
	cases := map[string]Workplace{"Remote": Remote, "OnSite": OnSite, "Hybrid": Hybrid, "on_site": OnSite, "fully": Remote, "": WorkplaceUnknown, "none": OnSite}
	for in, want := range cases {
		if got := ParseWorkplace(in); got != want {
			t.Errorf("ParseWorkplace(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPublishedTime(t *testing.T) {
	first := time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC)
	precise := Posting{PublishedAt: first.Add(-2 * time.Hour)}
	if got := precise.PublishedTime(first); !got.Equal(first.Add(-2 * time.Hour)) {
		t.Errorf("precise = %v", got)
	}
	dateOnly := Posting{PublishedAt: time.Date(2026, 11, 26, 0, 0, 0, 0, time.UTC), DateOnly: true}
	if got := dateOnly.PublishedTime(first); !got.Equal(first) {
		t.Errorf("date-only should use first seen, got %v", got)
	}
}

func TestApplyChannel(t *testing.T) {
	j := &Job{Posting: Posting{ApplyEmail: "jobs@acme.io", ApplyURL: "https://jobs.lever.co/acme/1/apply"}}
	if ch, _, _ := ApplyChannel(j); ch != ChannelEmail {
		t.Errorf("e-mail must come first, got %q", ch)
	}
	j = &Job{Posting: Posting{URL: "https://remoteok.com/x", ApplyURL: "https://jobs.lever.co/acme/1/apply"}}
	if ch, ref, _ := ApplyChannel(j); ch != ATSLever || ref.Slug != "acme" {
		t.Errorf("lever = %q %+v", ch, ref)
	}
	j = &Job{Posting: Posting{ApplyURL: "https://acme.wd1.myworkdayjobs.com/job/1"}}
	if ch, _, why := ApplyChannel(j); ch != "" || !strings.Contains(why, "Workday") {
		t.Errorf("workday = %q %q", ch, why)
	}
	if ch, _, why := ApplyChannel(&Job{}); ch != "" || why == "" {
		t.Errorf("empty = %q %q", ch, why)
	}
}
