package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/httpepo/kalico/internal/job"
)

// A database created before requeues existed gains the column, 0 for every job.
func TestMigrationAddsRequeuesToExistingJobs(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "jobs.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	body, err := migrationFiles.ReadFile("migrations/0001_init.sql")
	if err != nil {
		t.Fatal(err)
	}
	stmts := append(splitStatements(string(body)),
		`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at INTEGER NOT NULL)`,
		`INSERT INTO schema_migrations (version, applied_at) VALUES (1, 0)`,
		`INSERT INTO jobs (source, external_id, title, first_seen_at, last_seen_at, status, updated_at)
			VALUES ('ashby', 'qonto', 'Senior Android Engineer', 0, 0, 'FAILED', 0)`)
	for _, stmt := range stmts {
		if _, err := old.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	old.Close()
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	j, err := s.FindJob(ctx, "ashby", "qonto")
	if err != nil || j == nil || j.Status != job.StatusFailed || j.Requeues != 0 {
		t.Fatalf("job after the migration = %+v, %v", j, err)
	}
}

// Requeue only takes a job in the status it is given: QUEUED and SUBMITTED ones
// stay as they were.
func TestRequeueOnlyMovesJobsInTheGivenStatus(t *testing.T) {
	ctx := context.Background()
	s, _ := newStore(t)
	add := func(id string, st job.Status) *job.Job {
		j := &job.Job{Posting: job.Posting{Source: "ashby", ExternalID: id, Company: "Acme", Title: "iOS Engineer"},
			Status: st, Reason: "why " + id, ResumePath: "data/resumes/" + id + ".pdf"}
		if err := s.InsertJob(ctx, j); err != nil {
			t.Fatal(err)
		}
		return j
	}
	failed := add("failed", job.StatusFailed)
	for want := 1; want <= 2; want++ {
		n, err := s.Requeue(ctx, failed.ID, Requeueing{From: job.StatusFailed, ResumePath: "data/resumes/rebuilt.pdf", Reason: "requeued after: why failed"})
		if err != nil || n != want {
			t.Fatalf("requeue %d = %d, %v", want, n, err)
		}
		got, _ := s.GetJob(ctx, failed.ID)
		if got.Status != job.StatusQueued || got.Requeues != want || got.ResumePath != "data/resumes/rebuilt.pdf" ||
			got.Reason != "requeued after: why failed" {
			t.Errorf("after requeue %d: %s %q requeues=%d resume=%s", want, got.Status, got.Reason, got.Requeues, got.ResumePath)
		}
		if err := s.SetStatus(ctx, failed.ID, job.StatusFailed, "why failed"); err != nil {
			t.Fatal(err)
		}
	}
	held := add("held", job.StatusGapPartial)
	if _, err := s.Requeue(ctx, held.ID, Requeueing{From: job.StatusFailed, ResumePath: "data/resumes/rebuilt.pdf", Reason: "x"}); !errors.Is(err, ErrStatusChanged) {
		t.Errorf("GAP_PARTIAL given as FAILED: Requeue = %v, want ErrStatusChanged", err)
	}
	if n, err := s.Requeue(ctx, held.ID, Requeueing{From: job.StatusGapPartial, ResumePath: "data/resumes/held.pdf", Reason: "requeued after: why held"}); err != nil || n != 1 {
		t.Errorf("GAP_PARTIAL: Requeue = %d, %v", n, err)
	}
	if got, _ := s.GetJob(ctx, held.ID); got.Status != job.StatusQueued || got.ResumePath != "data/resumes/held.pdf" {
		t.Errorf("GAP_PARTIAL after requeue: %s resume=%s", got.Status, got.ResumePath)
	}
	for _, j := range []*job.Job{add("queued", job.StatusQueued), add("submitted", job.StatusSubmitted)} {
		if _, err := s.Requeue(ctx, j.ID, Requeueing{From: job.StatusFailed, ResumePath: "data/resumes/rebuilt.pdf", Reason: "x"}); !errors.Is(err, ErrStatusChanged) {
			t.Errorf("%s: Requeue = %v, want ErrStatusChanged", j.Status, err)
		}
		if err := s.SetStatusFrom(ctx, j.ID, job.StatusFailed, job.StatusSkippedRules, "x"); !errors.Is(err, ErrStatusChanged) {
			t.Errorf("%s: SetStatusFrom = %v, want ErrStatusChanged", j.Status, err)
		}
		got, _ := s.GetJob(ctx, j.ID)
		if got.Status != j.Status || got.Reason != j.Reason || got.ResumePath != j.ResumePath || got.Requeues != 0 {
			t.Errorf("%s changed: %s %q requeues=%d resume=%s", j.Status, got.Status, got.Reason, got.Requeues, got.ResumePath)
		}
	}
	if err := s.SetStatusFrom(ctx, failed.ID, job.StatusFailed, job.StatusSkippedRules, "stack: the title names \"Android\""); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetJob(ctx, failed.ID); got.Status != job.StatusSkippedRules || got.Reason != "stack: the title names \"Android\"" {
		t.Errorf("SetStatusFrom stored %s %q", got.Status, got.Reason)
	}
}

// A database created before reopens existed gains the column, 0 for every job.
func TestMigrationAddsReopensToExistingJobs(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "jobs.db")
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	stmts := []string{`CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, applied_at INTEGER NOT NULL)`}
	for version, name := range []string{"migrations/0001_init.sql", "migrations/0002_requeues.sql"} {
		body, err := migrationFiles.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		stmts = append(append(stmts, splitStatements(string(body))...),
			fmt.Sprintf(`INSERT INTO schema_migrations (version, applied_at) VALUES (%d, 0)`, version+1))
	}
	stmts = append(stmts, `INSERT INTO jobs (source, external_id, title, first_seen_at, last_seen_at, status, updated_at, requeues)
		VALUES ('himalayas', 'eleks', 'Senior iOS Developer', 0, 0, 'REJECTED', 0, 1)`)
	for _, stmt := range stmts {
		if _, err := old.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	old.Close()
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	j, err := s.FindJob(ctx, "himalayas", "eleks")
	if err != nil || j == nil || j.Status != job.StatusRejected || j.Reopens != 0 || j.Requeues != 1 {
		t.Fatalf("job after the migration = %+v, %v", j, err)
	}
}

// ReopenRejected only takes REJECTED jobs: they go back to matching (NEW)
// without their old audit, with one reopen more and their FAILED requeues
// untouched.
func TestReopenRejectedOnlyMovesRejectedJobs(t *testing.T) {
	ctx := context.Background()
	s, _ := newStore(t)
	add := func(id string, st job.Status) *job.Job {
		j := &job.Job{Posting: job.Posting{Source: "himalayas", ExternalID: id, Company: "ELEKS", Title: "Senior iOS Developer"},
			Status: st, Reason: "why " + id, AuditCategory: "REJEITADA", AuditJSON: `{"category":"REJEITADA"}`}
		if err := s.InsertJob(ctx, j); err != nil {
			t.Fatal(err)
		}
		return j
	}
	rejected := add("rejected", job.StatusRejected)
	for want := 1; want <= 2; want++ {
		n, err := s.ReopenRejected(ctx, rejected.ID, Reopening{Reason: "reevaluated: why rejected"})
		if err != nil || n != want {
			t.Fatalf("reopen %d = %d, %v", want, n, err)
		}
		got, _ := s.GetJob(ctx, rejected.ID)
		if got.Status != job.StatusNew || got.Reopens != want || got.Requeues != 0 || got.Reason != "reevaluated: why rejected" ||
			got.AuditCategory != "" || got.AuditJSON != "" {
			t.Errorf("after reopen %d: %s %q reopens=%d requeues=%d audit=%q %q", want, got.Status, got.Reason, got.Reopens,
				got.Requeues, got.AuditCategory, got.AuditJSON)
		}
		if want == 1 {
			if err := s.SetStatus(ctx, rejected.ID, job.StatusRejected, "why rejected"); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := s.ReopenRejected(ctx, rejected.ID, Reopening{Reason: "again"}); !errors.Is(err, ErrStatusChanged) {
		t.Errorf("reopening a NEW job = %v, want ErrStatusChanged", err)
	}
	for _, j := range []*job.Job{add("failed", job.StatusFailed), add("queued", job.StatusQueued)} {
		if _, err := s.ReopenRejected(ctx, j.ID, Reopening{Reason: "x"}); !errors.Is(err, ErrStatusChanged) {
			t.Errorf("%s: ReopenRejected = %v, want ErrStatusChanged", j.Status, err)
		}
		if got, _ := s.GetJob(ctx, j.ID); got.Status != j.Status || got.Reason != j.Reason || got.Reopens != 0 ||
			got.AuditCategory != j.AuditCategory {
			t.Errorf("%s changed: %s %q reopens=%d audit=%q", j.Status, got.Status, got.Reason, got.Reopens, got.AuditCategory)
		}
	}
}
