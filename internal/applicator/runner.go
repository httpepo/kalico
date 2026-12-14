package applicator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"

	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/db"
	"github.com/httpepo/kalico/internal/job"
	"github.com/httpepo/kalico/internal/mail"
	"github.com/httpepo/kalico/internal/matcher"
	"github.com/httpepo/kalico/internal/textutil"
)

// Mailbox is the dedicated engine mailbox (mail.Client implements it).
type Mailbox interface {
	Recent(ctx context.Context, since time.Time) ([]mail.Message, error)
	WaitForCode(ctx context.Context, since time.Time, timeout, poll time.Duration) (string, error)
	Send(ctx context.Context, m mail.Outgoing) error
}

// Runner applies to queued jobs, one at a time.
type Runner struct {
	Store      *db.Store
	CV         *config.MasterCV
	QA         *config.QAMemory
	App        config.Application
	Browser    config.Browser
	ProfileDir string
	LogsDir    string
	ResumesDir string
	UploadDir  string
	Location   *time.Location
	FreshHours float64
	Human      Human
	Mail       Mailbox // nil when the mailbox is not configured
	Fallback   *FallbackAnswerer
	Writer     *Writer
	Resume     matcher.ResumeBuilder // compiles again a resume older than master_cv.yaml
	Log        *slog.Logger
	DryRun     bool
	// GreenhouseAPI is the job board API base (tests point it elsewhere).
	GreenhouseAPI string
	HTTP          *http.Client
	// Launch opens the browser (tests may replace it).
	Launch func() (*Browser, error)
	// FormURL overrides adapter URLs (tests).
	FormURL func(ch Channel) string
	// Changed reports that the binary or a config file changed since the
	// daemon started; the daemon then exits so launchd starts the new version.
	Changed func() bool
	// Notify sends an alert (notify.Notifier.Send): each paused adapter, and
	// each application sent when Report is nil. A non-empty key rate-limits
	// a recurring one.
	Notify func(ctx context.Context, key, subject, body string)
	// Report sends the report of each application sent, resume attached
	// (notify.Notifier.SendReport).
	Report func(ctx context.Context, rep Report)
	// Summarizer writes the job and company summaries of the report.
	Summarizer *Summarizer
	// CoverLetterPDF lays a cover letter out as a PDF (resume.Builder); nil
	// leaves cover letter file inputs empty.
	CoverLetterPDF func(ctx context.Context, body string) ([]byte, error)
	// SalaryFloor answers salary expectation questions (profile_rules.yaml).
	SalaryFloor config.SalaryFloor
}

// Outcome reports one attempt.
type Outcome struct {
	JobID     int64
	Company   string
	Title     string
	Channel   string
	Status    job.Status // "" = left queued (adapter paused or dry run)
	Detail    string
	Attempted bool // a form was submitted or an e-mail sent: pacing applies
}

func (r *Runner) log() *slog.Logger {
	if r.Log == nil {
		return slog.Default()
	}
	return r.Log
}

func (r *Runner) now() time.Time { return r.Store.Now() }

// Apply runs pre-flight checks and the selected channel for one job.
func (r *Runner) Apply(ctx context.Context, j *job.Job) Outcome {
	out := Outcome{JobID: j.ID, Company: j.Company, Title: j.Title}
	finish := func(st job.Status, detail string) Outcome {
		out.Status, out.Detail = st, detail
		if st != "" && !r.DryRun {
			if err := r.Store.SetStatus(ctx, j.ID, st, detail); err != nil {
				out.Detail += " (status not saved: " + err.Error() + ")"
			}
		}
		return out
	}
	ch, chk := SelectChannel(j)
	out.Channel = ch.Name
	if !chk.OK() {
		return finish(chk.Status, chk.Reason)
	}
	pre, err := PreBrowser(ctx, j, r.App, r.Store, r.now())
	if err != nil {
		return finish("", "pre-flight: "+err.Error())
	}
	if !pre.OK() {
		return finish(pre.Status, pre.Reason)
	}
	if c := checkResumeFile(j.ResumePath, r.ResumesDir); !c.OK() {
		return finish(c.Status, c.Reason)
	}
	if ch.Name != job.ChannelEmail {
		st, err := r.Store.GetAdapterState(ctx, ch.Name)
		if err == nil && st.Paused && r.now().Sub(st.PausedAt) < time.Duration(r.App.BreakerCooldownHours)*time.Hour {
			return finish("", fmt.Sprintf("adapter %s paused by the circuit breaker since %s (%s)", ch.Name, st.PausedAt.Format(time.Kitchen), st.LastError))
		}
	}
	if ch.Name == job.ATSGreenhouse && !ch.Ref.EU { // the public API only serves US-hosted boards
		if c := r.greenhousePrecheck(ctx, ch.Ref, r.QA.For(j.Company)); !c.OK() {
			return finish(c.Status, c.Reason)
		}
	}
	if !r.DryRun && outdatedResume(j, r.CV) {
		if r.changed() {
			return finish("", "resume from another master_cv.yaml: the daemon restarts with the new configuration first")
		}
		if err := r.compileResumeAgain(ctx, j); err != nil {
			return finish("", textutil.Truncate("resume from another master_cv.yaml, not compiled again: "+err.Error(), 500))
		}
	}
	var appID int64
	if !r.DryRun {
		if appID, err = r.Store.StartApplication(ctx, j.ID, ch.Name, j.CompanyKey); err != nil {
			return finish("", err.Error())
		}
	}
	var status job.Status
	var detail string
	notes := &Notes{}
	if ch.Name == job.ChannelEmail {
		status, detail = r.applyEmail(ctx, j)
	} else {
		status, detail = r.applyBrowser(ctx, j, ch, notes)
	}
	out.Attempted = status == job.StatusSubmitted || status == job.StatusFailed
	if r.DryRun {
		out.Status, out.Detail = "", "dry run: "+detail
		return out
	}
	if status == "" {
		status, detail = job.StatusFailed, "no outcome: "+detail
	}
	saved := textutil.Truncate(detail, 500)
	if status == job.StatusFailed {
		if err := r.keepFailedResume(j, appID); err != nil {
			note := " (resume not kept: " + err.Error() + ")"
			detail, saved = detail+note, saved+note
		}
	}
	mayHaveReachedCompany := status == job.StatusSubmitted || Unconfirmed(detail)
	saveCtx := ctx
	if mayHaveReachedCompany {
		saveCtx = context.WithoutCancel(ctx)
	}
	if err := r.Store.FinishApplication(saveCtx, appID, j.ID, status, saved); err != nil {
		detail += " (not saved: " + err.Error() + ")"
	}
	isRequeuedFailure := status == job.StatusFailed && j.Requeues > 0
	if ch.Name != job.ChannelEmail && (status == job.StatusSubmitted || status == job.StatusFailed) && !isRequeuedFailure {
		st, err := r.Store.RecordAdapterResult(ctx, ch.Name, status == job.StatusSubmitted, detail, r.App.BreakerThreshold)
		if err == nil && st.Paused && status == job.StatusFailed && st.ConsecutiveFailures == r.App.BreakerThreshold {
			r.alert(ctx, "breaker:"+ch.Name, fmt.Sprintf("circuit breaker: %s paused after %d consecutive failures; last error: %s",
				ch.Name, st.ConsecutiveFailures, detail))
		}
	}
	if status == job.StatusSubmitted {
		r.report(ctx, j, ch.Name, detail, notes)
	}
	out.Status, out.Detail = status, detail
	return out
}

func (r *Runner) notify(ctx context.Context, key, subject, body string) {
	if r.Notify != nil && !r.DryRun {
		r.Notify(ctx, key, subject, body)
	}
}

// report sends the report of a submitted application, or a plain alert
// without Report.
func (r *Runner) report(ctx context.Context, j *job.Job, channel, detail string, notes *Notes) {
	if r.DryRun || (r.Report == nil && r.Notify == nil) {
		return
	}
	ctx = context.WithoutCancel(ctx)
	rep := applicationReport(j, channel, detail, r.Summarizer.Summarize(ctx, j), notes)
	if r.Report != nil {
		r.Report(ctx, rep)
		return
	}
	r.notify(ctx, "", rep.Subject, rep.Body)
}

func (r *Runner) alert(ctx context.Context, key, msg string) {
	r.notify(ctx, key, "Problem: "+textutil.Truncate(msg, 90), msg+"\n\nThe engine keeps running; this adapter resumes on its own after the cooldown.\n")
	r.log().Error(msg)
	if r.LogsDir == "" {
		return
	}
	os.MkdirAll(r.LogsDir, 0o755)
	f, err := os.OpenFile(filepath.Join(r.LogsDir, "alerts.log"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintf(f, "%s %s\n", r.now().Format(time.RFC3339), msg)
}

// compileResumeAgain replaces a resume compiled from another master_cv.yaml,
// and keeps in the job's audit the version and tailoring notes of the new
// one only.
func (r *Runner) compileResumeAgain(ctx context.Context, j *job.Job) error {
	v := verdictOf(j.AuditJSON)
	if r.Resume == nil || v == nil {
		return errors.New("no resume builder or no audit")
	}
	v.ResumeNotes = nil
	path, err := r.Resume.Build(ctx, j, v)
	if err != nil {
		return err
	}
	audit, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err := r.Store.SetResume(ctx, j.ID, path, string(audit)); err != nil {
		return err
	}
	j.ResumePath, j.AuditJSON = path, string(audit)
	r.log().Info("resume compiled again: master_cv.yaml version changed", "job", j.ID, "resume", path)
	return nil
}

// greenhousePrecheck reads the job's questions from the public API before
// opening a browser: a missing job is closed, and too many required
// free-text questions qa does not answer mean SKIPPED_TEXTAREAS.
func (r *Runner) greenhousePrecheck(ctx context.Context, ref job.ATSRef, qa *config.QAMemory) Check {
	base := strings.TrimSuffix(orDefault(r.GreenhouseAPI, "https://boards-api.greenhouse.io"), "/")
	u := fmt.Sprintf("%s/v1/boards/%s/jobs/%s?questions=true", base, url.PathEscape(ref.Slug), url.PathEscape(ref.JobID))
	client := r.HTTP
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return Check{}
	}
	resp, err := client.Do(req)
	if err != nil {
		return Check{} // the browser pass will decide
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return Check{job.StatusSkippedClosed, "the Greenhouse job no longer exists"}
	}
	var body struct {
		Questions []struct {
			Label    string `json:"label"`
			Required bool   `json:"required"`
			Fields   []struct {
				Name string `json:"name"`
				Type string `json:"type"`
			} `json:"fields"`
		} `json:"questions"`
	}
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if json.Unmarshal(data, &body) != nil {
		return Check{}
	}
	n := 0
	for _, q := range body.Questions {
		if !q.Required {
			continue
		}
		for _, f := range q.Fields {
			if f.Type == "textarea" && f.Name != "resume_text" {
				if _, ok := qa.Lookup(q.Label); !ok {
					n++
				}
				break
			}
		}
	}
	if n > r.App.MaxRequiredTextareas {
		return Check{job.StatusSkippedTextareas, fmt.Sprintf("%d required free-text questions (max %d)", n, r.App.MaxRequiredTextareas)}
	}
	return Check{}
}

// uploadCopy gives the uploaded file a recruiter-friendly name
// ("Ana_Souza_Resume.pdf") without touching the stored resume.
func (r *Runner) uploadCopy(j *job.Job) (string, error) {
	data, err := os.ReadFile(j.ResumePath)
	if err != nil {
		return "", fmt.Errorf("resume: %w", err)
	}
	dir := filepath.Join(r.uploadDir(), fmt.Sprint(j.ID))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	name := strings.ReplaceAll(strings.TrimSpace(textutil.Fold(r.CV.Personal.Name)), " ", "_") + "_Resume.pdf"
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		return "", err
	}
	return filepath.Abs(path)
}

func (r *Runner) uploadDir() string {
	return orDefault(r.UploadDir, filepath.Join(os.TempDir(), "kalico-upload"))
}

// failedResumesDir, inside ResumesDir, keeps the resume of every failed
// attempt: failed/<job>/<application>_<file>.
const failedResumesDir = "failed"

// keepFailedResume copies the resume of a failed attempt to failedResumesDir,
// never over an earlier copy, so the fix starts from the file that was used.
func (r *Runner) keepFailedResume(j *job.Job, appID int64) error {
	src, err := os.Open(j.ResumePath)
	if err != nil {
		return err
	}
	defer src.Close()
	dir := filepath.Join(r.ResumesDir, failedResumesDir, fmt.Sprint(j.ID))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	name := fmt.Sprintf("%d_%s", appID, filepath.Base(j.ResumePath))
	dst, err := os.OpenFile(filepath.Join(dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if _, err := io.Copy(dst, src); err != nil {
		return errors.Join(err, dst.Close(), os.Remove(dst.Name()))
	}
	return dst.Close()
}

// wordResume converts the PDF resume to .docx next to it, for forms that
// only accept Word files: pdftotext extracts the text, pandoc writes the
// document (headings and bullets kept).
func (r *Runner) wordResume(ctx context.Context, pdf string) (string, error) {
	pdftotext, err := exec.LookPath("pdftotext")
	if err != nil {
		return "", fmt.Errorf("%w (pdftotext missing: brew install poppler)", errWordOnly)
	}
	pandoc, err := exec.LookPath("pandoc")
	if err != nil {
		return "", fmt.Errorf("%w (pandoc missing: brew install pandoc)", errWordOnly)
	}
	text, err := exec.CommandContext(ctx, pdftotext, "-enc", "UTF-8", pdf, "-").Output()
	if err != nil {
		return "", fmt.Errorf("%w: pdftotext: %v", errWordOnly, err)
	}
	out := strings.TrimSuffix(pdf, filepath.Ext(pdf)) + ".docx"
	cmd := exec.CommandContext(ctx, pandoc, "-f", "markdown", "-t", "docx", "-o", out)
	cmd.Stdin = strings.NewReader(resumeMarkdown(string(text)))
	if msg, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("%w: pandoc: %v %s", errWordOnly, err, strings.TrimSpace(string(msg)))
	}
	return out, nil
}

// resumeMarkdown turns pdftotext output into Markdown: upper-case lines are
// section headings, "•" lines bullets, every other line its own paragraph.
func resumeMarkdown(text string) string {
	var b strings.Builder
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(strings.ReplaceAll(line, "\f", ""))
		switch {
		case line == "":
			continue
		case isHeading(line):
			b.WriteString("\n## " + titleCase(line) + "\n\n")
		case strings.HasPrefix(line, "•") || strings.HasPrefix(line, "- "):
			b.WriteString("- " + escapeMarkdown(strings.TrimSpace(strings.TrimLeft(line, "•- "))) + "\n")
		default:
			b.WriteString("\n" + escapeMarkdown(line) + "\n")
		}
	}
	return b.String()
}

func titleCase(s string) string {
	words := strings.Fields(strings.ToLower(s))
	for i, w := range words {
		r := []rune(w)
		r[0] = unicode.ToUpper(r[0])
		words[i] = string(r)
	}
	return strings.Join(words, " ")
}

func isHeading(line string) bool {
	letters := 0
	for _, r := range line {
		switch {
		case unicode.IsLower(r):
			return false
		case unicode.IsLetter(r):
			letters++
		}
	}
	return letters >= 4 && len([]rune(line)) <= 40
}

// escapeMarkdown keeps a line literal: no headings, lists or emphasis.
func escapeMarkdown(s string) string {
	s = strings.NewReplacer(`\`, `\\`, "*", `\*`, "_", `\_`, "`", "\\`", "[", `\[`, "]", `\]`).Replace(s)
	if s != "" && strings.ContainsRune("#+>-|", rune(s[0])) {
		s = `\` + s
	}
	if i := strings.IndexFunc(s, func(r rune) bool { return r < '0' || r > '9' }); i > 0 && i < len(s) && (s[i] == '.' || s[i] == ')') {
		s = s[:i] + `\` + s[i:]
	}
	return s
}

func orDefault(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}

func (r *Runner) applyEmail(ctx context.Context, j *job.Job) (job.Status, string) {
	letter := r.Writer.Write(ctx, j)
	if r.DryRun {
		return "", fmt.Sprintf("would e-mail %s: %q", j.ApplyEmail, letter.Subject)
	}
	if r.Mail == nil {
		return job.StatusFailed, "direct e-mail application needs the mailbox in engine.yaml (mail.*)"
	}
	pdf, err := os.ReadFile(j.ResumePath)
	if err != nil {
		return job.StatusFailed, "resume: " + err.Error()
	}
	name := strings.ReplaceAll(strings.TrimSpace(textutil.Fold(r.CV.Personal.Name)), " ", "_") + "_Resume.pdf"
	err = r.Mail.Send(ctx, mail.Outgoing{To: j.ApplyEmail, Subject: letter.Subject, Body: letter.Body,
		Attachments: []mail.Attachment{{Filename: name, ContentType: "application/pdf", Data: pdf}}})
	if err != nil {
		return job.StatusFailed, "smtp: " + err.Error()
	}
	return job.StatusSubmitted, "e-mailed " + j.ApplyEmail
}

func (r *Runner) launch() (*Browser, error) {
	if r.Launch != nil {
		return r.Launch()
	}
	return Launch(LaunchOptions{Bin: r.Browser.ChromePath, ProfileDir: r.ProfileDir, Headless: r.Browser.IsHeadless()})
}

func (r *Runner) applyBrowser(ctx context.Context, j *job.Job, ch Channel, notes *Notes) (status job.Status, detail string) {
	adapter := Adapters[ch.Name]
	b, err := r.launch()
	if err != nil {
		return job.StatusFailed, "browser: " + err.Error()
	}
	defer b.Close()
	page, err := b.StealthPage()
	if err != nil {
		return job.StatusFailed, "browser page: " + err.Error()
	}
	page = page.Context(ctx)
	defer func() {
		if rec := recover(); rec != nil {
			status, detail = job.StatusFailed, fmt.Sprint("browser panic: ", rec)
		}
		if status == job.StatusFailed || r.DryRun {
			r.screenshot(page, j.ID, map[bool]string{true: "dryrun", false: "failed"}[r.DryRun])
		}
	}()
	formURL := adapter.FormURL(ch.Ref)
	if r.FormURL != nil {
		formURL = r.FormURL(ch)
	}
	timeout := time.Duration(r.App.PageTimeoutSeconds) * time.Second
	if err := page.Timeout(timeout).Navigate(formURL); err != nil {
		return job.StatusFailed, "navigate: " + err.Error()
	}
	page.Timeout(timeout).WaitLoad()
	r.Human.Pause(ctx)
	dismissCookies(page)
	openForm(ctx, page, adapter, r.Human)
	if c, err := InspectPage(page); err != nil {
		return job.StatusFailed, "inspect: " + err.Error()
	} else if !c.OK() {
		return c.Status, c.Reason
	}
	filled, st, why := r.fillForm(ctx, page, j, notes)
	if st != "" {
		return st, why
	}
	if pendingTurnstile(ctx, page, turnstileWait) {
		return job.StatusSkippedCaptcha, "Cloudflare Turnstile did not pass"
	}
	if r.DryRun {
		return "", fmt.Sprintf("%d fields filled, not submitted (screenshot in %s)", filled, r.LogsDir)
	}
	return r.submit(ctx, page, j, adapter, 0)
}

// fillForm discovers, plans and fills the form. A non-empty status ends
// the attempt; what could be improved goes to notes.
func (r *Runner) fillForm(ctx context.Context, page *rod.Page, j *job.Job, notes *Notes) (int, job.Status, string) {
	fields, err := Discover(page)
	if err != nil {
		return 0, job.StatusFailed, err.Error()
	}
	visible := 0
	for _, f := range fields {
		if f.Visible {
			visible++
		}
	}
	if visible == 0 {
		return 0, job.StatusFailed, "no application form found on the page"
	}
	resume, err := r.uploadCopy(j)
	if err != nil {
		return 0, job.StatusFailed, err.Error()
	}
	for i := range fields { // a salary range dropdown must show its options to be answered
		if fields[i].Combobox && len(fields[i].Options) == 0 && Classify(fields[i]) == KindSalary {
			fields[i].Options = ProbeOptions(ctx, page, fields[i])
		}
	}
	salary := salaryContext{floor: r.SalaryFloor, job: j}
	letter := sync.OnceValue(func() string { return r.Writer.Write(ctx, j).Body })
	profile := &Profile{CV: r.CV, QA: r.QA.For(j.Company), ResumePath: resume,
		CoverLetter:     func(context.Context) (string, error) { return letter(), nil },
		CoverLetterFile: func(ctx context.Context) (string, error) { return r.coverLetterFile(ctx, j, letter()) },
		ResumeDOCX:      func(ctx context.Context) (string, error) { return r.wordResume(ctx, resume) },
		Salary: func(f Field) (string, error) {
			a, err := salary.answer(f)
			if err == nil {
				notes.SalarySent(a.Value, a.Workplace)
			}
			return a.Value, err
		}}
	answers, unknown, err := profile.Plan(ctx, fields)
	if errors.Is(err, errWordOnly) {
		return 0, job.StatusSkippedFormat, err.Error()
	}
	if skip, ok := asSkip(err); ok {
		return 0, skip.Status, skip.Reason
	}
	if err != nil {
		return 0, job.StatusFailed, err.Error()
	}
	if n := RequiredFreeText(fields, answers); n > r.App.MaxRequiredTextareas {
		return 0, job.StatusSkippedTextareas, fmt.Sprintf("%d required free-text answers (max %d)", n, r.App.MaxRequiredTextareas)
	}
	if len(unknown) > 0 {
		for i := range unknown { // the model must see the real choices of dropdowns
			if unknown[i].Combobox && len(unknown[i].Options) == 0 {
				unknown[i].Options = ProbeOptions(ctx, page, unknown[i])
			}
		}
		extra, st, why := r.resolveUnknown(ctx, page, j, unknown)
		if st != "" {
			return 0, st, why
		}
		for _, a := range extra {
			notes.Warn("the model answered %q with %q (confidence %.2f): save the answer in qa_memory.yaml",
				fieldName(a.Field), textutil.Truncate(a.Value, 120), a.Confidence)
		}
		answers = append(answers, extra...)
	}
	if why := salary.guard(answers); why != "" {
		return 0, job.StatusSkippedLowConfidence, why
	}
	warnEmptyOptionalFields(fields, answers, notes)
	filled := 0
	for _, a := range answers {
		if err := ctx.Err(); err != nil {
			return filled, job.StatusFailed, err.Error()
		}
		if err := Fill(ctx, page, r.Human, a, r.uploadDir()); err != nil {
			switch {
			case !a.Field.Required:
				r.log().Debug("optional field not filled", "label", a.Field.Label, "err", err)
				notes.Warn("optional field %q not filled: %v", fieldName(a.Field), err)
				continue
			case errors.Is(err, errNoOption) && a.Source == "llm":
				return filled, job.StatusSkippedLowConfidence, fmt.Sprintf("model answer for %q fits no option: %v", a.Field.Label, err)
			case errors.Is(err, errNoOption) && a.Kind == KindSchool:
				return filled, job.StatusSkippedLowConfidence, fmt.Sprintf("school not chosen: %v", err)
			case errors.Is(err, errNoOption):
				if st, why := r.chooseWithModel(ctx, page, j, a.Field); st != "" {
					return filled, st, why
				}
				notes.Warn("the saved answer %q fit no option of %q; the model chose one", a.Value, fieldName(a.Field))
			default:
				return filled, job.StatusFailed, fmt.Sprintf("fill %q: %v", a.Field.Label, err)
			}
		}
		filled++
		r.Human.Pause(ctx)
	}
	return filled, "", ""
}

// coverLetterFile writes the cover letter PDF next to the resume copy of
// the job, named after the candidate like it.
func (r *Runner) coverLetterFile(ctx context.Context, j *job.Job, body string) (string, error) {
	if r.CoverLetterPDF == nil {
		return "", errors.New("no cover letter layout")
	}
	pdf, err := r.CoverLetterPDF(ctx, body)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(r.uploadDir(), fmt.Sprint(j.ID))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	name := strings.ReplaceAll(strings.TrimSpace(textutil.Fold(r.CV.Personal.Name)), " ", "_") + "_Cover_Letter.pdf"
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, pdf, 0o644); err != nil {
		return "", err
	}
	return filepath.Abs(path)
}

// warnEmptyOptionalFields notes the visible optional fields left empty
// (diversity and consent questions apart): information the CV or
// qa_memory.yaml could give.
func warnEmptyOptionalFields(fields []Field, answers []Answer, notes *Notes) {
	answered := map[string]bool{}
	for _, a := range answers {
		answered[a.Field.ID] = true
	}
	var empty []string
	for _, f := range fields {
		k := Classify(f)
		name := fieldName(f)
		if !f.Visible || f.Required || answered[f.ID] || k == KindEEO || k == KindConsent || name == "" {
			continue
		}
		empty = append(empty, name)
	}
	if len(empty) > 0 {
		notes.Warn("optional fields left empty: %s", strings.Join(textutil.UniqueSorted(empty), ", "))
	}
}

// fieldName is the label of a field as a person reads it: without the
// required markers around it, and before the "*" some forms follow with the
// label again.
func fieldName(f Field) string {
	label := strings.Trim(strings.TrimSpace(f.Label), requiredMarkers+" ")
	label, _, _ = strings.Cut(label, "*")
	return strings.TrimSpace(orDefault(strings.TrimSpace(label), f.Name))
}

// chooseWithModel handles a required dropdown whose saved answer matches
// none of its options: the model picks among the real options under the
// 0.80 confidence lock. Failing that is a low-confidence skip, not an adapter
// failure (it must not trip the circuit breaker).
func (r *Runner) chooseWithModel(ctx context.Context, page *rod.Page, j *job.Job, f Field) (job.Status, string) {
	if f.Combobox && len(f.Options) == 0 {
		f.Options = ProbeOptions(ctx, page, f)
	}
	if len(f.Options) == 0 {
		return job.StatusSkippedLowConfidence, fmt.Sprintf("%q: no option matches the saved answer", f.Label)
	}
	extra, st, why := r.resolveUnknown(ctx, page, j, []Field{f})
	if st != "" {
		return st, why
	}
	if err := Fill(ctx, page, r.Human, extra[0], r.uploadDir()); err != nil {
		return job.StatusSkippedLowConfidence, fmt.Sprintf("%q: %v", f.Label, err)
	}
	return "", ""
}

// resolveUnknown is the Accessibility Tree + LLM fallback with the 0.80
// confidence lock.
func (r *Runner) resolveUnknown(ctx context.Context, page *rod.Page, j *job.Job, unknown []Field) ([]Answer, job.Status, string) {
	for _, f := range unknown {
		if f.Type == "file" {
			skip := requiredUploadSkip(f)
			return nil, skip.Status, skip.Reason
		}
	}
	return r.modelAnswers(ctx, j, unknown, accessibleFields(page, unknown))
}

// modelAnswers asks the model for the unknown fields, described by ax, under
// the confidence lock and the salary floor.
func (r *Runner) modelAnswers(ctx context.Context, j *job.Job, unknown []Field, ax []AXField) ([]Answer, job.Status, string) {
	llmAnswers, err := r.Fallback.Answer(ctx, j.Title, j.Company, ax)
	if err != nil {
		return nil, job.StatusSkippedLowConfidence, "unknown required fields and no model answer: " + err.Error()
	}
	got := map[string]AXAnswer{}
	for _, a := range llmAnswers {
		got[a.ID] = a
	}
	var out []Answer
	for i, f := range unknown {
		a, ok := got[f.ID]
		if !ok || a.Confidence < r.App.MinAnswerConfidence {
			return nil, job.StatusSkippedLowConfidence, fmt.Sprintf("%q answered with confidence %.2f (< %.2f)", ax[i].Name, a.Confidence, r.App.MinAnswerConfidence)
		}
		out = append(out, Answer{Field: f, Kind: KindUnknown, Value: a.Value, Source: "llm", Confidence: a.Confidence})
	}
	if why := (salaryContext{floor: r.SalaryFloor, job: j}).guard(out); why != "" {
		return nil, job.StatusSkippedLowConfidence, why
	}
	return out, "", ""
}

// resultTimeout is how long submit waits for the page to confirm, ask for the
// security code or show errors.
var resultTimeout = 30 * time.Second

// submit clicks submit and interprets the result, handling the e-mailed
// security code and one retry after validation errors. A failure once the
// click went through is unconfirmed: the application may have arrived.
func (r *Runner) submit(ctx context.Context, page *rod.Page, j *job.Job, a Adapter, attempt int) (job.Status, string) {
	before := ""
	if st, err := readDOM(page); err == nil {
		before = st.Text
	}
	btn, err := findSubmit(page, a)
	if err != nil {
		return job.StatusFailed, err.Error()
	}
	submittedAt := r.now()
	if err := clickLikeUser(btn); err != nil {
		return job.StatusFailed, "submit: " + err.Error()
	}
	state, info := waitForResult(ctx, page, before, resultTimeout)
	switch state {
	case stateSuccess:
		return job.StatusSubmitted, "confirmed on page: " + info
	case stateCaptcha:
		return job.StatusSkippedCaptcha, "after submit: " + info
	case stateCode:
		if r.Mail == nil {
			return job.StatusFailed, "security code requested but no mailbox is configured"
		}
		code, err := r.Mail.WaitForCode(ctx, submittedAt.Add(-time.Minute), time.Duration(r.App.CodeTimeoutSeconds)*time.Second,
			time.Duration(r.App.CodePollSeconds)*time.Second)
		if err != nil {
			return job.StatusFailed, "security code: " + err.Error()
		}
		if err := enterCode(ctx, page, r.Human, a, code); err != nil {
			return job.StatusFailed, "security code entry: " + err.Error()
		}
		state, info = waitForResult(ctx, page, "", resultTimeout)
		if state == stateSuccess {
			return job.StatusSubmitted, "confirmed after security code: " + info
		}
		return job.StatusFailed, unconfirmedPrefix + "after security code: " + info
	case stateInvalid:
		if attempt == 0 {
			if _, st, why := r.fillForm(ctx, page, j, nil); st != "" {
				return st, why
			}
			return r.submit(ctx, page, j, a, 1)
		}
		return job.StatusFailed, "validation errors: " + info
	}
	return job.StatusFailed, unconfirmedPrefix + info
}

func (r *Runner) screenshot(page *rod.Page, jobID int64, kind string) {
	if r.LogsDir == "" || page == nil {
		return
	}
	data, err := page.Screenshot(true, &proto.PageCaptureScreenshot{Format: proto.PageCaptureScreenshotFormatPng})
	if err != nil {
		return
	}
	os.MkdirAll(r.LogsDir, 0o755)
	os.WriteFile(filepath.Join(r.LogsDir, fmt.Sprintf("%s-job%d-%s.png", kind, jobID, r.now().Format("20060102-150405"))), data, 0o644)
}

// screenshotName matches the screenshots the runner saves in LogsDir.
var screenshotName = regexp.MustCompile(`^[a-z]+-job(\d+)-(\d{8}-\d{6})\.png$`)

// Screenshots maps each job to the path of its newest screenshot in logsDir
// (none when the directory cannot be read).
func Screenshots(logsDir string) map[int64]string {
	entries, _ := os.ReadDir(logsDir)
	newest, stamps := map[int64]string{}, map[int64]string{}
	for _, e := range entries {
		m := screenshotName.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		id, err := strconv.ParseInt(m[1], 10, 64)
		if err == nil && m[2] > stamps[id] {
			stamps[id], newest[id] = m[2], filepath.Join(logsDir, e.Name())
		}
	}
	return newest
}

// SubmittedToday counts today's submissions in the configured timezone.
func (r *Runner) SubmittedToday(ctx context.Context) (int, error) {
	now := r.now().In(r.loc())
	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, r.loc())
	return r.Store.SubmittedSince(ctx, midnight)
}

func (r *Runner) loc() *time.Location {
	if r.Location == nil {
		return time.UTC
	}
	return r.Location
}

// Next returns the next queued job: postings under the ideal age first.
func (r *Runner) Next(ctx context.Context, exclude []int64) (*job.Job, error) {
	cutoff := r.now().Add(-time.Duration(r.FreshHours * float64(time.Hour)))
	exclude = exclude[:len(exclude):len(exclude)] // never write into the caller's array
	for range 10000 {
		j, err := r.Store.NextQueued(ctx, cutoff, exclude)
		if err != nil || j == nil || r.Mail != nil || !NeedsMailbox(j) {
			return j, err
		}
		exclude = append(exclude, j.ID) // stays QUEUED until the mailbox is configured
	}
	return nil, nil
}

// NeedsMailbox reports the jobs that cannot be completed without the
// mailbox: direct e-mail applications and Greenhouse, which may ask for a
// security code sent by e-mail after the form is submitted. Without a mailbox
// they wait in the queue instead of failing.
func NeedsMailbox(j *job.Job) bool {
	ch, _, _ := job.ApplyChannel(j)
	return ch == job.ChannelEmail || ch == job.ATSGreenhouse
}

// CheckConfirmations marks submitted applications CONFIRMED when the
// "thank you for applying" e-mail arrived (IMAP double check).
func (r *Runner) CheckConfirmations(ctx context.Context) (int, error) {
	if r.Mail == nil {
		return 0, nil
	}
	pending, err := r.Store.PendingConfirmations(ctx, r.now().Add(-7*24*time.Hour))
	if err != nil || len(pending) == 0 {
		return 0, err
	}
	oldest := pending[0].StartedAt
	for _, p := range pending {
		if p.StartedAt.Before(oldest) {
			oldest = p.StartedAt
		}
	}
	msgs, err := r.Mail.Recent(ctx, oldest)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, p := range pending {
		for _, m := range msgs {
			if !m.Date.IsZero() && m.Date.Before(p.StartedAt.Add(-time.Minute)) {
				continue
			}
			if mail.IsConfirmation(m, p.Company) {
				if err := r.Store.ConfirmApplication(ctx, p.ID, p.JobID); err != nil {
					return n, err
				}
				n++
				break
			}
		}
	}
	return n, nil
}

// Daemon applies continuously: freshest jobs first, one every 20–40 minutes
// (random jitter), up to max_per_day per local day. It returns when ctx is
// cancelled (SIGTERM from launchd).
func (r *Runner) Daemon(ctx context.Context) error {
	excluded := map[int64]bool{}
	day := r.now().In(r.loc()).YearDay()
	for ctx.Err() == nil {
		if r.changed() {
			r.log().Info("binary or configuration changed: restarting the daemon")
			return ErrRestart
		}
		if d := r.now().In(r.loc()).YearDay(); d != day {
			day, excluded = d, map[int64]bool{}
		}
		if n, err := r.CheckConfirmations(ctx); err != nil {
			r.log().Warn("confirmation check failed", "err", err)
		} else if n > 0 {
			r.log().Info("applications confirmed by e-mail", "count", n)
		}
		used, err := r.SubmittedToday(ctx)
		if err != nil {
			return err
		}
		if used >= r.App.MaxPerDay {
			now := r.now().In(r.loc())
			next := time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, r.loc()).Add(time.Duration(1+rand.IntN(15)) * time.Minute)
			r.log().Info("daily cap reached", "submitted", used, "resume_at", next.Format(time.RFC3339))
			r.wait(ctx, next.Sub(now))
			continue
		}
		if held, err := r.waitWhilePaused(ctx); err != nil {
			return err
		} else if held {
			continue // the day, the cap or the binary may have changed meanwhile
		}
		ids := make([]int64, 0, len(excluded))
		for id := range excluded {
			ids = append(ids, id)
		}
		j, err := r.Next(ctx, ids)
		if err != nil {
			return err
		}
		if j == nil {
			r.wait(ctx, 5*time.Minute)
			continue
		}
		release := keepAwake()
		out := r.Apply(ctx, j)
		release()
		r.log().Info("application", "job", out.JobID, "company", out.Company, "title", out.Title, "channel", out.Channel,
			"status", out.Status, "detail", out.Detail)
		if out.Status == "" {
			excluded[j.ID] = true
		}
		if out.Attempted {
			wait := time.Duration(r.App.MinIntervalMinutes)*time.Minute +
				time.Duration(rand.Int64N(int64(time.Duration(r.App.MaxIntervalMinutes-r.App.MinIntervalMinutes)*time.Minute)+1))
			r.log().Info("next application", "at", r.now().Add(wait).Format(time.Kitchen))
			r.wait(ctx, wait)
		} else {
			sleep(ctx, 2*time.Second)
		}
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		return nil
	}
	return ctx.Err()
}

// ErrRestart ends the daemon after the binary or a config file changed:
// launchd (KeepAlive on a failed exit) starts it again with the new version,
// so `make build` or editing config/*.yaml needs no launchd command.
var ErrRestart = errors.New("binary or configuration changed: exiting so launchd restarts the daemon")

func (r *Runner) changed() bool { return r.Changed != nil && r.Changed() }

// pausePoll is how often a paused daemon checks whether applying resumed.
var pausePoll = 15 * time.Second

// waitWhilePaused holds the daemon while applying is paused (job-engine
// pause), logging the pause and the resume once each, and reports whether it
// held.
func (r *Runner) waitWhilePaused(ctx context.Context) (held bool, err error) {
	for ctx.Err() == nil && !r.changed() {
		since, paused, err := r.Store.ApplyingPausedSince(ctx)
		if err != nil {
			return held, err
		}
		if !paused {
			if held {
				r.log().Info("applying resumed")
			}
			return held, nil
		}
		if !held {
			r.log().Info("applying paused: job-engine resume starts it again", "since", since.Format(time.RFC3339))
			held = true
		}
		sleep(ctx, pausePoll)
	}
	return held, nil
}

// wait sleeps d, waking every minute to notice a new binary or config.
func (r *Runner) wait(ctx context.Context, d time.Duration) {
	for d > 0 && ctx.Err() == nil && !r.changed() {
		step := min(d, time.Minute)
		sleep(ctx, step)
		d -= step
	}
}
