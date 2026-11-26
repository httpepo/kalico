package cli

import "github.com/spf13/cobra"

func newCollectCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "collect",
		Short: "Fetch new postings from ATS endpoints and remote job boards",
		Long: `Queries public ATS endpoints (Greenhouse, Lever, Ashby, Workable,
SmartRecruiters, ...) and open remote job boards concurrently, applies
profile_rules.yaml (same-day freshness, geography, language, visa) and
stores the surviving postings in SQLite. Meant to run every hour.`,
		Args: cobra.NoArgs,
		RunE: notImplemented,
	}
}
