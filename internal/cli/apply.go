package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/spf13/cobra"

	"github.com/httpepo/kalico/internal/app"
	"github.com/httpepo/kalico/internal/applicator"
	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/job"
)

func newApplyCmd(g *globals) *cobra.Command {
	var daemon, dryRun bool
	var jobID int64
	cmd := &cobra.Command{
		Use:   "apply",
		Short: "Submit applications for matched jobs",
		Long: `Applies to queued jobs through the most reliable channel available —
direct e-mail (SMTP) or deterministic browser adapters (Greenhouse, Lever,
Ashby, Workable) with IMAP security codes — after the pre-flight check
(whitelist, cooldown, CAPTCHA/login/video walls, free-text limits).

Without --daemon it applies to the next queued job (or --job) and exits.
With --daemon it keeps running and sends one application every 20–40 minutes,
freshest jobs first, up to 20 per day; SIGTERM stops it cleanly, and
job-engine pause holds it between two applications until job-engine resume.
--dry-run fills the form (or drafts the e-mail) without submitting and saves a
screenshot in data/logs.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := g.open(cmd, config.Needs{Rules: true, CV: true, QA: true})
			if err != nil {
				return err
			}
			defer a.Close()
			r, err := a.Runner(cmd.Context(), dryRun)
			if err != nil {
				return err
			}
			if daemon {
				if dryRun {
					return fmt.Errorf("--daemon and --dry-run cannot be combined")
				}
				r.Changed = watchFiles(watchedPaths(g)...)
				if a.Engine().Application.KeepAwakeOn() {
					release := applicator.KeepAwakeOnPower()
					defer release()
				}
				printf(cmd, "apply daemon started (max %d/day, every %d–%d min); Ctrl+C to stop\n",
					a.Engine().Application.MaxPerDay, a.Engine().Application.MinIntervalMinutes, a.Engine().Application.MaxIntervalMinutes)
				requeueOnNewBuild(cmd, a)
				return r.Daemon(cmd.Context())
			}
			var j *job.Job
			if jobID > 0 {
				if j, err = a.Store.GetJob(cmd.Context(), jobID); err != nil {
					return err
				}
				if j == nil {
					return fmt.Errorf("job #%d not found", jobID)
				}
			} else {
				used, err := r.SubmittedToday(cmd.Context())
				if err != nil {
					return err
				}
				if used >= a.Engine().Application.MaxPerDay && !dryRun {
					printf(cmd, "daily cap reached (%d/%d)\n", used, a.Engine().Application.MaxPerDay)
					return nil
				}
				if j, err = r.Next(cmd.Context(), nil); err != nil {
					return err
				}
				if j == nil {
					printf(cmd, "no queued job; run `job-engine collect && job-engine match` first\n")
					return nil
				}
			}
			out := r.Apply(cmd.Context(), j)
			status := string(out.Status)
			switch {
			case status == "" && dryRun:
				status = "dry run, nothing submitted"
			case status == "":
				status = "left in the queue"
			}
			printf(cmd, "#%d %s — %s via %s: %s\n  %s\n", out.JobID, out.Company, out.Title, orNone(out.Channel), status, out.Detail)
			return nil
		},
	}
	cmd.Flags().BoolVar(&daemon, "daemon", false, "keep running and apply on a jittered schedule")
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "fill but do not submit")
	cmd.Flags().Int64Var(&jobID, "job", 0, "apply to this job id instead of the next queued one")
	return cmd
}

// requeueOnNewBuild runs `requeue --failed` the first time a build starts the
// daemon: the new binary may carry the fix of the failures.
func requeueOnNewBuild(cmd *cobra.Command, a *app.App) {
	build, err := buildStamp()
	if err == nil {
		var results []applicator.Requeued
		results, err = a.Requeuer().OncePerBuild(cmd.Context(), build)
		err = errors.Join(err, reportRequeued(cmd, results))
	}
	if err != nil {
		a.Log.Warn("requeue of FAILED jobs after a new build", "err", err)
	}
}

// buildStamp identifies this binary by its size and modification time.
func buildStamp() (string, error) {
	bin, err := os.Executable()
	if err != nil {
		return "", err
	}
	s, err := stampOf(bin)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%d %s", s.size, s.mod.UTC().Format(time.RFC3339Nano)), nil
}

// watchedPaths are the files whose change restarts a long-running command:
// this binary and the configuration files.
func watchedPaths(g *globals) []string {
	var paths []string
	if bin, err := os.Executable(); err == nil {
		paths = append(paths, bin)
	}
	for _, f := range []string{config.EngineFile, config.ProfileRulesFile, config.MasterCVFile, config.QAMemoryFile} {
		paths = append(paths, filepath.Join(g.configDir, f))
	}
	return paths
}

// settle is how long a changed file must stay untouched before it counts,
// so a binary still being written by `make build` is not started.
var settle = 15 * time.Second

// fileStamp is the size and modification time of a file.
type fileStamp struct {
	size int64
	mod  time.Time
}

// stampOf reads the stamp of a file, following symlinks.
func stampOf(p string) (fileStamp, error) {
	if real, err := filepath.EvalSymlinks(p); err == nil {
		p = real
	}
	fi, err := os.Stat(p)
	if err != nil {
		return fileStamp{}, err
	}
	return fileStamp{fi.Size(), fi.ModTime()}, nil
}

// watchFiles snapshots the size and modification time of files and returns
// a function reporting whether any of them changed (and settled) since.
func watchFiles(paths ...string) func() bool {
	start := map[string]fileStamp{}
	for _, p := range paths {
		if s, err := stampOf(p); err == nil {
			start[p] = s
		}
	}
	return func() bool {
		for p, before := range start {
			now, err := stampOf(p)
			if err == nil && now != before && time.Since(now.mod) >= settle {
				return true
			}
		}
		return false
	}
}

func orNone(s string) string {
	if s == "" {
		return "no channel"
	}
	return s
}
