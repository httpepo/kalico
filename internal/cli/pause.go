package cli

import (
	"github.com/spf13/cobra"

	"github.com/httpepo/kalico/internal/config"
)

func newPauseCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "pause",
		Short: "Stop applying after the application in progress, until resume",
		Long: `Holds the apply daemon: it finishes the application in progress, never cuts a
form in half the way stopping launchd does, and waits until job-engine resume.
collect and match go on, so the queue keeps filling. status shows the pause.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := g.open(cmd, config.Needs{})
			if err != nil {
				return err
			}
			defer a.Close()
			if err := a.Store.PauseApplying(cmd.Context()); err != nil {
				return err
			}
			printf(cmd, "applying paused: the apply daemon finishes the application in progress and waits for job-engine resume\n")
			return nil
		},
	}
}

func newResumeCmd(g *globals) *cobra.Command {
	return &cobra.Command{
		Use:   "resume",
		Short: "Apply again after pause",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := g.open(cmd, config.Needs{})
			if err != nil {
				return err
			}
			defer a.Close()
			if err := a.Store.ResumeApplying(cmd.Context()); err != nil {
				return err
			}
			printf(cmd, "applying resumed\n")
			return nil
		},
	}
}
