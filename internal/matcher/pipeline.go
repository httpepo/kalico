package matcher

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/db"
	"github.com/httpepo/kalico/internal/job"
	"github.com/httpepo/kalico/internal/llm"
	"github.com/httpepo/kalico/internal/textutil"
)

// LLM is what the matcher needs from the local model server.
type LLM interface {
	TwoStepLLM
	Embed(ctx context.Context, texts []string) ([][]float32, error)
	Rerank(ctx context.Context, query string, docs []string) ([]float64, error)
}

// ResumeBuilder compiles the tailored resume of an approved job.
type ResumeBuilder interface {
	Build(ctx context.Context, j *job.Job, v *Verdict) (path string, err error)
}

// Matcher runs the four-stage funnel over NEW jobs.
type Matcher struct {
	Store       *db.Store
	CV          *config.MasterCV
	QA          *config.QAMemory
	Rules       *config.ProfileRules
	Settings    config.Matching
	Application config.Application
	LLM         LLM
	EmbedModel  string
	Resume      ResumeBuilder
	Log         *slog.Logger
	Ontology    *Ontology
}

// Result summarizes a run.
type Result struct {
	Considered, Duplicates, Stale, Gated, Rejected, NoChannel, Ranked int
	Audited, Queued, ReviewGeo, GapPartial, AuditRejected             int
	DenseUsed, Reranked                                               bool
	Capacity                                                          int
	Errors                                                            []string
	ReviewIDs                                                         []int64 // jobs sent to REVIEW_GEO in this run
}

type candidate struct {
	job      *job.Job
	tversky  float64
	coverage float64
	missing  []string
	score    float64
}

// Run executes the funnel. limit caps how many jobs are approved (queued)
// in this run; it is further capped by the remaining daily capacity.
func (m *Matcher) Run(ctx context.Context, limit int) (Result, error) {
	var res Result
	if m.Log == nil {
		m.Log = slog.Default()
	}
	if m.Ontology == nil {
		m.Ontology = NewOntology(m.CV)
	}
	// Stage 1: MinHash/LSH deduplication.
	merged, err := Dedup(ctx, m.Store, 7*24*time.Hour, m.Settings.DedupJaccard)
	if err != nil {
		return res, err
	}
	res.Duplicates = merged

	jobs, err := m.Store.JobsByStatus(ctx, job.StatusNew)
	if err != nil {
		return res, err
	}
	now := m.Store.Now()
	ideal := time.Duration(m.Rules.Freshness.IdealMaxAgeHours * float64(time.Hour))
	maxAge := time.Duration(m.Application.MaxAgeHours * float64(time.Hour))
	cand := CandidateSkills(m.Ontology, m.CV)

	// Stage 2: negative gate + Tversky + weighted must-have coverage. A job
	// sent again (FAILED requeued, REJECTED reopened) is matched whatever its
	// age, as in the pre-flight.
	var survivors []*candidate
	for _, j := range jobs {
		res.Considered++
		if !j.AgeExempt() && j.Age(now) > maxAge {
			res.Stale++
			if err := m.Store.SetStatus(ctx, j.ID, job.StatusSkippedRules, fmt.Sprintf("stale: older than %.0fh before matching", m.Application.MaxAgeHours)); err != nil {
				return res, err
			}
			continue
		}
		if why, gated := NegativeGate(m.Ontology, j, cand, m.Rules.StackRules.NegativeGate); gated {
			res.Gated++
			if err := m.Store.SetStatus(ctx, j.ID, job.StatusRejected, why); err != nil {
				return res, err
			}
			continue
		}
		if why, unmet := UnmetRequirement(j, m.CV); unmet {
			res.Gated++
			if err := m.Store.SetStatus(ctx, j.ID, job.StatusRejected, why); err != nil {
				return res, err
			}
			continue
		}
		req := Requirements(m.Ontology, j)
		m.dropIgnoredGaps(req)
		cov, missing := Coverage(cand, req)
		reqSet := map[string]bool{}
		for s := range req {
			reqSet[s] = true
		}
		tv := Tversky(cand, reqSet, m.Settings.TverskyAlpha, m.Settings.TverskyBeta)
		if cov < m.Settings.MinCoverage || (m.Settings.MinTversky > 0 && tv < m.Settings.MinTversky) {
			res.Rejected++
			why := lowCoverageReason(cov, m.Settings.MinCoverage, missing, tv)
			if err := m.Store.SetStatus(ctx, j.ID, job.StatusRejected, why); err != nil {
				return res, err
			}
			continue
		}
		// Only jobs the applicator can submit by itself go on (e-mail or a
		// whitelisted ATS form); auditing the others would waste the LLM.
		if ch, _, why := job.ApplyChannel(j); ch == "" {
			res.NoChannel++
			if err := m.Store.SetStatus(ctx, j.ID, job.StatusSkippedDomain, "no automatic application channel: "+why); err != nil {
				return res, err
			}
			continue
		}
		survivors = append(survivors, &candidate{job: j, tversky: tv, coverage: cov, missing: missing})
	}
	if len(survivors) == 0 {
		return res, nil
	}

	// Stage 3: BM25F + dense embeddings fused with RRF, boosted when fresh.
	profile := m.profileQuery()
	jobsOnly := make([]*job.Job, len(survivors))
	for i, c := range survivors {
		jobsOnly[i] = c.job
	}
	rankings := [][]int{Ranks(BM25F(jobsOnly, append(m.CV.SkillNames(), m.CV.Titles...), m.Settings.BM25F))}
	if dense, err := m.denseScores(ctx, profile, jobsOnly); err != nil {
		m.Log.Warn("dense ranking unavailable, using BM25F only", "err", err)
		res.Errors = append(res.Errors, "embeddings: "+err.Error())
	} else {
		rankings = append(rankings, Ranks(dense))
		res.DenseUsed = true
	}
	fused := RRF(m.Settings.RRFK, rankings...)
	for i, c := range survivors {
		c.score = fused[i]
		if c.job.Age(now) <= ideal {
			c.score *= m.Settings.FreshBoost
		}
		if err := m.Store.SetScore(ctx, c.job.ID, c.score); err != nil {
			return res, err
		}
	}
	sort.SliceStable(survivors, func(a, b int) bool { return survivors[a].score > survivors[b].score })
	res.Ranked = len(survivors)

	// Stage 4: cross-encoder over the top N, then the LLM auditor.
	top := survivors[:min(len(survivors), m.Settings.RerankTop)]
	if reranked, err := m.rerank(ctx, profile, top); err == nil {
		top = reranked
		res.Reranked = true
	} else if !errors.Is(err, llm.ErrNoReranker) {
		m.Log.Warn("reranker failed, keeping RRF order", "err", err)
	}
	finalists := top[:min(len(top), m.Settings.Finalists)]

	capacity, err := m.capacity(ctx, limit)
	if err != nil {
		return res, err
	}
	res.Capacity = capacity
	if capacity <= 0 {
		m.Log.Info("daily capacity already queued; skipping the auditor", "finalists", len(finalists))
		return res, nil
	}
	auditor := &Auditor{LLM: m.LLM, CV: m.CV, QA: m.QA, Ontology: m.Ontology, MinConfidence: m.Settings.MinAuditConfidence,
		IgnoredGaps: m.Rules.IgnoredGaps}
	failures := 0
	for _, c := range finalists {
		if res.Queued >= capacity {
			break
		}
		if err := ctx.Err(); err != nil {
			return res, err
		}
		v, err := m.verdict(ctx, auditor, c)
		if err != nil {
			res.Errors = append(res.Errors, fmt.Sprintf("audit #%d: %v", c.job.ID, err))
			if failures++; failures >= 2 {
				return res, fmt.Errorf("auditor failing repeatedly (is Ollama running with %s?): %w", "the chat model", err)
			}
			continue
		}
		failures = 0
		res.Audited++
		status := StatusFor(v.Category)
		reason := orEmpty(v.Overridden, v.Summary)
		if status == job.StatusReviewGeo && m.appliesDespiteGeo(c.job) {
			status, reason = job.StatusQueued, geoReviewAppliedPrefix+reason
		}
		path := ""
		if status == job.StatusQueued {
			v.ResumeNotes = nil // a reused audit keeps no notes of an earlier resume
			if path, err = m.Resume.Build(ctx, c.job, v); err != nil {
				res.Errors = append(res.Errors, fmt.Sprintf("resume #%d: %v", c.job.ID, err))
				status, reason = job.StatusNew, "resume failed: "+err.Error()
			}
		}
		audit, _ := json.Marshal(v) // after the resume: it adds its tailoring notes
		if err := m.Store.SaveMatch(ctx, c.job.ID, db.MatchResult{Status: status, Reason: textutil.Truncate(reason, 500),
			Score: c.score, AuditCategory: v.Category, AuditJSON: string(audit), ResumePath: path}); err != nil {
			return res, err
		}
		switch status {
		case job.StatusQueued:
			res.Queued++
		case job.StatusReviewGeo:
			res.ReviewGeo++
			res.ReviewIDs = append(res.ReviewIDs, c.job.ID)
		case job.StatusGapPartial:
			res.GapPartial++
		case job.StatusRejected:
			res.AuditRejected++
		}
	}
	return res, nil
}

// dropIgnoredGaps removes from the required skills those of
// profile_rules.yaml ignored_gaps.
func (m *Matcher) dropIgnoredGaps(req map[string]float64) {
	for _, g := range m.Rules.IgnoredGaps {
		if canon, ok := m.Ontology.Canonical(g); ok {
			delete(req, canon)
		}
	}
}

// geoReviewAppliedPrefix starts the reason of a REVIEW_GEO verdict queued
// because the posting is in one of geo_review.apply_languages.
const geoReviewAppliedPrefix = "applied despite the location doubt, hoping for visa sponsorship: "

func (m *Matcher) appliesDespiteGeo(j *job.Job) bool {
	return j.Language != "" && slices.Contains(m.Rules.GeoReview.ApplyLanguages, j.Language)
}

// Reasons of the REJECTED jobs that master_cv.yaml decides: the negative gate,
// the must-have coverage and the unmet degree/certification requirements.
const (
	negativeGatePrefix = "negative gate: "
	lowCoveragePrefix  = "coverage "
)

// RejectedBySkills reports a job REJECTED by the negative gate or the
// coverage, which change with the skills in master_cv.yaml; the auditor's
// rejections (REJEITADA) do not.
func RejectedBySkills(j *job.Job) bool {
	return j.Status == job.StatusRejected && j.AuditCategory != Rejeitada &&
		(strings.HasPrefix(j.Reason, negativeGatePrefix) || strings.HasPrefix(j.Reason, lowCoveragePrefix) ||
			strings.HasPrefix(j.Reason, unmetRequirementPrefix))
}

func lowCoverageReason(coverage, minCoverage float64, missing []string, tversky float64) string {
	return fmt.Sprintf(lowCoveragePrefix+"%.0f%% < %.0f%% (missing %s); tversky %.2f", coverage*100, minCoverage*100,
		strings.Join(missing, ", "), tversky)
}

// verdict reuses a stored ALTA_ADERENCIA audit (when only the resume failed
// before) or runs the auditor.
func (m *Matcher) verdict(ctx context.Context, a *Auditor, c *candidate) (*Verdict, error) {
	if c.job.AuditCategory == AltaAderencia && c.job.AuditJSON != "" {
		var v Verdict
		if json.Unmarshal([]byte(c.job.AuditJSON), &v) == nil {
			return &v, nil
		}
	}
	v, err := a.Audit(ctx, c.job)
	if err != nil {
		return nil, err
	}
	v.Tversky, v.Coverage, v.Missing = c.tversky, c.coverage, c.missing
	return v, nil
}

// capacity is how many more jobs may be queued today.
func (m *Matcher) capacity(ctx context.Context, limit int) (int, error) {
	loc := m.Rules.Freshness.Location()
	now := m.Store.Now().In(loc)
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	submitted, err := m.Store.SubmittedSince(ctx, midnight)
	if err != nil {
		return 0, err
	}
	counts, err := m.Store.CountByStatus(ctx)
	if err != nil {
		return 0, err
	}
	free := m.Application.MaxPerDay - submitted - counts[job.StatusQueued]
	if limit > 0 && limit < free {
		free = limit
	}
	return free, nil
}

func (m *Matcher) profileQuery() string {
	p := m.CV.Personal
	return strings.Join([]string{p.Headline, strings.Join(m.CV.Titles, ", "), strings.Join(m.CV.SkillNames(), ", "), m.CV.Summary}, "\n")
}

func embedText(j *job.Job) string {
	return textutil.Truncate(j.Title+"\n"+mustHaveText(j)+"\n"+j.Description, 2000)
}

func (m *Matcher) denseScores(ctx context.Context, profile string, jobs []*job.Job) ([]float64, error) {
	pv, err := m.LLM.Embed(ctx, []string{profile})
	if err != nil {
		return nil, err
	}
	vecs := make([][]float32, len(jobs))
	var missing []int
	for i, j := range jobs {
		v, ok, err := m.Store.GetEmbedding(ctx, j.ID, m.EmbedModel)
		if err != nil {
			return nil, err
		}
		if ok {
			vecs[i] = v
		} else {
			missing = append(missing, i)
		}
	}
	for start := 0; start < len(missing); start += 16 {
		end := min(start+16, len(missing))
		texts := make([]string, 0, end-start)
		for _, i := range missing[start:end] {
			texts = append(texts, embedText(jobs[i]))
		}
		out, err := m.LLM.Embed(ctx, texts)
		if err != nil {
			return nil, err
		}
		for k, i := range missing[start:end] {
			vecs[i] = out[k]
			if err := m.Store.PutEmbedding(ctx, jobs[i].ID, m.EmbedModel, out[k]); err != nil {
				return nil, err
			}
		}
	}
	scores := make([]float64, len(jobs))
	for i := range jobs {
		scores[i] = Cosine(pv[0], vecs[i])
	}
	return scores, nil
}

func (m *Matcher) rerank(ctx context.Context, query string, top []*candidate) ([]*candidate, error) {
	docs := make([]string, len(top))
	for i, c := range top {
		docs[i] = textutil.Truncate(c.job.Title+"\n"+mustHaveText(c.job)+"\n"+c.job.Description, 1500)
	}
	scores, err := m.LLM.Rerank(ctx, query, docs)
	if err != nil {
		return nil, err
	}
	out := append([]*candidate(nil), top...)
	idx := map[*candidate]float64{}
	for i, c := range top {
		idx[c] = scores[i]
	}
	sort.SliceStable(out, func(a, b int) bool { return idx[out[a]] > idx[out[b]] })
	return out, nil
}
