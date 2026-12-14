package applicator

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/job"
)

// A paused daemon takes no job until applying resumes, and logs the pause and
// the resume once each.
func TestDaemonWaitsWhilePaused(t *testing.T) {
	old := pausePoll
	pausePoll = 10 * time.Millisecond
	defer func() { pausePoll = old }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store := openStore(t)
	// No application channel: the daemon skips it without a browser.
	j := &job.Job{Posting: job.Posting{Source: "himalayas", ExternalID: "x", Company: "Acme", Title: "iOS Engineer",
		URL: "https://himalayas.app/companies/acme/jobs/x", PublishedAt: time.Now()}, Status: job.StatusQueued}
	if err := store.InsertJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	if err := store.PauseApplying(ctx); err != nil {
		t.Fatal(err)
	}
	eng, _ := config.LoadEngine(filepath.Join(t.TempDir(), "none.yaml"))
	var logs bytes.Buffer
	r := &Runner{Store: store, App: eng.Application, FreshHours: 4, Log: slog.New(slog.NewTextHandler(&logs, nil))}
	done := make(chan error, 1)
	go func() { done <- r.Daemon(ctx) }()

	time.Sleep(20 * pausePoll)
	if got, _ := store.GetJob(ctx, j.ID); got.Status != job.StatusQueued {
		t.Fatalf("the paused daemon took the job: %s", got.Status)
	}
	if err := store.ResumeApplying(ctx); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		got, _ := store.GetJob(ctx, j.ID)
		if got.Status != job.StatusQueued {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the daemon did not take the job after resume")
		}
		time.Sleep(pausePoll)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Daemon = %v", err)
	}
	if n := strings.Count(logs.String(), "applying paused"); n != 1 {
		t.Errorf("%d pause lines, want 1:\n%s", n, logs.String())
	}
	if n := strings.Count(logs.String(), "applying resumed"); n != 1 {
		t.Errorf("%d resume lines, want 1:\n%s", n, logs.String())
	}
}
