package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

func TestCommandTree(t *testing.T) {
	root := newRootCmd()
	for _, path := range [][]string{{"onboard"}, {"sync-visa-db"}, {"collect"}, {"match"}, {"apply"}, {"requeue"}, {"mark-applied"},
		{"status"}, {"pause"}, {"resume"}, {"launchd", "install"}, {"launchd", "uninstall"}, {"launchd", "print"}} {
		cmd, _, err := root.Find(path)
		if err != nil || cmd.Name() != path[len(path)-1] {
			t.Errorf("subcommand %q is not registered (err: %v)", strings.Join(path, " "), err)
		}
	}
}

func TestVersionFlag(t *testing.T) {
	root := newRootCmd()
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetArgs([]string{"--version"})
	if err := root.ExecuteContext(t.Context()); err != nil {
		t.Fatalf("--version: %v", err)
	}
	if !strings.Contains(out.String(), version) {
		t.Errorf("--version printed %q, want it to contain %q", out.String(), version)
	}
}

// run executes the CLI inside dir and returns stdout.
func run(t *testing.T, dir string, args ...string) (string, error) {
	t.Helper()
	wd, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(wd)
	root := newRootCmd()
	var out, errOut bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&errOut)
	root.SetArgs(args)
	err := root.ExecuteContext(t.Context())
	if testing.Verbose() {
		t.Logf("stderr:\n%s", errOut.String())
	}
	return out.String(), err
}

// project copies the example configs into a temporary project directory.
func project(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "config", "templates"), 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join("..", "..", "config")
	for _, name := range []string{"master_cv", "profile_rules", "qa_memory", "engine"} {
		data, err := os.ReadFile(filepath.Join(src, name+".example.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(dir, "config", name+".example.yaml"), data, 0o644)
	}
	// Never talk to a real local Ollama from the tests (onboard would load
	// the models to measure their memory).
	os.WriteFile(filepath.Join(dir, "config", "engine.yaml"), []byte("llm:\n  base_url: \"http://127.0.0.1:9\"\n"), 0o600)
	return dir
}

func TestOnboardCreatesConfigsAndReportsPlaceholders(t *testing.T) {
	dir := project(t)
	out, err := run(t, dir, "onboard")
	if err != nil {
		t.Fatalf("onboard: %v\n%s", err, out)
	}
	for _, name := range []string{"master_cv.yaml", "profile_rules.yaml", "qa_memory.yaml", "engine.yaml"} {
		if !fileExists(filepath.Join(dir, "config", name)) {
			t.Errorf("%s not created", name)
		}
	}
	if !strings.Contains(out, "Ollama not reachable") {
		t.Errorf("the test engine.yaml points Ollama to a closed port:\n%s", out)
	}
	if !fileExists(filepath.Join(dir, "data", "jobs.db")) {
		t.Error("database not created")
	}
	// The example CV and QA memory still hold placeholders.
	if !strings.Contains(out, "master_cv.yaml") || !strings.Contains(out, "need attention") {
		t.Errorf("onboard output does not flag the placeholder files:\n%s", out)
	}
	// Second run: idempotent, nothing recreated.
	out, err = run(t, dir, "onboard")
	if err != nil || strings.Contains(out, "created ") {
		t.Errorf("second onboard: err=%v\n%s", err, out)
	}
}

func TestStatusOnEmptyDatabase(t *testing.T) {
	dir := project(t)
	if _, err := run(t, dir, "onboard"); err != nil {
		t.Fatal(err)
	}
	out, err := run(t, dir, "status", "--review", "--reset-breakers")
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	for _, want := range []string{"0/20 applications submitted", "no jobs yet", "never collected", "all adapters closed"} {
		if !strings.Contains(out, want) {
			t.Errorf("status output lacks %q:\n%s", want, out)
		}
	}
}

func TestApplyRefusesPlaceholderConfig(t *testing.T) {
	dir := project(t)
	if _, err := run(t, dir, "onboard"); err != nil {
		t.Fatal(err)
	}
	_, err := run(t, dir, "apply", "--dry-run")
	if err == nil || !strings.Contains(err.Error(), "onboard") {
		t.Fatalf("apply with example configs: got %v, want a validation error pointing to onboard", err)
	}
}

func TestLaunchdPrint(t *testing.T) {
	dir := project(t)
	if _, err := run(t, dir, "onboard"); err != nil {
		t.Fatal(err)
	}
	out, err := run(t, dir, "launchd", "print", "--limit", "15")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"<string>com.jobengine.collect</string>", "<string>cycle</string>", "<string>3600s</string>", "<string>15</string>",
		"<string>com.jobengine.apply</string>", "<string>--daemon</string>",
		"<key>KeepAlive</key>", "collect.log", "apply.log",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("plist lacks %q", want)
		}
	}
	if _, err := run(t, dir, "launchd", "print", "--interval", "60"); err == nil {
		t.Error("an interval under 5 minutes must be refused")
	}
}

func TestShellQuote(t *testing.T) {
	if got := shellQuote("/Users/me/it's here/job-engine"); got != `'/Users/me/it'\''s here/job-engine'` {
		t.Errorf("shellQuote = %s", got)
	}
}

func TestAge(t *testing.T) {
	now := mustTime(t, "2026-11-26T12:00:00Z")
	for in, want := range map[string]string{
		"2026-11-26T11:15:00Z": "45m", "2026-11-26T08:48:00Z": "3h12m", "2026-11-24T08:00:00Z": "2d4h",
	} {
		if got := age(now, mustTime(t, in)); got != want {
			t.Errorf("age(%s) = %s, want %s", in, got, want)
		}
	}
}

func mustTime(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestCheckESCO(t *testing.T) {
	dir := t.TempDir()
	csvPath := filepath.Join(dir, "skills_en.csv")
	os.WriteFile(csvPath, []byte("\ufeffconceptType,conceptUri,preferredLabel,altLabels\n"+
		"KnowledgeSkillCompetence,http://data.europa.eu/esco/skill/1,Swift (computer programming),\"Swift\nApple Swift\"\n"+
		"KnowledgeSkillCompetence,http://data.europa.eu/esco/skill/2,accounting,bookkeeping\n"), 0o644)
	for path, want := range map[string]string{
		"":                                "not configured",
		filepath.Join(dir, "missing.csv"): "esco.ec.europa.eu",
		csvPath:                           "2 synonyms added",
	} {
		cmd := &cobra.Command{}
		var out bytes.Buffer
		cmd.SetOut(&out)
		c := &checklist{cmd: cmd}
		checkESCO(c, path, nil)
		if !strings.Contains(out.String(), want) || c.pending != 0 {
			t.Errorf("checkESCO(%q) = %q (pending %d), want it to mention %q", path, out.String(), c.pending, want)
		}
	}
}

func TestWatchFiles(t *testing.T) {
	old := settle
	settle = 0
	defer func() { settle = old }()
	path := filepath.Join(t.TempDir(), "engine.yaml")
	os.WriteFile(path, []byte("a: 1\n"), 0o644)
	changed := watchFiles(path, filepath.Join(t.TempDir(), "missing.yaml"))
	if changed() {
		t.Fatal("nothing changed yet")
	}
	os.WriteFile(path, []byte("a: 22\n"), 0o644)
	if !changed() {
		t.Error("an edited config file must be noticed")
	}
}

func TestCycleRefusesShortIntervals(t *testing.T) {
	dir := project(t)
	if _, err := run(t, dir, "cycle", "--every", "1m"); err == nil || !strings.Contains(err.Error(), "too short") {
		t.Errorf("cycle --every 1m = %v, want a refusal", err)
	}
}
