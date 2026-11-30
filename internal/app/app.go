// Package app wires configuration, database and services together for the
// CLI commands.
package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/httpepo/kalico/internal/applicator"
	"github.com/httpepo/kalico/internal/collector"
	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/db"
	"github.com/httpepo/kalico/internal/llm"
	"github.com/httpepo/kalico/internal/mail"
	"github.com/httpepo/kalico/internal/matcher"
	"github.com/httpepo/kalico/internal/notify"
	"github.com/httpepo/kalico/internal/resume"
	"github.com/httpepo/kalico/internal/rules"
)

// App is an opened project: configuration plus database.
type App struct {
	Config *config.Bundle
	Store  *db.Store
	Log    *slog.Logger
}

// Open loads the configuration files listed in needs and opens the database.
func Open(ctx context.Context, configDir string, needs config.Needs, log *slog.Logger) (*App, error) {
	b, err := config.LoadBundle(configDir, needs)
	if err != nil {
		return nil, fmt.Errorf("%w\n(run `job-engine onboard` to create the files from the examples)", err)
	}
	store, err := db.Open(ctx, b.Engine.Paths.Database)
	if err != nil {
		return nil, err
	}
	return &App{Config: b, Store: store, Log: log}, nil
}

// Close releases the database.
func (a *App) Close() error { return a.Store.Close() }

// Engine is a shortcut to engine.yaml.
func (a *App) Engine() *config.Engine { return a.Config.Engine }

// Rules builds the rules engine.
func (a *App) Rules() *rules.Engine {
	return &rules.Engine{Rules: a.Config.Rules, Visa: a.Store, Lang: &rules.Lingua{}, Now: time.Now}
}

// Collector builds the collector with the real sources.
func (a *App) Collector() *collector.Collector {
	return collector.New(a.Store, a.Rules(), a.Engine().Sources, a.Log)
}

// LLM builds the Ollama client.
func (a *App) LLM() *llm.Client {
	l := a.Engine().LLM
	c := llm.New(l.BaseURL, l.ChatModel, l.EmbeddingModel, l.RerankerURL, time.Duration(l.TimeoutSeconds)*time.Second)
	c.NumCtx, c.KeepAlive = l.NumCtx, l.KeepAlive
	return c
}

// Ontology builds the skill ontology, enriched with ESCO when configured.
func (a *App) Ontology() *matcher.Ontology {
	ont := matcher.NewOntology(a.Config.CV)
	if path := a.Engine().Matching.ESCOSkillsCSV; path != "" {
		switch n, err := ont.LoadESCO(path); {
		case errors.Is(err, fs.ErrNotExist):
			a.Log.Debug("ESCO taxonomy not downloaded yet (optional)", "path", path)
		case err != nil:
			a.Log.Warn("ESCO skills not loaded", "path", path, "err", err)
		default:
			a.Log.Debug("ESCO synonyms loaded", "count", n)
		}
	}
	return ont
}

// Resume builds the resume factory.
func (a *App) Resume(model matcher.TwoStepLLM, ont *matcher.Ontology) *resume.Builder {
	e := a.Engine()
	var ignored []string
	if a.Config.Rules != nil {
		ignored = a.Config.Rules.IgnoredGaps
	}
	return &resume.Builder{CV: a.Config.CV, Ontology: ont, LLM: model, TemplatePath: e.Paths.Template,
		OutDir: e.Paths.ResumesDir, Log: a.Log, MaxProjects: e.Resume.MaxProjects, IgnoredGaps: ignored}
}

// Matcher builds the matching funnel.
func (a *App) Matcher() *matcher.Matcher {
	model := a.LLM()
	ont := a.Ontology()
	return &matcher.Matcher{Store: a.Store, CV: a.Config.CV, QA: a.Config.QA, Rules: a.Config.Rules,
		Settings: a.Engine().Matching, Application: a.Engine().Application, LLM: model,
		EmbedModel: a.Engine().LLM.EmbeddingModel, Resume: a.Resume(model, ont), Log: a.Log, Ontology: ont}
}

// Requeuer builds the requeue of FAILED jobs, with the rules and the resume
// factory of collect and match.
func (a *App) Requeuer() *applicator.Requeuer {
	ont := a.Ontology()
	return &applicator.Requeuer{Store: a.Store, Rules: a.Rules(), Ontology: ont, CV: a.Config.CV,
		Resume: a.Resume(a.LLM(), ont), ResumesDir: a.Engine().Paths.ResumesDir}
}

// Mail returns the mailbox client, or nil when mail is not configured.
func (a *App) Mail(ctx context.Context) (*mail.Client, error) {
	m := a.Engine().Mail
	if !m.Configured() {
		return nil, nil
	}
	pw, err := m.Password(ctx)
	if err != nil {
		return nil, err
	}
	return &mail.Client{Cfg: mail.Config{Address: m.Address, FromName: m.FromName, Username: m.Username, Password: pw,
		IMAPHost: m.IMAPHost, IMAPPort: m.IMAPPort, SMTPHost: m.SMTPHost, SMTPPort: m.SMTPPort}, Log: a.Log}, nil
}

// Notifier builds the alert sender: e-mail to the engine's own mailbox (or
// alerts.to) and macOS banners. Without a usable mailbox only banners remain.
func (a *App) Notifier(ctx context.Context) *notify.Notifier {
	e := a.Engine()
	n := &notify.Notifier{Mac: e.Alerts.MacOn(), KV: a.Store, Repeat: time.Duration(e.Alerts.RepeatMinutes) * time.Minute,
		Now: a.Store.Now, Log: a.Log}
	if e.Alerts.EmailOn() {
		switch mc, err := a.Mail(ctx); {
		case err != nil:
			a.Log.Warn("alert e-mails off: mailbox password unavailable", "err", err)
		case mc != nil:
			n.Mail, n.To = mc, e.Alerts.To
			if n.To == "" {
				n.To = e.Mail.Address
			}
		}
	}
	return n
}

// Runner builds the applicator.
func (a *App) Runner(ctx context.Context, dryRun bool) (*applicator.Runner, error) {
	e := a.Engine()
	model := a.LLM()
	ont := a.Ontology()
	r := &applicator.Runner{
		Store: a.Store, CV: a.Config.CV, QA: a.Config.QA, App: e.Application, Browser: e.Browser,
		ProfileDir: e.Paths.BrowserProfile, LogsDir: e.Paths.LogsDir, ResumesDir: e.Paths.ResumesDir, UploadDir: filepath.Join(e.Paths.ResumesDir, "upload"),
		Location: a.Config.Rules.Freshness.Location(), FreshHours: a.Config.Rules.Freshness.IdealMaxAgeHours,
		Human:       applicator.Human{MinKey: time.Duration(e.Application.KeystrokeMinMs) * time.Millisecond, MaxKey: time.Duration(e.Application.KeystrokeMaxMs) * time.Millisecond},
		Fallback:    &applicator.FallbackAnswerer{LLM: model, CV: a.Config.CV, QA: a.Config.QA, Ontology: ont},
		Writer:      &applicator.Writer{LLM: model, CV: a.Config.CV, Ontology: ont},
		Resume:      a.Resume(model, ont),
		Summarizer:  &applicator.Summarizer{LLM: model},
		SalaryFloor: a.Config.Rules.SalaryFloor,
		CoverLetterPDF: func(ctx context.Context, body string) ([]byte, error) {
			return a.Resume(model, ont).CoverLetterPDF(ctx, body)
		},
		Log: a.Log, DryRun: dryRun,
	}
	if !dryRun {
		n := a.Notifier(ctx)
		r.Notify = n.Send
		r.Report = func(ctx context.Context, rep applicator.Report) {
			n.SendReport(ctx, rep.Subject, rep.Body, rep.Attachments)
		}
	}
	// Without a usable mailbox the applicator still runs: e-mail applications
	// and Greenhouse jobs wait in the queue (Runner.Next) until it is fixed.
	switch mc, err := a.Mail(ctx); {
	case err != nil:
		a.Log.Warn("mailbox password unavailable: e-mail applications and Greenhouse wait in the queue", "err", err)
	case mc != nil:
		r.Mail = mc
	default:
		a.Log.Warn("mailbox not configured: e-mail applications and Greenhouse wait in the queue (engine.yaml mail.*)")
	}
	return r, nil
}

// EnsureDirs creates the runtime directories.
func EnsureDirs(p config.Paths) error {
	var errs []error
	for _, d := range []string{p.DataDir, p.ResumesDir, p.BrowserProfile, p.LogsDir} {
		errs = append(errs, os.MkdirAll(d, 0o755))
	}
	return errors.Join(errs...)
}
