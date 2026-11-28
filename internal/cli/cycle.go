package cli

import (
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/httpepo/kalico/internal/applicator"
	"github.com/httpepo/kalico/internal/collector"
	"github.com/httpepo/kalico/internal/config"
)

// errRestart ends a long-running command after the binary or a config file
// changed; launchd (KeepAlive on a failed exit) starts the new version.
var errRestart = errors.New("binary or configuration changed: exiting so launchd restarts the cycle")

func newCycleCmd(g *globals) *cobra.Command {
	var every time.Duration
	var limit, count int
	cmd := &cobra.Command{
		Use:   "cycle",
		Short: "Collect then match on a fixed interval (what launchd keeps running)",
		Long: `Runs collect followed by match every --every until stopped; this is the
com.jobengine.collect LaunchAgent (launchd install --interval). Keeping the
timer here instead of in launchd means no cycle is silently skipped.

While it runs on AC power it keeps the Mac awake (application.keep_awake), and
it exits when the binary or a config file changes so launchd starts the new
version.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if every < 5*time.Minute {
				return fmt.Errorf("--every %s is too short (minimum 5m)", every)
			}
			changed := watchFiles(watchedPaths(g)...)
			if eng, err := config.LoadEngine(filepath.Join(g.configDir, config.EngineFile)); err == nil && eng.Application.KeepAwakeOn() {
				release := applicator.KeepAwakeOnPower()
				defer release()
			}
			ctx := cmd.Context()
			for n := 1; ; n++ {
				start := time.Now()
				printf(cmd, "=== cycle %s\n", start.Format("2006-01-02 15:04:05"))
				release := applicator.KeepAwake() // a collection or inference is not cut by sleep
				if err := collectOnce(cmd, g, collector.Options{}); err != nil {
					printf(cmd, "collect failed: %v\n", err)
				}
				if ctx.Err() == nil {
					if err := matchOnce(cmd, g, limit); err != nil {
						printf(cmd, "match failed: %v\n", err)
					}
				}
				release()
				if count > 0 && n >= count {
					return nil
				}
				for next := start.Add(every); time.Now().Before(next); {
					if changed() {
						return errRestart
					}
					select {
					case <-ctx.Done():
						return nil
					case <-time.After(min(30*time.Second, time.Until(next))):
					}
				}
				if changed() {
					return errRestart
				}
			}
		},
	}
	cmd.Flags().DurationVar(&every, "every", time.Hour, "time between the starts of two cycles (minimum 5m)")
	cmd.Flags().IntVar(&limit, "limit", 20, "match --limit of each cycle")
	cmd.Flags().IntVar(&count, "count", 0, "stop after this many cycles (0 = run until stopped)")
	return cmd
}
