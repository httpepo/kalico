package cli

import (
	"fmt"
	"io"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/httpepo/kalico/internal/applicator"
	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/job"
	"github.com/httpepo/kalico/internal/textutil"
)

// statusOrder is the display order of the pipeline counters.
var statusOrder = []job.Status{
	job.StatusNew, job.StatusQueued, job.StatusSubmitted, job.StatusConfirmed,
	job.StatusReviewGeo, job.StatusGapPartial, job.StatusRejected, job.StatusSkippedRules, job.StatusDuplicate,
	job.StatusSkippedCooldown, job.StatusSkippedDomain, job.StatusSkippedCaptcha, job.StatusSkippedLogin,
	job.StatusSkippedMedia, job.StatusSkippedTextareas, job.StatusSkippedLowConfidence, job.StatusSkippedClosed, job.StatusSkippedFormat,
	job.StatusFailed,
}

func newStatusCmd(g *globals) *cobra.Command {
	var limit int
	var reset, review bool
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show pipeline counters, today's quota, the queue and recent applications",
		Long: `Prints today's application quota, the job counters per pipeline status, the
next queued jobs (fresh < 4h first), the FAILED jobs with their requeues, the
latest applications, the last run of every source, the circuit breakers and
the size of the company/visa tables.

--review lists the jobs the auditor sent to manual review (REVIEW_GEO and
GAP_PARTIAL) with their links, so you can apply to them by hand.
--reset-breakers resumes adapters paused after 3 consecutive failures.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := g.open(cmd, config.Needs{})
			if err != nil {
				return err
			}
			defer a.Close()
			ctx := cmd.Context()
			out := cmd.OutOrStdout()
			if reset {
				if err := a.Store.ResetAdapters(ctx); err != nil {
					return err
				}
				printf(cmd, "circuit breakers reset\n\n")
			}
			loc, fresh := time.Local, 4.0
			if r, err := config.LoadProfileRules(a.Config.Path(config.ProfileRulesFile)); err == nil {
				loc, fresh = r.Freshness.Location(), r.Freshness.IdealMaxAgeHours
			}
			now := a.Store.Now().In(loc)
			app := a.Engine().Application

			midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
			today, err := a.Store.SubmittedSince(ctx, midnight)
			if err != nil {
				return err
			}
			printf(cmd, "Today (%s, %s): %d/%d applications submitted\n", now.Format("Mon 02 Jan 15:04"), loc, today, app.MaxPerDay)

			counts, err := a.Store.CountByStatus(ctx)
			if err != nil {
				return err
			}
			printf(cmd, "\nPipeline\n  %s\n", formatCounts(counts))

			if review {
				jobs, err := a.Store.JobsByStatus(ctx, job.StatusReviewGeo, job.StatusGapPartial)
				if err != nil {
					return err
				}
				printf(cmd, "\nManual review (%d)\n", len(jobs))
				if len(jobs) == 0 {
					printf(cmd, "  nothing waiting\n")
				}
				w := table(out)
				if len(jobs) > 0 {
					fmt.Fprintln(w, "  ID\tCATEGORY\tAGE\tCOMPANY\tTITLE\tLINK\tWHY")
				}
				for _, j := range jobs {
					fmt.Fprintf(w, "  %d\t%s\t%s\t%s\t%s\t%s\t%s\n", j.ID, j.Status, age(now, j.EffectivePublishedAt()),
						textutil.Truncate(j.Company, 24), textutil.Truncate(j.Title, 40), firstNonEmpty(j.ApplyURL, j.URL, j.ApplyEmail),
						textutil.Truncate(j.Reason, 70))
				}
				w.Flush()
			}

			queued, err := a.Store.JobsByStatus(ctx, job.StatusQueued)
			if err != nil {
				return err
			}
			sort.SliceStable(queued, func(i, k int) bool {
				fi := now.Sub(queued[i].EffectivePublishedAt()).Hours() <= fresh
				fk := now.Sub(queued[k].EffectivePublishedAt()).Hours() <= fresh
				if fi != fk {
					return fi
				}
				return queued[i].Score > queued[k].Score
			})
			printf(cmd, "\nQueue (%d; next first)\n", len(queued))
			if len(queued) > 0 {
				w := table(out)
				fmt.Fprintln(w, "  ID\tAGE\tSCORE\tCOMPANY\tTITLE\tREGION")
				for i, j := range queued {
					if i == limit {
						break
					}
					fmt.Fprintf(w, "  %d\t%s\t%.4f\t%s\t%s\t%s\n", j.ID, age(now, j.EffectivePublishedAt()), j.Score,
						textutil.Truncate(j.Company, 24), textutil.Truncate(j.Title, 48), j.Region)
				}
				w.Flush()
			}

			failed, err := a.Store.JobsByStatus(ctx, job.StatusFailed)
			if err != nil {
				return err
			}
			if len(failed) > 0 {
				printf(cmd, "\nFailed (%d)\n", len(failed))
				w := table(out)
				fmt.Fprintln(w, "  ID\tCOMPANY\tTITLE\tREQUEUES\tWHY")
				for i, j := range failed {
					if i == limit {
						break
					}
					fmt.Fprintf(w, "  %d\t%s\t%s\t%d\t%s\n", j.ID, textutil.Truncate(j.Company, 24), textutil.Truncate(j.Title, 40),
						j.Requeues, textutil.Truncate(j.Reason, 70))
				}
				w.Flush()
				printf(cmd, "  (job-engine requeue <id> sends one again after the fix; a new build requeues them by itself,\n"+
					"   up to %d times each, but never the \"unconfirmed after submit\" ones: check the mailbox or the ATS first)\n",
					applicator.RequeueLimit)
			}

			apps, err := a.Store.RecentApplications(ctx, limit)
			if err != nil {
				return err
			}
			printf(cmd, "\nRecent applications\n")
			if len(apps) == 0 {
				printf(cmd, "  none yet\n")
			} else {
				w := table(out)
				fmt.Fprintln(w, "  WHEN\tSTATUS\tCHANNEL\tCOMPANY\tTITLE\tDETAIL")
				for _, ap := range apps {
					fmt.Fprintf(w, "  %s\t%s\t%s\t%s\t%s\t%s\n", ap.StartedAt.In(loc).Format("Jan 02 15:04"), ap.Status, ap.Channel,
						textutil.Truncate(ap.Company, 24), textutil.Truncate(ap.Title, 40), textutil.Truncate(ap.Detail, 60))
				}
				w.Flush()
			}

			runs, err := a.Store.LatestSourceRuns(ctx)
			if err != nil {
				return err
			}
			printf(cmd, "\nSources (last run)\n")
			if len(runs) == 0 {
				printf(cmd, "  never collected: run `job-engine collect`\n")
			} else {
				w := table(out)
				fmt.Fprintln(w, "  SOURCE\tLAST RUN\tFETCHED\tNEW\tERROR")
				for _, r := range runs {
					fmt.Fprintf(w, "  %s\t%s\t%d\t%d\t%s\n", r.Source, age(now, r.StartedAt)+" ago", r.Fetched, r.Inserted, textutil.Truncate(r.Error, 70))
				}
				w.Flush()
			}

			states, err := a.Store.AdapterStates(ctx)
			if err != nil {
				return err
			}
			var breakers []string
			for _, s := range states {
				switch {
				case s.Paused:
					resume := s.PausedAt.Add(time.Duration(app.BreakerCooldownHours) * time.Hour)
					breakers = append(breakers, fmt.Sprintf("%s PAUSED since %s (half-open retry after %s): %s",
						s.Adapter, s.PausedAt.In(loc).Format("Jan 02 15:04"), resume.In(loc).Format("Jan 02 15:04"), textutil.Truncate(s.LastError, 80)))
				case s.ConsecutiveFailures > 0:
					breakers = append(breakers, fmt.Sprintf("%s %d consecutive failure(s): %s", s.Adapter, s.ConsecutiveFailures, textutil.Truncate(s.LastError, 80)))
				}
			}
			printf(cmd, "\nCircuit breakers\n")
			if len(breakers) == 0 {
				printf(cmd, "  all adapters closed (healthy)\n")
			} else {
				printf(cmd, "  %s\n  (job-engine status --reset-breakers resumes them now)\n", strings.Join(breakers, "\n  "))
			}

			boards, err := a.Store.BoardCounts(ctx)
			if err != nil {
				return err
			}
			visa, err := a.Store.VisaSponsorCount(ctx)
			if err != nil {
				return err
			}
			printf(cmd, "\nCompany boards: %s\nH-1B sponsors: %d\n", formatMap(boards), visa)
			return nil
		},
	}
	cmd.Flags().IntVar(&limit, "limit", 10, "rows per table")
	cmd.Flags().BoolVar(&review, "review", false, "list the jobs waiting for manual review")
	cmd.Flags().BoolVar(&reset, "reset-breakers", false, "resume every paused applicator adapter")
	return cmd
}

func formatCounts(counts map[job.Status]int) string {
	var parts []string
	seen := map[job.Status]bool{}
	for _, st := range statusOrder {
		seen[st] = true
		if n := counts[st]; n > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", st, n))
		}
	}
	var extra []string
	for st, n := range counts {
		if !seen[st] && n > 0 {
			extra = append(extra, fmt.Sprintf("%s %d", st, n))
		}
	}
	sort.Strings(extra)
	parts = append(parts, extra...)
	if len(parts) == 0 {
		return "no jobs yet"
	}
	return strings.Join(parts, " · ")
}

func formatMap(m map[string]int) string {
	if len(m) == 0 {
		return "none yet"
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s %d", k, m[k])
	}
	return strings.Join(parts, " · ")
}

// age formats the time elapsed since t compactly: 45m, 3h12m, 2d4h.
func age(now, t time.Time) string {
	if t.IsZero() {
		return "?"
	}
	d := now.Sub(t)
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
	default:
		return fmt.Sprintf("%dd%dh", int(d.Hours())/24, int(d.Hours())%24)
	}
}

func table(w io.Writer) *tabwriter.Writer { return tabwriter.NewWriter(w, 0, 2, 2, ' ', 0) }

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
