package applicator

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/httpepo/kalico/internal/job"
	"github.com/httpepo/kalico/internal/matcher"
)

func reportJob(t *testing.T) *job.Job {
	t.Helper()
	resume := filepath.Join(t.TempDir(), "Acme_iOS.pdf")
	if err := os.WriteFile(resume, []byte("%PDF-1.7 resume"), 0o644); err != nil {
		t.Fatal(err)
	}
	audit, _ := json.Marshal(matcher.Verdict{Category: matcher.RevisaoManualGeo, Confidence: 0.9, Summary: "Strong Swift match.",
		MissingSkills: []string{"GraphQL"}, Coverage: 0.875, Tversky: 0.61, Missing: []string{"Bazel"}})
	return &job.Job{Posting: job.Posting{Company: "Acme", Title: "Senior iOS Engineer", Location: "Remote - Europe",
		URL: "https://boards.greenhouse.io/acme/jobs/1", Salary: "€80K - €95K",
		Description: "About Acme\nAcme builds banking apps for 2 million people.\nRequirements\n- 5+ years of Swift\n- SwiftUI"},
		ResumePath: resume, AuditCategory: matcher.RevisaoManualGeo, AuditJSON: string(audit)}
}

// Pedro, 29/11/2026: the e-mail sent after each application attaches the
// resume and adds a job summary, a company summary, Kalico's scores and the
// warnings the application raised.
func TestApplicationReport(t *testing.T) {
	j := reportJob(t)
	notes := &Notes{}
	notes.Warn("model answered %q", "Why Acme?")
	rep := applicationReport(j, "greenhouse", "confirmed on page", Summary{Job: "Senior iOS role on the banking app.",
		Company: "Acme builds banking apps."}, notes)
	if !strings.Contains(rep.Subject, "Applied to Acme — Senior iOS Engineer") {
		t.Errorf("subject = %q", rep.Subject)
	}
	for _, want := range []string{
		"Company: Acme", "Channel: greenhouse", "Result: confirmed on page", "Resume: Acme_iOS.pdf (attached)",
		"JOB SUMMARY\nSenior iOS role on the banking app.", "COMPANY SUMMARY\nAcme builds banking apps.",
		"Must-have coverage: 88% (missing: Bazel)", "Tversky similarity: 0.61", "Auditor: REVISAO_MANUAL_GEO, confidence 0.90",
		"Strong Swift match.", `model answered "Why Acme?"`, "skills the auditor found missing: GraphQL",
		"applied despite a location or work-authorization doubt",
	} {
		if !strings.Contains(rep.Body, want) {
			t.Errorf("report lacks %q:\n%s", want, rep.Body)
		}
	}
	if len(rep.Attachments) != 1 || rep.Attachments[0].Filename != "Acme_iOS.pdf" ||
		rep.Attachments[0].ContentType != "application/pdf" || string(rep.Attachments[0].Data) != "%PDF-1.7 resume" {
		t.Errorf("attachments = %+v", rep.Attachments)
	}
}

func TestApplicationReportWithoutResumeWarns(t *testing.T) {
	j := reportJob(t)
	j.ResumePath = filepath.Join(t.TempDir(), "missing.pdf")
	rep := applicationReport(j, "greenhouse", "ok", Summary{}, &Notes{})
	if len(rep.Attachments) != 0 || !strings.Contains(rep.Body, "resume not attached") {
		t.Errorf("a missing resume must be reported: %+v\n%s", rep.Attachments, rep.Body)
	}
}

func TestSummaryFallsBackToThePosting(t *testing.T) {
	var s *Summarizer
	got := s.Summarize(context.Background(), reportJob(t))
	if !strings.Contains(got.Job, "5+ years of Swift") || !strings.Contains(got.Job, "€80K - €95K") {
		t.Errorf("job summary = %q", got.Job)
	}
	if !strings.Contains(got.Company, "banking apps for 2 million people") {
		t.Errorf("company summary = %q", got.Company)
	}
}

// Pedro, 29/11/2026: the skills a job asks for and the CV lacks, and the
// other tailoring corrections, come back in the report.
func TestReportListsTheTailoringNotes(t *testing.T) {
	j := reportJob(t)
	audit, _ := json.Marshal(matcher.Verdict{Category: matcher.AltaAderencia, Confidence: 0.9,
		ResumeNotes: []string{"the job asks for Rust, which master_cv.yaml does not list", "summary rejected: claims privacy, which is not in master_cv.yaml"}})
	j.AuditJSON = string(audit)
	rep := applicationReport(j, "greenhouse", "ok", Summary{}, &Notes{})
	for _, want := range []string{"- resume: the job asks for Rust, which master_cv.yaml does not list",
		"- resume: summary rejected: claims privacy, which is not in master_cv.yaml"} {
		if !strings.Contains(rep.Body, want) {
			t.Errorf("report lacks %q:\n%s", want, rep.Body)
		}
	}
}
