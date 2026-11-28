package cli

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/db"
)

func newSyncVisaDBCmd(g *globals) *cobra.Command {
	var files []string
	cmd := &cobra.Command{
		Use:   "sync-visa-db",
		Short: "Import the USCIS H-1B Employer Data Hub CSV",
		Long: `Imports the public USCIS H-1B Employer Data Hub file(s) into the local
us_visa_sponsors table. On-site San Francisco jobs are only accepted from
employers with a real H-1B approval history (or an explicit sponsorship
mention in the job description). Run it once a year, when USCIS publishes
new data. Several files (fiscal years) can be given; they are merged.

Download: uscis.gov → Tools → Reports and Studies → H-1B Employer Data Hub.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := g.open(cmd, config.Needs{})
			if err != nil {
				return err
			}
			defer a.Close()
			var all []db.VisaSponsor
			for _, pattern := range files {
				matches, err := filepath.Glob(pattern)
				if err != nil || len(matches) == 0 {
					return fmt.Errorf("no file matches %s", pattern)
				}
				for _, path := range matches {
					f, err := os.Open(path)
					if err != nil {
						return err
					}
					rows, err := db.ParseUSCIS(f)
					f.Close()
					if err != nil {
						return fmt.Errorf("%s: %w", path, err)
					}
					printf(cmd, "%s: %d rows\n", path, len(rows))
					all = append(all, rows...)
				}
			}
			n, err := a.Store.ReplaceVisaSponsors(cmd.Context(), all)
			if err != nil {
				return err
			}
			printf(cmd, "us_visa_sponsors: %d employers\n", n)
			return nil
		},
	}
	cmd.Flags().StringSliceVar(&files, "csv", []string{"data/h1b_employer_datahub.csv"}, "USCIS H-1B Employer Data Hub file(s); globs and repeats allowed")
	return cmd
}
