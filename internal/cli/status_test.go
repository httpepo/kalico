package cli

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/httpepo/kalico/internal/app"
	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/job"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata/")

// statusNow is the fixed clock of the status fixture: 15:00 in São Paulo,
// the timezone of profile_rules.example.yaml.
var statusNow = time.Date(2026, 12, 13, 18, 0, 0, 0, time.UTC)

// statusFixture moves into a new project whose database holds rows for every
// section of status, read at statusNow.
func statusFixture(t *testing.T) *app.App {
	t.Helper()
	dir := project(t)
	rules, err := os.ReadFile(filepath.Join(dir, "config", "profile_rules.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config", "profile_rules.yaml"), rules, 0o644); err != nil {
		t.Fatal(err)
	}
	engine := "llm:\n  base_url: \"http://127.0.0.1:9\"\n  chat_model: \"chat-model\"\n  embedding_model: \"embedding-model\"\n"
	if err := os.WriteFile(filepath.Join(dir, "config", "engine.yaml"), []byte(engine), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	ctx := t.Context()
	a, err := app.Open(ctx, "config", config.Needs{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	a.Store.Now = func() time.Time { return statusNow }

	ago := func(d time.Duration) time.Time { return statusNow.Add(-d) }
	add := func(st job.Status, company, title string, change func(*job.Job)) int64 {
		j := &job.Job{Posting: job.Posting{Source: "lever", ExternalID: company + title, Company: company, Title: title,
			URL: "https://jobs.example.com/" + job.CompanyKey(company), PublishedAt: ago(30 * time.Hour)}, Status: st}
		if change != nil {
			change(j)
		}
		if err := a.Store.InsertJob(ctx, j); err != nil {
			t.Fatal(err)
		}
		return j.ID
	}
	add(job.StatusQueued, "Acme", "Senior iOS Engineer", func(j *job.Job) {
		j.PublishedAt, j.Score, j.Region, j.ApplyURL = ago(2*time.Hour), 0.8123, "EU", "https://jobs.lever.co/acme/1"
	})
	add(job.StatusQueued, "Beta", "iOS Engineer", func(j *job.Job) { j.Score, j.Region = 0.91, "US" })
	add(job.StatusQueued, "Gamma", "Staff Mobile Engineer", func(j *job.Job) {
		j.PublishedAt, j.FirstSeenAt, j.Score, j.Region = time.Time{}, ago(50*time.Hour), 0.7, "LATAM"
	})
	add(job.StatusReviewGeo, "Delta", "Senior iOS Developer", func(j *job.Job) {
		j.Reason = "location: hybrid in Lisbon, relocation not stated"
	})
	add(job.StatusGapPartial, "Epsilon", "Mobile Engineer (React Native)", func(j *job.Job) {
		j.Reason, j.ApplyURL = "gap: React Native 2 years < 4", "https://jobs.ashbyhq.com/epsilon/2"
	})
	qonto := add(job.StatusFailed, "Qonto", "Senior Android Engineer - AI Product", func(j *job.Job) {
		j.Reason = "resume: open data/resumes/Qonto.pdf: no such file or directory"
	})
	zeta := add(job.StatusFailed, "Zeta", "Senior iOS Engineer", func(j *job.Job) {
		j.Reason, j.ResumePath = "unconfirmed after submit: no confirmation after submit", "data/resumes/Zeta_Senior_iOS_Engineer.pdf"
	})
	eta := add(job.StatusSubmitted, "Eta", "iOS Engineer", func(j *job.Job) { j.ResumePath = "data/resumes/Eta_iOS_Engineer.pdf" })
	theta := add(job.StatusConfirmed, "Theta", "Senior iOS Engineer", func(j *job.Job) {
		j.ResumePath = "data/resumes/Theta_Senior_iOS_Engineer.pdf"
	})
	iota := add(job.StatusSubmitted, "Iota", "Mobile Developer", nil)
	add(job.StatusRejected, "Kappa", "Android Engineer", nil)
	add(job.StatusSkippedRules, "Lambda", "Backend Engineer", nil)

	logs := filepath.Join("data", "logs")
	if err := os.MkdirAll(logs, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"failed-job%d-20261212-101500.png", "failed-job%d-20261213-091000.png", "dryrun-job%d-20261211-080000.png",
	} {
		if err := os.WriteFile(filepath.Join(logs, fmt.Sprintf(name, zeta)), []byte("png"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(logs, fmt.Sprintf("failed-job%d0-20261213-120000.png", zeta)), []byte("png"), 0o644); err != nil {
		t.Fatal(err)
	}

	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := a.Store.SQL().ExecContext(ctx, query, args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	exec(`UPDATE jobs SET requeues = 2 WHERE id = ?`, qonto)
	exec(`UPDATE jobs SET requeues = 1 WHERE id = ?`, zeta)
	application := func(jobID int64, channel string, st job.Status, detail string, started time.Duration) {
		exec(`INSERT INTO applications (job_id, channel, status, detail, company_key, started_at, finished_at)
			SELECT id, ?, ?, ?, company_key, ?, ? FROM jobs WHERE id = ?`,
			channel, string(st), detail, ago(started).Unix(), ago(started-time.Minute).Unix(), jobID)
	}
	application(theta, "lever", job.StatusConfirmed, "submitted", 26*time.Hour)
	application(zeta, "lever", job.StatusFailed, "unconfirmed after submit: no confirmation after submit", 5*time.Hour)
	application(eta, "greenhouse", job.StatusSubmitted, "submitted", 3*time.Hour)
	application(iota, job.ChannelManual, job.StatusSubmitted, markedByHand, time.Hour)

	exec(`INSERT INTO source_runs (source, started_at, finished_at, fetched, inserted, error) VALUES (?, ?, ?, ?, ?, ?)`,
		"greenhouse", ago(40*time.Minute).Unix(), ago(35*time.Minute).Unix(), 120, 3, "")
	exec(`INSERT INTO source_runs (source, started_at, finished_at, fetched, inserted, error) VALUES (?, ?, ?, ?, ?, ?)`,
		"himalayas", ago(3*time.Hour).Unix(), ago(3*time.Hour).Unix(), 0, 0, "HTTP 429 Too Many Requests")
	exec(`INSERT INTO adapter_state (adapter, consecutive_failures, paused, paused_at, last_error, updated_at) VALUES
		('ashby', 1, 0, NULL, 'ashby: submit button not found', ?),
		('greenhouse', 0, 0, NULL, '', ?),
		('lever', 3, 1, ?, 'lever: no confirmation after submit', ?)`,
		ago(time.Hour).Unix(), ago(time.Hour).Unix(), ago(2*time.Hour).Unix(), ago(2*time.Hour).Unix())
	exec(`INSERT INTO companies (ats, slug, origin, added_at) VALUES
		('greenhouse', 'acme', 'seed', ?), ('greenhouse', 'eta', 'seed', ?), ('lever', 'zeta', 'commoncrawl', ?)`,
		ago(100*time.Hour).Unix(), ago(100*time.Hour).Unix(), ago(100*time.Hour).Unix())
	exec(`INSERT INTO us_visa_sponsors (company_key, name_norm, name, fiscal_year, approvals, denials) VALUES
		('acme', 'acme', 'Acme Inc', 2025, 12, 1), ('beta', 'beta', 'Beta LLC', 2025, 3, 0)`)
	return a
}

// runStatus prints the status of a with the options and returns the output.
func runStatus(t *testing.T, a *app.App, o statusOptions) []byte {
	t.Helper()
	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetContext(t.Context())
	if err := printStatus(cmd, a, o); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

// golden compares got with testdata/name, or rewrites the file with -update.
func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join(goldenDir, name)
	if *update {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test ./internal/cli -run %s -update)", err, t.Name())
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s changed (go test ./internal/cli -run %s -update rewrites it):\ngot:\n%s\nwant:\n%s", path, t.Name(), got, want)
	}
}

// goldenDir is testdata/ of this package, wherever the test moved to.
var goldenDir = func() string {
	wd, err := os.Getwd()
	if err != nil {
		panic(err)
	}
	return filepath.Join(wd, "testdata")
}()

func TestStatusText(t *testing.T) {
	a := statusFixture(t)
	golden(t, "status.golden.txt", runStatus(t, a, statusOptions{limit: 2, review: true}))
}

// The macOS app decodes this file in its tests too (macos/Tests): both sides
// read the same contract.
func TestStatusJSON(t *testing.T) {
	a := statusFixture(t)
	if err := a.Store.PauseApplying(t.Context()); err != nil {
		t.Fatal(err)
	}
	golden(t, "status.golden.json", runStatus(t, a, statusOptions{limit: 10, json: true}))
}

// On an empty database every list is empty, never null, and stdout holds
// nothing but the JSON (the macOS app decodes it).
func TestStatusJSONOnEmptyDatabase(t *testing.T) {
	dir := project(t)
	out, err := run(t, dir, "status", "--json", "--reset-breakers")
	if err != nil {
		t.Fatal(err)
	}
	var r map[string]any
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatalf("stdout is not one JSON object: %v\n%s", err, out)
	}
	if r["schema"] != float64(1) {
		t.Errorf("schema = %v, want 1", r["schema"])
	}
	for _, key := range []string{"queue", "review", "failed", "applications", "sources", "breakers"} {
		if list, ok := r[key].([]any); !ok || len(list) != 0 {
			t.Errorf("%s = %#v, want an empty list", key, r[key])
		}
	}
	for _, key := range []string{"counts", "boards"} {
		if m, ok := r[key].(map[string]any); !ok || len(m) != 0 {
			t.Errorf("%s = %#v, want an empty object", key, r[key])
		}
	}
}

// pause and resume change what both status outputs report.
func TestPauseAndResumeShowInStatus(t *testing.T) {
	dir := project(t)
	pausedLine := "Applying PAUSED since"
	for _, step := range []struct {
		cmd    string
		paused bool
	}{{"pause", true}, {"pause", true}, {"resume", false}, {"resume", false}} {
		if _, err := run(t, dir, step.cmd); err != nil {
			t.Fatalf("%s: %v", step.cmd, err)
		}
		text, err := run(t, dir, "status")
		if err != nil {
			t.Fatal(err)
		}
		out, err := run(t, dir, "status", "--json")
		if err != nil {
			t.Fatal(err)
		}
		var r struct {
			PausedSince *time.Time `json:"paused_since"`
		}
		if err := json.Unmarshal([]byte(out), &r); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(text, pausedLine) != step.paused || (r.PausedSince != nil) != step.paused {
			t.Errorf("after %s: paused_since %v, text:\n%s", step.cmd, r.PausedSince, text)
		}
	}
}
