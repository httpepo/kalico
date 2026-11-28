package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/httpepo/kalico/internal/app"
	"github.com/httpepo/kalico/internal/applicator"
	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/db"
	"github.com/httpepo/kalico/internal/job"
)

func TestRequeueTakesJobIDsOrFailed(t *testing.T) {
	dir := project(t)
	for args, want := range map[string]string{
		"":             "--failed",
		"--failed 307": "--failed",
		"abc":          "not a job id",
		"0":            "not a job id",
	} {
		_, err := run(t, dir, append([]string{"requeue"}, strings.Fields(args)...)...)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("requeue %s = %v, want an error about %q", args, err, want)
		}
	}
}

func TestStatusListsFailedJobs(t *testing.T) {
	dir := project(t)
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(dir, "data", "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range []*job.Job{
		{Posting: job.Posting{Source: "ashby", ExternalID: "q", Company: "Qonto", Title: "Senior Android Engineer - AI Product"},
			Status: job.StatusFailed, Reason: "resume: open data/resumes/Qonto.pdf: no such file or directory"},
		{Posting: job.Posting{Source: "lever", ExternalID: "a", Company: "Acme", Title: "Senior iOS Engineer"},
			Status: job.StatusFailed, Reason: "unconfirmed after submit: no confirmation after submit"},
		{Posting: job.Posting{Source: "lever", ExternalID: "b", Company: "Beta", Title: "iOS Engineer"}, Status: job.StatusQueued},
	} {
		if err := store.InsertJob(ctx, j); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.SQL().Exec(`UPDATE jobs SET requeues = 2 WHERE company = 'Qonto'`); err != nil {
		t.Fatal(err)
	}
	store.Close()
	out, err := run(t, dir, "status")
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	for _, want := range []string{"Failed (2)", "REQUEUES", "Senior Android Engineer", "resume: open data/resumes/Qonto.pdf",
		"unconfirmed after submit", "job-engine requeue <id>"} {
		if !strings.Contains(out, want) {
			t.Errorf("status output lacks %q:\n%s", want, out)
		}
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "Qonto") && !slices.Contains(strings.Fields(line), "2") {
			t.Errorf("the Qonto line does not show its 2 requeues: %q", line)
		}
	}
}

func TestReportRequeued(t *testing.T) {
	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetOut(&out)
	err := reportRequeued(cmd, []applicator.Requeued{
		{JobID: 1, Company: "Acme", Title: "Senior iOS Engineer", Status: job.StatusQueued, Detail: "requeue 1"},
		{JobID: 307, Company: "Qonto", Title: "Senior Android Engineer", Status: job.StatusSkippedRules, Detail: `stack: the title names "Android"`},
		{JobID: 9, Company: "Beta", Title: "iOS Engineer", Status: job.StatusFailed, Err: errors.New("resume: typst failed")},
		{JobID: 99, Err: errors.New("job #99 not found")},
	})
	want := "#1 Acme — Senior iOS Engineer: QUEUED (requeue 1)\n" +
		"#307 Qonto — Senior Android Engineer: SKIPPED_RULES (stack: the title names \"Android\")\n" +
		"#9 Beta — iOS Engineer: not requeued: resume: typst failed\n" +
		"#99: not requeued: job #99 not found\n"
	if out.String() != want {
		t.Errorf("output:\n%s\nwant:\n%s", out.String(), want)
	}
	if err == nil || err.Error() != "2 job(s) not requeued" {
		t.Errorf("error = %v", err)
	}
}

// The apply daemon requeues the FAILED jobs once per build, with the rules,
// resume factory and database of the app.
func TestDaemonStartRequeuesOncePerBuild(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	profile, err := config.LoadProfileRules(filepath.Join("..", "..", "config", "profile_rules.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	eng := config.DefaultEngine()
	eng.Paths.ResumesDir = t.TempDir()
	resume := filepath.Join(eng.Paths.ResumesDir, "Acme_Senior_iOS_Engineer.pdf")
	if err := os.WriteFile(resume, []byte("%PDF-1.7 test"), 0o644); err != nil {
		t.Fatal(err)
	}
	j := &job.Job{Posting: job.Posting{Source: "lever", ExternalID: "x", Company: "Acme", Title: "Senior iOS Engineer",
		Location: "Remote - Europe", Workplace: job.Remote, ApplyURL: "https://jobs.lever.co/acme/x",
		Description: "We are looking for a senior iOS engineer to join our mobile team and build great products with Swift.",
		PublishedAt: time.Now().AddDate(0, -1, 0)}, Status: job.StatusFailed, Reason: "browser: chrome not found", ResumePath: resume}
	if err := store.InsertJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	a := &app.App{Config: &config.Bundle{Dir: t.TempDir(), Engine: eng, Rules: profile,
		CV: &config.MasterCV{Personal: config.Personal{Name: "Ana Souza"}, Skills: []config.Skill{{Name: "Swift"}}}},
		Store: store, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetContext(ctx)
	requeueOnNewBuild(cmd, a)
	if got, _ := store.GetJob(ctx, j.ID); got.Status != job.StatusQueued || !strings.Contains(out.String(), "#1 Acme — Senior iOS Engineer: QUEUED") {
		t.Fatalf("first start: job %s, output %q", got.Status, out.String())
	}
	if err := store.SetStatus(ctx, j.ID, job.StatusFailed, "browser: chrome not found"); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	requeueOnNewBuild(cmd, a)
	if got, _ := store.GetJob(ctx, j.ID); got.Status != job.StatusFailed || out.Len() != 0 {
		t.Errorf("second start of the same build: job %s, output %q", got.Status, out.String())
	}
}

// Each match reevaluates the jobs the gate or the coverage rejected, once per
// content of master_cv.yaml, with the rules and the database of the app.
func TestMatchReevaluatesRejectedJobsOncePerCV(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	profile, err := config.LoadProfileRules(filepath.Join("..", "..", "config", "profile_rules.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	reason := "coverage 60% < 75% (missing XCTest); tversky 0.49"
	j := &job.Job{Posting: job.Posting{Source: "himalayas", ExternalID: "x", Company: "Acme", Title: "Senior iOS Engineer",
		Location: "Remote - Europe", Workplace: job.Remote, URL: "https://himalayas.app/companies/acme/jobs/x",
		Description: "We are looking for a senior iOS engineer to join our mobile team and build great products with Swift.",
		PublishedAt: time.Now().AddDate(0, -1, 0)}, Status: job.StatusRejected, Reason: reason}
	if err := store.InsertJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	cv := &config.MasterCV{Personal: config.Personal{Name: "Ana Souza"}, Skills: []config.Skill{{Name: "Swift"}}, Version: "v1"}
	a := &app.App{Config: &config.Bundle{Dir: t.TempDir(), Engine: config.DefaultEngine(), Rules: profile, CV: cv},
		Store: store, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	cmd := &cobra.Command{}
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetContext(ctx)
	reevaluateOnCVChange(cmd, a)
	if got, _ := store.GetJob(ctx, j.ID); got.Status != job.StatusNew || !strings.Contains(out.String(), "#1 Acme — Senior iOS Engineer: NEW") {
		t.Fatalf("first match of this CV: job %s, output %q", got.Status, out.String())
	}
	if err := store.SetStatus(ctx, j.ID, job.StatusRejected, reason); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	reevaluateOnCVChange(cmd, a)
	if got, _ := store.GetJob(ctx, j.ID); got.Status != job.StatusRejected || out.Len() != 0 {
		t.Errorf("second match of the same CV: job %s, output %q", got.Status, out.String())
	}
	cv.Skills, cv.Version = append(cv.Skills, config.Skill{Name: "XCTest"}), "v2"
	reevaluateOnCVChange(cmd, a)
	if got, _ := store.GetJob(ctx, j.ID); got.Status != job.StatusNew || got.Reopens != 2 {
		t.Errorf("first match of the edited CV: job %s, reopens %d", got.Status, got.Reopens)
	}
}

func TestBuildStampIdentifiesThisBinary(t *testing.T) {
	first, err := buildStamp()
	if err != nil || first == "" {
		t.Fatalf("buildStamp = %q, %v", first, err)
	}
	if again, err := buildStamp(); err != nil || again != first {
		t.Errorf("buildStamp changed without a new binary: %q then %q (%v)", first, again, err)
	}
}
