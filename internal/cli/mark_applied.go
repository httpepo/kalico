package cli

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/httpepo/kalico/internal/app"
	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/db"
)

// markedByHand is the reason and detail of an application recorded by
// mark-applied.
const markedByHand = "applied by hand (job-engine mark-applied)"

func newMarkAppliedCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "mark-applied <job id>...",
		Short: "Record applications you made by hand",
		Long: `Records that you applied to these jobs yourself — typically the ones the engine
cannot apply to (no e-mail or whitelisted ATS form, SKIPPED_DOMAIN). Each job
becomes SUBMITTED with an application on the "manual" channel: status lists it,
and the company cooldown (application.company_cooldown_days) keeps the engine
away from the company's other jobs. The daily cap only counts the engine's own
applications.

A QUEUED job leaves the queue: mark it before you apply to it by hand, so the
daemon does not take it meanwhile. SUBMITTED and CONFIRMED jobs are refused.`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ids, err := jobIDs(args)
			if err != nil {
				return err
			}
			a, err := g.open(cmd, config.Needs{})
			if err != nil {
				return err
			}
			defer a.Close()
			failures := 0
			for _, id := range ids {
				if err := markApplied(cmd, a, id); err != nil {
					printf(cmd, "#%d: not marked: %v\n", id, err)
					failures++
				}
			}
			if failures > 0 {
				return fmt.Errorf("%d job(s) not marked", failures)
			}
			return nil
		},
	}
}

func markApplied(cmd *cobra.Command, a *app.App, id int64) error {
	ctx := cmd.Context()
	err := a.Store.MarkApplied(ctx, id, markedByHand)
	j, getErr := a.Store.GetJob(ctx, id)
	switch {
	case getErr != nil:
		return getErr
	case j == nil:
		return fmt.Errorf("job #%d not found", id)
	case errors.Is(err, db.ErrStatusChanged):
		return fmt.Errorf("%s — %s is already %s", j.Company, j.Title, j.Status)
	case err != nil:
		return err
	}
	until := a.Store.Now().AddDate(0, 0, a.Engine().Application.CooldownDays)
	printf(cmd, "#%d %s — %s: SUBMITTED by hand (company cooldown until %s)\n", j.ID, j.Company, j.Title,
		until.Format("2006-01-02"))
	return nil
}
