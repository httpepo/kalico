package cli

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/httpepo/kalico/internal/app"
	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/textutil"
)

func newMatchCmd(g *globals) *cobra.Command {
	var limit int
	cmd := &cobra.Command{
		Use:   "match",
		Short: "Rank collected jobs and compile tailored resumes",
		Long: `Runs the matching funnel over the collected postings — MinHash/LSH dedup,
negative gate + Tversky index with must-have coverage, BM25F + embeddings fused
with RRF (boosting postings under 4h old), the optional cross-encoder and the
local LLM auditor (ALTA_ADERENCIA, REVISAO_MANUAL_GEO, GAP_PARCIAL,
REJEITADA) — then compiles a tailored Typst resume for each approved job and
queues it for the applicator. --limit caps the approvals of this run; the
remaining daily capacity caps it too.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return matchOnce(cmd, g, limit)
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 20, "maximum number of jobs to approve in this run")
	return cmd
}

// alertReview lists the jobs the auditor sent to manual review (location,
// visa or eligibility doubts): the engine does not apply to them.
func alertReview(cmd *cobra.Command, a *app.App, ids []int64) {
	if len(ids) == 0 {
		return
	}
	var b strings.Builder
	for _, id := range ids {
		j, err := a.Store.GetJob(cmd.Context(), id)
		if err != nil || j == nil {
			continue
		}
		link := j.URL
		if link == "" {
			link = j.ApplyURL
		}
		fmt.Fprintf(&b, "- %s — %s (%s)\n  %s\n  %s\n\n", j.Company, j.Title, orNone(j.Location), link, textutil.Truncate(j.Reason, 300))
	}
	a.Notifier(cmd.Context()).Send(cmd.Context(), "", fmt.Sprintf("%d job(s) need your decision", len(ids)),
		"The auditor liked these jobs but has a doubt about location, visa or eligibility, so the engine did not apply:\n\n"+
			b.String()+"Apply by hand if they make sense. The list: ./bin/job-engine status --review\n")
}

// reevaluateOnCVChange sends the jobs REJECTED by the negative gate or the
// coverage back to matching the first time a master_cv.yaml content is
// matched (the version of the CV this match loaded): the skills added since
// may let them through.
func reevaluateOnCVChange(cmd *cobra.Command, a *app.App) {
	results, err := a.Requeuer().OncePerCV(cmd.Context(), a.Config.CV.Version)
	if err = errors.Join(err, reportRequeued(cmd, results)); err != nil {
		a.Log.Warn("reevaluation of REJECTED jobs after a master_cv.yaml change", "err", err)
	}
}

// matchOnce runs the matching funnel once with the current configuration
// (the match command and each cycle).
func matchOnce(cmd *cobra.Command, g *globals, limit int) error {
	a, err := g.open(cmd, config.Needs{Rules: true, CV: true})
	if err != nil {
		return err
	}
	defer a.Close()
	if qa, err := config.LoadQAMemory(a.Config.Path(config.QAMemoryFile)); err == nil {
		a.Config.QA = qa
	} else {
		a.Log.Warn("qa_memory.yaml not usable; the auditor will not see your work-authorization answers", "err", err)
	}
	reevaluateOnCVChange(cmd, a)
	res, err := a.Matcher().Run(cmd.Context(), limit)
	printf(cmd, "considered %d · stale %d · gated %d · low coverage %d · no application channel %d · duplicates merged %d\n",
		res.Considered, res.Stale, res.Gated, res.Rejected, res.NoChannel, res.Duplicates)
	printf(cmd, "ranked %d (dense=%v, reranked=%v) · capacity %d · audited %d\n",
		res.Ranked, res.DenseUsed, res.Reranked, res.Capacity, res.Audited)
	printf(cmd, "queued %d · review geo %d · partial gap %d · rejected by auditor %d\n",
		res.Queued, res.ReviewGeo, res.GapPartial, res.AuditRejected)
	if len(res.Errors) > 0 {
		printf(cmd, "warnings:\n  %s\n", strings.Join(res.Errors, "\n  "))
	}
	alertReview(cmd, a, res.ReviewIDs)
	if budget := a.Engine().LLM.MemoryBudgetGB; budget > 0 && res.Audited+res.Ranked > 0 {
		if f, ferr := a.LLM().MeasureFootprint(cmd.Context(), budget); ferr == nil && len(f.Models) > 0 {
			switch {
			case len(f.OnCPU) > 0:
				printf(cmd, "memory: %.1f GB, but %s — see `job-engine onboard`\n", f.TotalGB, strings.Join(f.OnCPU, ", "))
			case f.Over:
				printf(cmd, "memory: %.1f GB, above the %.0f GB budget (llm.memory_budget_gb)\n", f.TotalGB, budget)
			default:
				printf(cmd, "memory: %.1f GB of %.0f GB, 100%% in fast memory\n", f.TotalGB, budget)
			}
		}
	}
	return err
}
