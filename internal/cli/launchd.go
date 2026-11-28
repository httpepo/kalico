package cli

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"text/template"

	"github.com/spf13/cobra"

	"github.com/httpepo/kalico/internal/config"
)

// launchd labels (documentation §8.2).
const (
	collectLabel = "com.jobengine.collect"
	applyLabel   = "com.jobengine.apply"
)

type launchdOptions struct {
	interval int
	limit    int
	load     bool
}

// agent is one LaunchAgent to render.
type agent struct {
	Label     string
	Args      []string
	WorkDir   string
	Log       string
	Path      string
	Interval  int  // StartInterval in seconds (0 = none)
	KeepAlive bool // restart the daemon when it exits with an error
}

var plistTemplate = template.Must(template.New("plist").Funcs(template.FuncMap{"x": xmlEscape}).Parse(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>{{x .Label}}</string>
	<key>ProgramArguments</key>
	<array>
{{- range .Args}}
		<string>{{x .}}</string>
{{- end}}
	</array>
	<key>WorkingDirectory</key>
	<string>{{x .WorkDir}}</string>
	<key>EnvironmentVariables</key>
	<dict>
		<key>PATH</key>
		<string>{{x .Path}}</string>
	</dict>
	<key>StandardOutPath</key>
	<string>{{x .Log}}</string>
	<key>StandardErrorPath</key>
	<string>{{x .Log}}</string>
	<key>RunAtLoad</key>
	<true/>
{{- if .Interval}}
	<key>StartInterval</key>
	<integer>{{.Interval}}</integer>
{{- end}}
{{- if .KeepAlive}}
	<key>KeepAlive</key>
	<dict>
		<key>SuccessfulExit</key>
		<false/>
	</dict>
	<key>ThrottleInterval</key>
	<integer>300</integer>
{{- end}}
	<key>ProcessType</key>
	<string>Background</string>
</dict>
</plist>
`))

func xmlEscape(s string) string {
	var b bytes.Buffer
	xml.EscapeText(&b, []byte(s))
	return b.String()
}

func newLaunchdCmd(g *globals) *cobra.Command {
	o := &launchdOptions{}
	cmd := &cobra.Command{
		Use:   "launchd",
		Short: "Install the macOS LaunchAgents (hourly collect+match, apply daemon)",
		Long: `Manages the two LaunchAgents of documentation §8.2 in ~/Library/LaunchAgents:

  com.jobengine.collect  keeps "cycle --every <interval>" running: collect, then
                         match, every hour by default (--interval, in seconds)
  com.jobengine.apply    keeps "apply --daemon" running (20–40 min between
                         applications, fresh < 4h jobs first, 20/day)

Both keep the Mac awake while it is on AC power (application.keep_awake) and
restart by themselves when the binary or a config file changes.

The plists point to this binary, the current directory (WorkingDirectory) and
--config, and log to data/logs/. Run the install from the project directory.`,
	}
	cmd.PersistentFlags().IntVar(&o.interval, "interval", 3600, "seconds between collect+match cycles")
	cmd.PersistentFlags().IntVar(&o.limit, "limit", 20, "match --limit used by the hourly cycle")

	install := &cobra.Command{
		Use:   "install",
		Short: "Write the plists and load them with launchctl",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			agents, err := buildAgents(g, o)
			if err != nil {
				return err
			}
			if runtime.GOOS != "darwin" {
				return errors.New("launchd is only available on macOS; on Linux use `job-engine launchd print` as a reference for a systemd timer or cron")
			}
			dir, err := launchAgentsDir()
			if err != nil {
				return err
			}
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return err
			}
			for _, a := range agents {
				os.MkdirAll(filepath.Dir(a.Log), 0o755)
				data, err := renderPlist(a)
				if err != nil {
					return err
				}
				path := filepath.Join(dir, a.Label+".plist")
				if err := os.WriteFile(path, data, 0o644); err != nil {
					return err
				}
				printf(cmd, "wrote %s\n", path)
				if o.load {
					launchctl("bootout", guiDomain()+"/"+a.Label) // ignore "not loaded"
					if out, err := launchctl("bootstrap", guiDomain(), path); err != nil {
						return fmt.Errorf("launchctl bootstrap %s: %v: %s", a.Label, err, out)
					}
					printf(cmd, "loaded %s\n", a.Label)
				}
			}
			if !o.load {
				printf(cmd, "not loaded (--load=false): launchctl bootstrap %s <plist>\n", guiDomain())
			}
			printf(cmd, "logs: %s\n", filepath.Dir(agents[0].Log))
			return nil
		},
	}
	install.Flags().BoolVar(&o.load, "load", true, "load the agents right away")

	uninstall := &cobra.Command{
		Use:   "uninstall",
		Short: "Unload the agents and remove the plists",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if runtime.GOOS != "darwin" {
				return errors.New("launchd is only available on macOS")
			}
			dir, err := launchAgentsDir()
			if err != nil {
				return err
			}
			for _, label := range []string{collectLabel, applyLabel} {
				launchctl("bootout", guiDomain()+"/"+label)
				path := filepath.Join(dir, label+".plist")
				if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
					return err
				}
				printf(cmd, "removed %s\n", label)
			}
			return nil
		},
	}

	printCmd := &cobra.Command{
		Use:   "print",
		Short: "Print the plists without installing them",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			agents, err := buildAgents(g, o)
			if err != nil {
				return err
			}
			for _, a := range agents {
				data, err := renderPlist(a)
				if err != nil {
					return err
				}
				printf(cmd, "<!-- ~/Library/LaunchAgents/%s.plist -->\n%s\n", a.Label, data)
			}
			return nil
		},
	}
	cmd.AddCommand(install, uninstall, printCmd)
	return cmd
}

// buildAgents resolves the absolute paths and builds both agents.
func buildAgents(g *globals, o *launchdOptions) ([]agent, error) {
	if o.interval < 300 {
		return nil, fmt.Errorf("--interval %d is too short (minimum 300 seconds)", o.interval)
	}
	bin, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if resolved, err := filepath.EvalSymlinks(bin); err == nil {
		bin = resolved
	}
	wd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	cfgDir, err := filepath.Abs(g.configDir)
	if err != nil {
		return nil, err
	}
	eng, err := config.LoadEngine(filepath.Join(cfgDir, config.EngineFile))
	if err != nil {
		return nil, err
	}
	logs := eng.Paths.LogsDir
	if !filepath.IsAbs(logs) {
		logs = filepath.Join(wd, logs)
	}
	path := "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
	// The cycle keeps its own timer (launchd skips StartInterval runs that
	// fall while the Mac sleeps) and, like the apply daemon, keeps the Mac
	// awake on AC power and exits when the binary or config changes.
	collectArgs := []string{bin, "--config", cfgDir, "cycle", "--every", fmt.Sprintf("%ds", o.interval), "--limit", fmt.Sprint(o.limit)}
	applyArgs := []string{bin, "--config", cfgDir, "apply", "--daemon"}
	return []agent{
		{Label: collectLabel, Args: collectArgs, WorkDir: wd, Log: filepath.Join(logs, "collect.log"), Path: path, KeepAlive: true},
		{Label: applyLabel, Args: applyArgs, WorkDir: wd, Log: filepath.Join(logs, "apply.log"), Path: path, KeepAlive: true},
	}, nil
}

func renderPlist(a agent) ([]byte, error) {
	var b bytes.Buffer
	err := plistTemplate.Execute(&b, a)
	return b.Bytes(), err
}

func launchAgentsDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "Library", "LaunchAgents"), nil
}

func guiDomain() string { return fmt.Sprintf("gui/%d", os.Getuid()) }

func launchctl(args ...string) (string, error) {
	out, err := exec.Command("launchctl", args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// shellQuote quotes s for /bin/sh.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
