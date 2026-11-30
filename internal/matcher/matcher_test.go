package matcher

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/db"
	"github.com/httpepo/kalico/internal/job"
	"github.com/httpepo/kalico/internal/llm"
)

func testCV() *config.MasterCV {
	return &config.MasterCV{
		Personal: config.Personal{Name: "Ana Souza", Headline: "Senior iOS Engineer", Location: "Curitiba, Brazil"},
		Titles:   []string{"Senior iOS Engineer"},
		Skills: []config.Skill{{Name: "Swift"}, {Name: "SwiftUI"}, {Name: "UIKit"}, {Name: "Combine"},
			{Name: "Concurrency", Aliases: []string{"async/await"}}, {Name: "Swift Package Manager", Aliases: []string{"SPM"}},
			{Name: "XCTest"}, {Name: "REST"}},
		Experience: []config.Experience{{Company: "Acme", Title: "Senior iOS Engineer", Bullets: []config.Bullet{
			{ID: "e0b0", Text: "Built the checkout in SwiftUI with Core Data."}}}},
	}
}

func TestOntology(t *testing.T) {
	o := NewOntology(testCV())
	got := o.Extract("We use Swift Package Manager (SPM), Swift and SwiftUI. Combine knowledge; combine skills with async/await.")
	if got["Swift Package Manager"] != 2 || got["Swift"] != 1 || got["SwiftUI"] != 1 || got["Combine"] != 1 || got["Swift Concurrency"] != 1 {
		t.Errorf("Extract = %v", got)
	}
	if c, ok := o.Canonical("Concurrency"); !ok || c != "Swift Concurrency" {
		t.Errorf("CV alias should map onto the built-in canonical, got %q %v", c, ok)
	}
	cand := CandidateSkills(o, testCV())
	for _, s := range []string{"iOS", "Core Data", "Swift Concurrency", "Combine"} {
		if !cand[s] {
			t.Errorf("candidate skills miss %s: %v", s, cand)
		}
	}
	// AppKit <-> macOS (documentation §3): either one satisfies the other.
	cv := testCV()
	cv.Skills = append(cv.Skills, config.Skill{Name: "AppKit"})
	if cand := CandidateSkills(NewOntology(cv), cv); !cand["macOS"] || !cand["AppKit"] {
		t.Errorf("AppKit should also count as macOS: %v", cand)
	}
	if cand := CandidateSkills(o, testCV()); cand["macOS"] {
		t.Error("macOS must not appear without AppKit or macOS in the CV")
	}
	// Ordinary words only count as skills when written as the name.
	got = o.Extract("A solid foundation in CS, cursor-based pagination and a dry run. We use Foundation, Cursor and DRY code.")
	if got["Foundation"] != 1 || got["Cursor"] != 1 || got["DRY"] != 1 {
		t.Errorf("case-sensitive names: %v", got)
	}
}

func TestTverskyAndCoverage(t *testing.T) {
	c := map[string]bool{"Swift": true, "SwiftUI": true, "UIKit": true, "Combine": true, "XCTest": true}
	r := map[string]bool{"Swift": true, "SwiftUI": true, "GraphQL": true}
	// 2 / (2 + 0.1*3 + 0.9*1) = 2/3.2
	if got := Tversky(c, r, 0.1, 0.9); math.Abs(got-0.625) > 1e-9 {
		t.Errorf("Tversky = %v", got)
	}
	cov, missing := Coverage(c, map[string]float64{"Swift": 2, "SwiftUI": 1, "GraphQL": 1})
	if math.Abs(cov-0.75) > 1e-9 || len(missing) != 1 || missing[0] != "GraphQL" {
		t.Errorf("Coverage = %v %v", cov, missing)
	}
	if cov, _ := Coverage(c, nil); cov != 1 {
		t.Errorf("empty requirements coverage = %v", cov)
	}
	if got := RRF(60, []int{1, 2}, []int{2, 1}); math.Abs(got[0]-(1.0/61+1.0/62)) > 1e-12 {
		t.Errorf("RRF = %v", got)
	}
}

func TestNegativeGate(t *testing.T) {
	o := NewOntology(testCV())
	cand := CandidateSkills(o, testCV())
	terms := []string{"React Native", "Flutter", "Kotlin"}
	rn := &job.Job{Posting: job.Posting{Title: "Senior React Native Engineer", Description: "iOS and Android."}}
	if why, gated := NegativeGate(o, rn, cand, terms); !gated || !strings.Contains(why, "React Native") {
		t.Errorf("RN title: %q %v", why, gated)
	}
	kotlinPlus := &job.Job{Posting: job.Posting{Title: "iOS Engineer",
		Description: "Requirements\n- 5 years of Swift\nNice to have\n- Kotlin"}}
	if _, gated := NegativeGate(o, kotlinPlus, cand, terms); gated {
		t.Error("Kotlin as nice-to-have must not gate")
	}
	kotlinMust := &job.Job{Posting: job.Posting{Title: "Mobile Engineer", Requirements: "- Swift and Kotlin in production"}}
	if _, gated := NegativeGate(o, kotlinMust, cand, terms); !gated {
		t.Error("Kotlin as a requirement must gate")
	}
}

func TestBM25FPrefersRealIOSRoles(t *testing.T) {
	jobs := []*job.Job{
		{Posting: job.Posting{Title: "Backend Engineer", Description: "Go services. Collaborate with the iOS team on APIs.",
			CompanyInfo: "We love Swift and SwiftUI apps."}},
		{Posting: job.Posting{Title: "Senior iOS Engineer", Requirements: "- Swift, SwiftUI, Combine",
			Description: "Build our iOS app in Swift and SwiftUI."}},
	}
	w := config.BM25FSettings{TitleWeight: 4, RequirementsWeight: 2, BodyWeight: 1, CompanyWeight: 0.3, K1: 1.2, B: 0.75}
	s := BM25F(jobs, []string{"iOS", "Swift", "SwiftUI", "Combine"}, w)
	if !(s[1] > s[0]) {
		t.Errorf("iOS role should outrank backend role: %v", s)
	}
	if r := Ranks(s); r[1] != 1 || r[0] != 2 {
		t.Errorf("ranks = %v", r)
	}
}

func TestDuplicateGroups(t *testing.T) {
	desc := "We are hiring a senior iOS engineer to build our banking app with Swift and SwiftUI. " +
		"You will own features end to end, from design reviews with product managers to shipping releases every week. " +
		"Our stack includes Combine, Core Data, modular architecture with Swift Package Manager and extensive XCTest coverage. " +
		"You will mentor engineers, improve app performance, accessibility and reliability for millions of customers. " +
		"Requirements include five years of professional iOS development and strong communication skills in English."
	jobs := []*job.Job{
		{ID: 1, Posting: job.Posting{Source: "remoteok", Company: "Acme", Title: "Senior iOS Engineer", Description: desc}},
		{ID: 2, Posting: job.Posting{Source: "greenhouse", ATS: "greenhouse", Company: "Acme Inc.", Title: "Sr. iOS Engineer",
			Description: desc + " Apply now.", ApplyURL: "https://boards.greenhouse.io/embed/job_app?for=acme&token=2"}},
		{ID: 3, Posting: job.Posting{Source: "himalayas", Company: "Other", Title: "Android Engineer", Description: "Kotlin and Compose all day long."}},
		{ID: 4, Posting: job.Posting{Source: "hackernews", Company: "Zeta", Title: "iOS Dev", Description: "short"}},
		{ID: 5, Posting: job.Posting{Source: "jobicy", Company: "Zeta, Inc.", Title: "iOS Dev", Description: "different text entirely"}},
	}
	groups := DuplicateGroups(jobs, 0.8)
	if len(groups) != 2 {
		t.Fatalf("groups = %d", len(groups))
	}
	ids := func(g []*job.Job) string {
		var s []string
		for _, j := range g {
			s = append(s, string(rune('0'+j.ID)))
		}
		return strings.Join(s, ",")
	}
	if !(strings.Contains(ids(groups[0]), "1") && strings.Contains(ids(groups[0]), "2")) {
		t.Errorf("minhash group = %s", ids(groups[0]))
	}
	if canonicalRank(jobs[1]) <= canonicalRank(jobs[0]) {
		t.Error("the Greenhouse posting (direct ATS URL) must be canonical")
	}
}

// fakeLLM approves jobs whose title contains "iOS" and invents nothing.
type fakeLLM struct{ verdicts map[string]Verdict }

func (f *fakeLLM) TwoStep(_ context.Context, _, prompt string, _ json.RawMessage, out any) (string, error) {
	for title, v := range f.verdicts {
		if strings.Contains(prompt, "Title: "+title+"\n") {
			b, _ := json.Marshal(v)
			return "analysis of " + title, json.Unmarshal(b, out)
		}
	}
	b, _ := json.Marshal(Verdict{Category: Rejeitada, Confidence: 1})
	return "no", json.Unmarshal(b, out)
}

func (f *fakeLLM) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		out[i] = []float32{float32(strings.Count(t, "Swift")), 1}
	}
	return out, nil
}

func (f *fakeLLM) Rerank(context.Context, string, []string) ([]float64, error) {
	return nil, llm.ErrNoReranker
}

type fakeResume struct{ built []int64 }

func (f *fakeResume) Build(_ context.Context, j *job.Job, _ *Verdict) (string, error) {
	f.built = append(f.built, j.ID)
	return "data/resumes/x.pdf", nil
}

func TestPipeline(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now()
	store.Now = func() time.Time { return now }
	rules, err := config.LoadProfileRules(filepath.Join("..", "..", "config", "profile_rules.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	add := func(title, req string, age time.Duration) *job.Job {
		j := &job.Job{Posting: job.Posting{Source: "greenhouse", ExternalID: title, Company: "Co " + title, Title: title,
			Requirements: req, Description: "Swift iOS app. " + req, PublishedAt: now.Add(-age),
			ApplyURL: "https://boards.greenhouse.io/embed/job_app?for=co&token=" + strings.ReplaceAll(title, " ", "")}, Status: job.StatusNew}
		if err := store.InsertJob(ctx, j); err != nil {
			t.Fatal(err)
		}
		return j
	}
	good := add("Senior iOS Engineer", "- Swift, SwiftUI, Combine, XCTest", time.Hour)
	geoJob := add("iOS Engineer US", "- Swift, UIKit", 2*time.Hour)
	rn := add("React Native Developer", "- React Native, TypeScript", time.Hour)
	gap := add("iOS Platform Engineer", "- Swift, GraphQL, Bazel, Terraform, Rust", time.Hour)
	stale := add("Old iOS Engineer", "- Swift", 30*time.Hour)
	workday := add("Staff iOS Engineer", "- Swift, SwiftUI", time.Hour)
	workday.ApplyURL = "https://acme.wd5.myworkdayjobs.com/en-US/careers/job/123"
	if _, err := store.SQL().ExecContext(ctx, `UPDATE jobs SET apply_url = ? WHERE id = ?`, workday.ApplyURL, workday.ID); err != nil {
		t.Fatal(err)
	}

	fake := &fakeLLM{verdicts: map[string]Verdict{
		"Senior iOS Engineer": {Category: AltaAderencia, Confidence: 0.95, EvidenceSkills: []string{"Swift", "SwiftUI", "Combine"}},
		"iOS Engineer US":     {Category: AltaAderencia, Confidence: 0.9, EvidenceSkills: []string{"Swift"}, GeoConcern: true},
	}}
	resume := &fakeResume{}
	eng, _ := config.LoadEngine(filepath.Join(t.TempDir(), "none.yaml"))
	m := &Matcher{Store: store, CV: testCV(), Rules: rules, Settings: eng.Matching, Application: eng.Application,
		LLM: fake, EmbedModel: "test", Resume: resume}
	res, err := m.Run(ctx, 20)
	if err != nil {
		t.Fatal(err)
	}
	if res.Stale != 1 || res.Gated != 1 || res.Rejected != 1 || res.NoChannel != 1 || res.Queued != 1 || res.ReviewGeo != 1 || !res.DenseUsed {
		t.Errorf("result = %+v", res)
	}
	check := func(j *job.Job, want job.Status) {
		got, _ := store.GetJob(ctx, j.ID)
		if got.Status != want {
			t.Errorf("%s: status %s, want %s (%s)", j.Title, got.Status, want, got.Reason)
		}
	}
	check(good, job.StatusQueued)
	check(geoJob, job.StatusReviewGeo)
	check(rn, job.StatusRejected)
	check(gap, job.StatusRejected)
	check(stale, job.StatusSkippedRules)
	check(workday, job.StatusSkippedDomain)
	if len(resume.built) != 1 || resume.built[0] != good.ID {
		t.Errorf("resumes built for %v", resume.built)
	}
	g, _ := store.GetJob(ctx, good.ID)
	if g.ResumePath == "" || g.AuditCategory != AltaAderencia || g.Score <= 0 {
		t.Errorf("queued job = %+v", g)
	}
}

// Pedro, 29/11/2026: a strong match whose only doubt is the location or the
// work authorization is applied to when the posting is in English, hoping for
// visa sponsorship.
func TestGeoReviewInEnglishIsApplied(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now()
	store.Now = func() time.Time { return now }
	rules, err := config.LoadProfileRules(filepath.Join("..", "..", "config", "profile_rules.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	rules.GeoReview.ApplyLanguages = []string{"en"}
	add := func(title, lang string) *job.Job {
		j := &job.Job{Posting: job.Posting{Source: "greenhouse", ExternalID: title, Company: "Co " + title, Title: title,
			Requirements: "- Swift, UIKit", Description: "Swift iOS app. - Swift, UIKit", PublishedAt: now.Add(-time.Hour),
			ApplyURL: "https://boards.greenhouse.io/embed/job_app?for=co&token=" + strings.ReplaceAll(title, " ", "")},
			Language: lang, Status: job.StatusNew}
		if err := store.InsertJob(ctx, j); err != nil {
			t.Fatal(err)
		}
		return j
	}
	english := add("iOS Engineer Toronto", "en")
	german := add("iOS Entwickler Berlin", "de")
	geo := Verdict{Category: RevisaoManualGeo, Confidence: 0.9, EvidenceSkills: []string{"Swift"}}
	fake := &fakeLLM{verdicts: map[string]Verdict{"iOS Engineer Toronto": geo, "iOS Entwickler Berlin": geo}}
	resume := &fakeResume{}
	eng, _ := config.LoadEngine(filepath.Join(t.TempDir(), "none.yaml"))
	m := &Matcher{Store: store, CV: testCV(), Rules: rules, Settings: eng.Matching, Application: eng.Application,
		LLM: fake, EmbedModel: "test", Resume: resume}
	res, err := m.Run(ctx, 20)
	if err != nil {
		t.Fatal(err)
	}
	if res.Queued != 1 || res.ReviewGeo != 1 {
		t.Errorf("result = %+v", res)
	}
	if got, _ := store.GetJob(ctx, english.ID); got.Status != job.StatusQueued || got.ResumePath == "" ||
		got.AuditCategory != RevisaoManualGeo || !strings.HasPrefix(got.Reason, geoReviewAppliedPrefix) {
		t.Errorf("English geo review = %s %q", got.Status, got.Reason)
	}
	if got, _ := store.GetJob(ctx, german.ID); got.Status != job.StatusReviewGeo {
		t.Errorf("German geo review = %s %q", got.Status, got.Reason)
	}
}

type promptRecorder struct {
	fakeLLM
	prompts []string
}

func (p *promptRecorder) TwoStep(ctx context.Context, system, prompt string, schema json.RawMessage, out any) (string, error) {
	p.prompts = append(p.prompts, prompt)
	return p.fakeLLM.TwoStep(ctx, system, prompt, schema, out)
}

// Pedro, 29/11/2026: requirements he does not care about (WebSockets, Sentry,
// conversational UX…) never count as gaps, neither in the coverage nor for
// the auditor, and never discard a job by themselves.
func TestIgnoredGapsNeitherLowerTheCoverageNorReachTheAuditorAsGaps(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now()
	store.Now = func() time.Time { return now }
	rules, err := config.LoadProfileRules(filepath.Join("..", "..", "config", "profile_rules.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	rules.IgnoredGaps = []string{"WebSockets", "Sentry", "Conversational UX"}
	j := &job.Job{Posting: job.Posting{Source: "greenhouse", ExternalID: "ws", Company: "Co", Title: "iOS Engineer",
		Requirements: "- Swift, SwiftUI, WebSockets, Sentry", Description: "Swift iOS app. - Swift, SwiftUI, WebSockets, Sentry",
		PublishedAt: now.Add(-time.Hour), ApplyURL: "https://boards.greenhouse.io/embed/job_app?for=co&token=1"},
		Language: "en", Status: job.StatusNew}
	if err := store.InsertJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	llm := &promptRecorder{fakeLLM: fakeLLM{verdicts: map[string]Verdict{
		"iOS Engineer": {Category: AltaAderencia, Confidence: 0.95, EvidenceSkills: []string{"Swift"}}}}}
	eng, _ := config.LoadEngine(filepath.Join(t.TempDir(), "none.yaml"))
	m := &Matcher{Store: store, CV: testCV(), Rules: rules, Settings: eng.Matching, Application: eng.Application,
		LLM: llm, EmbedModel: "test", Resume: &fakeResume{}}
	if _, err := m.Run(ctx, 20); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.GetJob(ctx, j.ID); got.Status != job.StatusQueued {
		t.Errorf("status = %s (%s)", got.Status, got.Reason)
	}
	if len(llm.prompts) != 1 || !strings.Contains(llm.prompts[0], "WebSockets, Sentry, Conversational UX") {
		t.Errorf("the auditor was not told to ignore them: %q", llm.prompts)
	}
}

// A job sent again (FAILED requeued, REJECTED reopened) is matched whatever
// its age, and a reopened job still below the coverage is REJECTED again with
// the new reason; the others still go stale.
func TestPipelineIgnoresTheAgeOfJobsSentAgain(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	rules, err := config.LoadProfileRules(filepath.Join("..", "..", "config", "profile_rules.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	add := func(title, company, req, desc, counter string) *job.Job {
		j := &job.Job{Posting: job.Posting{Source: "greenhouse", ExternalID: title, Company: company, Title: title,
			Requirements: req, Description: desc, PublishedAt: time.Now().AddDate(0, 0, -10),
			ApplyURL: "https://boards.greenhouse.io/embed/job_app?for=" + strings.ToLower(company) + "&token=1"}, Status: job.StatusNew}
		if err := store.InsertJob(ctx, j); err != nil {
			t.Fatal(err)
		}
		if counter != "" {
			if _, err := store.SQL().ExecContext(ctx, `UPDATE jobs SET `+counter+` = 1 WHERE id = ?`, j.ID); err != nil {
				t.Fatal(err)
			}
		}
		return j
	}
	old := add("Senior iOS Engineer", "Payfast", "- Swift, SwiftUI, Combine", "Payments app for small shops.", "")
	requeued := add("Staff iOS Engineer", "Maplane", "- Swift, UIKit, XCTest", "Routing and offline maps for drivers.", "requeues")
	reopened := add("Lead iOS Engineer", "Tunely", "- Swift, SwiftUI, REST", "Music lessons booked from the phone.", "reopens")
	gap := add("Principal iOS Engineer", "Ledgerly", "- Swift, GraphQL, Bazel, Terraform, Rust", "Ledger tools for accountants.", "reopens")
	fake := &fakeLLM{verdicts: map[string]Verdict{
		"Staff iOS Engineer": {Category: AltaAderencia, Confidence: 0.95, EvidenceSkills: []string{"Swift", "UIKit", "XCTest"}},
		"Lead iOS Engineer":  {Category: AltaAderencia, Confidence: 0.95, EvidenceSkills: []string{"Swift", "SwiftUI", "REST"}},
	}}
	eng, _ := config.LoadEngine(filepath.Join(t.TempDir(), "none.yaml"))
	m := &Matcher{Store: store, CV: testCV(), Rules: rules, Settings: eng.Matching, Application: eng.Application,
		LLM: fake, EmbedModel: "test", Resume: &fakeResume{}}
	res, err := m.Run(ctx, 20)
	if err != nil {
		t.Fatal(err)
	}
	if res.Stale != 1 || res.Rejected != 1 || res.Queued != 2 {
		t.Errorf("result = %+v", res)
	}
	if got, _ := store.GetJob(ctx, old.ID); got.Status != job.StatusSkippedRules || !strings.Contains(got.Reason, "stale") {
		t.Errorf("10-day-old job: %s %q, want stale", got.Status, got.Reason)
	}
	for _, j := range []*job.Job{requeued, reopened} {
		if got, _ := store.GetJob(ctx, j.ID); got.Status != job.StatusQueued {
			t.Errorf("10-day-old %s sent again: %s %q, want QUEUED", j.Title, got.Status, got.Reason)
		}
	}
	if got, _ := store.GetJob(ctx, gap.ID); got.Status != job.StatusRejected || !RejectedBySkills(got) ||
		!strings.Contains(got.Reason, "missing Bazel, GraphQL, Rust, Terraform") {
		t.Errorf("reopened job still below the coverage: %s %q, want REJECTED with the new reason", got.Status, got.Reason)
	}
}

// The daily capacity of the match counts the engine's applications only.
func TestCapacityIgnoresApplicationsMadeByHand(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	rules, err := config.LoadProfileRules(filepath.Join("..", "..", "config", "profile_rules.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var jobs []*job.Job
	for _, company := range []string{"Acme", "Beta"} {
		j := &job.Job{Posting: job.Posting{Source: "lever", ExternalID: company, Company: company, Title: "iOS Engineer"},
			Status: job.StatusQueued}
		if err := store.InsertJob(ctx, j); err != nil {
			t.Fatal(err)
		}
		jobs = append(jobs, j)
	}
	app, err := store.StartApplication(ctx, jobs[0].ID, job.ATSLever, "acme")
	if err == nil {
		err = store.FinishApplication(ctx, app, jobs[0].ID, job.StatusSubmitted, "confirmed on page")
	}
	if err == nil {
		err = store.MarkApplied(ctx, jobs[1].ID, "applied by hand")
	}
	if err != nil {
		t.Fatal(err)
	}
	eng, _ := config.LoadEngine(filepath.Join(t.TempDir(), "none.yaml"))
	m := &Matcher{Store: store, Rules: rules, Application: eng.Application}
	if free, err := m.capacity(ctx, 0); err != nil || free != eng.Application.MaxPerDay-1 {
		t.Errorf("capacity = %d, %v; want %d (one application by the engine, one by hand)", free, err, eng.Application.MaxPerDay-1)
	}
}

// The negative gate and the coverage depend on master_cv.yaml, so a new CV
// may lift them; the auditor's REJEITADA is not reopened by a new CV, even
// when its text reads like a coverage reason.
func TestRejectedBySkillsMeansTheGateOrTheCoverage(t *testing.T) {
	ont := NewOntology(testCV())
	rn := &job.Job{Posting: job.Posting{Title: "React Native Developer", Requirements: "- React Native"}}
	gate, gated := NegativeGate(ont, rn, CandidateSkills(ont, testCV()), []string{"React Native"})
	if !gated {
		t.Fatal("the React Native job passed the gate")
	}
	coverage := lowCoverageReason(0.6, 0.75, []string{"Fastlane", "XCTest"}, 0.49)
	if coverage != "coverage 60% < 75% (missing Fastlane, XCTest); tversky 0.49" {
		t.Errorf("coverage reason = %q", coverage)
	}
	for _, c := range []struct {
		j    job.Job
		want bool
	}{
		{job.Job{Status: job.StatusRejected, Reason: gate}, true},
		{job.Job{Status: job.StatusRejected, Reason: coverage}, true},
		{job.Job{Status: job.StatusRejected, Reason: coverage, AuditCategory: AltaAderencia}, true},
		{job.Job{Status: job.StatusRejected, Reason: coverage, AuditCategory: Rejeitada}, false},
		{job.Job{Status: job.StatusRejected, Reason: "The candidate lacks Android experience.", AuditCategory: Rejeitada}, false},
		{job.Job{Status: job.StatusSkippedRules, Reason: "stale: older than 48h before matching"}, false},
		{job.Job{Status: job.StatusFailed, Reason: coverage}, false},
	} {
		if got := RejectedBySkills(&c.j); got != c.want {
			t.Errorf("RejectedBySkills(%s %q, audit %q) = %v, want %v", c.j.Status, c.j.Reason, c.j.AuditCategory, got, c.want)
		}
	}
}

func TestAuditorValidation(t *testing.T) {
	a := &Auditor{CV: testCV(), Ontology: NewOntology(testCV()), MinConfidence: 0.8}
	v := &Verdict{Category: AltaAderencia, Confidence: 0.9, EvidenceSkills: []string{"Swift", "iOS development", "5 years of experience"}}
	a.validate(v)
	if v.Category != AltaAderencia {
		t.Errorf("valid evidence overridden: %+v", v)
	}
	v = &Verdict{Category: AltaAderencia, Confidence: 0.9, EvidenceSkills: []string{"Swift", "Kotlin"}}
	a.validate(v)
	if v.Category != GapParcial || !strings.Contains(v.Overridden, "Kotlin") {
		t.Errorf("invented skill: %+v", v)
	}
	v = &Verdict{Category: AltaAderencia, Confidence: 0.5}
	a.validate(v)
	if v.Category != GapParcial {
		t.Errorf("low confidence: %+v", v)
	}
	if StatusFor(RevisaoManualGeo) != job.StatusReviewGeo || StatusFor("x") != job.StatusRejected {
		t.Error("StatusFor")
	}
}

// ESCO v1.2.1 (§3): only concepts whose preferred label names a known skill
// contribute synonyms, so umbrella concepts that list a skill next to other
// products or methods never turn those into synonyms (zero false positives),
// and labels learned from one concept never pull in another.
func TestLoadESCOSynonymsOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "skills_en.csv")
	data := "\ufeffconceptType,conceptUri,skillType,reuseLevel,preferredLabel,altLabels\n" +
		"KnowledgeSkillCompetence,u1,knowledge,sector-specific,Swift (computer programming),\"Swift\nswift programming paradigms\"\n" +
		"KnowledgeSkillCompetence,u2,knowledge,cross-sector,tools for software configuration management,\"Git\nCFEngine\nRundeck\"\n" +
		"KnowledgeSkillCompetence,u3,knowledge,cross-sector,ICT project management methodologies,\"Scrum\nPRINCE2\"\n" +
		"KnowledgeSkillCompetence,u4,knowledge,cross-sector,machine learning,\"ML\nsupervised learning\"\n" +
		"KnowledgeSkillCompetence,u5,knowledge,sector-specific,ML (computer programming),\"ML systems\nStandard ML\"\n"
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	o := NewOntology(testCV())
	n, err := o.LoadESCO(path)
	if err != nil {
		t.Fatal(err)
	}
	if n != 4 {
		t.Errorf("LoadESCO added %d synonyms, want 4", n)
	}
	for label, want := range map[string]string{
		"Swift (computer programming)": "Swift", "swift programming paradigms": "Swift",
		"ML": "Machine Learning", "supervised learning": "Machine Learning",
	} {
		if c, ok := o.Canonical(label); !ok || c != want {
			t.Errorf("Canonical(%q) = %q %v, want %q", label, c, ok, want)
		}
	}
	for _, label := range []string{"CFEngine", "Rundeck", "PRINCE2", "tools for software configuration management", "ML systems", "Standard ML"} {
		if c, ok := o.Canonical(label); ok {
			t.Errorf("%q must not become a synonym (got %q)", label, c)
		}
	}
	if got := o.Extract("Experience with CFEngine, Rundeck and PRINCE2"); len(got) != 0 {
		t.Errorf("umbrella labels matched skills: %v", got)
	}
}

// noteResume records a tailoring note in the verdict, as resume.Builder does.
type noteResume struct{ fakeResume }

func (n *noteResume) Build(ctx context.Context, j *job.Job, v *Verdict) (string, error) {
	if v != nil {
		v.ResumeNotes = append(v.ResumeNotes, "the job asks for Rust, which master_cv.yaml does not list")
	}
	return n.fakeResume.Build(ctx, j, v)
}

// The tailoring notes reach the stored audit, so the application report can
// list them (the audit is saved after the resume is built).
func TestTailoringNotesAreStoredWithTheAudit(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now()
	store.Now = func() time.Time { return now }
	rules, err := config.LoadProfileRules(filepath.Join("..", "..", "config", "profile_rules.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	j := &job.Job{Posting: job.Posting{Source: "greenhouse", ExternalID: "n", Company: "Co", Title: "Senior iOS Engineer",
		Requirements: "- Swift, SwiftUI", Description: "Swift iOS app. - Swift, SwiftUI", PublishedAt: now.Add(-time.Hour),
		ApplyURL: "https://boards.greenhouse.io/embed/job_app?for=co&token=1"}, Status: job.StatusNew}
	if err := store.InsertJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	llm := &fakeLLM{verdicts: map[string]Verdict{"Senior iOS Engineer": {Category: AltaAderencia, Confidence: 0.95, EvidenceSkills: []string{"Swift"}}}}
	eng, _ := config.LoadEngine(filepath.Join(t.TempDir(), "none.yaml"))
	m := &Matcher{Store: store, CV: testCV(), Rules: rules, Settings: eng.Matching, Application: eng.Application,
		LLM: llm, EmbedModel: "test", Resume: &noteResume{}}
	if _, err := m.Run(ctx, 20); err != nil {
		t.Fatal(err)
	}
	got, _ := store.GetJob(ctx, j.ID)
	var v Verdict
	if err := json.Unmarshal([]byte(got.AuditJSON), &v); err != nil || len(v.ResumeNotes) != 1 || !strings.Contains(v.ResumeNotes[0], "Rust") {
		t.Errorf("stored audit = %s (%v)", got.AuditJSON, err)
	}
}
