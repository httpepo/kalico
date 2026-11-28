package applicator

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/stealth"
)

// chromeCandidates are checked in order; on macOS the native Google Chrome
// app comes first (avoids Gatekeeper/code-signing issues with downloads).
func chromeCandidates() []string {
	switch runtime.GOOS {
	case "darwin":
		home, _ := os.UserHomeDir()
		return []string{
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			filepath.Join(home, "Applications/Google Chrome.app/Contents/MacOS/Google Chrome"),
			"/Applications/Chromium.app/Contents/MacOS/Chromium",
			"/Applications/Google Chrome Canary.app/Contents/MacOS/Google Chrome Canary",
		}
	default:
		var out []string
		for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser"} {
			if p, err := exec.LookPath(name); err == nil {
				out = append(out, p)
			}
		}
		return out
	}
}

// FindChrome returns the browser binary to drive: the configured path, the
// local Google Chrome/Chromium, or rod's managed browser if already present.
// An empty result lets rod download its managed Chromium.
func FindChrome(configured string) string {
	if configured != "" {
		return configured
	}
	for _, p := range chromeCandidates() {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	if p, ok := launcher.LookPath(); ok {
		return p
	}
	return ""
}

// Browser is a launched Chrome with a persistent profile.
type Browser struct {
	*rod.Browser
	launcher *launcher.Launcher
}

// LaunchOptions configure the browser.
type LaunchOptions struct {
	Bin        string
	ProfileDir string
	Headless   bool
}

// Launch starts Chrome with the persistent profile (cookies and form
// autofill history survive between runs, like a regular user).
func Launch(o LaunchOptions) (*Browser, error) {
	if o.ProfileDir == "" {
		return nil, errors.New("browser: profile directory required")
	}
	dir, err := filepath.Abs(o.ProfileDir)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	l := launcher.New().UserDataDir(dir).
		Set("disable-blink-features", "AutomationControlled").
		Set("window-size", "1366,900").
		Set("lang", "en-US").
		Delete("enable-automation")
	if bin := FindChrome(o.Bin); bin != "" {
		l = l.Bin(bin)
	}
	if o.Headless {
		l = l.HeadlessNew(true)
	} else {
		l = l.Headless(false)
	}
	if runtime.GOOS == "linux" && os.Geteuid() == 0 {
		l = l.NoSandbox(true) // containers run as root
	}
	u, err := l.Launch()
	if err != nil {
		return nil, fmt.Errorf("launch chrome: %w", err)
	}
	b := rod.New().ControlURL(u)
	if err := b.Connect(); err != nil {
		l.Kill()
		return nil, fmt.Errorf("connect chrome: %w", err)
	}
	return &Browser{Browser: b, launcher: l}, nil
}

// StealthPage opens a tab with go-rod/stealth evasions injected.
func (b *Browser) StealthPage() (*rod.Page, error) { return stealth.Page(b.Browser) }

// Close shuts the browser down, keeping the profile directory.
func (b *Browser) Close() {
	b.Browser.Close()
	b.launcher.Kill()
}
