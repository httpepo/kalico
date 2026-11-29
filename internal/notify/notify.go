// Package notify tells the candidate what the engine did without reading
// logs: an e-mail to their own mailbox and a macOS notification for each
// application sent and for problems (rate limiting, a paused adapter, jobs
// that need a human decision).
package notify

import (
	"context"
	"log/slog"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"github.com/httpepo/kalico/internal/mail"
)

// Mailer sends one message (mail.Client).
type Mailer interface {
	Send(ctx context.Context, m mail.Outgoing) error
}

// KV remembers when each problem was last reported (db.Store).
type KV interface {
	GetKV(ctx context.Context, key string) (string, bool, error)
	SetKV(ctx context.Context, key, value string) error
}

// Notifier delivers alerts. A nil *Notifier is valid and does nothing.
type Notifier struct {
	Mail   Mailer        // nil: no e-mail
	To     string        // recipient, normally the engine's own mailbox
	Mac    bool          // macOS Notification Center via osascript
	KV     KV            // nil: problems are not rate limited
	Repeat time.Duration // the same problem is reported at most this often
	Now    func() time.Time
	Log    *slog.Logger

	banner func(title, text string) error // tests replace osascript
}

// Send delivers one alert. A non-empty key marks a recurring problem: it is
// sent at most once per Repeat. Delivery failures are logged, never fatal.
func (n *Notifier) Send(ctx context.Context, key, subject, body string) {
	if n == nil {
		return
	}
	if key != "" && n.KV != nil {
		k := "alert:" + key
		if v, ok, err := n.KV.GetKV(ctx, k); err == nil && ok {
			if last, err := time.Parse(time.RFC3339, v); err == nil && n.now().Sub(last) < n.Repeat {
				return
			}
		}
		if err := n.KV.SetKV(ctx, k, n.now().Format(time.RFC3339)); err != nil {
			n.log().Warn("alert state not saved", "key", key, "err", err)
		}
	}
	n.deliver(ctx, subject, body, nil)
}

// SendReport delivers the report of an application with its attachments
// (the resume sent). Delivery failures are logged, never fatal.
func (n *Notifier) SendReport(ctx context.Context, subject, body string, attachments []mail.Attachment) {
	if n == nil {
		return
	}
	n.deliver(ctx, subject, body, attachments)
}

func (n *Notifier) deliver(ctx context.Context, subject, body string, attachments []mail.Attachment) {
	if n.Mail != nil && n.To != "" {
		m := mail.Outgoing{To: n.To, Subject: mail.AlertPrefix + " " + subject, Body: body, Attachments: attachments}
		if err := n.Mail.Send(ctx, m); err != nil {
			n.log().Warn("alert e-mail not sent", "subject", subject, "err", err)
		}
	}
	if n.Mac {
		banner := n.banner
		if banner == nil {
			banner = macBanner
		}
		if err := banner("Kalico", subject); err != nil {
			n.log().Warn("macOS notification not shown", "err", err)
		}
	}
	n.log().Info("alert", "subject", subject)
}

func (n *Notifier) now() time.Time {
	if n.Now != nil {
		return n.Now()
	}
	return time.Now()
}

func (n *Notifier) log() *slog.Logger {
	if n.Log != nil {
		return n.Log
	}
	return slog.Default()
}

// macBanner shows a Notification Center banner (no-op off macOS).
func macBanner(title, text string) error {
	if runtime.GOOS != "darwin" {
		return nil
	}
	script := `display notification "` + appleScriptString(text) + `" with title "` + appleScriptString(title) + `"`
	return exec.Command("/usr/bin/osascript", "-e", script).Run()
}

// appleScriptString escapes text for a double-quoted AppleScript literal.
func appleScriptString(s string) string {
	if r := []rune(s); len(r) > 200 {
		s = string(r[:200])
	}
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", " ", "\r", " ").Replace(s)
}
