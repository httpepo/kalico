package cli

import "github.com/spf13/cobra"

func newSyncVisaDBCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "sync-visa-db",
		Short: "Import the USCIS H-1B Employer Data Hub CSV",
		Long: `Imports the public USCIS H-1B Employer Data Hub CSV into the local
us_visa_sponsors table. On-site San Francisco jobs are only accepted from
employers with a real H-1B approval history (or an explicit sponsorship
mention in the job description). Run it once a year, when USCIS publishes
new data.`,
		Args: cobra.NoArgs,
		RunE: notImplemented,
	}
	cmd.Flags().String("csv", "data/h1b_employer_datahub.csv", "path to the USCIS H-1B Employer Data Hub CSV")
	return cmd
}
