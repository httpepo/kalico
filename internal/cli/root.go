// Package cli wires the job-engine command tree (Cobra). Each subcommand
// lives in its own file and delegates the real work to the internal packages.
package cli

import (
	"context"
	"errors"
	"fmt"

	"github.com/spf13/cobra"
)

// version is injected at build time:
//
//	go build -ldflags "-X github.com/httpepo/kalico/internal/cli.version=v0.1.0"
var version = "dev"

// errNotImplemented is returned by commands that are still stubs.
var errNotImplemented = errors.New("not implemented yet")

// Execute builds the command tree and runs it with ctx, which main cancels on
// SIGINT/SIGTERM. Cobra already prints the error, so the caller only has to
// set the exit code.
func Execute(ctx context.Context) error {
	return newRootCmd().ExecuteContext(ctx)
}

func newRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:   "job-engine",
		Short: "Autonomous local job search & application engine",
		Long: `job-engine discovers remote and targeted on-site tech jobs, filters them
against an immutable candidate profile, compiles ATS-proof tailored resumes
and applies autonomously — 100% local, zero paid APIs.`,
		Version:      version,
		SilenceUsage: true, // runtime errors should not dump the usage text
	}

	root.AddCommand(
		newOnboardCmd(),
		newSyncVisaDBCmd(),
		newCollectCmd(),
		newMatchCmd(),
		newApplyCmd(),
		newStatusCmd(),
	)
	return root
}

// notImplemented is the RunE shared by stub commands.
func notImplemented(cmd *cobra.Command, _ []string) error {
	return fmt.Errorf("%s: %w", cmd.Name(), errNotImplemented)
}
