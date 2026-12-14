package config

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const exampleDir = "../../config"

func TestExampleProfileRulesAndEngineLoad(t *testing.T) {
	r, err := LoadProfileRules(filepath.Join(exampleDir, "profile_rules.example.yaml"))
	if err != nil {
		t.Fatalf("profile_rules.example.yaml: %v", err)
	}
	if r.Freshness.Location().String() != "America/Sao_Paulo" || r.Freshness.IdealMaxAgeHours != 4 {
		t.Errorf("freshness = %+v", r.Freshness)
	}
	if got := len(r.WorkplaceRules.Remote.AllowedRegions); got < 4 {
		t.Errorf("remote regions = %d, want >= 4", got)
	}
	sf := r.WorkplaceRules.OnsiteOrHybrid.Allowed[1]
	if !sf.RequireVisaSponsorship || sf.VisaCheckMode != VisaUSCISOrMention {
		t.Errorf("San Francisco rule = %+v", sf)
	}

	e, err := LoadEngine(filepath.Join(exampleDir, "engine.example.yaml"))
	if err != nil {
		t.Fatalf("engine.example.yaml: %v", err)
	}
	if e.Application.MaxPerDay != 20 || e.Matching.RRFK != 60 || e.Matching.BM25F.TitleWeight != 4 {
		t.Errorf("engine defaults not applied: %+v %+v", e.Application, e.Matching)
	}
	if !e.Sources.Greenhouse.On() || len(e.Sources.Greenhouse.Slugs) == 0 {
		t.Errorf("greenhouse source = %+v", e.Sources.Greenhouse)
	}
}

func TestMissingEngineFileUsesDefaults(t *testing.T) {
	e, err := LoadEngine(filepath.Join(t.TempDir(), "engine.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if e.Paths.Database != "data/jobs.db" || e.Application.CooldownDays != 120 || e.LLM.ChatModel != "gemma-4-26b-a4b-it-4bit" {
		t.Errorf("defaults: %+v %+v", e.Paths, e.Application)
	}
	if e.LLM.BaseURL != "http://127.0.0.1:8000" || e.LLM.EmbeddingModel != "Qwen3-Embedding-0.6B-8bit" || e.LLM.APIKeyEnv != "JOB_ENGINE_LLM_API_KEY" {
		t.Errorf("llm defaults: %+v", e.LLM)
	}
}

func TestExamplesWithPlaceholdersAreRejected(t *testing.T) {
	if _, err := LoadMasterCV(filepath.Join(exampleDir, "master_cv.example.yaml")); err == nil {
		t.Error("master_cv.example.yaml should fail validation until filled in")
	}
	_, err := LoadQAMemory(filepath.Join(exampleDir, "qa_memory.example.yaml"))
	if err == nil || !strings.Contains(err.Error(), "placeholder") {
		t.Errorf("qa_memory.example.yaml: got %v, want placeholder error", err)
	}
}

func TestUnknownKeysFail(t *testing.T) {
	p := filepath.Join(t.TempDir(), "profile_rules.yaml")
	os.WriteFile(p, []byte("freshness:\n  same_day_onyl: true\nstack_rules:\n  must_have_any: [iOS]\n"), 0o600)
	if _, err := LoadProfileRules(p); err == nil || !strings.Contains(err.Error(), "same_day_onyl") {
		t.Errorf("typo should fail, got %v", err)
	}
}

func TestMasterCV(t *testing.T) {
	p := filepath.Join(t.TempDir(), "master_cv.yaml")
	os.WriteFile(p, []byte(`
personal:
  name: "Ana Souza"
  email: "ana@souza.dev"
skills:
  - name: Swift
  - name: Swift Package Manager
    aliases: [SPM]
experience:
  - company: Acme
    title: iOS Engineer
    bullets:
      - "Built the payments flow in SwiftUI."
      - text: "Cut cold start by 40%."
        skills: [Swift]
`), 0o600)
	cv, err := LoadMasterCV(p)
	if err != nil {
		t.Fatal(err)
	}
	if cv.Personal.FirstName != "Ana" || cv.Personal.LastName != "Souza" {
		t.Errorf("name split = %q %q", cv.Personal.FirstName, cv.Personal.LastName)
	}
	if cv.Personal.CurrentCompany != "Acme" || cv.Personal.Headline != "iOS Engineer" || cv.Titles[0] != "iOS Engineer" {
		t.Errorf("derived fields = %+v titles=%v", cv.Personal, cv.Titles)
	}
	b, ok := cv.Bullet("e0b1")
	if !ok || b.Text != "Cut cold start by 40%." || b.Skills[0] != "Swift" {
		t.Errorf("bullet e0b1 = %+v %v", b, ok)
	}
}

// The version of master_cv.yaml is the SHA-256 of the bytes the CV was
// decoded from: any edit of the file is a new version, rewriting the same
// bytes is not.
func TestMasterCVVersionIsTheSHA256OfItsContent(t *testing.T) {
	p := filepath.Join(t.TempDir(), "master_cv.yaml")
	load := func(content string) *MasterCV {
		t.Helper()
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		cv, err := LoadMasterCV(p)
		if err != nil {
			t.Fatal(err)
		}
		return cv
	}
	content := "personal:\n  name: \"Ana Souza\"\n  email: \"ana@souza.dev\"\nskills:\n  - name: Swift\n"
	first := load(content)
	if sum := sha256.Sum256([]byte(content)); first.Version != hex.EncodeToString(sum[:]) {
		t.Errorf("version = %q, want the SHA-256 of the file", first.Version)
	}
	if again := load(content); again.Version != first.Version {
		t.Errorf("same content, new version: %q then %q", first.Version, again.Version)
	}
	if edited := load(content + "# confirmed by Pedro\n"); edited.Version == first.Version {
		t.Error("an edited file kept its version")
	}
}

func TestQALookupPrefersLongestPattern(t *testing.T) {
	q := &QAMemory{Answers: []QAEntry{
		{Patterns: []string{"years of experience"}, Answer: "8"},
		{Patterns: []string{"years of experience with Swift"}, Answer: "7"},
		{Patterns: []string{"sponsorship"}, Answer: "Yes"},
	}}
	cases := map[string]string{
		"How many years of experience with Swift do you have?": "7",
		"Years of experience in software":                      "8",
		"Will you now or in the future require SPONSORSHIP?":   "Yes",
	}
	for question, want := range cases {
		if got, ok := q.Lookup(question); !ok || got != want {
			t.Errorf("Lookup(%q) = %q, %v; want %q", question, got, ok, want)
		}
	}
	if _, ok := q.Lookup("What is your favourite colour?"); ok {
		t.Error("unexpected match")
	}
}

func TestQAAnswersForOneCompany(t *testing.T) {
	path := filepath.Join(t.TempDir(), QAMemoryFile)
	if err := os.WriteFile(path, []byte(`answers:
  - patterns: ["why are you interested in this position"]
    companies: ["Wispr"]
    answer: "The role spans iOS, Apple Watch and CarPlay."
  - patterns: ["why are you interested"]
    answer: "I like building iOS products."
  - patterns: ["sponsorship"]
    answer: "Yes"
`), 0o644); err != nil {
		t.Fatal(err)
	}
	q, err := LoadQAMemory(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name string
		qa   *QAMemory
		want string
	}{
		{"no job", q, "I like building iOS products."},
		{"Wispr Flow", q.For("Wispr Flow"), "The role spans iOS, Apple Watch and CarPlay."},
		{"WISPR FLOW", q.For("WISPR FLOW"), "The role spans iOS, Apple Watch and CarPlay."},
		{"Wisprly", q.For("Wisprly"), "I like building iOS products."},
		{"Acme", q.For("Acme"), "I like building iOS products."},
	} {
		if got, ok := c.qa.Lookup("Why are you interested in this position?"); !ok || got != c.want {
			t.Errorf("%s: Lookup = %q, %v; want %q", c.name, got, ok, c.want)
		}
		if got, ok := c.qa.Lookup("Will you require visa sponsorship?"); !ok || got != "Yes" {
			t.Errorf("%s: the answer for every company = %q, %v", c.name, got, ok)
		}
	}
	var none *QAMemory
	if none.For("Acme") != nil {
		t.Error("a missing qa_memory.yaml gave answers")
	}
}

func TestQAAnswerForTheCompanyWinsATie(t *testing.T) {
	q := &QAMemory{Answers: []QAEntry{
		{Patterns: []string{"why are you interested"}, Answer: "I like building iOS products."},
		{Patterns: []string{"why are you interested"}, Companies: []string{"Wispr"}, Answer: "The role spans iOS and CarPlay."},
	}}
	if got, _ := q.For("Wispr Flow").Lookup("Why are you interested in this role?"); got != "The role spans iOS and CarPlay." {
		t.Errorf("Wispr Flow got %q, want the answer written for it", got)
	}
}

func TestQACompaniesMustNameACompany(t *testing.T) {
	path := filepath.Join(t.TempDir(), QAMemoryFile)
	if err := os.WriteFile(path, []byte(`answers:
  - patterns: ["why are you interested"]
    companies: [" "]
    answer: "The role spans iOS and CarPlay."
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadQAMemory(path); err == nil || !strings.Contains(err.Error(), "empty company") {
		t.Errorf("LoadQAMemory = %v, want an empty company error", err)
	}
}

func TestFreshnessNeedsALimit(t *testing.T) {
	dir := t.TempDir()
	src, err := os.ReadFile(filepath.Join(exampleDir, "profile_rules.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for body, want := range map[string]string{
		"same_day_only: false":                      "set same_day_only or max_age_hours",
		"same_day_only: false\n  max_age_hours: -1": "max_age_hours must be 0 or more",
		"same_day_only: false\n  max_age_hours: 48": "",
	} {
		path := filepath.Join(dir, "profile_rules.yaml")
		os.WriteFile(path, []byte(strings.Replace(string(src), "same_day_only: true", body, 1)), 0o644)
		_, err := LoadProfileRules(path)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%q: err = %v, want %q", body, err, want)
		}
	}
}

func TestAlertDefaults(t *testing.T) {
	e := DefaultEngine()
	if !e.Application.KeepAwakeOn() {
		t.Error("the apply daemon keeps the Mac awake on power by default")
	}
	if !e.Alerts.EmailOn() || !e.Alerts.MacOn() || e.Alerts.RepeatMinutes != 120 {
		t.Errorf("alerts = %+v", e.Alerts)
	}
	off := false
	e.Alerts.Email = &off
	if e.Alerts.EmailOn() {
		t.Error("email: false must turn e-mail alerts off")
	}
}

// Workable answered 429 for hours once asked 600 boards per cycle at 5 req/s:
// it gets its own batch and pace, the other sources keep theirs.
func TestWorkableBatchAndPace(t *testing.T) {
	s := DefaultEngine().Sources
	if got := s.BoardsPerCycle(s.Workable); got != 100 || s.Workable.RatePerSecond != 0.5 {
		t.Errorf("workable = %d boards at %v req/s, want 100 at 0.5", got, s.Workable.RatePerSecond)
	}
	for _, name := range []string{"greenhouse", "lever", "ashby"} {
		a, ok := s.ATS(name)
		if !ok || s.BoardsPerCycle(a) != 600 || a.RatePerSecond != 5 || a.MaxBoardsPerCycle != 0 {
			t.Errorf("%s = %+v, want the global 600 boards at 5 req/s", name, a)
		}
	}
	if b, ok := s.Board("remoteok"); !ok || b.MinIntervalMinutes != 60 {
		t.Errorf("remoteok = %+v, %v", b, ok)
	}
	if _, ok := s.ATS("remoteok"); ok {
		t.Error("remoteok is a job board, not an ATS")
	}
	s.MaxBoardsPerCycle = 50
	if got := s.BoardsPerCycle(s.Workable); got != 50 {
		t.Errorf("sources.max_boards_per_cycle 50 must cap workable too, got %d", got)
	}
	path := filepath.Join(t.TempDir(), "engine.yaml")
	os.WriteFile(path, []byte("sources:\n  workable:\n    max_boards_per_cycle: 40\n    rate_per_second: 0.2\n"), 0o644)
	e, err := LoadEngine(path)
	if err != nil || e.Sources.BoardsPerCycle(e.Sources.Workable) != 40 || e.Sources.Workable.RatePerSecond != 0.2 {
		t.Errorf("workable from engine.yaml = %+v, %v", e.Sources.Workable, err)
	}
}

func TestCooldownBelowDocumentedMinimumFails(t *testing.T) {
	path := filepath.Join(t.TempDir(), "engine.yaml")
	if err := os.WriteFile(path, []byte("application:\n  company_cooldown_days: 30\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadEngine(path); err == nil {
		t.Error("a 30-day cooldown must be refused (documentation §7: 90-180 days)")
	}
}

func TestExampleLLMIsOMLX(t *testing.T) {
	e, err := LoadEngine(filepath.Join(exampleDir, "engine.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if e.LLM.BaseURL != "http://127.0.0.1:8000" || e.LLM.ChatModel != "gemma-4-26b-a4b-it-4bit" || e.LLM.RerankerModel != "" {
		t.Errorf("example llm = %+v", e.LLM)
	}
}

// The Ollama settings are gone: an engine.yaml that still has one must fail
// to load and name it, so the migration to oMLX cannot pass silently.
func TestOllamaSettingsAreRefused(t *testing.T) {
	for _, key := range []string{"num_ctx: 32768", "keep_alive: \"5m\"", "memory_budget_gb: 16", "reranker_url: \"\""} {
		path := filepath.Join(t.TempDir(), "engine.yaml")
		os.WriteFile(path, []byte("llm:\n  "+key+"\n"), 0o644)
		_, err := LoadEngine(path)
		name, _, _ := strings.Cut(key, ":")
		if err == nil || !strings.Contains(err.Error(), name) {
			t.Errorf("%s: err = %v, want a refusal naming it", name, err)
		}
	}
}

func TestLLMAPIKey(t *testing.T) {
	ctx := context.Background()
	t.Setenv("KALICO_TEST_LLM_KEY", "")
	if k, err := (LLM{APIKeyEnv: "KALICO_TEST_LLM_KEY"}).APIKey(ctx); k != "" || err != nil {
		t.Errorf("no key configured: %q, %v; want no key and no error", k, err)
	}
	if k, err := (LLM{APIKeyCommand: "printf ' from-command \\n'"}).APIKey(ctx); k != "from-command" || err != nil {
		t.Errorf("command: %q, %v", k, err)
	}
	t.Setenv("KALICO_TEST_LLM_KEY", "from-env")
	if k, _ := (LLM{APIKeyEnv: "KALICO_TEST_LLM_KEY", APIKeyCommand: "echo from-command"}).APIKey(ctx); k != "from-env" {
		t.Errorf("the environment variable must win, got %q", k)
	}
	if _, err := (LLM{APIKeyCommand: "exit 44"}).APIKey(ctx); err == nil || !strings.Contains(err.Error(), "llm.api_key_command") {
		t.Errorf("failing command: err = %v", err)
	}
}

// Pedro, 29/11/2026: one place decides which floor a job gets, for the
// salary filter and for the salary expectation answers.
func TestSalaryFloorFor(t *testing.T) {
	f := SalaryFloor{Remote: map[string]float64{"USD": 72000}, Onsite: map[string]float64{"USD": 200000, "GBP": 70000}}
	cases := []struct {
		region, currency string
		want             float64
		ok               bool
	}{
		{"remote:United States", "USD", 72000, true},
		{"onsite:San Francisco", "USD", 200000, true},
		{"onsite:London", "GBP", 70000, true},
		{"remote:Europe", "GBP", 0, false},
		{"onsite:London", "CHF", 0, false},
	}
	for _, c := range cases {
		if got, ok := f.For(c.region, c.currency); got != c.want || ok != c.ok {
			t.Errorf("For(%q, %q) = %v %v, want %v %v", c.region, c.currency, got, ok, c.want, c.ok)
		}
	}
}

// Pedro, 29/11/2026: the apps he published go on the resume as projects.
func TestMasterCVProjects(t *testing.T) {
	base := `
personal:
  name: "Ana Souza"
  email: "ana@souza.dev"
skills:
  - name: Swift
projects:
`
	write := func(projects string) string {
		p := filepath.Join(t.TempDir(), "master_cv.yaml")
		os.WriteFile(p, []byte(base+projects), 0o600)
		return p
	}
	cv, err := LoadMasterCV(write(`  - name: "Chrono Wrist"
    role: "Developer"
    platforms: ["watchOS", "iOS"]
    url: "https://apps.apple.com/us/app/chrono-wrist/id6756188383"
    summary: "Apple Watch timer for study and training sets."
    skills: ["watchOS", "Objective-C"]
`))
	if err != nil {
		t.Fatal(err)
	}
	if len(cv.Projects) != 1 || cv.Projects[0].Platforms[0] != "watchOS" || cv.Projects[0].Skills[1] != "Objective-C" {
		t.Errorf("projects = %+v", cv.Projects)
	}
	for name, bad := range map[string]string{
		"no summary":     "  - name: \"Trinkit\"\n",
		"no name":        "  - summary: \"A collector's app.\"\n",
		"plain http url": "  - name: \"Trinkit\"\n    summary: \"A collector's app.\"\n    url: \"http://example.org\"\n",
	} {
		if _, err := LoadMasterCV(write(bad)); err == nil {
			t.Errorf("%s: loaded", name)
		}
	}
}

func TestResumeDefaults(t *testing.T) {
	if got := DefaultEngine().Resume.MaxProjects; got != 3 {
		t.Errorf("resume.max_projects = %d, want 3", got)
	}
}
