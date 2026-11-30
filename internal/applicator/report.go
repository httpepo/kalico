package applicator

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/httpepo/kalico/internal/job"
	"github.com/httpepo/kalico/internal/mail"
	"github.com/httpepo/kalico/internal/matcher"
	"github.com/httpepo/kalico/internal/textutil"
)

// Notes collects the warnings one application raised: hints to improve the
// resume, qa_memory.yaml or Kalico itself. A nil *Notes drops them.
type Notes struct {
	warnings []string
	salary   string // the salary expectation sent, if the form asked for one
}

// SalarySent records the salary expectation answered from salary_floor with
// the floor (remote or onsite) it came from.
func (n *Notes) SalarySent(answer, workplace string) {
	if n == nil {
		return
	}
	n.salary = fmt.Sprintf("%s (salary_floor, %s)", answer, workplace)
}

// Warn records one warning.
func (n *Notes) Warn(format string, args ...any) {
	if n == nil {
		return
	}
	n.warnings = append(n.warnings, fmt.Sprintf(format, args...))
}

// Summary describes the job and the company in a few sentences.
type Summary struct {
	Job     string `json:"job_summary"`
	Company string `json:"company_summary"`
}

var summarySchema = json.RawMessage(`{"type":"object","properties":{"job_summary":{"type":"string"},` +
	`"company_summary":{"type":"string"}},"required":["job_summary","company_summary"]}`)

// Limits of the summaries in the report.
const (
	maxSummaryRunes   = 700
	postingExcerpt    = 4 // requirement lines quoted when the model is unavailable
	summaryPromptText = 6000
)

// Summarizer writes the job and company summaries of the report with the
// local model; a nil Summarizer, or a model that fails, quotes the posting.
type Summarizer struct {
	LLM matcher.TwoStepLLM
}

// Summarize describes j for the report.
func (s *Summarizer) Summarize(ctx context.Context, j *job.Job) Summary {
	quoted := postingSummary(j)
	if s == nil || s.LLM == nil {
		return quoted
	}
	prompt := "JOB POSTING:\nTitle: " + j.Title + "\nCompany: " + j.Company + "\nLocation: " + orDefault(j.Location, "not stated") +
		"\nSalary: " + orDefault(j.Salary, "not stated") + "\nCompany information: " + orDefault(j.CompanyInfo, "not stated") +
		"\nDescription:\n" + textutil.Truncate(j.Description, summaryPromptText) + `

Write two short plain-text summaries in English, at most 60 words each, using only facts from the posting
(it may be in another language):
1. job_summary: what the role does, the five most important requirements, workplace and salary when stated.
2. company_summary: what the company does, its product, customers, size or stage, from any part of the posting
   (introductions and "about us" paragraphs included). Write "Not described in the posting." only when no
   sentence of the posting describes the company.`
	var out Summary
	system := "You summarize job postings faithfully. Never invent facts."
	if _, err := s.LLM.TwoStep(ctx, system, prompt, summarySchema, &out); err != nil {
		return quoted
	}
	return Summary{Job: textutil.Truncate(orDefault(out.Job, quoted.Job), maxSummaryRunes),
		Company: textutil.Truncate(orDefault(out.Company, quoted.Company), maxSummaryRunes)}
}

// postingSummary quotes the posting: its first requirements, workplace and
// salary, and its company section.
func postingSummary(j *job.Job) Summary {
	sections := textutil.SplitSections(j.Description)
	requirements := orDefault(j.Requirements, textutil.Collect(sections, textutil.SectionRequirements))
	var parts []string
	if lines := firstLines(requirements, postingExcerpt); lines != "" {
		parts = append(parts, "Requirements: "+lines)
	}
	if j.Workplace != job.WorkplaceUnknown {
		parts = append(parts, "Workplace: "+string(j.Workplace))
	}
	if j.Salary != "" {
		parts = append(parts, "Salary: "+j.Salary)
	}
	company := orDefault(j.CompanyInfo, textutil.Collect(sections, textutil.SectionCompany))
	return Summary{
		Job:     textutil.Truncate(orDefault(strings.Join(parts, "\n"), "Not described in the posting."), maxSummaryRunes),
		Company: textutil.Truncate(orDefault(strings.TrimSpace(company), "Not described in the posting."), maxSummaryRunes),
	}
}

func firstLines(text string, n int) string {
	var out []string
	for _, l := range strings.Split(text, "\n") {
		if l = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(l), "-•*")); l != "" {
			out = append(out, l)
		}
		if len(out) == n {
			break
		}
	}
	return strings.Join(out, "; ")
}

// Report is the e-mail sent after each application.
type Report struct {
	Subject     string
	Body        string
	Attachments []mail.Attachment
}

// applicationReport builds the report of a submitted application: what was
// sent where, the summaries, Kalico's scores and the warnings, with the
// resume attached.
func applicationReport(j *job.Job, channel, detail string, sum Summary, notes *Notes) Report {
	if notes == nil {
		notes = &Notes{}
	}
	link := orDefault(j.URL, j.ApplyURL)
	if channel == job.ChannelEmail {
		channel = "e-mail to " + j.ApplyEmail
	}
	var attachments []mail.Attachment
	resume := filepath.Base(j.ResumePath)
	if data, err := os.ReadFile(j.ResumePath); err != nil {
		notes.Warn("resume not attached: %v", err)
	} else {
		attachments = append(attachments, mail.Attachment{Filename: resume, ContentType: "application/pdf", Data: data})
		resume += " (attached)"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Company: %s\nJob: %s\nLocation: %s\nChannel: %s\nPosting: %s\nResume: %s\nResult: %s\n",
		j.Company, j.Title, orDefault(j.Location, "-"), channel, link, resume, detail)
	if notes.salary != "" {
		fmt.Fprintf(&b, "Salary expectation sent: %s\n", notes.salary)
	}
	fmt.Fprintf(&b, "\nJOB SUMMARY\n%s\n\nCOMPANY SUMMARY\n%s\n\nKALICO SCORE\n", orDefault(sum.Job, "-"), orDefault(sum.Company, "-"))
	writeScores(&b, j, notes)
	b.WriteString("\nWARNINGS (possible improvements to the resume, qa_memory.yaml or Kalico)\n")
	if len(notes.warnings) == 0 {
		b.WriteString("None.\n")
	}
	for _, w := range notes.warnings {
		fmt.Fprintf(&b, "- %s\n", w)
	}
	b.WriteString("\nEvery application: ./bin/job-engine status\n")
	return Report{Subject: "Applied to " + j.Company + " — " + j.Title, Body: b.String(), Attachments: attachments}
}

// writeScores prints the scores of the match and adds the auditor's doubts
// to the warnings.
func writeScores(b *strings.Builder, j *job.Job, notes *Notes) {
	var v matcher.Verdict
	if j.AuditJSON == "" || json.Unmarshal([]byte(j.AuditJSON), &v) != nil {
		b.WriteString("Not available: no audit stored for this job.\n")
		return
	}
	missing := ""
	if len(v.Missing) > 0 {
		missing = " (missing: " + strings.Join(v.Missing, ", ") + ")"
	}
	fmt.Fprintf(b, "Must-have coverage: %.0f%%%s\nTversky similarity: %.2f\nAuditor: %s, confidence %.2f\n",
		v.Coverage*100, missing, v.Tversky, v.Category, v.Confidence)
	if v.Summary != "" {
		fmt.Fprintf(b, "Auditor summary: %s\n", v.Summary)
	}
	if len(v.MissingSkills) > 0 {
		notes.Warn("skills the auditor found missing: %s", strings.Join(v.MissingSkills, ", "))
	}
	if v.Overridden != "" {
		notes.Warn("the auditor's verdict was overridden: %s", v.Overridden)
	}
	if j.AuditCategory == matcher.RevisaoManualGeo {
		notes.Warn("applied despite a location or work-authorization doubt (geo_review.apply_languages)")
	}
	for _, n := range v.ResumeNotes {
		notes.Warn("resume: %s", n)
	}
}
