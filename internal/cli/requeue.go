package cli

import (
	"errors"
	"fmt"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/httpepo/kalico/internal/applicator"
	"github.com/httpepo/kalico/internal/config"
)

func newRequeueCmd(g *globals) *cobra.Command {
	var failed bool
	cmd := &cobra.Command{
		Use:   "requeue <job id>... | --failed",
		Short: "Send FAILED, reviewed or answered jobs to the queue again, or REJECTED jobs back to matching",
		Long: fmt.Sprintf(`Puts FAILED jobs back in the queue (QUEUED) once the cause is fixed. Each job
is checked again against the current profile_rules.yaml and negative gate — all
but the age, since a fix may take days — and turns SKIPPED_RULES when they
refuse it. A missing or unusable resume is compiled again. The daemon then
applies with the usual pace, daily cap, circuit breaker and pre-flight checks.

Requeued by id, the jobs held for you go back the same way: GAP_PARTIAL and
REVIEW_GEO once you reviewed them, SKIPPED_TEXTAREAS and SKIPPED_LOW_CONFIDENCE
once the answers they lacked are in qa_memory.yaml.

A REJECTED job goes back to matching (NEW) instead, whoever rejected it: after
the profile rules (age apart again), the next match runs the negative gate, the
coverage, the auditor and the resume with the current master_cv.yaml. Each
match does this by itself, once per master_cv.yaml content, for the jobs the
gate or the coverage rejected.

--failed takes every FAILED job except those already requeued %d times and the
"unconfirmed after submit" ones, which may have reached the company: requeue
them by id once you have checked the mailbox or the ATS. The apply daemon runs
--failed by itself the first time a new build starts.`, applicator.RequeueLimit),
		RunE: func(cmd *cobra.Command, args []string) error {
			if failed == (len(args) > 0) {
				return errors.New("give the job ids or --failed")
			}
			ids, err := jobIDs(args)
			if err != nil {
				return err
			}
			a, err := g.open(cmd, config.Needs{Rules: true, CV: true})
			if err != nil {
				return err
			}
			defer a.Close()
			q := a.Requeuer()
			if !failed {
				return reportRequeued(cmd, q.RequeueIDs(cmd.Context(), ids))
			}
			results, err := q.RequeueFailed(cmd.Context())
			if err == nil && len(results) == 0 {
				printf(cmd, "no FAILED job\n")
			}
			return errors.Join(err, reportRequeued(cmd, results))
		},
	}
	cmd.Flags().BoolVar(&failed, "failed", false,
		fmt.Sprintf("requeue every FAILED job (up to %d times each, never the unconfirmed ones)", applicator.RequeueLimit))
	return cmd
}

func jobIDs(args []string) ([]int64, error) {
	ids := make([]int64, 0, len(args))
	for _, a := range args {
		id, err := strconv.ParseInt(a, 10, 64)
		if err != nil || id <= 0 {
			return nil, fmt.Errorf("%q is not a job id", a)
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// reportRequeued prints one line per job; the error counts the jobs that
// could not be requeued.
func reportRequeued(cmd *cobra.Command, results []applicator.Requeued) error {
	failures := 0
	for _, r := range results {
		name := fmt.Sprintf("#%d %s — %s", r.JobID, r.Company, r.Title)
		if r.Company == "" && r.Title == "" {
			name = fmt.Sprintf("#%d", r.JobID)
		}
		if r.Err != nil {
			printf(cmd, "%s: not requeued: %v\n", name, r.Err)
			failures++
			continue
		}
		printf(cmd, "%s: %s (%s)\n", name, r.Status, r.Detail)
	}
	if failures > 0 {
		return fmt.Errorf("%d job(s) not requeued", failures)
	}
	return nil
}
