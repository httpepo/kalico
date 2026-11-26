// Command job-engine is the Kalico CLI and daemon: it collects job postings,
// matches them against the candidate profile and applies autonomously.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/httpepo/kalico/internal/cli"
)

func main() {
	os.Exit(run())
}

func run() int {
	// Cancel the command context on Ctrl+C or when launchd stops the job.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := cli.Execute(ctx); err != nil {
		return 1
	}
	return 0
}
