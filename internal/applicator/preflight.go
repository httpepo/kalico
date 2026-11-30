package applicator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/go-rod/rod"

	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/job"
	"github.com/httpepo/kalico/internal/matcher"
	"github.com/httpepo/kalico/internal/textutil"
)

// Verdict of a check: an empty Status means "go ahead".
type Check struct {
	Status job.Status
	Reason string
}

func (c Check) OK() bool { return c.Status == "" }

// Channel identifies how a job is applied to.
type Channel struct {
	Name string // email, greenhouse, lever, ashby, workable
	Ref  job.ATSRef
}

// SelectChannel applies the documented priority: direct e-mail (SMTP) first,
// then the deterministic ATS adapters on whitelisted hosts. Anything else is
// skipped before a browser is opened.
func SelectChannel(j *job.Job) (Channel, Check) {
	name, ref, why := job.ApplyChannel(j)
	if name == "" {
		return Channel{}, Check{job.StatusSkippedDomain, why}
	}
	return Channel{Name: name, Ref: ref}, Check{}
}

// CooldownLookup tells when a company last received an application.
type CooldownLookup interface {
	LastSubmissionTo(ctx context.Context, companyKey string) (time.Time, bool, error)
}

// PreBrowser applies the checks that need no browser: freshness at apply
// time (not for a job sent again after FAILED or REJECTED: its fix or new
// skill may take longer than the window), company cooldown and the resume
// file.
func PreBrowser(ctx context.Context, j *job.Job, app config.Application, cd CooldownLookup, now time.Time) (Check, error) {
	if j.ResumePath == "" {
		return Check{job.StatusFailed, "no compiled resume"}, nil
	}
	if age := j.Age(now); !j.AgeExempt() && age > time.Duration(app.MaxAgeHours*float64(time.Hour)) {
		return Check{job.StatusSkippedRules, fmt.Sprintf("stale: posted %.0fh ago (> %.0fh)", age.Hours(), app.MaxAgeHours)}, nil
	}
	key := j.CompanyKey
	if key == "" {
		key = job.CompanyKey(j.Company)
	}
	last, ok, err := cd.LastSubmissionTo(ctx, key)
	if err != nil {
		return Check{}, err
	}
	if ok && now.Sub(last) < time.Duration(app.CooldownDays)*24*time.Hour {
		return Check{job.StatusSkippedCooldown, fmt.Sprintf("applied to %s on %s (cooldown %d days)", j.Company, last.Format("2006-01-02"), app.CooldownDays)}, nil
	}
	return Check{}, nil
}

func checkResumeFile(path, resumesDir string) Check {
	resolved, err := pathInside(resumesDir, path)
	if err == nil {
		err = readableFile(resolved)
	}
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return Check{job.StatusFailed, "resume file missing: " + path}
	case err != nil:
		return Check{job.StatusFailed, "resume file unusable: " + err.Error()}
	}
	return Check{}
}

// outdatedResume reports a resume not compiled from the master_cv.yaml in use
// (its Version, recorded in the job's audit; a job without an audit has
// nothing to compare): it may claim what the CV no longer says.
func outdatedResume(j *job.Job, cv *config.MasterCV) bool {
	if cv == nil || cv.Version == "" {
		return false
	}
	v := verdictOf(j.AuditJSON)
	return v != nil && v.ResumeCV != cv.Version
}

// verdictOf decodes a job's audit, nil when it has none.
func verdictOf(auditJSON string) *matcher.Verdict {
	var v matcher.Verdict
	if json.Unmarshal([]byte(auditJSON), &v) != nil {
		return nil
	}
	return &v
}

func readableFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular file", path)
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	return f.Close()
}

// domStateJS inspects the loaded page for the documented blockers.
const domStateJS = `() => {
  const visible = (el) => { if (!el) return false; const st = getComputedStyle(el); if (st.display === 'none' || st.visibility === 'hidden') return false;
    const r = el.getBoundingClientRect(); return r.width > 2 && r.height > 2; };
  const frames = Array.from(document.querySelectorAll('iframe'));
  const src = (f) => (f.getAttribute('src') || '').toLowerCase();
  let captcha = '';
  // Lever and others load hCaptcha/Turnstile invisibly on every form; only a
  // challenge actually shown to the user is an (interactive) barrier. Lever's
  // hidden enclave iframe is the one shown as the challenge after submit.
  for (const f of frames) {
    const s = src(f), shown = visible(f);
    if (s.includes('hcaptcha.com') && shown) captcha = 'hCaptcha';
    else if (s.includes('challenges.cloudflare.com') && shown) captcha = 'Cloudflare Turnstile';
    else if ((s.includes('arkoselabs') || s.includes('funcaptcha')) && shown) captcha = 'Arkose Labs';
    else if (s.includes('recaptcha') && s.includes('anchor') && !s.includes('size=invisible') && visible(f)) captcha = 'reCAPTCHA checkbox';
    else if (s.includes('recaptcha') && s.includes('bframe') && visible(f)) captcha = 'reCAPTCHA challenge';
    else if (s.includes('clearme.com')) captcha = 'identity verification (CLEAR)';
  }
  for (const sel of ['.h-captcha', '.cf-turnstile', '#FunCaptcha', '[data-hcaptcha-widget-id]']) {
    const el = document.querySelector(sel); if (el && visible(el)) captcha = captcha || sel;
  }
  const text = (document.body ? document.body.innerText : '').slice(0, 30000);
  const password = Array.from(document.querySelectorAll('input[type=password]')).some(visible);
  return JSON.stringify({captcha, password, text, url: location.href});
}`

type domState struct {
	Captcha  string `json:"captcha"`
	Password bool   `json:"password"`
	Text     string `json:"text"`
	URL      string `json:"url"`
}

func readDOM(page *rod.Page) (domState, error) {
	var st domState
	res, err := page.Eval(domStateJS)
	if err != nil {
		return st, err
	}
	err = json.Unmarshal([]byte(res.Value.Str()), &st)
	return st, err
}

var (
	mediaPhrases  = []string{"loom com", "loom video", "hirevue", "spark hire", "sparkhire", "hackerrank", "testgorilla", "codility", "record a video", "video interview", "video introduction", "willo"}
	closedPhrases = []string{"no longer accepting applications", "position has been filled", "job is no longer available",
		"this job is closed", "posting is closed", "no longer open", "page not found", "job not found", "this position is no longer"}
	loginPhrases = []string{"sign in to apply", "log in to apply", "create an account to apply", "create your account", "sign in with"}
	// SMS/phone verification is an identity barrier (documentation §7.4):
	// the engine only reads codes from its mailbox.
	smsPhrases = []string{"verify your phone", "verify your mobile", "code sent to your phone", "code to your phone",
		"we texted", "sent you a text", "text message with a code", "sms code", "sms verification",
		"verification code via sms", "code via sms", "codigo por sms", "codigo via sms"}
)

// InspectPage is the post-load pre-flight: CAPTCHA/identity walls, login
// walls, video/test requirements and closed postings end the attempt.
func InspectPage(page *rod.Page) (Check, error) {
	st, err := readDOM(page)
	if err != nil {
		return Check{}, err
	}
	padded := textutil.Padded(st.Text)
	switch {
	case st.Captcha != "":
		return Check{job.StatusSkippedCaptcha, st.Captcha}, nil
	case st.Password:
		return Check{job.StatusSkippedLogin, "the form asks for a password (account wall)"}, nil
	}
	if p, ok := textutil.ContainsAnyPhrase(padded, closedPhrases); ok {
		return Check{job.StatusSkippedClosed, p}, nil
	}
	if p, ok := textutil.ContainsAnyPhrase(padded, loginPhrases); ok {
		return Check{job.StatusSkippedLogin, p}, nil
	}
	if p, ok := textutil.ContainsAnyPhrase(padded, smsPhrases); ok {
		return Check{job.StatusSkippedCaptcha, "SMS/phone verification (" + p + ")"}, nil
	}
	if p, ok := textutil.ContainsAnyPhrase(padded, mediaPhrases); ok {
		return Check{job.StatusSkippedMedia, "requires " + p}, nil
	}
	return Check{}, nil
}

// Outcome of waiting after a submit.
type submitState int

const (
	stateUnknown submitState = iota
	stateSuccess
	stateCode
	stateInvalid
	stateCaptcha
)

var successPhrases = []string{"thank you for applying", "thanks for applying", "application submitted", "application has been submitted",
	"application was submitted", "application has been received", "we ve received your application", "we have received your application",
	"your application has been sent", "application received", "thank you for your application",
	"recebemos sua candidatura", "candidatura enviada"}

var codePhrases = []string{"security code", "verification code", "enter the code", "confirmation code", "code sent to your email",
	"verify your email", "codigo de seguranca", "codigo de verificacao", "digite o codigo"}

const invalidJS = `() => {
  const visible = (el) => { const r = el.getBoundingClientRect(); return r.width > 0 && r.height > 0; };
  const out = [];
  for (const el of document.querySelectorAll('[aria-invalid="true"]')) if (visible(el)) out.push(el.getAttribute('data-kalico-id') || el.name || el.id || 'field');
  for (const el of document.querySelectorAll('.error, .field-error, [class*="error-message"], [class*="errorMessage"], [role="alert"]')) {
    const t = (el.innerText || '').trim(); if (t && visible(el) && /required|invalid|must|please/i.test(t)) out.push(t.slice(0, 80));
  }
  return JSON.stringify(out);
}`

// waitForResult polls the page after submit until success, a code prompt,
// validation errors or a challenge appear (or the timeout passes).
func waitForResult(ctx context.Context, page *rod.Page, before string, timeout time.Duration) (submitState, string) {
	deadline := time.Now().Add(timeout)
	beforePadded := textutil.Padded(before)
	isNew := func(p string) bool { return !strings.Contains(beforePadded, " "+textutil.Normalize(p)+" ") }
	for time.Now().Before(deadline) && ctx.Err() == nil {
		sleep(ctx, 500*time.Millisecond)
		st, err := readDOM(page)
		if err != nil {
			continue // navigating
		}
		padded := textutil.Padded(st.Text)
		lowerURL := strings.ToLower(st.URL)
		for _, p := range successPhrases {
			if textutil.ContainsPhrase(padded, p) && isNew(p) {
				return stateSuccess, p
			}
		}
		if strings.Contains(lowerURL, "confirmation") || strings.Contains(lowerURL, "/thanks") || strings.Contains(lowerURL, "thank-you") {
			return stateSuccess, st.URL
		}
		if st.Captcha != "" {
			return stateCaptcha, st.Captcha
		}
		for _, p := range smsPhrases {
			if textutil.ContainsPhrase(padded, p) && isNew(p) {
				return stateCaptcha, "SMS/phone verification (" + p + ")"
			}
		}
		for _, p := range codePhrases {
			if textutil.ContainsPhrase(padded, p) && isNew(p) {
				return stateCode, p
			}
		}
		if res, err := page.Eval(invalidJS); err == nil {
			var inv []string
			if json.Unmarshal([]byte(res.Value.Str()), &inv) == nil && len(inv) > 0 {
				return stateInvalid, strings.Join(inv, "; ")
			}
		}
	}
	if ctx.Err() != nil {
		return stateUnknown, ctx.Err().Error()
	}
	return stateUnknown, "no confirmation after submit"
}

// errSkip carries a Check out of deep browser code.
type errSkip struct{ check Check }

func (e errSkip) Error() string { return string(e.check.Status) + ": " + e.check.Reason }

func asSkip(err error) (Check, bool) {
	var s errSkip
	if errors.As(err, &s) {
		return s.check, true
	}
	return Check{}, false
}

// turnstileWait is how long a Cloudflare Turnstile widget may take to issue
// its token by itself before the job is skipped.
const turnstileWait = 15 * time.Second

const turnstilePresentJS = `() => !!document.querySelector('#cf-turnstile, .cf-turnstile, [name="cf-turnstile-response"]')`
const turnstilePassedJS = `() => [...document.querySelectorAll('[name="cf-turnstile-response"]')].some(i => i.value !== '')`

// pendingTurnstile reports a Turnstile widget whose token never arrived:
// the form cannot be sent behind it (Personio keeps its submit disabled).
func pendingTurnstile(ctx context.Context, page *rod.Page, wait time.Duration) bool {
	if present, err := page.Eval(turnstilePresentJS); err != nil || !present.Value.Bool() {
		return false
	}
	deadline := time.Now().Add(wait)
	for {
		if passed, err := page.Eval(turnstilePassedJS); err == nil && passed.Value.Bool() {
			return false
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return true
		}
		sleep(ctx, 500*time.Millisecond)
	}
}
