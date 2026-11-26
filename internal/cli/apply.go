package cli

import "github.com/spf13/cobra"

func newApplyCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "apply",
		Short: "Submit applications for matched jobs",
		Long: `Applies to matched jobs through the most reliable channel available —
direct email (SMTP) or deterministic browser adapters (Greenhouse, Lever,
Ashby, Workable) with IMAP verification codes — after the pre-flight check.
With --daemon it keeps running and sends one application every 20–40
minutes, freshest jobs first, up to 20 per day.`,
		Args: cobra.NoArgs,
		RunE: notImplemented,
	}
	cmd.Flags().Bool("daemon", false, "keep running and apply on a jittered schedule")
	return cmd
}
