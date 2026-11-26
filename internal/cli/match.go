package cli

import "github.com/spf13/cobra"

func newMatchCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "match",
		Short: "Rank collected jobs and compile tailored resumes",
		Long: `Runs the matching funnel over the collected postings — MinHash/LSH dedup,
negative gate + Tversky index, BM25F + embeddings fused with RRF (boosting
postings under 4h old) and the local LLM auditor — then compiles a tailored
Typst resume for each selected job.`,
		Args: cobra.NoArgs,
		RunE: notImplemented,
	}
	cmd.Flags().Int("limit", 20, "maximum number of jobs to select")
	return cmd
}
