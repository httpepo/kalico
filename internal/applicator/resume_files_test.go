package applicator

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/db"
	"github.com/httpepo/kalico/internal/job"
	"github.com/httpepo/kalico/internal/matcher"
)

type hostileLLM struct {
	path  string
	asked []string
}

func (h *hostileLLM) TwoStep(_ context.Context, _, prompt string, _ json.RawMessage, out any) (string, error) {
	start := strings.Index(prompt, "FORM FIELDS (JSON):\n")
	end := strings.Index(prompt, "\n\nFor each field")
	var fields []AXField
	if start >= 0 && end > start {
		json.Unmarshal([]byte(prompt[start+len("FORM FIELDS (JSON):\n"):end]), &fields)
	}
	var answers []AXAnswer
	for _, f := range fields {
		h.asked = append(h.asked, f.Name)
		answers = append(answers, AXAnswer{ID: f.ID, Value: h.path, Confidence: 0.99})
	}
	b, _ := json.Marshal(map[string]any{"answers": answers})
	return "analysis", json.Unmarshal(b, out)
}

func writeFile(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("%PDF-1.7 test"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func fillWithoutPage(a Answer, uploadDir string) (err error) {
	defer func() {
		if recover() != nil {
			err = errors.New("Fill touched the page: SetFiles would have run")
		}
	}()
	return Fill(context.Background(), nil, Human{Fast: true}, a, uploadDir)
}

func resolveWithoutPage(r *Runner, f Field) (answers []Answer, status job.Status, why string) {
	defer func() {
		if recover() != nil {
			why = "resolveUnknown touched the page"
		}
	}()
	j := &job.Job{Posting: job.Posting{Title: "Senior iOS Engineer", Company: "Acme"}}
	return r.resolveUnknown(context.Background(), nil, j, []Field{f})
}

func TestPlanSkipsRequiredUploadsOtherThanTheResume(t *testing.T) {
	resume := Field{ID: "1", Type: "file", Label: "Resume/CV", Required: true, Visible: true}
	cover := Field{ID: "2", Type: "file", Label: "Cover Letter", Required: true, Visible: true}
	cases := map[string]struct {
		resumePath string
		fields     []Field
		label      string
	}{
		"required cover letter":   {"/uploads/1/Ana_Souza_Resume.pdf", []Field{resume, cover}, "Cover Letter"},
		"resume input, no resume": {"", []Field{resume}, "Resume/CV"},
	}
	for name, c := range cases {
		p := &Profile{CV: testCV(), QA: testQA(), ResumePath: c.resumePath}
		_, unknown, err := p.Plan(context.Background(), c.fields)
		skip, ok := asSkip(err)
		if !ok || skip.Status != job.StatusSkippedFormat || !strings.Contains(skip.Reason, c.label) {
			t.Errorf("%s: Plan error = %v, want SKIPPED_FORMAT naming %q", name, err, c.label)
		}
		if len(unknown) != 0 {
			t.Errorf("%s: the upload went to the model: %+v", name, unknown)
		}
	}
}

func TestPlanLeavesOptionalUploadsEmpty(t *testing.T) {
	p := &Profile{CV: testCV(), QA: testQA(), ResumePath: "/uploads/1/Ana_Souza_Resume.pdf"}
	fields := []Field{
		{ID: "1", Type: "file", Label: "Resume/CV", Required: true, Visible: true},
		{ID: "2", Type: "file", Label: "Cover Letter", Visible: true},
		{ID: "3", Type: "file", Label: "Portfolio", Visible: true},
	}
	answers, unknown, err := p.Plan(context.Background(), fields)
	if err != nil || len(unknown) != 0 {
		t.Fatalf("Plan = %v, unknown = %+v", err, unknown)
	}
	if len(answers) != 1 || answers[0].Field.ID != "1" || answers[0].Source != sourceResume {
		t.Errorf("only the resume input gets a file: %+v", answers)
	}
}

func TestFillRefusesFilesOutsideTheUploadDir(t *testing.T) {
	uploads := t.TempDir()
	resumeCopy := filepath.Join(uploads, "7", "Ana_Souza_Resume.pdf")
	writeFile(t, resumeCopy)
	secret := filepath.Join(t.TempDir(), "id_rsa")
	writeFile(t, secret)
	lookalike := filepath.Join(uploads+"-evil", "Ana_Souza_Resume.pdf")
	writeFile(t, lookalike)
	link := filepath.Join(uploads, "7", "link.pdf")
	if err := os.Symlink(secret, link); err != nil {
		t.Fatal(err)
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	climbing, err := filepath.Rel(wd, secret)
	if err != nil {
		t.Fatal(err)
	}
	escaping := uploads + "/7/../../" + filepath.Base(filepath.Dir(secret)) + "/id_rsa"
	upload := Field{ID: "1", Type: "file", Label: "Cover Letter", Required: true, Visible: true}
	for name, a := range map[string]Answer{
		"model answer, even inside":      {Field: upload, Source: "llm", Value: resumeCopy},
		"absolute path outside":          {Field: upload, Source: sourceResume, Value: secret},
		"relative path climbing out":     {Field: upload, Source: sourceResume, Value: climbing},
		"dot-dot escaping the dir":       {Field: upload, Source: sourceResume, Value: escaping},
		"symlink pointing outside":       {Field: upload, Source: sourceResume, Value: link},
		"sibling dir sharing the prefix": {Field: upload, Source: sourceResume, Value: lookalike},
	} {
		if err := fillWithoutPage(a, uploads); !errors.Is(err, errUploadRefused) {
			t.Errorf("%s: Fill = %v, want errUploadRefused", name, err)
		}
	}
}

func TestUploadablePathAcceptsTheResumeCopy(t *testing.T) {
	uploads := t.TempDir()
	resumeCopy := filepath.Join(uploads, "7", "Ana_Souza_Resume.pdf")
	writeFile(t, resumeCopy)
	want, err := filepath.EvalSymlinks(resumeCopy)
	if err != nil {
		t.Fatal(err)
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	relativeUploads, err := filepath.Rel(wd, uploads)
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{uploads, relativeUploads} {
		got, err := uploadablePath(Answer{Source: sourceResume, Value: resumeCopy}, dir)
		if err != nil || got != want {
			t.Errorf("uploadablePath(%q) = %q, %v; want %q", dir, got, err, want)
		}
	}
}

func TestResolveUnknownNeverAnswersFileFields(t *testing.T) {
	hostile := &hostileLLM{path: "/etc/passwd"}
	r := &Runner{App: config.Application{MinAnswerConfidence: 0.8},
		Fallback: &FallbackAnswerer{LLM: hostile, CV: testCV(), QA: testQA(), Ontology: matcher.NewOntology(testCV())}}
	upload := Field{ID: "1", Type: "file", Label: "Cover Letter", Required: true, Visible: true}
	answers, status, why := resolveWithoutPage(r, upload)
	if len(answers) != 0 || status != job.StatusSkippedFormat || !strings.Contains(why, "Cover Letter") {
		t.Errorf("resolveUnknown = %+v, %s, %q; want no answer and SKIPPED_FORMAT", answers, status, why)
	}
	if len(hostile.asked) != 0 {
		t.Errorf("the model was asked about %q", hostile.asked)
	}
}

func TestRequiredCoverLetterIsSkippedAndTheModelNeverPicksAFile(t *testing.T) {
	fx := &fixture{}
	srv := fx.server(t)
	r, store, j, _ := newRunner(t, srv, "/gh-cover-letter")
	secret := filepath.Join(t.TempDir(), "secret.txt")
	writeFile(t, secret)
	hostile := &hostileLLM{path: secret}
	r.Fallback.LLM = hostile
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	out := r.Apply(ctx, j)
	if out.Status != job.StatusSkippedFormat || !strings.Contains(out.Detail, "Cover Letter") {
		t.Fatalf("outcome = %+v", out)
	}
	if len(hostile.asked) != 0 {
		t.Errorf("the model was asked about %q", hostile.asked)
	}
	fx.mu.Lock()
	defer fx.mu.Unlock()
	if fx.form != nil || fx.files != nil {
		t.Errorf("the form was submitted: %v %v", fx.form, fx.files)
	}
	if st, _ := store.GetAdapterState(ctx, job.ATSGreenhouse); st.ConsecutiveFailures != 0 {
		t.Error("a skip must not count as an adapter failure")
	}
}

func TestCheckResumeFileAcceptsAReadableResumeInsideTheDir(t *testing.T) {
	resumes := t.TempDir()
	resume := filepath.Join(resumes, "Qonto_Senior_Android_Engineer.pdf")
	writeFile(t, resume)
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	relativeResume, err := filepath.Rel(wd, resume)
	if err != nil {
		t.Fatal(err)
	}
	relativeResumes, err := filepath.Rel(wd, resumes)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range [][2]string{{resume, resumes}, {relativeResume, relativeResumes}} {
		if got := checkResumeFile(c[0], c[1]); !got.OK() {
			t.Errorf("checkResumeFile(%q, %q) = %+v, want OK", c[0], c[1], got)
		}
	}
}

func TestPreflightFailsUnusableResumeWithoutOpeningTheBrowser(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	eng, _ := config.LoadEngine(filepath.Join(t.TempDir(), "none.yaml"))
	resumes := t.TempDir()
	writeFile(t, filepath.Join(resumes, "held", "Qonto_Senior_Android_Engineer.pdf"))
	outside := filepath.Join(t.TempDir(), "Other_Company.pdf")
	writeFile(t, outside)
	link := filepath.Join(resumes, "Linked.pdf")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	cases := map[string]struct{ path, reason string }{
		"moved to held/":          {filepath.Join(resumes, "Qonto_Senior_Android_Engineer.pdf"), "missing"},
		"outside the resumes dir": {outside, "not inside"},
		"symlink leaving the dir": {link, "not inside"},
		"a directory, not a file": {filepath.Join(resumes, "held"), "not a regular file"},
	}
	if os.Geteuid() != 0 {
		locked := filepath.Join(resumes, "Locked.pdf")
		writeFile(t, locked)
		if err := os.Chmod(locked, 0); err != nil {
			t.Fatal(err)
		}
		cases["unreadable"] = struct{ path, reason string }{locked, "permission denied"}
	}
	r := &Runner{Store: store, App: eng.Application, ResumesDir: resumes, Launch: func() (*Browser, error) {
		t.Error("the browser was opened")
		return nil, errors.New("no browser in this test")
	}}
	for name, c := range cases {
		j := &job.Job{Posting: job.Posting{Source: "ashby", ExternalID: name, Company: "Company " + name,
			Title: "Senior Android Engineer", ApplyURL: "https://jobs.ashbyhq.com/qonto/0b1c-uuid/application",
			PublishedAt: time.Now().Add(-time.Hour)}, Status: job.StatusQueued, ResumePath: c.path}
		if err := store.InsertJob(ctx, j); err != nil {
			t.Fatal(err)
		}
		out := r.Apply(ctx, j)
		got, _ := store.GetJob(ctx, j.ID)
		if out.Status != job.StatusFailed || got.Status != job.StatusFailed || !strings.Contains(got.Reason, c.reason) {
			t.Errorf("%s: outcome = %+v, stored %s %q; want FAILED with %q", name, out, got.Status, got.Reason, c.reason)
		}
	}
	var started int
	if err := store.SQL().QueryRow(`SELECT COUNT(*) FROM applications`).Scan(&started); err != nil || started != 0 {
		t.Errorf("applications started: %d (%v)", started, err)
	}
	if st, _ := store.GetAdapterState(ctx, job.ATSAshby); st.ConsecutiveFailures != 0 {
		t.Error("a resume caught by the pre-flight must not count as an adapter failure")
	}
	if _, err := os.Stat(filepath.Join(resumes, failedResumesDir)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("no attempt, so no copy in %s/: %v", failedResumesDir, err)
	}
}
