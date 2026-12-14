// Package cli wires the job-engine command tree (Cobra). Each subcommand
// lives in its own file and delegates the real work to the internal packages.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/spf13/cobra"

	"github.com/httpepo/kalico/internal/app"
	"github.com/httpepo/kalico/internal/config"
)

// version is injected at build time:
//
//	go build -ldflags "-X github.com/httpepo/kalico/internal/cli.version=v0.1.0"
var version = "dev"

// errNotImplemented is kept for commands that may be stubbed in the future.
var errNotImplemented = errors.New("not implemented yet")

// globals are the persistent flags.
type globals struct {
	configDir string
	debug     bool
}

// Execute builds the command tree and runs it with ctx, which main cancels on
// SIGINT/SIGTERM. Cobra already prints the error, so the caller only has to
// set the exit code.
func Execute(ctx context.Context) error {
	return newRootCmd().ExecuteContext(ctx)
}

func newRootCmd() *cobra.Command {
	g := &globals{}
	root := &cobra.Command{
		Use:   "job-engine",
		Short: "Autonomous local job search & application engine",
		Long: `job-engine discovers remote and targeted on-site tech jobs, filters them
against an immutable candidate profile, compiles ATS-proof tailored resumes
and applies autonomously — 100% local, zero paid APIs.

Typical cycle:  onboard → sync-visa-db → collect → match → apply --daemon`,
		Version:      version,
		SilenceUsage: true, // runtime errors should not dump the usage text
	}
	root.PersistentFlags().StringVar(&g.configDir, "config", "config", "directory with the YAML configuration files")
	root.PersistentFlags().BoolVar(&g.debug, "debug", false, "verbose logging")

	root.AddCommand(
		newOnboardCmd(g),
		newSyncVisaDBCmd(g),
		newCollectCmd(g),
		newMatchCmd(g),
		newCycleCmd(g),
		newApplyCmd(g),
		newRequeueCmd(g),
		newMarkAppliedCmd(g),
		newStatusCmd(g),
		newPauseCmd(g),
		newResumeCmd(g),
		newLaunchdCmd(g),
	)
	return root
}

func (g *globals) logger(w io.Writer) *slog.Logger {
	level := slog.LevelInfo
	if g.debug {
		level = slog.LevelDebug
	}
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: level}))
}

// open loads the configuration and the database for a command.
func (g *globals) open(cmd *cobra.Command, needs config.Needs) (*app.App, error) {
	log := g.logger(cmd.ErrOrStderr())
	slog.SetDefault(log)
	a, err := app.Open(cmd.Context(), g.configDir, needs, log)
	if err != nil {
		return nil, err
	}
	if err := app.EnsureDirs(a.Engine().Paths); err != nil {
		a.Close()
		return nil, err
	}
	return a, nil
}

func printf(cmd *cobra.Command, format string, args ...any) {
	fmt.Fprintf(cmd.OutOrStdout(), format, args...)
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
