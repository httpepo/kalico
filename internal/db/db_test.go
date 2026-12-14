package db

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/httpepo/kalico/internal/job"
)

func newStore(t *testing.T) (*Store, *time.Time) {
	t.Helper()
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "data", "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	return s, &now
}

func TestMigrateIsIdempotent(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "jobs.db")
	for i := 0; i < 2; i++ {
		s, err := Open(ctx, path)
		if err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
		s.Close()
	}
}

// The daemon and the cycle open the database at once after a new build: both
// start, and the pending migration runs once.
func TestConcurrentOpensRunAPendingMigrationOnce(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "jobs.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, stmt := range []string{`ALTER TABLE jobs DROP COLUMN requeues`, `DELETE FROM schema_migrations WHERE version = 2`} {
		if _, err := s.SQL().ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	writer, err := s.SQL().BeginTx(ctx, nil)
	if err == nil {
		_, err = writer.ExecContext(ctx, `UPDATE schema_migrations SET applied_at = applied_at`)
	}
	if err != nil {
		t.Fatal(err)
	}
	opened := make(chan error, 2)
	for range 2 {
		go func() {
			other, err := Open(ctx, path)
			if err == nil {
				err = other.Close()
			}
			opened <- err
		}()
	}
	select {
	case err := <-opened:
		t.Fatalf("an open finished while another process was writing: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	if err := writer.Rollback(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := <-opened; err != nil {
			t.Errorf("concurrent open: %v", err)
		}
	}
	var columns, applied int
	if err := s.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('jobs') WHERE name = 'requeues'`).Scan(&columns); err != nil {
		t.Fatal(err)
	}
	if err := s.SQL().QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations WHERE version = 2`).Scan(&applied); err != nil {
		t.Fatal(err)
	}
	if columns != 1 || applied != 1 {
		t.Errorf("requeues columns = %d, version 2 recorded %d times; want 1 and 1", columns, applied)
	}
}

func TestJobLifecycle(t *testing.T) {
	ctx := context.Background()
	s, now := newStore(t)
	j := &job.Job{Posting: job.Posting{Source: "greenhouse", ExternalID: "1", Company: "Acme, Inc.", Title: "iOS Engineer",
		Locations: []string{"Lisbon"}, Countries: []string{"PT"}, Workplace: job.Remote,
		PublishedAt: now.Add(-2 * time.Hour)}, Status: job.StatusNew}
	if err := s.InsertJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	got, err := s.FindJob(ctx, "greenhouse", "1")
	if err != nil || got == nil {
		t.Fatalf("FindJob = %v, %v", got, err)
	}
	if got.CompanyKey != "acme" || got.Countries[0] != "PT" || got.Workplace != job.Remote || !got.PublishedAt.Equal(now.Add(-2*time.Hour)) {
		t.Errorf("round trip = %+v", got)
	}
	if missing, _ := s.FindJob(ctx, "greenhouse", "2"); missing != nil {
		t.Error("expected nil for unknown job")
	}

	// queue ordering: fresh (< 4h) before higher score
	old := &job.Job{Posting: job.Posting{Source: "lever", ExternalID: "a", Company: "Old", Title: "iOS",
		PublishedAt: now.Add(-10 * time.Hour)}, Status: job.StatusQueued, Score: 0.9}
	fresh := &job.Job{Posting: job.Posting{Source: "lever", ExternalID: "b", Company: "Fresh", Title: "iOS",
		PublishedAt: now.Add(-1 * time.Hour)}, Status: job.StatusQueued, Score: 0.1}
	for _, x := range []*job.Job{old, fresh} {
		if err := s.InsertJob(ctx, x); err != nil {
			t.Fatal(err)
		}
	}
	next, err := s.NextQueued(ctx, now.Add(-4*time.Hour), nil)
	if err != nil || next == nil || next.ID != fresh.ID {
		t.Fatalf("NextQueued = %+v, %v; want fresh", next, err)
	}
	next, _ = s.NextQueued(ctx, now.Add(-4*time.Hour), []int64{fresh.ID})
	if next == nil || next.ID != old.ID {
		t.Fatalf("NextQueued excluding fresh = %+v", next)
	}

	// duplicates carry the apply channel over
	dup := &job.Job{Posting: job.Posting{Source: "hackernews", ExternalID: "x", Company: "Acme", Title: "iOS Engineer",
		ApplyEmail: "jobs@acme.com"}, Status: job.StatusNew}
	s.InsertJob(ctx, dup)
	if err := s.MarkDuplicate(ctx, dup, j); err != nil {
		t.Fatal(err)
	}
	canon, _ := s.GetJob(ctx, j.ID)
	d, _ := s.GetJob(ctx, dup.ID)
	if canon.ApplyEmail != "jobs@acme.com" || d.Status != job.StatusDuplicate || d.CanonicalID != j.ID {
		t.Errorf("merge: canon=%+v dup=%+v", canon.ApplyEmail, d)
	}

	counts, _ := s.CountByStatus(ctx)
	if counts[job.StatusQueued] != 2 || counts[job.StatusDuplicate] != 1 {
		t.Errorf("counts = %v", counts)
	}

	if err := s.PutEmbedding(ctx, j.ID, "m", []float32{0.5, -1, 2}); err != nil {
		t.Fatal(err)
	}
	v, ok, err := s.GetEmbedding(ctx, j.ID, "m")
	if err != nil || !ok || len(v) != 3 || v[1] != -1 {
		t.Errorf("embedding = %v %v %v", v, ok, err)
	}
}

func TestApplicationsCapAndCooldown(t *testing.T) {
	ctx := context.Background()
	s, now := newStore(t)
	j := &job.Job{Posting: job.Posting{Source: "ashby", ExternalID: "1", Company: "Ramp", Title: "iOS"}, Status: job.StatusQueued}
	s.InsertJob(ctx, j)
	id, err := s.StartApplication(ctx, j.ID, job.ATSAshby, "ramp")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.FinishApplication(ctx, id, j.ID, job.StatusSubmitted, ""); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.SubmittedSince(ctx, now.Add(-time.Hour)); n != 1 {
		t.Errorf("SubmittedSince = %d", n)
	}
	last, ok, _ := s.LastSubmissionTo(ctx, "ramp")
	if !ok || !last.Equal(*now) {
		t.Errorf("LastSubmissionTo = %v %v", last, ok)
	}
	pending, _ := s.PendingConfirmations(ctx, now.Add(-24*time.Hour))
	if len(pending) != 1 || pending[0].Company != "Ramp" {
		t.Fatalf("pending = %+v", pending)
	}
	s.ConfirmApplication(ctx, id, j.ID)
	if got, _ := s.GetJob(ctx, j.ID); got.Status != job.StatusConfirmed {
		t.Errorf("job status = %s", got.Status)
	}
}

// An application made by hand marks the job SUBMITTED and starts the company
// cooldown, but the daily cap only counts the engine's own submissions.
// SUBMITTED and CONFIRMED jobs cannot be marked again.
func TestMarkAppliedRecordsAnApplicationMadeByHand(t *testing.T) {
	ctx := context.Background()
	s, now := newStore(t)
	add := func(id string, st job.Status) *job.Job {
		j := &job.Job{Posting: job.Posting{Source: "himalayas", ExternalID: id, Company: "WEX Inc.", Title: "Senior Mobile Engineer"},
			Status: st, Reason: "why " + id}
		if err := s.InsertJob(ctx, j); err != nil {
			t.Fatal(err)
		}
		return j
	}
	queued := add("queued", job.StatusQueued)
	if err := s.MarkApplied(ctx, queued.ID, "applied by hand"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.GetJob(ctx, queued.ID); got.Status != job.StatusSubmitted || got.Reason != "applied by hand" {
		t.Errorf("marked job: %s %q", got.Status, got.Reason)
	}
	apps, err := s.RecentApplications(ctx, 10)
	if err != nil || len(apps) != 1 {
		t.Fatalf("applications = %+v, %v", apps, err)
	}
	if a := apps[0]; a.JobID != queued.ID || a.Channel != job.ChannelManual || a.Status != job.StatusSubmitted ||
		a.CompanyKey != "wex" || a.Detail != "applied by hand" || !a.StartedAt.Equal(*now) || !a.FinishedAt.Equal(*now) {
		t.Errorf("application = %+v", a)
	}
	if last, ok, err := s.LastSubmissionTo(ctx, "wex"); err != nil || !ok || !last.Equal(*now) {
		t.Errorf("LastSubmissionTo = %v %v %v; want the manual application (cooldown)", last, ok, err)
	}
	if n, err := s.SubmittedSince(ctx, now.Add(-time.Hour)); err != nil || n != 0 {
		t.Errorf("SubmittedSince = %d, %v; want 0 (the daily cap ignores applications made by hand)", n, err)
	}
	for _, st := range []job.Status{job.StatusNew, job.StatusRejected, job.StatusDuplicate, job.StatusSkippedDomain,
		job.StatusReviewGeo, job.StatusFailed} {
		j := add(string(st), st)
		if err := s.MarkApplied(ctx, j.ID, "applied by hand"); err != nil {
			t.Errorf("%s: MarkApplied = %v", st, err)
		}
		if got, _ := s.GetJob(ctx, j.ID); got.Status != job.StatusSubmitted {
			t.Errorf("%s job marked: %s", st, got.Status)
		}
	}
	marked, _ := s.RecentApplications(ctx, 20)
	for _, j := range []*job.Job{queued, add("confirmed", job.StatusConfirmed)} {
		before, _ := s.GetJob(ctx, j.ID)
		if err := s.MarkApplied(ctx, j.ID, "again"); !errors.Is(err, ErrStatusChanged) {
			t.Errorf("%s: MarkApplied = %v, want ErrStatusChanged", before.Status, err)
		}
		if got, _ := s.GetJob(ctx, j.ID); got.Status != before.Status || got.Reason != before.Reason {
			t.Errorf("%s changed: %s %q", before.Status, got.Status, got.Reason)
		}
	}
	if err := s.MarkApplied(ctx, 9999, "x"); !errors.Is(err, ErrStatusChanged) {
		t.Errorf("unknown job: MarkApplied = %v, want ErrStatusChanged", err)
	}
	if apps, _ := s.RecentApplications(ctx, 20); len(apps) != len(marked) {
		t.Errorf("refused marks recorded applications: %d, want %d", len(apps), len(marked))
	}
}

func TestBoardsAndBreaker(t *testing.T) {
	ctx := context.Background()
	s, now := newStore(t)
	s.AddBoard(ctx, "greenhouse", "seed", OriginConfig)
	s.AddBoard(ctx, "greenhouse", "cold", OriginCommonCrawl)
	s.MarkBoardPolled(ctx, "greenhouse", "cold", PollOK, false)
	s.MarkBoardPolled(ctx, "greenhouse", "seed", PollOK, false)
	boards, _ := s.BoardsToPoll(ctx, "greenhouse", 24*time.Hour, 10)
	if len(boards) != 1 || boards[0].Slug != "seed" {
		t.Errorf("only the seed is due right after polling: %+v", boards)
	}
	*now = now.Add(25 * time.Hour)
	boards, _ = s.BoardsToPoll(ctx, "greenhouse", 24*time.Hour, 10)
	if len(boards) != 2 {
		t.Errorf("cold board due after a day: %+v", boards)
	}
	for i := 0; i < 3; i++ {
		s.MarkBoardPolled(ctx, "greenhouse", "cold", PollNotFound, false)
	}
	if counts, _ := s.BoardCounts(ctx); counts["greenhouse"] != 1 {
		t.Errorf("3 x 404 should deactivate: %v", counts)
	}

	for i := 0; i < 3; i++ {
		st, _ := s.RecordAdapterResult(ctx, "greenhouse", false, "layout changed", 3)
		if (i == 2) != st.Paused {
			t.Errorf("after %d failures paused=%v", i+1, st.Paused)
		}
	}
	st, _ := s.RecordAdapterResult(ctx, "greenhouse", true, "", 3)
	if st.Paused || st.ConsecutiveFailures != 0 {
		t.Errorf("success should reset: %+v", st)
	}
}

func TestVisaSponsors(t *testing.T) {
	ctx := context.Background()
	s, _ := newStore(t)
	n, err := s.ReplaceVisaSponsors(ctx, []VisaSponsor{
		{Name: "STRIPE INC", FiscalYear: 2024, Approvals: 120},
		{Name: "Stripe, Inc.", FiscalYear: 2025, Approvals: 80, Denials: 2},
		{Name: "META PLATFORMS INC", FiscalYear: 2025, Approvals: 3000},
	})
	if err != nil || n != 2 {
		t.Fatalf("ReplaceVisaSponsors = %d, %v", n, err)
	}
	if a, ok, _ := s.VisaApprovals(ctx, "Stripe"); !ok || a != 200 {
		t.Errorf("Stripe = %d %v", a, ok)
	}
	if a, ok, _ := s.VisaApprovals(ctx, "Meta"); !ok || a != 3000 {
		t.Errorf("Meta prefix = %d %v", a, ok)
	}
	if _, ok, _ := s.VisaApprovals(ctx, "Nubank"); ok {
		t.Error("Nubank should not be found")
	}
}

func TestKVAndSourceRuns(t *testing.T) {
	ctx := context.Background()
	s, now := newStore(t)
	s.SetKV(ctx, "k", "v1")
	s.SetKV(ctx, "k", "v2")
	if v, ok, _ := s.GetKV(ctx, "k"); !ok || v != "v2" {
		t.Errorf("kv = %q %v", v, ok)
	}
	id, _ := s.StartSourceRun(ctx, "remotive")
	s.FinishSourceRun(ctx, id, 10, 2, nil)
	if n, _ := s.SourceRunsSince(ctx, "remotive", now.Add(-time.Hour)); n != 1 {
		t.Errorf("runs = %d", n)
	}
	runs, _ := s.LatestSourceRuns(ctx)
	if len(runs) != 1 || runs[0].Inserted != 2 {
		t.Errorf("latest = %+v", runs)
	}
}

// Pausing twice keeps the first time, and resuming twice is harmless.
func TestPauseApplying(t *testing.T) {
	ctx := context.Background()
	s, now := newStore(t)
	if _, paused, err := s.ApplyingPausedSince(ctx); err != nil || paused {
		t.Fatalf("a new database is paused = %v, %v", paused, err)
	}
	first := *now
	for range 2 {
		if err := s.PauseApplying(ctx); err != nil {
			t.Fatal(err)
		}
		*now = now.Add(time.Hour)
	}
	if since, paused, err := s.ApplyingPausedSince(ctx); err != nil || !paused || !since.Equal(first) {
		t.Errorf("after two pauses = %v, %v, %v; want paused since %v", since, paused, err, first)
	}
	for range 2 {
		if err := s.ResumeApplying(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if _, paused, err := s.ApplyingPausedSince(ctx); err != nil || paused {
		t.Errorf("after resume, paused = %v, %v", paused, err)
	}
}
