package cli

import "github.com/spf13/cobra"

func newStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show pipeline counters and today's application quota",
		Args:  cobra.NoArgs,
		RunE:  notImplemented,
	}
}
