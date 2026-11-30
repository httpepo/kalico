package applicator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/db"
	"github.com/httpepo/kalico/internal/job"
	"github.com/httpepo/kalico/internal/matcher"
	"github.com/httpepo/kalico/internal/rules"
)

type fakeBuilder struct {
	dir     string
	err     error
	cv      string
	note    string
	built   []int64
	onBuild func()
}

func (b *fakeBuilder) Build(_ context.Context, j *job.Job, v *matcher.Verdict) (string, error) {
	b.built = append(b.built, j.ID)
	if b.onBuild != nil {
		b.onBuild()
	}
	if b.err != nil {
		return "", b.err
	}
	if v != nil {
		v.ResumeCV = b.cv
		if b.note != "" {
			v.ResumeNotes = append(v.ResumeNotes, b.note)
		}
	}
	path := filepath.Join(b.dir, fmt.Sprintf("Rebuilt_%d.pdf", j.ID))
	return path, os.WriteFile(path, []byte("%PDF-1.7 rebuilt"), 0o644)
}

func openStore(t *testing.T) *db.Store {
	t.Helper()
	store, err := db.Open(context.Background(), filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return store
}

func newRequeuer(t *testing.T) (*Requeuer, *db.Store, *fakeBuilder) {
	t.Helper()
	profile, err := config.LoadProfileRules(filepath.Join("..", "..", "config", "profile_rules.example.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	profile.StackRules.TitleMustHaveAny = []string{"iOS", "Swift", "Mobile"}
	profile.StackRules.TitleRejectAny = []string{"Android"}
	store := openStore(t)
	resumes := t.TempDir()
	b := &fakeBuilder{dir: resumes}
	q := &Requeuer{Store: store, Rules: &rules.Engine{Rules: profile, Now: time.Now}, Ontology: matcher.NewOntology(testCV()),
		CV: testCV(), Resume: b, ResumesDir: resumes}
	return q, store, b
}

// failedJob stores a FAILED job, posted a month ago, that the rules accept
// apart from its title, with a usable resume.
func failedJob(t *testing.T, q *Requeuer, title, reason string) *job.Job {
	t.Helper()
	slug := strings.ReplaceAll(strings.ToLower(title), " ", "-")
	resume := filepath.Join(q.ResumesDir, slug+".pdf")
	writeFile(t, resume)
	j := &job.Job{Posting: job.Posting{Source: "lever", ExternalID: slug, Company: "Acme", Title: title,
		Location: "Remote - Europe", Workplace: job.Remote, Description: "We build iOS apps in Swift and SwiftUI.",
		ApplyURL: "https://jobs.lever.co/acme/" + slug, PublishedAt: time.Now().AddDate(0, -1, 0)},
		Status: job.StatusFailed, Reason: reason, ResumePath: resume}
	if err := q.Store.InsertJob(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	return j
}

func stored(t *testing.T, store *db.Store, id int64) *job.Job {
	t.Helper()
	j, err := store.GetJob(context.Background(), id)
	if err != nil || j == nil {
		t.Fatalf("job #%d: %v", id, err)
	}
	return j
}

// rejectedJob stores a job REJECTED for reason (audit: the auditor's
// category, if any), posted a month ago, that the rules accept apart from its
// title.
func rejectedJob(t *testing.T, q *Requeuer, title, reason, audit string) *job.Job {
	t.Helper()
	slug := strings.ReplaceAll(strings.ToLower(title), " ", "-")
	j := &job.Job{Posting: job.Posting{Source: "himalayas", ExternalID: slug, Company: "Acme", Title: title,
		Location: "Remote - Europe", Workplace: job.Remote, Description: "We build iOS apps in Swift and SwiftUI.",
		URL: "https://himalayas.app/companies/acme/jobs/" + slug, PublishedAt: time.Now().AddDate(0, -1, 0)},
		Status: job.StatusRejected, Reason: reason, AuditCategory: audit}
	if err := q.Store.InsertJob(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	return j
}

type englishOnly struct{}

func (englishOnly) Detect(string) string { return "en" }

// A reopened job takes the language and region of the new evaluation: jobs
// stored without a language never met geo_review.apply_languages (Paired,
// 29/11/2026).
func TestReopenedJobTakesTheNewLanguageAndRegion(t *testing.T) {
	ctx := context.Background()
	q, store, _ := newRequeuer(t)
	q.Rules.Lang = englishOnly{}
	j := rejectedJob(t, q, "Senior iOS Engineer", "geo review", "REVISAO_MANUAL_GEO")
	if got := q.RequeueIDs(ctx, []int64{j.ID}); got[0].Status != job.StatusNew {
		t.Fatalf("requeue = %+v", got[0])
	}
	if after := stored(t, store, j.ID); after.Language != "en" || after.Region != "remote:Europe" {
		t.Errorf("language = %q, region = %q", after.Language, after.Region)
	}
}

func TestRequeueRefusesJobsInOtherStatuses(t *testing.T) {
	ctx := context.Background()
	q, store, b := newRequeuer(t)
	j := failedJob(t, q, "Senior iOS Engineer", "browser: chrome not found")
	for _, st := range []job.Status{job.StatusQueued, job.StatusSubmitted, job.StatusSkippedRules, job.StatusSkippedCaptcha} {
		if err := store.SetStatus(ctx, j.ID, st, "as it was"); err != nil {
			t.Fatal(err)
		}
		got := q.RequeueIDs(ctx, []int64{j.ID})
		after := stored(t, store, j.ID)
		if len(got) != 1 || got[0].Err == nil || after.Status != st || after.Reason != "as it was" || after.Requeues != 0 {
			t.Errorf("%s: requeue = %+v; job is %s %q, requeues %d", st, got, after.Status, after.Reason, after.Requeues)
		}
	}
	if got := q.RequeueIDs(ctx, []int64{9999}); len(got) != 1 || got[0].Err == nil {
		t.Errorf("unknown job: %+v", got)
	}
	if len(b.built) != 0 {
		t.Errorf("resumes built for %v", b.built)
	}
}

func TestRequeueSkipsJobsTheRulesNowRefuse(t *testing.T) {
	ctx := context.Background()
	q, store, b := newRequeuer(t)
	android := failedJob(t, q, "Senior Android Engineer - AI Product", "resume: open Qonto.pdf: no such file or directory")
	flutter := failedJob(t, q, "Senior Mobile Engineer (Flutter)", "no application form found on the page")
	reviewed := heldJob(t, q, "Senior Android Engineer, Payments", job.StatusGapPartial)
	got := q.RequeueIDs(ctx, []int64{android.ID, flutter.ID, reviewed.ID})
	for i, c := range []struct {
		j    *job.Job
		want string
	}{{android, "title"}, {flutter, "negative gate"}, {reviewed, "title"}} {
		after := stored(t, store, c.j.ID)
		if got[i].Err != nil || got[i].Status != job.StatusSkippedRules || after.Status != job.StatusSkippedRules ||
			!strings.Contains(after.Reason, c.want) || after.Requeues != 0 {
			t.Errorf("%s: requeue = %+v; job is %s %q, requeues %d; want SKIPPED_RULES (%s)", c.j.Title, got[i],
				after.Status, after.Reason, after.Requeues, c.want)
		}
	}
	if len(b.built) != 0 {
		t.Errorf("resumes built for refused jobs: %v", b.built)
	}
}

func heldJob(t *testing.T, q *Requeuer, title string, st job.Status) *job.Job {
	t.Helper()
	j := failedJob(t, q, title, "")
	j.Status, j.Reason = st, "held: "+string(st)
	if err := q.Store.SetStatus(context.Background(), j.ID, j.Status, j.Reason); err != nil {
		t.Fatal(err)
	}
	return j
}

func TestRequeueSendsJobsHeldForReviewOrAnswers(t *testing.T) {
	ctx := context.Background()
	q, store, b := newRequeuer(t)
	var held []*job.Job
	var ids []int64
	for _, st := range []job.Status{job.StatusGapPartial, job.StatusReviewGeo, job.StatusSkippedTextareas, job.StatusSkippedLowConfidence} {
		j := heldJob(t, q, "iOS Engineer "+strings.ToLower(string(st)), st)
		held, ids = append(held, j), append(ids, j.ID)
	}
	if _, err := store.SQL().Exec(`UPDATE jobs SET resume_path = '' WHERE id = ?`, held[0].ID); err != nil {
		t.Fatal(err)
	}
	got := q.RequeueIDs(ctx, ids)
	for i, j := range held {
		after := stored(t, store, j.ID)
		if got[i].Err != nil || got[i].Status != job.StatusQueued || after.Status != job.StatusQueued || after.Requeues != 1 ||
			!strings.Contains(after.Reason, j.Reason) {
			t.Errorf("%s: requeue = %+v; job is %s %q, requeues %d", j.Status, got[i], after.Status, after.Reason, after.Requeues)
		}
		if c := checkResumeFile(after.ResumePath, q.ResumesDir); !c.OK() {
			t.Errorf("%s: queued with an unusable resume: %+v", j.Status, c)
		}
	}
	if fmt.Sprint(b.built) != fmt.Sprint([]int64{held[0].ID}) {
		t.Errorf("resumes built for %v, want the job held for review only", b.built)
	}
}

func TestRequeueFailedLeavesHeldJobsAlone(t *testing.T) {
	ctx := context.Background()
	q, store, _ := newRequeuer(t)
	reviewed := heldJob(t, q, "Senior iOS Engineer", job.StatusGapPartial)
	if got, err := q.RequeueFailed(ctx); err != nil || len(got) != 0 {
		t.Fatalf("RequeueFailed = %+v, %v", got, err)
	}
	if after := stored(t, store, reviewed.ID); after.Status != job.StatusGapPartial {
		t.Errorf("job is %s, want it left %s", after.Status, job.StatusGapPartial)
	}
}

func TestRequeueCompilesTheMissingResumeAndIgnoresAge(t *testing.T) {
	ctx := context.Background()
	q, store, b := newRequeuer(t)
	moved := failedJob(t, q, "Senior iOS Engineer", "resume: open senior-ios-engineer.pdf: no such file or directory")
	if err := os.Rename(moved.ResumePath, filepath.Join(q.ResumesDir, "held.pdf")); err != nil {
		t.Fatal(err)
	}
	never := failedJob(t, q, "iOS Engineer", "no compiled resume")
	if _, err := store.SQL().Exec(`UPDATE jobs SET resume_path = '' WHERE id = ?`, never.ID); err != nil {
		t.Fatal(err)
	}
	usable := failedJob(t, q, "Mobile Engineer, iOS", "navigate: timeout")
	got := q.RequeueIDs(ctx, []int64{moved.ID, never.ID, usable.ID})
	for i, j := range []*job.Job{moved, never, usable} {
		after := stored(t, store, j.ID)
		if got[i].Err != nil || got[i].Status != job.StatusQueued || after.Status != job.StatusQueued || after.Requeues != 1 {
			t.Fatalf("%s: requeue = %+v; job is %s, requeues %d", j.Title, got[i], after.Status, after.Requeues)
		}
		if c := checkResumeFile(after.ResumePath, q.ResumesDir); !c.OK() {
			t.Errorf("%s: queued with an unusable resume: %+v", j.Title, c)
		}
		if !strings.Contains(after.Reason, j.Reason) {
			t.Errorf("%s: reason %q lost the failure %q", j.Title, after.Reason, j.Reason)
		}
	}
	if fmt.Sprint(b.built) != fmt.Sprint([]int64{moved.ID, never.ID}) {
		t.Errorf("resumes built for %v, want the missing ones only", b.built)
	}
	if after := stored(t, store, usable.ID); after.ResumePath != usable.ResumePath {
		t.Errorf("a usable resume was replaced: %s", after.ResumePath)
	}
}

func TestRequeueLeavesTheJobFailedWhenTheResumeCannotBeBuilt(t *testing.T) {
	ctx := context.Background()
	q, store, b := newRequeuer(t)
	b.err = errors.New("typst: executable file not found in $PATH")
	j := failedJob(t, q, "Senior iOS Engineer", "resume: open x.pdf: no such file or directory")
	if err := os.Remove(j.ResumePath); err != nil {
		t.Fatal(err)
	}
	got := q.RequeueIDs(ctx, []int64{j.ID})
	after := stored(t, store, j.ID)
	if len(got) != 1 || got[0].Err == nil || !strings.Contains(got[0].Err.Error(), "typst") {
		t.Errorf("requeue = %+v, want the build error", got)
	}
	if after.Status != job.StatusFailed || after.Reason != j.Reason || after.Requeues != 0 {
		t.Errorf("job is %s %q, requeues %d; want it untouched", after.Status, after.Reason, after.Requeues)
	}
}

// --failed (and the daemon after a new build) leaves to a person the jobs
// that may have reached the company and those requeued RequeueLimit times;
// requeue <id> still sends them.
func TestRequeueFailedLeavesUnconfirmedAndWornJobsToAPerson(t *testing.T) {
	ctx := context.Background()
	q, store, _ := newRequeuer(t)
	fresh := failedJob(t, q, "Senior iOS Engineer", "browser: chrome not found")
	unconfirmed := failedJob(t, q, "iOS Engineer", unconfirmedPrefix+"no confirmation after submit")
	worn := failedJob(t, q, "Mobile Engineer, iOS", "no application form found on the page")
	last := failedJob(t, q, "Senior Mobile Engineer, iOS", "navigate: timeout")
	for j, n := range map[*job.Job]int{worn: RequeueLimit, last: RequeueLimit - 1} {
		if _, err := store.SQL().Exec(`UPDATE jobs SET requeues = ? WHERE id = ?`, n, j.ID); err != nil {
			t.Fatal(err)
		}
	}
	got, err := q.RequeueFailed(ctx)
	if err != nil || len(got) != 4 {
		t.Fatalf("RequeueFailed = %+v, %v", got, err)
	}
	want := map[int64]struct {
		status   job.Status
		requeues int
	}{fresh.ID: {job.StatusQueued, 1}, unconfirmed.ID: {job.StatusFailed, 0}, worn.ID: {job.StatusFailed, RequeueLimit},
		last.ID: {job.StatusQueued, RequeueLimit}}
	for _, r := range got {
		after := stored(t, store, r.JobID)
		if w := want[r.JobID]; r.Err != nil || r.Status != w.status || after.Status != w.status || after.Requeues != w.requeues {
			t.Errorf("#%d %s: requeue = %+v; job is %s, requeues %d; want %s, %d", r.JobID, after.Title, r, after.Status,
				after.Requeues, w.status, w.requeues)
		}
		if r.Status == job.StatusFailed && r.Detail == "" {
			t.Errorf("#%d: left FAILED without saying why", r.JobID)
		}
	}
	if err := store.SetStatus(ctx, last.ID, job.StatusFailed, "navigate: timeout"); err != nil {
		t.Fatal(err)
	}
	if _, err := q.RequeueFailed(ctx); err != nil {
		t.Fatal(err)
	}
	if after := stored(t, store, last.ID); after.Status != job.StatusFailed || after.Requeues != RequeueLimit {
		t.Errorf("after its last requeue the job is %s with %d requeues; want it left FAILED", after.Status, after.Requeues)
	}
	for _, r := range q.RequeueIDs(ctx, []int64{unconfirmed.ID, worn.ID}) {
		if after := stored(t, store, r.JobID); r.Err != nil || after.Status != job.StatusQueued {
			t.Errorf("requeue %d by id = %+v; job is %s", r.JobID, r, after.Status)
		}
	}
	if after := stored(t, store, worn.ID); after.Requeues != RequeueLimit+1 {
		t.Errorf("requeues = %d, want %d", after.Requeues, RequeueLimit+1)
	}
}

func TestRequeueOncePerBuild(t *testing.T) {
	ctx := context.Background()
	q, store, _ := newRequeuer(t)
	j := failedJob(t, q, "Senior iOS Engineer", "browser: chrome not found")
	if got, err := q.OncePerBuild(ctx, "build 1"); err != nil || len(got) != 1 || got[0].Status != job.StatusQueued {
		t.Fatalf("first start of build 1 = %+v, %v", got, err)
	}
	if err := store.SetStatus(ctx, j.ID, job.StatusFailed, "browser: chrome not found"); err != nil {
		t.Fatal(err)
	}
	if got, err := q.OncePerBuild(ctx, "build 1"); err != nil || len(got) != 0 {
		t.Errorf("second start of build 1 = %+v, %v; want nothing", got, err)
	}
	if after := stored(t, store, j.ID); after.Status != job.StatusFailed {
		t.Errorf("job requeued again by the same build: %s", after.Status)
	}
	if got, err := q.OncePerBuild(ctx, "build 2"); err != nil || len(got) != 1 || got[0].Status != job.StatusQueued {
		t.Errorf("first start of build 2 = %+v, %v", got, err)
	}
	if after := stored(t, store, j.ID); after.Requeues != 2 {
		t.Errorf("requeues = %d, want 2", after.Requeues)
	}
}

// A job the batch could not requeue (here, its resume would not compile)
// waits for the next build or `requeue <id>`: running the batch again with
// the same build would also resend the jobs it already sent.
func TestRequeueOncePerBuildSavesTheBuildDespiteAJobError(t *testing.T) {
	ctx := context.Background()
	q, store, b := newRequeuer(t)
	b.err = errors.New("typst: executable file not found in $PATH")
	j := failedJob(t, q, "Senior iOS Engineer", "resume file missing: x.pdf")
	if err := os.Remove(j.ResumePath); err != nil {
		t.Fatal(err)
	}
	if got, err := q.OncePerBuild(ctx, "build 1"); err != nil || len(got) != 1 || got[0].Err == nil {
		t.Fatalf("first start of build 1 = %+v, %v; want the job error", got, err)
	}
	if after := stored(t, store, j.ID); after.Status != job.StatusFailed || after.Requeues != 0 {
		t.Errorf("job is %s with %d requeues; want it untouched", after.Status, after.Requeues)
	}
	b.err = nil
	if got, err := q.OncePerBuild(ctx, "build 1"); err != nil || len(got) != 0 {
		t.Errorf("second start of build 1 = %+v, %v; want nothing", got, err)
	}
	if got, err := q.OncePerBuild(ctx, "build 2"); err != nil || len(got) != 1 || got[0].Status != job.StatusQueued {
		t.Errorf("first start of build 2 = %+v, %v", got, err)
	}
}

// A batch cut short (SIGTERM while a resume compiles) stops there and runs
// again at the next start of the same build.
func TestRequeueOncePerBuildRunsAnInterruptedBatchAgain(t *testing.T) {
	q, store, b := newRequeuer(t)
	var jobs []*job.Job
	for _, title := range []string{"Senior iOS Engineer", "iOS Engineer"} {
		j := failedJob(t, q, title, "resume file missing")
		if err := os.Remove(j.ResumePath); err != nil {
			t.Fatal(err)
		}
		jobs = append(jobs, j)
	}
	ctx, cancel := context.WithCancel(context.Background())
	b.onBuild, b.err = cancel, context.Canceled
	if _, err := q.OncePerBuild(ctx, "build 1"); !errors.Is(err, context.Canceled) {
		t.Errorf("interrupted batch = %v, want context.Canceled", err)
	}
	if len(b.built) != 1 {
		t.Errorf("resumes built after the cancel: %v", b.built)
	}
	b.onBuild, b.err = nil, nil
	got, err := q.OncePerBuild(context.Background(), "build 1")
	if err != nil || len(got) != 2 {
		t.Fatalf("next start of build 1 = %+v, %v; want both jobs", got, err)
	}
	for _, j := range jobs {
		if after := stored(t, store, j.ID); after.Status != job.StatusQueued || after.Requeues != 1 {
			t.Errorf("%s is %s with %d requeues", j.Title, after.Status, after.Requeues)
		}
	}
}

// requeue <id> sends a REJECTED job back to matching, whoever rejected it and
// whatever its age, unless the rules now refuse it; no resume is compiled
// before the auditor approves it again.
func TestRequeueSendsRejectedJobsBackToMatching(t *testing.T) {
	ctx := context.Background()
	q, store, b := newRequeuer(t)
	coverage := rejectedJob(t, q, "Senior iOS Engineer", "coverage 60% < 75% (missing XCTest); tversky 0.49", "")
	auditor := rejectedJob(t, q, "iOS Engineer", "The candidate lacks the seniority.", matcher.Rejeitada)
	android := rejectedJob(t, q, "Senior Android Engineer", "coverage 25% < 75% (missing Kotlin); tversky 0.11", "")
	got := q.RequeueIDs(ctx, []int64{coverage.ID, auditor.ID, android.ID})
	for i, j := range []*job.Job{coverage, auditor} {
		after := stored(t, store, j.ID)
		if got[i].Err != nil || got[i].Status != job.StatusNew || after.Status != job.StatusNew || after.Reopens != 1 ||
			after.Requeues != 0 || after.AuditCategory != "" || after.Reason != "requeued after: "+j.Reason {
			t.Errorf("%s: requeue = %+v; job is %s %q, reopens %d, requeues %d, audit %q", j.Title, got[i], after.Status,
				after.Reason, after.Reopens, after.Requeues, after.AuditCategory)
		}
	}
	if after := stored(t, store, android.ID); got[2].Err != nil || got[2].Status != job.StatusSkippedRules ||
		after.Status != job.StatusSkippedRules || !strings.Contains(after.Reason, "title") || after.Reopens != 0 {
		t.Errorf("Android: requeue = %+v; job is %s %q, reopens %d; want SKIPPED_RULES", got[2], after.Status, after.Reason,
			after.Reopens)
	}
	if len(b.built) != 0 {
		t.Errorf("resumes built for %v before any audit", b.built)
	}
}

// A new master_cv.yaml sends back to matching the jobs the negative gate or
// the coverage rejected; the auditor's rejections wait for requeue <id>, and a
// job the rules now refuse becomes SKIPPED_RULES.
func TestReevaluateRejectedReopensTheGateAndCoverageRejections(t *testing.T) {
	ctx := context.Background()
	q, store, b := newRequeuer(t)
	coverage := rejectedJob(t, q, "Senior iOS Engineer", "coverage 60% < 75% (missing XCTest); tversky 0.49", "")
	gate := rejectedJob(t, q, "iOS Engineer", "negative gate: the requirements demand Flutter", "")
	auditor := rejectedJob(t, q, "Mobile Engineer, iOS", "coverage of the must-haves is weak", matcher.Rejeitada)
	android := rejectedJob(t, q, "Senior Android Engineer", "coverage 25% < 75% (missing Kotlin); tversky 0.11", "")
	got, err := q.ReevaluateRejected(ctx)
	if err != nil || len(got) != 3 {
		t.Fatalf("ReevaluateRejected = %+v, %v; want the gate and coverage rejections", got, err)
	}
	want := map[int64]job.Status{coverage.ID: job.StatusNew, gate.ID: job.StatusNew, android.ID: job.StatusSkippedRules}
	for _, r := range got {
		if after := stored(t, store, r.JobID); r.Err != nil || r.Status != want[r.JobID] || after.Status != want[r.JobID] {
			t.Errorf("#%d %s: reevaluation = %+v; job is %s %q; want %s", r.JobID, after.Title, r, after.Status, after.Reason,
				want[r.JobID])
		}
	}
	if after := stored(t, store, coverage.ID); after.Reopens != 1 ||
		after.Reason != "reevaluated after master_cv.yaml changed; was: "+coverage.Reason {
		t.Errorf("reopened job: %q, reopens %d", after.Reason, after.Reopens)
	}
	if after := stored(t, store, auditor.ID); after.Status != job.StatusRejected || after.Reopens != 0 ||
		after.AuditCategory != matcher.Rejeitada || after.Reason != auditor.Reason {
		t.Errorf("the auditor's rejection changed: %s %q reopens %d audit %q", after.Status, after.Reason, after.Reopens,
			after.AuditCategory)
	}
	if len(b.built) != 0 {
		t.Errorf("resumes built for %v before any audit", b.built)
	}
}

func TestReevaluateOncePerCV(t *testing.T) {
	ctx := context.Background()
	q, store, _ := newRequeuer(t)
	j := rejectedJob(t, q, "Senior iOS Engineer", "coverage 60% < 75% (missing XCTest); tversky 0.49", "")
	if got, err := q.OncePerCV(ctx, "cv 1"); err != nil || len(got) != 1 || got[0].Status != job.StatusNew {
		t.Fatalf("first match of cv 1 = %+v, %v", got, err)
	}
	if err := store.SetStatus(ctx, j.ID, job.StatusRejected, j.Reason); err != nil {
		t.Fatal(err)
	}
	if got, err := q.OncePerCV(ctx, "cv 1"); err != nil || len(got) != 0 {
		t.Errorf("second match of cv 1 = %+v, %v; want nothing", got, err)
	}
	if after := stored(t, store, j.ID); after.Status != job.StatusRejected {
		t.Errorf("job reopened again by the same CV: %s", after.Status)
	}
	if got, err := q.OncePerCV(ctx, "cv 2"); err != nil || len(got) != 1 || got[0].Status != job.StatusNew {
		t.Errorf("first match of cv 2 = %+v, %v", got, err)
	}
	if after := stored(t, store, j.ID); after.Reopens != 2 {
		t.Errorf("reopens = %d, want 2", after.Reopens)
	}
}

// A job the database refused (a trigger stands in for "database is locked"
// while the daemon writes) keeps the CV version unsaved: the next match tries
// it again, and only then is the version saved.
func TestReevaluateOncePerCVTriesARefusedJobAgain(t *testing.T) {
	ctx := context.Background()
	q, store, _ := newRequeuer(t)
	stuck := rejectedJob(t, q, "Senior iOS Engineer", "coverage 60% < 75% (missing XCTest); tversky 0.49", "")
	other := rejectedJob(t, q, "iOS Engineer", "coverage 57% < 75% (missing UI Testing); tversky 0.34", "")
	lock := fmt.Sprintf(`CREATE TRIGGER locked BEFORE UPDATE ON jobs WHEN OLD.id = %d BEGIN
		SELECT RAISE(ABORT, 'database is locked'); END`, stuck.ID)
	if _, err := store.SQL().ExecContext(ctx, lock); err != nil {
		t.Fatal(err)
	}
	got, err := q.OncePerCV(ctx, "cv 1")
	if err != nil || len(got) != 2 {
		t.Fatalf("first match of cv 1 = %+v, %v", got, err)
	}
	if after := stored(t, store, stuck.ID); after.Status != job.StatusRejected {
		t.Fatalf("the refused job is %s", after.Status)
	}
	if after := stored(t, store, other.ID); after.Status != job.StatusNew {
		t.Errorf("the other job is %s, want NEW", after.Status)
	}
	if _, err := store.SQL().ExecContext(ctx, `DROP TRIGGER locked`); err != nil {
		t.Fatal(err)
	}
	if got, err := q.OncePerCV(ctx, "cv 1"); err != nil || len(got) != 1 || got[0].JobID != stuck.ID || got[0].Status != job.StatusNew {
		t.Errorf("next match of cv 1 = %+v, %v; want the refused job reopened", got, err)
	}
	if err := store.SetStatus(ctx, stuck.ID, job.StatusRejected, stuck.Reason); err != nil {
		t.Fatal(err)
	}
	if got, err := q.OncePerCV(ctx, "cv 1"); err != nil || len(got) != 0 {
		t.Errorf("third match of cv 1 = %+v, %v; want nothing once every job went through", got, err)
	}
}

// Reopening a job for every new master_cv.yaml does not spend the requeues a
// FAILED job is allowed: reopened by RequeueLimit CV versions, then FAILED,
// the job is still requeued by --failed and by the daemon after a new build.
func TestReopensDoNotSpendTheFailedRequeueLimit(t *testing.T) {
	ctx := context.Background()
	q, store, _ := newRequeuer(t)
	reason := "coverage 60% < 75% (missing XCTest); tversky 0.49"
	j := rejectedJob(t, q, "Senior iOS Engineer", reason, "")
	for v := 1; v <= RequeueLimit; v++ {
		if got, err := q.OncePerCV(ctx, fmt.Sprintf("cv %d", v)); err != nil || len(got) != 1 || got[0].Status != job.StatusNew {
			t.Fatalf("cv %d = %+v, %v", v, got, err)
		}
		if err := store.SetStatus(ctx, j.ID, job.StatusRejected, reason); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.SetStatus(ctx, j.ID, job.StatusFailed, "browser: chrome crashed"); err != nil {
		t.Fatal(err)
	}
	got, err := q.RequeueFailed(ctx)
	if err != nil || len(got) != 1 || got[0].Status != job.StatusQueued {
		t.Fatalf("RequeueFailed = %+v, %v; want the job requeued", got, err)
	}
	if after := stored(t, store, j.ID); after.Requeues != 1 || after.Reopens != RequeueLimit {
		t.Errorf("requeues = %d, reopens = %d; want 1 and %d", after.Requeues, after.Reopens, RequeueLimit)
	}
}

// cancelOnDetect cancels the batch during the rules check of its n-th job.
type cancelOnDetect struct {
	n      int
	cancel context.CancelFunc
}

func (c *cancelOnDetect) Detect(string) string {
	if c.n--; c.n == 0 {
		c.cancel()
	}
	return "en"
}

// A batch cut short (SIGTERM during the rules check of its last job) does not
// save the CV version: the next match of the same master_cv.yaml reopens the
// job left behind.
func TestReevaluateOncePerCVRunsAnInterruptedBatchAgain(t *testing.T) {
	q, store, _ := newRequeuer(t)
	jobs := []*job.Job{
		rejectedJob(t, q, "Senior iOS Engineer", "coverage 60% < 75% (missing XCTest); tversky 0.49", ""),
		rejectedJob(t, q, "iOS Engineer", "coverage 57% < 75% (missing UI Testing); tversky 0.34", ""),
	}
	ctx, cancel := context.WithCancel(context.Background())
	q.Rules.Lang = &cancelOnDetect{n: 2, cancel: cancel}
	if _, err := q.OncePerCV(ctx, "cv 1"); !errors.Is(err, context.Canceled) {
		t.Errorf("interrupted batch = %v, want context.Canceled", err)
	}
	q.Rules.Lang = nil
	got, err := q.OncePerCV(context.Background(), "cv 1")
	if err != nil || len(got) != 1 || got[0].Status != job.StatusNew {
		t.Fatalf("next match of cv 1 = %+v, %v; want the job left behind", got, err)
	}
	for _, j := range jobs {
		if after := stored(t, store, j.ID); after.Status != job.StatusNew || after.Reopens != 1 {
			t.Errorf("%s is %s with %d reopens", j.Title, after.Status, after.Reopens)
		}
	}
}

// A requeued job is sent whatever its age; the other pre-flight checks stay.
func TestPreflightIgnoresTheAgeOfRequeuedJobs(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	eng, _ := config.LoadEngine(filepath.Join(t.TempDir(), "none.yaml"))
	now := time.Now()
	j := &job.Job{Posting: job.Posting{Source: "lever", ExternalID: "old", Company: "Acme", Title: "Senior iOS Engineer",
		PublishedAt: now.AddDate(0, 0, -10)}, Status: job.StatusQueued, ResumePath: "data/resumes/Acme.pdf"}
	if c, err := PreBrowser(ctx, j, eng.Application, store, now); err != nil || c.Status != job.StatusSkippedRules {
		t.Fatalf("a 10-day-old job = %+v, %v; want stale", c, err)
	}
	j.Requeues = 1
	if c, err := PreBrowser(ctx, j, eng.Application, store, now); err != nil || !c.OK() {
		t.Errorf("a requeued 10-day-old job = %+v, %v; want OK", c, err)
	}
	if err := store.InsertJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	app, err := store.StartApplication(ctx, j.ID, job.ATSLever, "acme")
	if err == nil {
		err = store.FinishApplication(ctx, app, j.ID, job.StatusSubmitted, "confirmed on page")
	}
	if err != nil {
		t.Fatal(err)
	}
	if c, err := PreBrowser(ctx, j, eng.Application, store, now); err != nil || c.Status != job.StatusSkippedCooldown {
		t.Errorf("a requeued job of a company applied to today = %+v, %v; want SKIPPED_COOLDOWN", c, err)
	}
}

// A job reopened after REJECTED is applied to whatever its age, like a
// requeued one.
func TestPreflightIgnoresTheAgeOfReopenedJobs(t *testing.T) {
	ctx := context.Background()
	eng, _ := config.LoadEngine(filepath.Join(t.TempDir(), "none.yaml"))
	now := time.Now()
	j := &job.Job{Posting: job.Posting{Source: "himalayas", ExternalID: "old", Company: "Acme", Title: "Senior iOS Engineer",
		PublishedAt: now.AddDate(0, 0, -10)}, Status: job.StatusQueued, ResumePath: "data/resumes/Acme.pdf", Reopens: 1}
	if c, err := PreBrowser(ctx, j, eng.Application, openStore(t), now); err != nil || !c.OK() {
		t.Errorf("a reopened 10-day-old job = %+v, %v; want OK", c, err)
	}
}

func emailRunner(t *testing.T, resumes string, mb *fakeMailbox) *Runner {
	t.Helper()
	eng, _ := config.LoadEngine(filepath.Join(t.TempDir(), "none.yaml"))
	return &Runner{Store: openStore(t), CV: testCV(), QA: testQA(), App: eng.Application, ResumesDir: resumes, Mail: mb,
		Writer: &Writer{CV: testCV(), Ontology: matcher.NewOntology(testCV())},
		Launch: func() (*Browser, error) { return nil, errors.New("chrome crashed") }}
}

func queuedJob(t *testing.T, r *Runner, p job.Posting, resume string) *job.Job {
	t.Helper()
	p.Source, p.Title, p.PublishedAt = "test", "Senior iOS Engineer", time.Now().Add(-time.Hour)
	j := &job.Job{Posting: p, Status: job.StatusQueued, ResumePath: resume}
	if err := r.Store.InsertJob(context.Background(), j); err != nil {
		t.Fatal(err)
	}
	return j
}

// Every failed attempt leaves a copy of the resume it used in
// failed/<job>/<application>_<file>, never over an earlier copy.
func TestFailedAttemptsKeepACopyOfTheResume(t *testing.T) {
	ctx := context.Background()
	resumes := t.TempDir()
	resume := filepath.Join(resumes, "Acme_Senior_iOS_Engineer.pdf")
	sent := []byte("%PDF-1.7 the resume of the attempt")
	if err := os.WriteFile(resume, sent, 0o644); err != nil {
		t.Fatal(err)
	}
	r := emailRunner(t, resumes, &fakeMailbox{sendErr: errors.New("535 authentication failed")})
	email := queuedJob(t, r, job.Posting{ExternalID: "mail", Company: "Acme", ApplyEmail: "jobs@acme.com"}, resume)
	form := queuedJob(t, r, job.Posting{ExternalID: "form", Company: "Beta",
		ApplyURL: "https://jobs.lever.co/beta/0d0c7c9e-1111-2222-3333-444455556666"}, resume)
	for _, j := range []*job.Job{email, form, email} {
		if err := r.Store.SetStatus(ctx, j.ID, job.StatusQueued, ""); err != nil {
			t.Fatal(err)
		}
		if out := r.Apply(ctx, j); out.Status != job.StatusFailed || strings.Contains(out.Detail, "not kept") {
			t.Fatalf("#%d: outcome = %+v", j.ID, out)
		}
	}
	for j, attempts := range map[*job.Job]int{email: 2, form: 1} {
		copies, _ := filepath.Glob(filepath.Join(resumes, failedResumesDir, fmt.Sprint(j.ID), "*_Acme_Senior_iOS_Engineer.pdf"))
		if len(copies) != attempts {
			t.Errorf("#%d: copies %v, want one per attempt (%d)", j.ID, copies, attempts)
		}
		for _, c := range copies {
			if data, err := os.ReadFile(c); err != nil || string(data) != string(sent) {
				t.Errorf("%s = %q, %v; want the resume of the attempt", c, data, err)
			}
		}
	}
	if data, err := os.ReadFile(resume); err != nil || string(data) != string(sent) {
		t.Errorf("the original resume changed: %q, %v", data, err)
	}
}

func TestResumeCopyErrorGoesToTheDetail(t *testing.T) {
	ctx := context.Background()
	resumes := t.TempDir()
	resume := filepath.Join(resumes, "Acme_Senior_iOS_Engineer.pdf")
	writeFile(t, resume)
	if err := os.WriteFile(filepath.Join(resumes, failedResumesDir), []byte("a file where the folder goes"), 0o644); err != nil {
		t.Fatal(err)
	}
	r := emailRunner(t, resumes, &fakeMailbox{sendErr: errors.New("connection reset")})
	j := queuedJob(t, r, job.Posting{ExternalID: "mail", Company: "Acme", ApplyEmail: "jobs@acme.com"}, resume)
	out := r.Apply(ctx, j)
	after := stored(t, r.Store, j.ID)
	if out.Status != job.StatusFailed || !strings.Contains(out.Detail, "resume not kept: ") ||
		!strings.Contains(after.Reason, "resume not kept: ") || !strings.HasPrefix(after.Reason, "smtp: ") {
		t.Errorf("outcome = %+v; stored %q", out, after.Reason)
	}
}

// A failure after the submit click may still have reached the company: its
// reason says so, so that --failed and the daemon leave it to a person.
func TestFailuresAfterTheSubmitClickAreUnconfirmed(t *testing.T) {
	old := resultTimeout
	resultTimeout = 3 * time.Second
	defer func() { resultTimeout = old }()
	for name, fx := range map[string]*fixture{"no confirmation": {silent: true}, "after the security code": {withCode: true}} {
		srv := fx.server(t)
		r, store, j, mb := newRunner(t, srv, "/gh")
		mb.code = "WRONG123"
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		out := r.Apply(ctx, j)
		cancel()
		after := stored(t, store, j.ID)
		if out.Status != job.StatusFailed || !Unconfirmed(after.Reason) {
			t.Errorf("%s: outcome = %+v; stored %s %q", name, out, after.Status, after.Reason)
		}
		fx.mu.Lock()
		if fx.form == nil {
			t.Errorf("%s: the form was not submitted", name)
		}
		fx.mu.Unlock()
	}
}

// requeued fails the job and puts it back in the queue, as `requeue` does.
func requeued(t *testing.T, store *db.Store, j *job.Job) *job.Job {
	t.Helper()
	ctx := context.Background()
	if err := store.SetStatus(ctx, j.ID, job.StatusFailed, "browser: chrome crashed"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Requeue(ctx, j.ID, db.Requeueing{From: job.StatusFailed, ResumePath: j.ResumePath, Reason: "requeued after: browser: chrome crashed"}); err != nil {
		t.Fatal(err)
	}
	return stored(t, store, j.ID)
}

// The failure of a requeued job does not count for the circuit breaker, which
// still counts the failures of new jobs.
func TestRequeuedFailuresDoNotCountForTheBreaker(t *testing.T) {
	ctx := context.Background()
	resumes := t.TempDir()
	resume := filepath.Join(resumes, "Acme_Senior_iOS_Engineer.pdf")
	writeFile(t, resume)
	r := emailRunner(t, resumes, &fakeMailbox{})
	leverJob := func(slug string) *job.Job {
		return queuedJob(t, r, job.Posting{ExternalID: slug, Company: slug,
			ApplyURL: "https://jobs.lever.co/" + slug + "/0d0c7c9e-1111-2222-3333-444455556666"}, resume)
	}
	fresh, again := leverJob("fresh"), requeued(t, r.Store, leverJob("again"))
	for _, j := range []*job.Job{fresh, again} {
		if out := r.Apply(ctx, j); out.Status != job.StatusFailed {
			t.Fatalf("#%d: outcome = %+v", j.ID, out)
		}
		if st, _ := r.Store.GetAdapterState(ctx, job.ATSLever); st.ConsecutiveFailures != 1 {
			t.Errorf("after the failure of #%d (requeues %d): %d consecutive failures, want 1", j.ID, j.Requeues, st.ConsecutiveFailures)
		}
	}
}

// A job reopened after REJECTED (new master_cv.yaml or requeue <id>) is applied
// to for the first time: its failure counts for the circuit breaker like a
// new job's.
func TestReopenedJobFailuresCountForTheBreaker(t *testing.T) {
	ctx := context.Background()
	resumes := t.TempDir()
	resume := filepath.Join(resumes, "Acme_Senior_iOS_Engineer.pdf")
	writeFile(t, resume)
	r := emailRunner(t, resumes, &fakeMailbox{})
	j := queuedJob(t, r, job.Posting{ExternalID: "reopened", Company: "reopened",
		ApplyURL: "https://jobs.lever.co/reopened/0d0c7c9e-1111-2222-3333-444455556666"}, resume)
	if err := r.Store.SetStatus(ctx, j.ID, job.StatusRejected, "coverage 60% < 75% (missing XCTest); tversky 0.49"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Store.ReopenRejected(ctx, j.ID, db.Reopening{Reason: "reevaluated after master_cv.yaml changed"}); err != nil {
		t.Fatal(err)
	}
	if err := r.Store.SetStatus(ctx, j.ID, job.StatusQueued, "approved by the auditor"); err != nil {
		t.Fatal(err)
	}
	if out := r.Apply(ctx, stored(t, r.Store, j.ID)); out.Status != job.StatusFailed {
		t.Fatalf("outcome = %+v", out)
	}
	if st, _ := r.Store.GetAdapterState(ctx, job.ATSLever); st.ConsecutiveFailures != 1 {
		t.Errorf("after the first failure of a reopened job: %d consecutive failures, want 1", st.ConsecutiveFailures)
	}
}

// A requeued job sent successfully still resets the circuit breaker.
func TestRequeuedSuccessStillResetsTheBreaker(t *testing.T) {
	fx := &fixture{}
	srv := fx.server(t)
	r, store, j, _ := newRunner(t, srv, "/gh")
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	for range 2 {
		if _, err := store.RecordAdapterResult(ctx, job.ATSGreenhouse, false, "layout changed", r.App.BreakerThreshold); err != nil {
			t.Fatal(err)
		}
	}
	if out := r.Apply(ctx, requeued(t, store, j)); out.Status != job.StatusSubmitted {
		t.Fatalf("outcome = %+v", out)
	}
	if st, _ := store.GetAdapterState(ctx, job.ATSGreenhouse); st.ConsecutiveFailures != 0 {
		t.Errorf("%d consecutive failures after the success, want 0", st.ConsecutiveFailures)
	}
}

// SIGTERM right after the submit click: the attempt is saved as an
// unconfirmed failure, so the job does not go back to the queue.
func TestStopRightAfterTheSubmitClickSavesTheAttempt(t *testing.T) {
	ctx, stop := context.WithTimeout(context.Background(), 90*time.Second)
	defer stop()
	fx := &fixture{silent: true, onSubmit: func() { time.AfterFunc(time.Second, stop) }}
	srv := fx.server(t)
	r, store, j, _ := newRunner(t, srv, "/gh")
	out := r.Apply(ctx, j)
	after := stored(t, store, j.ID)
	if out.Status != job.StatusFailed || after.Status != job.StatusFailed || !Unconfirmed(after.Reason) {
		t.Errorf("outcome = %+v; stored %s %q; want an unconfirmed FAILED", out, after.Status, after.Reason)
	}
	bg := context.Background()
	attempts, err := store.RecentApplications(bg, 10)
	if err != nil || len(attempts) != 1 || attempts[0].Status != job.StatusFailed || attempts[0].FinishedAt.IsZero() {
		t.Errorf("attempts = %+v, %v; want one finished FAILED", attempts, err)
	}
	if next, err := r.Next(bg, nil); err != nil || next != nil {
		t.Errorf("Next = %+v, %v; want an empty queue", next, err)
	}
	if st, _ := store.GetAdapterState(bg, job.ATSGreenhouse); st.ConsecutiveFailures != 0 {
		t.Errorf("breaker: %d consecutive failures; an interrupted attempt must not move it", st.ConsecutiveFailures)
	}
}

// SIGTERM right after an e-mail application went out: it is saved as
// SUBMITTED, so the next start does not send it again.
func TestStopRightAfterTheEmailIsSentSavesTheApplication(t *testing.T) {
	resumes := t.TempDir()
	resume := filepath.Join(resumes, "Acme_Senior_iOS_Engineer.pdf")
	writeFile(t, resume)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	mb := &fakeMailbox{onSend: stop}
	r := emailRunner(t, resumes, mb)
	j := queuedJob(t, r, job.Posting{ExternalID: "mail", Company: "Acme", ApplyEmail: "jobs@acme.com"}, resume)
	if out := r.Apply(ctx, j); out.Status != job.StatusSubmitted || len(mb.sent) != 1 {
		t.Fatalf("outcome = %+v, %d e-mails sent", out, len(mb.sent))
	}
	if after := stored(t, r.Store, j.ID); after.Status != job.StatusSubmitted {
		t.Errorf("stored %s %q; want SUBMITTED", after.Status, after.Reason)
	}
	if next, err := r.Next(context.Background(), nil); err != nil || next != nil {
		t.Errorf("Next = %+v, %v; want an empty queue", next, err)
	}
}

// SIGTERM before the submit click: nothing reached the company, so the job
// stays QUEUED for the next start, as before, and the breaker does not move.
func TestStopBeforeTheSubmitClickLeavesTheJobQueued(t *testing.T) {
	resumes := t.TempDir()
	resume := filepath.Join(resumes, "Acme_Senior_iOS_Engineer.pdf")
	writeFile(t, resume)
	r := emailRunner(t, resumes, &fakeMailbox{})
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	r.Launch = func() (*Browser, error) {
		stop()
		return nil, context.Canceled
	}
	j := queuedJob(t, r, job.Posting{ExternalID: "form", Company: "Acme",
		ApplyURL: "https://jobs.lever.co/acme/0d0c7c9e-1111-2222-3333-444455556666"}, resume)
	if out := r.Apply(ctx, j); out.Status != job.StatusFailed {
		t.Fatalf("outcome = %+v", out)
	}
	if after := stored(t, r.Store, j.ID); after.Status != job.StatusQueued {
		t.Errorf("stored %s %q; want QUEUED for the next start", after.Status, after.Reason)
	}
	if st, _ := r.Store.GetAdapterState(context.Background(), job.ATSLever); st.ConsecutiveFailures != 0 {
		t.Errorf("breaker: %d consecutive failures; an interrupted attempt must not move it", st.ConsecutiveFailures)
	}
}
