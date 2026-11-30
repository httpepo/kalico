package applicator

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/db"
	"github.com/httpepo/kalico/internal/job"
	"github.com/httpepo/kalico/internal/matcher"
	"github.com/httpepo/kalico/internal/rules"
	"github.com/httpepo/kalico/internal/textutil"
)

// RequeueLimit caps how many times `requeue --failed` and the daemon, after a
// new build, send a job again; `requeue <id>` sends it whatever the count.
const RequeueLimit = 3

// unconfirmedPrefix starts the reason of a failure after the submit click.
const unconfirmedPrefix = "unconfirmed after submit: "

// requeueBuildKey (kv) holds the build whose start already requeued.
const requeueBuildKey = "requeue:build"

// requeueCVKey (kv) holds the master_cv.yaml version whose match already
// reevaluated the REJECTED jobs.
const requeueCVKey = "requeue:cv"

// queueAgain are the statuses `requeue <id>` sends back to the queue: a fixed
// failure, a manual review done (GAP_PARTIAL, REVIEW_GEO) or the answers a
// skip waited for, now saved (SKIPPED_TEXTAREAS, SKIPPED_LOW_CONFIDENCE).
var queueAgain = []job.Status{job.StatusFailed, job.StatusGapPartial, job.StatusReviewGeo, job.StatusSkippedTextareas,
	job.StatusSkippedLowConfidence}

// Unconfirmed reports a failure after the submit click: the application may
// have reached the company, so only `requeue <id>` sends it again, once
// someone has checked the mailbox or the ATS.
func Unconfirmed(reason string) bool { return strings.HasPrefix(reason, unconfirmedPrefix) }

// Requeuer puts FAILED jobs back in the queue after a fix, and, by id, the
// jobs held for a review or for answers (queueAgain). The current profile
// rules and negative gate are checked again, age apart, and a missing or
// unusable resume is compiled again; the daemon then applies with every
// pre-flight check but the age. REJECTED jobs go back to matching instead
// (NEW), after the profile rules alone, so the next match runs the gate, the
// coverage, the auditor and the resume again, age apart too.
type Requeuer struct {
	Store      *db.Store
	Rules      *rules.Engine
	Ontology   *matcher.Ontology
	CV         *config.MasterCV
	Resume     matcher.ResumeBuilder
	ResumesDir string
}

// Requeued is what a requeue did to one job.
type Requeued struct {
	JobID          int64
	Company, Title string
	Status         job.Status // QUEUED, SKIPPED_RULES, or the status it was left in
	Detail         string
	Err            error
}

// RequeueIDs sends the given jobs of queueAgain back to the queue, whatever
// their requeues or failure, and the given REJECTED jobs back to matching,
// whoever rejected them.
func (q *Requeuer) RequeueIDs(ctx context.Context, ids []int64) []Requeued {
	out := make([]Requeued, 0, len(ids))
	for _, id := range ids {
		j, err := q.Store.GetJob(ctx, id)
		if err == nil && j == nil {
			err = fmt.Errorf("job #%d not found", id)
		}
		if err != nil {
			out = append(out, Requeued{JobID: id, Err: err})
			continue
		}
		out = append(out, q.requeue(ctx, j))
	}
	return out
}

// RequeueFailed sends every FAILED job again but the unconfirmed ones and
// those requeued RequeueLimit times, which stay FAILED for a person. A
// cancelled ctx stops the batch with its error.
func (q *Requeuer) RequeueFailed(ctx context.Context) ([]Requeued, error) {
	jobs, err := q.Store.JobsByStatus(ctx, job.StatusFailed)
	if err != nil {
		return nil, err
	}
	out := make([]Requeued, 0, len(jobs))
	for _, j := range jobs {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		switch {
		case Unconfirmed(j.Reason):
			out = append(out, unchanged(j, "it may have reached the company: check the mailbox or the ATS, then requeue it by id"))
		case j.Requeues >= RequeueLimit:
			out = append(out, unchanged(j, fmt.Sprintf("already requeued %d times: requeue it by id after the fix", j.Requeues)))
		default:
			out = append(out, q.requeue(ctx, j))
		}
	}
	return out, nil
}

// OncePerBuild runs RequeueFailed the first time a build starts the daemon:
// the new binary may carry the fix of the failures.
func (q *Requeuer) OncePerBuild(ctx context.Context, build string) ([]Requeued, error) {
	last, _, err := q.Store.GetKV(ctx, requeueBuildKey)
	if err != nil || last == build {
		return nil, err
	}
	out, err := q.RequeueFailed(ctx)
	if err != nil {
		return out, err
	}
	return out, q.Store.SetKV(ctx, requeueBuildKey, build)
}

// ReevaluateRejected sends back to matching the jobs REJECTED by the negative
// gate or the coverage, which depend on master_cv.yaml; the auditor's
// rejections wait for `requeue <id>`. A cancelled ctx stops the batch with
// its error.
func (q *Requeuer) ReevaluateRejected(ctx context.Context) ([]Requeued, error) {
	jobs, err := q.Store.JobsByStatus(ctx, job.StatusRejected)
	if err != nil {
		return nil, err
	}
	var out []Requeued
	for _, j := range jobs {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		if matcher.RejectedBySkills(j) {
			out = append(out, q.reopen(ctx, j, "reevaluated after master_cv.yaml changed; was: "))
		}
	}
	return out, ctx.Err()
}

// OncePerCV runs ReevaluateRejected the first time a master_cv.yaml version
// is matched: the skills it added may lift the gate or the coverage. The
// version is saved only once every job went through, so a job the database
// refused (busy while the daemon writes) is tried again at the next match;
// the jobs already back in matching are not REJECTED any more.
func (q *Requeuer) OncePerCV(ctx context.Context, version string) ([]Requeued, error) {
	last, _, err := q.Store.GetKV(ctx, requeueCVKey)
	if err != nil || last == version {
		return nil, err
	}
	out, err := q.ReevaluateRejected(ctx)
	if err != nil || anyRefused(out) {
		return out, err
	}
	return out, q.Store.SetKV(ctx, requeueCVKey, version)
}

// anyRefused reports a job the database did not change; one another process
// moved first (ErrStatusChanged) is done.
func anyRefused(results []Requeued) bool {
	for _, r := range results {
		if r.Err != nil && !errors.Is(r.Err, db.ErrStatusChanged) {
			return true
		}
	}
	return false
}

func (q *Requeuer) requeue(ctx context.Context, j *job.Job) Requeued {
	res := unchanged(j, "")
	if j.Status == job.StatusRejected {
		return q.reopen(ctx, j, "requeued after: ")
	}
	if !slices.Contains(queueAgain, j.Status) {
		res.Err = fmt.Errorf("job #%d is %s: requeue takes %s and REJECTED jobs", j.ID, j.Status, statusList(queueAgain))
		return res
	}
	if why := q.refusal(ctx, j); why != "" {
		if res.Err = q.Store.SetStatusFrom(ctx, j.ID, j.Status, job.StatusSkippedRules, why); res.Err == nil {
			res.Status, res.Detail = job.StatusSkippedRules, why
		}
		return res
	}
	resume, rebuilt, err := q.usableResume(ctx, j)
	if err != nil {
		res.Err = err
		return res
	}
	n, err := q.Store.Requeue(ctx, j.ID, db.Requeueing{From: j.Status, ResumePath: resume,
		Reason: textutil.Truncate("requeued after: "+j.Reason, 500)})
	if err != nil {
		res.Err = err
		return res
	}
	res.Status, res.Detail = job.StatusQueued, fmt.Sprintf("requeue %d", n)
	if rebuilt {
		res.Detail += "; resume compiled again: " + resume
	}
	return res
}

// reopen sends a REJECTED job back to matching (NEW) with its reason after
// prefix, unless the current profile rules refuse it (age apart): the gate,
// the coverage and the auditor are the next match's.
func (q *Requeuer) reopen(ctx context.Context, j *job.Job, prefix string) Requeued {
	res := unchanged(j, "")
	d := q.Rules.EvaluateIgnoringAge(ctx, &j.Posting)
	if !d.Accept {
		if res.Err = q.Store.SetStatusFrom(ctx, j.ID, job.StatusRejected, job.StatusSkippedRules, d.Reason); res.Err == nil {
			res.Status, res.Detail = job.StatusSkippedRules, d.Reason
		}
		return res
	}
	n, err := q.Store.ReopenRejected(ctx, j.ID,
		db.Reopening{Reason: textutil.Truncate(prefix+j.Reason, 500), Language: d.Language, Region: d.Region})
	if err != nil {
		res.Err = err
		return res
	}
	res.Status, res.Detail = job.StatusNew, fmt.Sprintf("reopen %d: back to matching", n)
	return res
}

// usableResume returns the resume of the job, compiled again when the file
// fails the pre-flight check (missing or unusable).
func (q *Requeuer) usableResume(ctx context.Context, j *job.Job) (path string, rebuilt bool, err error) {
	if checkResumeFile(j.ResumePath, q.ResumesDir).OK() {
		return j.ResumePath, false, nil
	}
	if path, err = q.Resume.Build(ctx, j, nil); err != nil {
		return "", false, fmt.Errorf("resume: %w", err)
	}
	return path, true, nil
}

// refusal returns why the current rules turn the job down, age apart: the
// rules engine, then the negative gate of match ("" = accepted).
func (q *Requeuer) refusal(ctx context.Context, j *job.Job) string {
	if d := q.Rules.EvaluateIgnoringAge(ctx, &j.Posting); !d.Accept {
		return d.Reason
	}
	why, _ := matcher.NegativeGate(q.Ontology, j, matcher.CandidateSkills(q.Ontology, q.CV), q.Rules.Rules.StackRules.NegativeGate)
	return why
}

func statusList(statuses []job.Status) string {
	names := make([]string, len(statuses))
	for i, s := range statuses {
		names[i] = string(s)
	}
	return strings.Join(names, ", ")
}

func unchanged(j *job.Job, why string) Requeued {
	return Requeued{JobID: j.ID, Company: j.Company, Title: j.Title, Status: j.Status, Detail: why}
}
