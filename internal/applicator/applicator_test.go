package applicator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/db"
	"github.com/httpepo/kalico/internal/job"
	"github.com/httpepo/kalico/internal/mail"
	"github.com/httpepo/kalico/internal/matcher"
	"github.com/httpepo/kalico/internal/textutil"
)

// chromeBin finds a browser for integration tests ($CHROME_BIN, the local
// Chrome/Chromium, or the Playwright build of the CI sandbox).
func chromeBin(t *testing.T) string {
	t.Helper()
	if b := os.Getenv("CHROME_BIN"); b != "" {
		return b
	}
	if matches, _ := filepath.Glob("/opt/pw-browsers/chromium-*/chrome-linux64/chrome"); len(matches) > 0 {
		return matches[0]
	}
	if b := FindChrome(""); b != "" {
		return b
	}
	t.Skip("no Chrome/Chromium available")
	return ""
}

func testCV() *config.MasterCV {
	return &config.MasterCV{
		Personal: config.Personal{FirstName: "Ana", LastName: "Souza", Name: "Ana Souza", Email: "ana@souza.dev",
			Phone: "+55 41 90000-0000", Location: "Curitiba, PR, Brazil", Country: "Brazil", Headline: "Senior iOS Engineer",
			Links: config.Links{LinkedIn: "https://www.linkedin.com/in/ana"}, CurrentCompany: "Acme", CurrentTitle: "iOS Engineer"},
		Skills:     []config.Skill{{Name: "Swift"}, {Name: "SwiftUI"}},
		Experience: []config.Experience{{Company: "Acme", Title: "iOS Engineer"}},
		Titles:     []string{"Senior iOS Engineer"},
	}
}

func testQA() *config.QAMemory {
	return &config.QAMemory{Answers: []config.QAEntry{
		{Patterns: []string{"authorized to work"}, Answer: "Yes"},
		{Patterns: []string{"sponsorship"}, Answer: "No"},
	}}
}

type fakeMailbox struct {
	code    string
	sent    []mail.Outgoing
	sendErr error
	onSend  func()
}

func (f *fakeMailbox) Recent(context.Context, time.Time) ([]mail.Message, error) { return nil, nil }
func (f *fakeMailbox) WaitForCode(context.Context, time.Time, time.Duration, time.Duration) (string, error) {
	return f.code, nil
}
func (f *fakeMailbox) Send(_ context.Context, m mail.Outgoing) error {
	if f.sendErr != nil {
		return f.sendErr
	}
	f.sent = append(f.sent, m)
	if f.onSend != nil {
		f.onSend()
	}
	return nil
}

// fakeLLM answers every unknown field with a fixed sentence.
type fakeLLM struct{}

func (fakeLLM) TwoStep(_ context.Context, _, prompt string, _ json.RawMessage, out any) (string, error) {
	start := strings.Index(prompt, "FORM FIELDS (JSON):\n")
	end := strings.Index(prompt, "\n\nFor each field")
	var fields []AXField
	if start >= 0 && end > start {
		json.Unmarshal([]byte(prompt[start+len("FORM FIELDS (JSON):\n"):end]), &fields)
	}
	var answers []AXAnswer
	for _, f := range fields {
		answers = append(answers, AXAnswer{ID: f.ID, Value: "I love building iOS apps with Swift and SwiftUI.", Confidence: 0.9})
	}
	b, _ := json.Marshal(map[string]any{"answers": answers})
	return "analysis", json.Unmarshal(b, out)
}

type fixture struct {
	mu       sync.Mutex
	form     map[string]string
	files    map[string]string
	ashby    map[string]any
	react    map[string]any
	lever    map[string]string
	withCode bool
	silent   bool // the page after submit confirms nothing
	onSubmit func()
}

func (fx *fixture) server(t *testing.T) *httptest.Server {
	page := func(name string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			b, err := os.ReadFile(filepath.Join("testdata", name))
			if err != nil {
				t.Error(err)
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write(b)
		}
	}
	thanks := `<!doctype html><html><body><h1>Thank you for applying!</h1></body></html>`
	mux := http.NewServeMux()
	mux.HandleFunc("/gh", page("greenhouse.html"))
	mux.HandleFunc("/ashby", page("ashby.html"))
	mux.HandleFunc("/gh-react", page("greenhouse_react.html"))
	mux.HandleFunc("/lever", page("lever.html"))
	mux.HandleFunc("/word", page("word.html"))
	mux.HandleFunc("/sms", page("sms.html"))
	mux.HandleFunc("/lever-submit", func(w http.ResponseWriter, r *http.Request) {
		r.ParseMultipartForm(1 << 20)
		fx.mu.Lock()
		fx.lever = map[string]string{}
		for k, v := range r.MultipartForm.Value {
			fx.lever[k] = strings.Join(v, ",")
		}
		for k, v := range r.MultipartForm.File {
			fx.lever[k] = v[0].Filename
		}
		fx.mu.Unlock()
		io.WriteString(w, `<!doctype html><html><body><h2>Application submitted!</h2></body></html>`)
	})
	mux.HandleFunc("/gh-invisible-captcha", func(w http.ResponseWriter, r *http.Request) {
		// Lever-style passive hCaptcha: hidden enclave iframe, zero-height widget
		b, _ := os.ReadFile(filepath.Join("testdata", "greenhouse.html"))
		hidden := `<div class="h-captcha" data-sitekey="x" style="height:0;overflow:hidden"></div>` +
			`<iframe src="https://newassets.hcaptcha.com/captcha/v1/abc/static/hcaptcha-enclave.html#frame=enclave" ` +
			`style="visibility:hidden" width="1024" height="768"></iframe></body>`
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, strings.Replace(string(b), "</body>", hidden, 1))
	})
	mux.HandleFunc("/gh-captcha-after-submit", func(w http.ResponseWriter, r *http.Request) {
		// Lever (29/11/2026): the hidden enclave iframe of the passive hCaptcha
		// is the one shown as the challenge once the form is submitted.
		b, _ := os.ReadFile(filepath.Join("testdata", "greenhouse.html"))
		challenge := `<iframe id="hc" src="https://newassets.hcaptcha.com/captcha/v1/abc/static/hcaptcha-enclave.html#frame=enclave" ` +
			`style="visibility:hidden" width="1024" height="768"></iframe><script>
document.addEventListener('submit', (e) => { e.preventDefault(); e.stopImmediatePropagation();
  document.getElementById('hc').style.visibility = 'visible'; }, true);
</script></body>`
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, strings.Replace(string(b), "</body>", challenge, 1))
	})
	turnstile := func(token string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			b, _ := os.ReadFile(filepath.Join("testdata", "greenhouse.html"))
			widget := `<div id="cf-turnstile" style="width:300px;height:65px"><input type="hidden" name="cf-turnstile-response" value="` +
				token + `"></div></body>`
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, strings.Replace(string(b), "</body>", widget, 1))
		}
	}
	mux.HandleFunc("/gh-turnstile-pending", turnstile(""))
	mux.HandleFunc("/gh-turnstile-passed", turnstile("0.token"))
	mux.HandleFunc("/gh-cover-letter", func(w http.ResponseWriter, r *http.Request) {
		b, _ := os.ReadFile(filepath.Join("testdata", "greenhouse.html"))
		upload := `<div><label for="cover">Cover Letter *</label><input type="file" id="cover" name="cover_letter" required></div></form>`
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, strings.Replace(string(b), "</form>", upload, 1))
	})
	mux.HandleFunc("/gh-salary", func(w http.ResponseWriter, r *http.Request) {
		b, _ := os.ReadFile(filepath.Join("testdata", "greenhouse.html"))
		fields := `<div><label for="salary">` + protonSalaryQuestion + ` *</label><input id="salary" name="salary_text" required></div>
  <div><label for="band">Expected salary band *</label><select id="band" name="salary_band" required><option value="">Please select</option>
    <option>£50,000 - £60,000</option><option>£60,001 - £75,000</option><option>£75,001 - £90,000</option></select></div>
  <div><label for="monthly">Monthly salary expectation in GBP (numbers only) *</label><input id="monthly" type="number" name="salary_monthly" required></div></form>`
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, strings.Replace(string(b), "</form>", fields, 1))
	})
	mux.HandleFunc("/gh-react-submit", func(w http.ResponseWriter, r *http.Request) {
		fx.mu.Lock()
		json.NewDecoder(r.Body).Decode(&fx.react)
		fx.mu.Unlock()
	})
	mux.HandleFunc("/captcha", page("captcha.html"))
	mux.HandleFunc("/login", page("login.html"))
	mux.HandleFunc("/submit", func(w http.ResponseWriter, r *http.Request) {
		r.ParseMultipartForm(1 << 20)
		fx.mu.Lock()
		fx.form, fx.files = map[string]string{}, map[string]string{}
		for k, v := range r.MultipartForm.Value {
			fx.form[k] = v[0]
		}
		for k, v := range r.MultipartForm.File {
			fx.files[k] = v[0].Filename
		}
		fx.mu.Unlock()
		if fx.onSubmit != nil {
			fx.onSubmit()
		}
		if fx.withCode {
			page("code.html")(w, r)
			return
		}
		if fx.silent {
			io.WriteString(w, `<!doctype html><html><body><p>Processing…</p></body></html>`)
			return
		}
		io.WriteString(w, thanks)
	})
	mux.HandleFunc("/verify", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		var code strings.Builder
		for i := 0; i < 8; i++ {
			code.WriteString(r.FormValue("c" + string(rune('0'+i))))
		}
		if code.String() != "Ab3dE5fG" {
			io.WriteString(w, "<html><body>Wrong code</body></html>")
			return
		}
		io.WriteString(w, thanks)
	})
	mux.HandleFunc("/ashby-submit", func(w http.ResponseWriter, r *http.Request) {
		fx.mu.Lock()
		json.NewDecoder(r.Body).Decode(&fx.ashby)
		fx.mu.Unlock()
	})
	mux.HandleFunc("/v1/boards/acme/jobs/1", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"id":1,"questions":[{"label":"Resume/CV","required":true,"fields":[{"name":"resume","type":"input_file"},{"name":"resume_text","type":"textarea"}]},
			{"label":"Why Acme?","required":true,"fields":[{"name":"question_1","type":"textarea"}]}]}`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func newRunner(t *testing.T, srv *httptest.Server, path string) (*Runner, *db.Store, *job.Job, *fakeMailbox) {
	t.Helper()
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	resumes := t.TempDir()
	resume := filepath.Join(resumes, "Acme_iOS.pdf")
	os.WriteFile(resume, []byte("%PDF-1.7 test resume"), 0o644)
	eng, _ := config.LoadEngine(filepath.Join(t.TempDir(), "none.yaml"))
	bin := chromeBin(t)
	mb := &fakeMailbox{code: "Ab3dE5fG"}
	ont := matcher.NewOntology(testCV())
	r := &Runner{Store: store, CV: testCV(), QA: testQA(), App: eng.Application, LogsDir: t.TempDir(), UploadDir: t.TempDir(),
		FreshHours: 4, Human: Human{Fast: true}, Mail: mb, GreenhouseAPI: srv.URL, ResumesDir: resumes,
		Fallback: &FallbackAnswerer{LLM: fakeLLM{}, CV: testCV(), QA: testQA(), Ontology: ont},
		Writer:   &Writer{CV: testCV(), Ontology: ont},
		Launch: func() (*Browser, error) {
			return Launch(LaunchOptions{Bin: bin, ProfileDir: filepath.Join(t.TempDir(), "profile"), Headless: true})
		},
		FormURL: func(Channel) string { return srv.URL + path },
	}
	j := &job.Job{Posting: job.Posting{Source: "greenhouse", ExternalID: "acme:1", Company: "Acme", Title: "Senior iOS Engineer",
		ApplyURL: "https://boards.greenhouse.io/embed/job_app?for=acme&token=1", PublishedAt: time.Now().Add(-time.Hour)},
		Status: job.StatusQueued, ResumePath: resume}
	if err := store.InsertJob(ctx, j); err != nil {
		t.Fatal(err)
	}
	return r, store, j, mb
}

func TestGreenhouseFlowWithSecurityCode(t *testing.T) {
	fx := &fixture{withCode: true}
	srv := fx.server(t)
	r, store, j, _ := newRunner(t, srv, "/gh")
	var alerts []string
	r.Notify = func(_ context.Context, key, subject, body string) {
		alerts = append(alerts, subject+" | "+body)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	out := r.Apply(ctx, j)
	if out.Status != job.StatusSubmitted {
		t.Fatalf("outcome = %+v", out)
	}
	if len(alerts) != 1 || !strings.Contains(alerts[0], "Applied to Acme — Senior iOS Engineer") || !strings.Contains(alerts[0], "greenhouse") {
		t.Errorf("alerts = %q", alerts)
	}
	fx.mu.Lock()
	defer fx.mu.Unlock()
	want := map[string]string{
		"job_application[first_name]": "Ana", "job_application[last_name]": "Souza", "job_application[email]": "ana@souza.dev",
		"authorized": "1", "sponsorship": "0", "gender": "Decline To Self Identify", "consent": "yes",
		"linkedin": "https://www.linkedin.com/in/ana", "website_hp": "",
	}
	for k, v := range want {
		if fx.form[k] != v {
			t.Errorf("form[%s] = %q, want %q", k, fx.form[k], v)
		}
	}
	if fx.files["resume"] != "Ana_Souza_Resume.pdf" {
		t.Errorf("uploaded = %v", fx.files)
	}
	got, _ := store.GetJob(ctx, j.ID)
	if got.Status != job.StatusSubmitted {
		t.Errorf("job status = %s", got.Status)
	}
	if n, _ := store.SubmittedSince(ctx, time.Now().Add(-time.Hour)); n != 1 {
		t.Errorf("submitted count = %d", n)
	}
}

func runnerWithAudit(t *testing.T, fx *fixture, audit string, b *fakeBuilder) (*Runner, *db.Store, *job.Job) {
	t.Helper()
	r, store, j, _ := newRunner(t, fx.server(t), "/gh")
	b.dir, r.Resume = r.ResumesDir, b
	cv := *testCV()
	cv.Version = "cv-v2"
	r.CV = &cv
	if _, err := store.SQL().Exec(`UPDATE jobs SET audit_json = ? WHERE id = ?`, audit, j.ID); err != nil {
		t.Fatal(err)
	}
	j.AuditJSON = audit
	return r, store, j
}

func TestApplyCompilesAgainAResumeFromAnotherCV(t *testing.T) {
	for _, c := range []struct {
		name, audit string
		recompiled  bool
	}{
		{"resume from an earlier CV", `{"category":"ALTA_ADERENCIA","resume_notes":["a note of the old resume"],"resume_cv":"cv-v1"}`, true},
		{"resume from the CV in use", `{"category":"ALTA_ADERENCIA","resume_cv":"cv-v2"}`, false},
		{"audit written before versions were kept", `{"category":"ALTA_ADERENCIA"}`, true},
		{"job without an audit", "", false},
	} {
		b := &fakeBuilder{cv: "cv-v2", note: "the job asks for Bitrise, which master_cv.yaml does not list"}
		r, store, j := runnerWithAudit(t, &fixture{withCode: true}, c.audit, b)
		var reports []string
		r.Report = func(_ context.Context, rep Report) { reports = append(reports, rep.Body) }
		old := j.ResumePath
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		out := r.Apply(ctx, j)
		cancel()
		after, _ := store.GetJob(context.Background(), j.ID)
		if out.Status != job.StatusSubmitted || (len(b.built) == 1) != c.recompiled || (after.ResumePath != old) != c.recompiled {
			t.Errorf("%s: outcome %+v, built %v, resume %s (was %s)", c.name, out, b.built, after.ResumePath, old)
		}
		if c.recompiled && c.audit != "" {
			if !strings.Contains(after.AuditJSON, `"resume_cv":"cv-v2"`) || !strings.Contains(after.AuditJSON, "Bitrise") ||
				strings.Contains(after.AuditJSON, "old resume") {
				t.Errorf("%s: audit %s, want the version and notes of the new resume only", c.name, after.AuditJSON)
			}
			if len(reports) != 1 || !strings.Contains(reports[0], "Bitrise") || strings.Contains(reports[0], "old resume") {
				t.Errorf("%s: report %q, want the notes of the new resume", c.name, reports)
			}
		}
	}
}

func TestApplyNeverSendsAnOutdatedResume(t *testing.T) {
	fx := &fixture{withCode: true}
	r, store, j := runnerWithAudit(t, fx, `{"category":"ALTA_ADERENCIA","resume_cv":"cv-v1"}`,
		&fakeBuilder{err: errors.New("model unavailable")})
	out := r.Apply(context.Background(), j)
	after, _ := store.GetJob(context.Background(), j.ID)
	fx.mu.Lock()
	posted := len(fx.form) > 0
	fx.mu.Unlock()
	if out.Status != "" || out.Attempted || posted || after.Status != job.StatusQueued || !strings.Contains(out.Detail, "master_cv.yaml") {
		t.Errorf("outcome %+v, form posted %v; job is %s; want it left queued", out, posted, after.Status)
	}
}

func TestAConfigChangeRestartsBeforeTheResumeIsCompiledAgain(t *testing.T) {
	b := &fakeBuilder{cv: "cv-v2"}
	r, store, j := runnerWithAudit(t, &fixture{withCode: true}, `{"category":"ALTA_ADERENCIA","resume_cv":"cv-v1"}`, b)
	r.Changed = func() bool { return true }
	out := r.Apply(context.Background(), j)
	after, _ := store.GetJob(context.Background(), j.ID)
	if out.Status != "" || len(b.built) != 0 || after.Status != job.StatusQueued {
		t.Errorf("outcome %+v, built %v, job is %s; want it left queued for the restarted daemon", out, b.built, after.Status)
	}
}

func TestDryRunKeepsAnOutdatedResume(t *testing.T) {
	b := &fakeBuilder{cv: "cv-v2"}
	r, store, j := runnerWithAudit(t, &fixture{withCode: true}, `{"category":"ALTA_ADERENCIA","resume_cv":"cv-v1"}`, b)
	r.DryRun = true
	old := j.ResumePath
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	out := r.Apply(ctx, j)
	after, _ := store.GetJob(context.Background(), j.ID)
	if len(b.built) != 0 || after.ResumePath != old || !strings.Contains(out.Detail, "not submitted") {
		t.Errorf("dry run: outcome %+v, built %v, resume %s (was %s)", out, b.built, after.ResumePath, old)
	}
}

func TestPausedAdapterLeavesAnOutdatedResumeAlone(t *testing.T) {
	b := &fakeBuilder{cv: "cv-v2"}
	r, store, j := runnerWithAudit(t, &fixture{withCode: true}, `{"category":"ALTA_ADERENCIA","resume_cv":"cv-v1"}`, b)
	for range r.App.BreakerThreshold {
		if _, err := store.RecordAdapterResult(context.Background(), job.ATSGreenhouse, false, "timeout", r.App.BreakerThreshold); err != nil {
			t.Fatal(err)
		}
	}
	if out := r.Apply(context.Background(), j); out.Status != "" || len(b.built) != 0 {
		t.Errorf("paused adapter: outcome %+v, built %v; want the job left queued and its resume untouched", out, b.built)
	}
}

func TestAshbyStyleFormWithFallback(t *testing.T) {
	fx := &fixture{}
	srv := fx.server(t)
	r, _, j, _ := newRunner(t, srv, "/ashby")
	j.ApplyURL = "https://jobs.ashbyhq.com/ashco/abc-123/application"
	r.Store.SQL().Exec(`UPDATE jobs SET apply_url = ? WHERE id = ?`, j.ApplyURL, j.ID)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	out := r.Apply(ctx, j)
	if out.Status != job.StatusSubmitted || out.Channel != job.ATSAshby {
		t.Fatalf("outcome = %+v", out)
	}
	fx.mu.Lock()
	defer fx.mu.Unlock()
	want := map[string]string{"name": "Ana Souza", "email": "ana@souza.dev", "resume": "Ana_Souza_Resume.pdf",
		"sponsorship": "No", "location": "Curitiba, Paraná, Brazil", "why": "I love building iOS apps with Swift and SwiftUI."}
	for k, v := range want {
		if fx.ashby[k] != v {
			t.Errorf("ashby[%s] = %v, want %q", k, fx.ashby[k], v)
		}
	}
	if fx.ashby["autofill"] != false {
		t.Error("the resume went to the 'Autofill from resume' box")
	}
}

func TestDOMPreflightAndDryRun(t *testing.T) {
	fx := &fixture{}
	srv := fx.server(t)
	for path, want := range map[string]job.Status{"/captcha": job.StatusSkippedCaptcha, "/login": job.StatusSkippedLogin} {
		r, store, j, _ := newRunner(t, srv, path)
		out := r.Apply(context.Background(), j)
		if out.Status != want {
			t.Errorf("%s: outcome = %+v", path, out)
		}
		if st, _ := store.GetAdapterState(context.Background(), job.ATSGreenhouse); st.ConsecutiveFailures != 0 {
			t.Errorf("%s: a skip must not count as an adapter failure", path)
		}
	}
	r, store, j, _ := newRunner(t, srv, "/gh")
	r.DryRun = true
	out := r.Apply(context.Background(), j)
	if out.Status != "" || !strings.Contains(out.Detail, "not submitted") {
		t.Errorf("dry run outcome = %+v", out)
	}
	if got, _ := store.GetJob(context.Background(), j.ID); got.Status != job.StatusQueued {
		t.Errorf("dry run changed the job status to %s", got.Status)
	}
	if fx.form != nil {
		t.Error("dry run submitted the form")
	}
}

func TestPreflightRules(t *testing.T) {
	fx := &fixture{}
	srv := fx.server(t)
	r, store, j, mb := newRunner(t, srv, "/gh")
	ctx := context.Background()
	// e-mail channel wins when the posting lists an address
	j.ApplyEmail = "cto@acme.com"
	out := r.Apply(ctx, j)
	if out.Status != job.StatusSubmitted || out.Channel != job.ChannelEmail || len(mb.sent) != 1 {
		t.Fatalf("email outcome = %+v sent=%d", out, len(mb.sent))
	}
	if a := mb.sent[0].Attachments; len(a) != 1 || a[0].Filename != "Ana_Souza_Resume.pdf" || !strings.Contains(mb.sent[0].Body, "Ana Souza") {
		t.Errorf("email = %+v", mb.sent[0])
	}
	// same company again: cooldown
	j2 := &job.Job{Posting: job.Posting{Source: "lever", ExternalID: "x", Company: "Acme", Title: "iOS",
		ApplyURL: "https://jobs.lever.co/acme/x", PublishedAt: time.Now()}, Status: job.StatusQueued, ResumePath: j.ResumePath}
	store.InsertJob(ctx, j2)
	if out := r.Apply(ctx, j2); out.Status != job.StatusSkippedCooldown {
		t.Errorf("cooldown outcome = %+v", out)
	}
	// account-wall ATS: skipped before any browser
	j3 := &job.Job{Posting: job.Posting{Source: "remoteok", ExternalID: "y", Company: "Beta", Title: "iOS",
		ApplyURL: "https://beta.wd5.myworkdayjobs.com/careers/job/1", PublishedAt: time.Now()}, Status: job.StatusQueued, ResumePath: j.ResumePath}
	store.InsertJob(ctx, j3)
	if out := r.Apply(ctx, j3); out.Status != job.StatusSkippedDomain || !strings.Contains(out.Detail, "Workday") {
		t.Errorf("workday outcome = %+v", out)
	}
	// stale posting
	j4 := &job.Job{Posting: job.Posting{Source: "lever", ExternalID: "z", Company: "Gamma", Title: "iOS",
		ApplyURL: "https://jobs.lever.co/gamma/z", PublishedAt: time.Now().Add(-30 * time.Hour)}, Status: job.StatusQueued, ResumePath: j.ResumePath}
	store.InsertJob(ctx, j4)
	if out := r.Apply(ctx, j4); out.Status != job.StatusSkippedRules {
		t.Errorf("stale outcome = %+v", out)
	}
}

func TestClassifyAndChoose(t *testing.T) {
	cases := map[string]Kind{
		"First Name":                      KindFirstName,
		"LinkedIn Profile":                KindLinkedIn,
		"Current company":                 KindCompany,
		"School name":                     KindUnknown,
		"Veteran status":                  KindEEO,
		"Will you require sponsorship?":   KindUnknown,
		"Full legal name":                 KindFullName,
		"How many years of experience do": KindYears,
	}
	for label, want := range cases {
		if got := Classify(Field{Label: label, Type: "text", Tag: "input"}); got != want {
			t.Errorf("Classify(%q) = %s, want %s", label, got, want)
		}
	}
	opts := []Option{{"", "Select..."}, {"1", "Yes, I am authorized"}, {"0", "No"}, {"d", "I don't wish to answer"}}
	for answer, want := range map[string]string{"Yes": "1", "no": "0", "decline": "d"} {
		if o, ok := ChooseOption(opts, answer); !ok || o.Value != want {
			t.Errorf("ChooseOption(%q) = %+v %v", answer, o, ok)
		}
	}
}

// TestGreenhouseReactForm drives a replica of the current Greenhouse board
// form: comboboxes answered by clicking options (exact, yes/no, fuzzy,
// numeric range, decline), an async location search, a hidden file input
// and a free-text question answered by the model.
func TestGreenhouseReactForm(t *testing.T) {
	fx := &fixture{}
	srv := fx.server(t)
	r, store, j, _ := newRunner(t, srv, "/gh-react")
	r.QA.Answers = append(r.QA.Answers,
		config.QAEntry{Patterns: []string{"hear about"}, Answer: "Company careers page"},
		config.QAEntry{Patterns: []string{"ios experience"}, Answer: "8"},
		config.QAEntry{Patterns: []string{"work from the office"}, Answer: "Yes"})
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	out := r.Apply(ctx, j)
	if out.Status != job.StatusSubmitted {
		t.Fatalf("outcome = %+v", out)
	}
	fx.mu.Lock()
	defer fx.mu.Unlock()
	want := map[string]string{
		"first_name": "Ana", "last_name": "Souza", "email": "ana@souza.dev", "phone": "+55 41 90000-0000",
		"country": "Brazil", "candidate-location": "Curitiba, State of Paraná, Brazil",
		"question_1": "https://www.linkedin.com/in/ana", "question_2": "Yes", "question_3": "Yes", "question_4": "No",
		"question_5": "Company Website", "question_6": "6-10", "gender": "I don't wish to answer",
		"question_7": "I love building iOS apps with Swift and SwiftUI.", "resume": "Ana_Souza_Resume.pdf",
	}
	for k, v := range want {
		if got, _ := fx.react[k].(string); got != v {
			t.Errorf("react[%s] = %q, want %q", k, got, v)
		}
	}
	if got, _ := store.GetJob(ctx, j.ID); got.Status != job.StatusSubmitted {
		t.Errorf("job status = %s", got.Status)
	}
}

// The iFood Greenhouse form asks its diversity questions in Portuguese, all
// with "Não quero responder" (29/11/2026).
func TestPortugueseDemographicQuestionsAreDeclined(t *testing.T) {
	for _, label := range []string{"Qual é sua cor ou raça?", "Com qual gênero você se identifica?",
		"Qual sua orientação sexual?", "Você é uma pessoa com deficiência?",
		"Se você é uma pessoa com deficiência, por favor, nos informe qual é a sua deficiência:",
		"Você está ciente de que respondendo esse formulário de diversidade, você aceita o Aviso de Diversidade – D&I?"} {
		if got := Classify(Field{Label: label, Tag: "select", Options: []Option{{"a", "Sim"}}}); got != KindEEO {
			t.Errorf("Classify(%q) = %s, want %s", label, got, KindEEO)
		}
	}
	for _, label := range []string{"Você já trabalhou no desenvolvimento iOS utilizando o Swift?", "Onde você descobriu a vaga?",
		"Quais são seus pronomes?"} {
		if got := Classify(Field{Label: label, Tag: "select", Options: []Option{{"a", "Sim"}}}); got == KindEEO {
			t.Errorf("Classify(%q) = %s", label, got)
		}
	}
	opts := []Option{{"1", "Branco: Pessoas com fenótipo predominantemente europeu"}, {"2", "Pardo: Indivíduos com fenótipo mestiço"},
		{"3", "Não quero responder"}}
	if o, ok := ChooseOption(opts, "decline"); !ok || o.Value != "3" {
		t.Errorf("ChooseOption(decline) = %+v %v", o, ok)
	}
}

// The prompt shown by the iFood board after submit (29/11/2026).
func TestPortugueseSecurityCodePromptIsRecognized(t *testing.T) {
	text := textutil.Padded("Um código de verificação foi enviado para ana@souza.dev. Para enviar sua inscrição, digite " +
		"o código de 8 caracteres para confirmar que você é uma pessoa. Código de segurança Enviar inscrição")
	if _, ok := textutil.ContainsAnyPhrase(text, codePhrases); !ok {
		t.Error("the Portuguese security code prompt is not recognized")
	}
}

// Pedro, 29/11/2026: "where did you hear about us" takes the company's own
// site, else "Other", else any option (it has no impact), never a referral.
func TestHeardAboutPrefersTheCompanySite(t *testing.T) {
	opts := func(texts ...string) []Option {
		out := []Option{{"", "Select..."}}
		for _, s := range texts {
			out = append(out, Option{Value: s, Text: s})
		}
		return out
	}
	cases := []struct {
		label string
		opts  []Option
		want  string
	}{
		{"Onde você descobriu a vaga?", opts("LinkedIn", "Indicação", "Site de carreiras", "Nenhuma das alternativas acima"), "Site de carreiras"},
		{"How did you hear about us?", opts("LinkedIn", "Company Website", "Other"), "Company Website"},
		{"How did you hear about this job?", opts("LinkedIn", "Employee Referral", "Other"), "Other"},
		{"Where did you find this position?", opts("Employee Referral", "Glassdoor", "Indeed"), "Glassdoor"},
	}
	for _, c := range cases {
		f := Field{ID: "src", Label: c.label, Tag: "select", Type: "select", Options: c.opts, Visible: true, Required: true}
		if k := Classify(f); k != KindHeardAbout {
			t.Errorf("Classify(%q) = %s", c.label, k)
		}
		p := &Profile{CV: &config.MasterCV{}, QA: &config.QAMemory{}}
		answers, unknown, err := p.Plan(context.Background(), []Field{f})
		if err != nil || len(unknown) > 0 || len(answers) != 1 {
			t.Fatalf("%s: answers=%+v unknown=%+v err=%v", c.label, answers, unknown, err)
		}
		if o, _ := ChooseOption(f.Options, answers[0].Value); o.Text != c.want {
			t.Errorf("%s: picked %q, want %q", c.label, o.Text, c.want)
		}
	}
}

// The report of a real application attaches the resume and lists the field
// the model had to answer, so it can go to qa_memory.yaml.
func TestApplicationReportOfARealApplication(t *testing.T) {
	fx := &fixture{}
	srv := fx.server(t)
	r, _, j, _ := newRunner(t, srv, "/gh-react")
	r.QA.Answers = append(r.QA.Answers,
		config.QAEntry{Patterns: []string{"hear about"}, Answer: "Company careers page"},
		config.QAEntry{Patterns: []string{"ios experience"}, Answer: "8"},
		config.QAEntry{Patterns: []string{"work from the office"}, Answer: "Yes"})
	var reports []Report
	r.Report = func(_ context.Context, rep Report) { reports = append(reports, rep) }
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	if out := r.Apply(ctx, j); out.Status != job.StatusSubmitted {
		t.Fatalf("outcome = %+v", out)
	}
	if len(reports) != 1 {
		t.Fatalf("reports = %+v", reports)
	}
	rep := reports[0]
	if len(rep.Attachments) != 1 || rep.Attachments[0].Filename != "Acme_iOS.pdf" {
		t.Errorf("attachments = %+v", rep.Attachments)
	}
	if !strings.Contains(rep.Body, "the model answered") || !strings.Contains(rep.Body, "qa_memory.yaml") {
		t.Errorf("the model-answered field is not reported:\n%s", rep.Body)
	}
}

// Pedro, 29/11/2026: a cover letter field gets the letter Kalico wrote, as a
// PDF next to the resume, instead of staying empty.
func TestCoverLetterIsAttached(t *testing.T) {
	fx := &fixture{}
	srv := fx.server(t)
	r, _, j, _ := newRunner(t, srv, "/gh-react")
	r.QA.Answers = append(r.QA.Answers,
		config.QAEntry{Patterns: []string{"hear about"}, Answer: "Company careers page"},
		config.QAEntry{Patterns: []string{"ios experience"}, Answer: "8"},
		config.QAEntry{Patterns: []string{"work from the office"}, Answer: "Yes"})
	var letters []string
	r.CoverLetterPDF = func(_ context.Context, body string) ([]byte, error) {
		letters = append(letters, body)
		return []byte("%PDF-1.7 cover letter"), nil
	}
	var reports []Report
	r.Report = func(_ context.Context, rep Report) { reports = append(reports, rep) }
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	if out := r.Apply(ctx, j); out.Status != job.StatusSubmitted {
		t.Fatalf("outcome = %+v", out)
	}
	fx.mu.Lock()
	got, _ := fx.react["cover_letter"].(string)
	fx.mu.Unlock()
	if got != "Ana_Souza_Cover_Letter.pdf" {
		t.Errorf("cover letter uploaded = %q", got)
	}
	if len(letters) != 1 || !strings.Contains(letters[0], "Ana") {
		t.Errorf("letters written = %q", letters)
	}
	if len(reports) != 1 || strings.Contains(reports[0].Body, "Cover Letter") {
		t.Errorf("the cover letter must not be reported as empty: %+v", reports)
	}
}

func TestOnlyTheResumeAndKalicosCoverLetterAreUploaded(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "letter.pdf")
	writeFile(t, path)
	for src, allowed := range map[string]bool{sourceResume: true, sourceCoverLetter: true, "llm": false, "qa": false} {
		_, err := uploadablePath(Answer{Value: path, Source: src}, dir)
		if (err == nil) != allowed {
			t.Errorf("source %s: err = %v, allowed = %v", src, err, allowed)
		}
	}
}

// Pedro, 29/11/2026: salary expectations come from salary_floor, in the
// question's currency and period, whatever the field type.
func TestSalaryExpectationsOnARealForm(t *testing.T) {
	fx := &fixture{}
	srv := fx.server(t)
	r, _, j, _ := newRunner(t, srv, "/gh-salary")
	r.SalaryFloor = pedroFloors()
	j.Region, j.Location = "onsite:London", "London, United Kingdom"
	var reports []Report
	r.Report = func(_ context.Context, rep Report) { reports = append(reports, rep) }
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	if out := r.Apply(ctx, j); out.Status != job.StatusSubmitted {
		t.Fatalf("outcome = %+v", out)
	}
	fx.mu.Lock()
	defer fx.mu.Unlock()
	for k, want := range map[string]string{"salary_text": "GBP 70,000+ per year", "salary_band": "£60,001 - £75,000", "salary_monthly": "5834"} {
		if got := fx.form[k]; got != want {
			t.Errorf("form[%s] = %q, want %q", k, got, want)
		}
	}
	if len(reports) != 1 || !strings.Contains(reports[0].Body, "Salary expectation sent:") {
		t.Errorf("reports = %+v", reports)
	}
}

func TestChooseOptionFallbacks(t *testing.T) {
	opts := func(texts ...string) []Option {
		out := make([]Option, len(texts))
		for i, s := range texts {
			out[i] = Option{Value: s, Text: s}
		}
		return out
	}
	cases := []struct {
		opts   []Option
		answer string
		want   string
	}{
		{opts("0-2", "3-5", "6-10", "10+"), "8", "6-10"},
		{opts("0-2", "3-5", "6-10", "10+"), "12 years", "10+"},
		{opts("Less than 2 years", "2 to 5 years", "More than 5 years"), "8", "More than 5 years"},
		{opts("Less than 2 years", "2 to 5 years", "More than 5 years"), "1", "Less than 2 years"},
		{opts("LinkedIn", "Company Website", "Employee Referral", "Other"), "Company careers page", "Company Website"},
		{opts("Yes, I am authorized", "No"), "Yes", "Yes, I am authorized"},
		{opts("Man", "Woman", "I don't wish to answer"), "decline", "I don't wish to answer"},
		{opts("LinkedIn", "Indeed"), "Company careers page", ""},
		{opts("Man", "Woman"), "decline", ""},
	}
	for _, c := range cases {
		got, ok := ChooseOption(c.opts, c.answer)
		if (c.want == "") == ok || got.Text != c.want {
			t.Errorf("ChooseOption(%v, %q) = %q, %v; want %q", c.opts, c.answer, got.Text, ok, c.want)
		}
	}
}

func TestClassifyQuestions(t *testing.T) {
	for label, want := range map[string]Kind{
		"Are you willing to work from the office location of the job?": KindUnknown,
		"Do you currently live in the country of this job?":            KindUnknown,
		"Location (City)":  KindLocation,
		"Country":          KindCountry,
		"LinkedIn Profile": KindLinkedIn,
	} {
		if got := Classify(Field{Label: label, Type: "text"}); got != want {
			t.Errorf("Classify(%q) = %s, want %s", label, got, want)
		}
	}
}

func TestPassiveCaptchaIsNotABarrier(t *testing.T) {
	fx := &fixture{}
	srv := fx.server(t)
	r, _, j, _ := newRunner(t, srv, "/gh-invisible-captcha")
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if out := r.Apply(ctx, j); out.Status != job.StatusSubmitted {
		t.Fatalf("an invisible hCaptcha must not skip the job: %+v", out)
	}
}

func TestCaptchaShownAfterSubmitSkipsTheJob(t *testing.T) {
	fx := &fixture{}
	srv := fx.server(t)
	r, _, j, _ := newRunner(t, srv, "/gh-captcha-after-submit")
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if out := r.Apply(ctx, j); out.Status != job.StatusSkippedCaptcha || !strings.Contains(out.Detail, "hCaptcha") {
		t.Fatalf("an hCaptcha challenge shown after submit must skip the job: %+v", out)
	}
}

func TestPendingTurnstileSkipsInsteadOfFailing(t *testing.T) {
	fx := &fixture{}
	srv := fx.server(t)
	r, _, j, _ := newRunner(t, srv, "/gh-turnstile-pending")
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if out := r.Apply(ctx, j); out.Status != job.StatusSkippedCaptcha || !strings.Contains(out.Detail, "Turnstile") {
		t.Fatalf("a Turnstile that never passes must skip the job: %+v", out)
	}
	if fx.form != nil {
		t.Error("the form was submitted behind a pending Turnstile")
	}
	r, _, j, _ = newRunner(t, srv, "/gh-turnstile-passed")
	if out := r.Apply(ctx, j); out.Status != job.StatusSubmitted {
		t.Fatalf("a passed Turnstile must not block the submission: %+v", out)
	}
}

// TestLeverForm drives a replica of the Lever form: "✱" labels, the
// keydown-driven location typeahead that clears itself unless a suggestion
// is chosen, a checkbox card question and a radio question.
func TestLeverForm(t *testing.T) {
	fx := &fixture{}
	srv := fx.server(t)
	r, _, j, _ := newRunner(t, srv, "/lever")
	j.ApplyURL = "https://jobs.lever.co/acme/0b1c-uuid/apply"
	r.QA.Answers = append(r.QA.Answers, config.QAEntry{Patterns: []string{"previously worked"}, Answer: "No"})
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	out := r.Apply(ctx, j)
	if out.Status != job.StatusSubmitted || out.Channel != job.ATSLever {
		t.Fatalf("outcome = %+v", out)
	}
	fx.mu.Lock()
	defer fx.mu.Unlock()
	want := map[string]string{
		"name": "Ana Souza", "email": "ana@souza.dev", "phone": "+55 41 90000-0000", "org": "Acme",
		"location": "Curitiba, Parana, Brazil", "urls[LinkedIn]": "https://www.linkedin.com/in/ana",
		"cards[c1][field0]": "No", "cards[c2][field0]": "No", "resume": "Ana_Souza_Resume.pdf",
	}
	for k, v := range want {
		if fx.lever[k] != v {
			t.Errorf("lever[%s] = %q, want %q", k, fx.lever[k], v)
		}
	}
	if !strings.Contains(fx.lever["selectedLocation"], "Curitiba") {
		t.Errorf("location suggestion not selected: %q", fx.lever["selectedLocation"])
	}
}

// minimalPDF is a one-page PDF with real text (pdftotext can read it).
func minimalPDF(lines ...string) []byte {
	var content strings.Builder
	content.WriteString("BT /F1 12 Tf 72 720 Td")
	for i, l := range lines {
		if i > 0 {
			content.WriteString(" 0 -16 Td")
		}
		content.WriteString(" (" + l + ") Tj")
	}
	content.WriteString(" ET")
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", content.Len(), content.String()),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
	}
	var b strings.Builder
	b.WriteString("%PDF-1.4\n")
	var offsets []int
	for i, o := range objs {
		offsets = append(offsets, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, off := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xref)
	return []byte(b.String())
}

func TestWordOnlyResume(t *testing.T) {
	for _, bin := range []string{"pandoc", "pdftotext"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip(bin + " not installed")
		}
	}
	fx := &fixture{}
	srv := fx.server(t)
	r, _, j, _ := newRunner(t, srv, "/word")
	os.WriteFile(j.ResumePath, minimalPDF("Ana Souza", "SUMMARY", "iOS engineer building with Swift_UI"), 0o644)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if out := r.Apply(ctx, j); out.Status != job.StatusSubmitted {
		t.Fatalf("outcome = %+v", out)
	}
	fx.mu.Lock()
	defer fx.mu.Unlock()
	if fx.files["resume"] != "Ana_Souza_Resume.docx" {
		t.Errorf("uploaded = %v", fx.files)
	}
}

func TestResumeMarkdownAndWordOnly(t *testing.T) {
	md := resumeMarkdown("Ana Souza\nSenior iOS Engineer\n\nEXPERIENCE\n• Shipped *SwiftUI* apps\n1. not a list\n# not a heading\f")
	for _, want := range []string{"\n## Experience\n", "- Shipped \\*SwiftUI\\* apps\n", "1\\. not a list", "\\# not a heading", "\nAna Souza\n"} {
		if !strings.Contains(md, want) {
			t.Errorf("markdown lacks %q:\n%s", want, md)
		}
	}
	for accept, want := range map[string]bool{".doc,.docx": true, "application/msword": true, ".pdf,.docx": false, "": false, "*/*": false, "image/*": false} {
		if got := wordOnly(accept); got != want {
			t.Errorf("wordOnly(%q) = %v", accept, got)
		}
	}
}

func TestSMSVerificationIsSkippedNotFailed(t *testing.T) {
	fx := &fixture{}
	srv := fx.server(t)
	r, store, j, _ := newRunner(t, srv, "/sms")
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	out := r.Apply(ctx, j)
	if out.Status != job.StatusSkippedCaptcha || !strings.Contains(out.Detail, "SMS") {
		t.Fatalf("outcome = %+v", out)
	}
	if st, _ := store.GetAdapterState(ctx, job.ATSGreenhouse); st.ConsecutiveFailures != 0 {
		t.Error("an SMS wall must not count as an adapter failure")
	}
}

func TestGreenhouseTextareaLimitBeforeBrowser(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"id":9,"questions":[
			{"label":"Resume/CV","required":true,"fields":[{"name":"resume","type":"input_file"},{"name":"resume_text","type":"textarea"}]},
			{"label":"Why us?","required":true,"fields":[{"name":"q1","type":"textarea"}]},
			{"label":"Describe a hard bug","required":true,"fields":[{"name":"q2","type":"textarea"}]},
			{"label":"Your proudest project","required":true,"fields":[{"name":"q3","type":"textarea"}]},
			{"label":"Anything else?","required":false,"fields":[{"name":"q4","type":"textarea"}]}]}`)
	}))
	defer api.Close()
	eng, _ := config.LoadEngine(filepath.Join(t.TempDir(), "none.yaml"))
	r := &Runner{App: eng.Application, GreenhouseAPI: api.URL}
	ref := job.ATSRef{ATS: job.ATSGreenhouse, Slug: "acme", JobID: "9"}
	if c := r.greenhousePrecheck(context.Background(), ref, testQA()); c.Status != job.StatusSkippedTextareas {
		t.Errorf("3 required free-text questions: got %+v, want SKIPPED_TEXTAREAS", c)
	}
	qa := &config.QAMemory{Answers: []config.QAEntry{{Patterns: []string{"why us"}, Answer: "Your iOS craft."}}}
	if c := r.greenhousePrecheck(context.Background(), ref, qa); !c.OK() {
		t.Errorf("one answered by qa_memory leaves 2 (the limit): got %+v", c)
	}
}

func TestApplyUsesTheAnswersSavedForTheJobsCompany(t *testing.T) {
	for _, c := range []struct{ company, sponsorship string }{{"Acme", "1"}, {"Globex", "0"}} {
		fx := &fixture{withCode: true}
		srv := fx.server(t)
		r, _, j, _ := newRunner(t, srv, "/gh")
		r.QA = &config.QAMemory{Answers: append(testQA().Answers,
			config.QAEntry{Patterns: []string{"require visa sponsorship"}, Companies: []string{c.company}, Answer: "Yes"})}
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		out := r.Apply(ctx, j)
		cancel()
		fx.mu.Lock()
		got := fx.form["sponsorship"]
		fx.mu.Unlock()
		if out.Status != job.StatusSubmitted || got != c.sponsorship {
			t.Errorf("answer saved for %s on an Acme job: outcome %+v, sponsorship = %q, want %q", c.company, out, got, c.sponsorship)
		}
	}
}

func TestGreenhousePrecheckUsesTheAnswersOfTheJobsCompany(t *testing.T) {
	for _, c := range []struct {
		company string
		want    job.Status
	}{{"Acme", job.StatusSubmitted}, {"Globex", job.StatusSkippedTextareas}} {
		fx := &fixture{withCode: true}
		srv := fx.server(t)
		r, _, j, _ := newRunner(t, srv, "/gh")
		r.App.MaxRequiredTextareas = 0
		r.QA = &config.QAMemory{Answers: append(testQA().Answers,
			config.QAEntry{Patterns: []string{"why acme"}, Companies: []string{c.company}, Answer: "Your iOS craft."})}
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		out := r.Apply(ctx, j)
		cancel()
		if out.Status != c.want {
			t.Errorf("answer saved for %s on an Acme job: outcome %+v, want %s", c.company, out, c.want)
		}
	}
}

type promptRecorder struct{ prompts *[]string }

func (l promptRecorder) TwoStep(_ context.Context, _, prompt string, _ json.RawMessage, _ any) (string, error) {
	*l.prompts = append(*l.prompts, prompt)
	return "", nil
}

func TestFallbackSeesOnlyTheAnswersOfTheJobsCompany(t *testing.T) {
	var prompts []string
	qa := &config.QAMemory{Answers: []config.QAEntry{
		{Patterns: []string{"why are you interested in this position"}, Companies: []string{"Wispr"},
			Answer: "The role spans iOS, Apple Watch and CarPlay."},
		{Patterns: []string{"sponsorship"}, Answer: "Yes"},
	}}
	fa := &FallbackAnswerer{LLM: promptRecorder{&prompts}, CV: testCV(), QA: qa, Ontology: matcher.NewOntology(testCV())}
	fields := []AXField{{ID: "q", Role: "textbox", Name: "Why are you interested in this position?", Required: true}}
	for _, company := range []string{"Acme", "Wispr Flow"} {
		if _, err := fa.Answer(context.Background(), "iOS Engineer", company, fields); err != nil {
			t.Fatal(err)
		}
	}
	if len(prompts) != 2 || strings.Contains(prompts[0], "CarPlay") || !strings.Contains(prompts[1], "CarPlay") {
		t.Errorf("Wispr's answer must reach the Wispr prompt only: %d prompts, Acme has it = %v", len(prompts),
			len(prompts) > 0 && strings.Contains(prompts[0], "CarPlay"))
	}
	for i, p := range prompts {
		if !strings.Contains(p, "sponsorship: Yes") {
			t.Errorf("prompt %d lost the answer for every company", i)
		}
	}
}

// Without a mailbox, e-mail and Greenhouse jobs stay QUEUED (they would fail
// without SMTP or the e-mailed security code); the other ATS go first.
func TestNextWithoutMailboxKeepsEmailAndGreenhouseQueued(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now()
	for _, p := range []job.Posting{
		{Source: "hn", ExternalID: "hn:1", Company: "Mail Co", Title: "iOS Engineer", ApplyEmail: "jobs@mail.co", PublishedAt: now.Add(-time.Hour)},
		{Source: "greenhouse", ExternalID: "gh:1", Company: "GH Co", Title: "iOS Engineer",
			ApplyURL: "https://boards.greenhouse.io/ghco/jobs/1", PublishedAt: now.Add(-time.Hour)},
		{Source: "lever", ExternalID: "lv:1", Company: "Lever Co", Title: "iOS Engineer",
			ApplyURL: "https://jobs.lever.co/leverco/0d0c7c9e-1111-2222-3333-444455556666", PublishedAt: now.Add(-2 * time.Hour)},
	} {
		if err := store.InsertJob(ctx, &job.Job{Posting: p, Status: job.StatusQueued}); err != nil {
			t.Fatal(err)
		}
	}
	r := &Runner{Store: store, FreshHours: 4}
	j, err := r.Next(ctx, nil)
	if err != nil || j == nil || j.Company != "Lever Co" {
		t.Fatalf("Next without mailbox = %+v, %v; want the Lever job", j, err)
	}
	if next, _ := r.Next(ctx, []int64{j.ID}); next != nil {
		t.Errorf("only mailbox jobs are left, Next = %s", next.Company)
	}
	r.Mail = &fakeMailbox{}
	if next, _ := r.Next(ctx, nil); next == nil || next.Company == "Lever Co" {
		t.Errorf("with a mailbox the fresher e-mail/Greenhouse jobs come first, got %+v", next)
	}
	counts, _ := store.CountByStatus(ctx)
	if counts[job.StatusQueued] != 3 {
		t.Errorf("jobs must stay queued: %v", counts)
	}
}

// A new binary or edited config ends the daemon (launchd restarts it), also
// while it waits between applications.
func TestDaemonRestartsOnChange(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	eng, _ := config.LoadEngine(filepath.Join(t.TempDir(), "none.yaml"))
	calls := 0
	r := &Runner{Store: store, App: eng.Application, FreshHours: 4, Changed: func() bool { calls++; return calls > 1 }}
	done := make(chan error, 1)
	go func() { done <- r.Daemon(ctx) }()
	select {
	case err := <-done:
		if !errors.Is(err, ErrRestart) {
			t.Fatalf("Daemon = %v, want ErrRestart", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the daemon kept sleeping after the change")
	}
}

// An application made by hand (mark-applied) starts the company cooldown like
// one the engine sent.
func TestCooldownCountsApplicationsMadeByHand(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	eng, _ := config.LoadEngine(filepath.Join(t.TempDir(), "none.yaml"))
	now := time.Now()
	add := func(id string) *job.Job {
		j := &job.Job{Posting: job.Posting{Source: "himalayas", ExternalID: id, Company: "WEX Inc.", Title: "Senior Mobile Engineer",
			PublishedAt: now.Add(-time.Hour)}, Status: job.StatusQueued, ResumePath: "data/resumes/WEX.pdf"}
		if err := store.InsertJob(ctx, j); err != nil {
			t.Fatal(err)
		}
		return j
	}
	byHand, next := add("by-hand"), add("next")
	if c, err := PreBrowser(ctx, next, eng.Application, store, now); err != nil || !c.OK() {
		t.Fatalf("before the application by hand = %+v, %v", c, err)
	}
	if err := store.MarkApplied(ctx, byHand.ID, "applied by hand"); err != nil {
		t.Fatal(err)
	}
	if c, err := PreBrowser(ctx, next, eng.Application, store, now); err != nil || c.Status != job.StatusSkippedCooldown {
		t.Errorf("another job of a company applied to by hand = %+v, %v; want SKIPPED_COOLDOWN", c, err)
	}
}
