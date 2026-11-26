package cli

import "github.com/spf13/cobra"

func newOnboardCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "onboard",
		Short: "Prepare the local environment (configs, database, dependencies)",
		Long: `Creates the data/ directories, copies the config/*.example.yaml files,
initializes the SQLite database and checks the external dependencies
(Google Chrome, typst, pdftotext, Ollama and its models).`,
		Args: cobra.NoArgs,
		RunE: notImplemented,
	}
}
