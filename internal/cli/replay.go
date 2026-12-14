package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/job"
	"github.com/httpepo/kalico/internal/matcher"
)

func newReplayAuditsCmd(g *globals) *cobra.Command {
	var perCategory int
	var out string
	cmd := &cobra.Command{
		Use:   "replay-audits",
		Short: "Audit stored jobs again with the current model and compare, without saving",
		Long: `Runs the LLM auditor again on jobs that already have a verdict, up to
--per-category jobs of each stored category (lowest ids first), with the
models in engine.yaml. It saves nothing: use it to judge a new model before
switching to it. --out gets one TSV row per job with the stored and the new
category, confidence and summary, the seconds the audit took, the length of
the analysis, and whether a reasoning marker leaked into the text. Run it on
a copy of data/, because opening the database migrates it.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return replayAudits(cmd, g, perCategory, out)
		},
	}
	cmd.Flags().IntVar(&perCategory, "per-category", 6, "jobs to audit again per stored category")
	cmd.Flags().StringVar(&out, "out", "", "TSV file with one row per job")
	return cmd
}

func replayAudits(cmd *cobra.Command, g *globals, perCategory int, outPath string) error {
	ctx := cmd.Context()
	a, err := g.open(cmd, config.Needs{Rules: true, CV: true, QA: true})
	if err != nil {
		return err
	}
	defer a.Close()
	jobs, err := a.Store.AuditedJobs(ctx)
	if err != nil {
		return err
	}
	sample := sampleByCategory(jobs, perCategory)
	w := io.Discard
	if outPath != "" {
		f, err := os.Create(outPath)
		if err != nil {
			return err
		}
		defer f.Close()
		w = f
	}
	fmt.Fprintln(w, strings.Join([]string{"id", "first_seen", "company", "title", "old_category", "new_category",
		"old_confidence", "new_confidence", "seconds", "analysis_chars", "leak", "error", "old_summary", "new_summary"}, "\t"))
	e := a.Engine()
	auditor := &matcher.Auditor{LLM: a.LLM(), CV: a.Config.CV, QA: a.Config.QA, Ontology: a.Ontology(),
		MinConfidence: e.Matching.MinAuditConfidence, IgnoredGaps: a.Config.Rules.IgnoredGaps}
	var t replayTotals
	for i, j := range sample {
		var old matcher.Verdict
		json.Unmarshal([]byte(j.AuditJSON), &old)
		start := time.Now()
		v, err := auditor.Audit(ctx, j)
		secs := time.Since(start).Seconds()
		t.add(j.AuditCategory, v, err, secs)
		row := []string{fmt.Sprint(j.ID), j.FirstSeenAt.UTC().Format(time.RFC3339), j.Company, j.Title,
			j.AuditCategory, "", fmt.Sprintf("%.2f", old.Confidence), "", fmt.Sprintf("%.1f", secs), "", "", "", old.Summary, ""}
		if err != nil {
			row[11] = err.Error()
		} else {
			row[5], row[7], row[9] = v.Category, fmt.Sprintf("%.2f", v.Confidence), fmt.Sprint(len(v.Analysis))
			row[10], row[13] = fmt.Sprint(leaked(v.Analysis+v.Summary)), v.Summary
		}
		fmt.Fprintln(w, tsvRow(row))
		printf(cmd, "[%d/%d] job %d: %s -> %s (%.0f s)\n", i+1, len(sample), j.ID, j.AuditCategory, row[5], secs)
	}
	printf(cmd, "%s\n", t.summary())
	return nil
}

// sampleByCategory keeps up to n jobs of each audit category, in the order
// given (the store returns them by id).
func sampleByCategory(jobs []*job.Job, n int) []*job.Job {
	taken := map[string]int{}
	var out []*job.Job
	for _, j := range jobs {
		if taken[j.AuditCategory] < n {
			taken[j.AuditCategory]++
			out = append(out, j)
		}
	}
	return out
}

// leaked reports a reasoning or chat-template marker in text that should
// hold only the model's answer.
func leaked(text string) bool {
	for _, m := range []string{"<think", "</think", "<|", "|>", "_of_turn>"} {
		if strings.Contains(text, m) {
			return true
		}
	}
	return false
}

func tsvRow(cells []string) string {
	clean := make([]string, len(cells))
	for i, c := range cells {
		clean[i] = strings.Join(strings.Fields(c), " ")
	}
	return strings.Join(clean, "\t")
}

type replayTotals struct {
	n, failed, agree, leaks, empty int
	secs                           []float64
}

func (t *replayTotals) add(oldCategory string, v *matcher.Verdict, err error, secs float64) {
	t.n++
	t.secs = append(t.secs, secs)
	switch {
	case err != nil:
		t.failed++
		return
	case v.Category == oldCategory:
		t.agree++
	}
	if leaked(v.Analysis + v.Summary) {
		t.leaks++
	}
	if strings.TrimSpace(v.Analysis) == "" {
		t.empty++
	}
}

func (t *replayTotals) summary() string {
	if t.n == 0 {
		return "no stored verdicts to audit again"
	}
	s := slices.Clone(t.secs)
	slices.Sort(s)
	pct := func(p float64) float64 { return s[min(len(s)-1, int(p*float64(len(s))))] }
	return fmt.Sprintf("audited %d: %d failed, %d with an empty analysis, %d with a reasoning marker, "+
		"%d of %d valid verdicts agree with the stored category; seconds per audit p50 %.0f, p95 %.0f, max %.0f",
		t.n, t.failed, t.empty, t.leaks, t.agree, t.n-t.failed, pct(0.5), pct(0.95), s[len(s)-1])
}
