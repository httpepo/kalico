package matcher

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/job"
	"github.com/httpepo/kalico/internal/textutil"
)

// Audit categories (documentation §3, stage 4).
const (
	AltaAderencia    = "ALTA_ADERENCIA"
	RevisaoManualGeo = "REVISAO_MANUAL_GEO"
	GapParcial       = "GAP_PARCIAL"
	Rejeitada        = "REJEITADA"
)

// Verdict is the auditor's structured output.
type Verdict struct {
	Category       string   `json:"category"`
	Confidence     float64  `json:"confidence"`
	EvidenceSkills []string `json:"evidence_skills"`
	MissingSkills  []string `json:"missing_skills"`
	GeoConcern     bool     `json:"geo_concern"`
	Summary        string   `json:"summary"`
	// Filled by Go, not by the model:
	Analysis   string   `json:"analysis,omitempty"`
	Overridden string   `json:"overridden,omitempty"`
	Tversky    float64  `json:"tversky"`
	Coverage   float64  `json:"coverage"`
	Missing    []string `json:"missing_requirements,omitempty"`
	// ResumeNotes are the tailoring corrections of the resume built for the
	// job (resume.Builder), shown in the application report.
	ResumeNotes []string `json:"resume_notes,omitempty"`
	// ResumeCV is the master_cv.yaml version (MasterCV.Version) that resume
	// was compiled from.
	ResumeCV string `json:"resume_cv,omitempty"`
}

var verdictSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "category": {"type": "string", "enum": ["ALTA_ADERENCIA", "REVISAO_MANUAL_GEO", "GAP_PARCIAL", "REJEITADA"]},
    "confidence": {"type": "number", "minimum": 0, "maximum": 1},
    "evidence_skills": {"type": "array", "items": {"type": "string"}},
    "missing_skills": {"type": "array", "items": {"type": "string"}},
    "geo_concern": {"type": "boolean"},
    "summary": {"type": "string"}
  },
  "required": ["category", "confidence", "evidence_skills", "missing_skills", "geo_concern", "summary"]
}`)

const auditSystem = `You are a meticulous technical recruiter deciding whether a candidate should apply to a job.
Be strict: approve only strong matches. Use only facts from the candidate profile; never assume a skill,
title or experience that is not written there.`

// TwoStepLLM is the subset of llm.Client the auditor needs.
type TwoStepLLM interface {
	TwoStep(ctx context.Context, system, prompt string, schema json.RawMessage, out any) (string, error)
}

// Auditor classifies finalists with the two-step pattern and validates the
// answer deterministically against master_cv.yaml.
type Auditor struct {
	LLM           TwoStepLLM
	CV            *config.MasterCV
	QA            *config.QAMemory
	Ontology      *Ontology
	MinConfidence float64
	IgnoredGaps   []string // profile_rules.yaml ignored_gaps
}

// ProfileText renders the master CV for prompts.
func ProfileText(cv *config.MasterCV, qa *config.QAMemory) string {
	var b strings.Builder
	p := cv.Personal
	fmt.Fprintf(&b, "Name: %s\nHeadline: %s\nBased in: %s\n", p.Name, p.Headline, orEmpty(p.Location, p.City+", "+p.Country))
	if p.YearsOfExperience > 0 {
		fmt.Fprintf(&b, "Years of experience: %d\n", p.YearsOfExperience)
	}
	if qa != nil {
		for _, q := range []string{"authorized to work in the united states", "require visa sponsorship", "willing to relocate"} {
			if a, ok := qa.Lookup(q); ok {
				fmt.Fprintf(&b, "%s? %s\n", q, a)
			}
		}
	}
	fmt.Fprintf(&b, "Skills: %s\n", strings.Join(cv.SkillNames(), ", "))
	if cv.Summary != "" {
		fmt.Fprintf(&b, "Summary: %s\n", strings.TrimSpace(cv.Summary))
	}
	b.WriteString("Experience:\n")
	for _, e := range cv.Experience {
		fmt.Fprintf(&b, "- %s at %s (%s – %s)\n", e.Title, e.Company, e.Start, orEmpty(e.End, "present"))
		for _, bl := range e.Bullets {
			fmt.Fprintf(&b, "  * %s\n", bl.Text)
		}
	}
	if len(cv.Languages) > 0 {
		var langs []string
		for _, l := range cv.Languages {
			langs = append(langs, l.Name+" ("+l.Level+")")
		}
		fmt.Fprintf(&b, "Languages: %s\n", strings.Join(langs, ", "))
	}
	if len(cv.Education) > 0 {
		b.WriteString("Education:\n")
		for _, e := range cv.Education {
			fmt.Fprintf(&b, "- %s, %s\n", e.Degree, e.Institution)
		}
	}
	if len(cv.Certifications) > 0 {
		fmt.Fprintf(&b, "Certifications: %s\n", strings.Join(cv.Certifications, ", "))
	}
	return b.String()
}

func orEmpty(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}

func jobText(j *job.Job) string {
	locs := strings.Join(j.AllLocations(), " / ")
	return fmt.Sprintf("Title: %s\nCompany: %s\nLocation: %s\nWorkplace: %s\nAccepted by rule: %s\nDescription:\n%s",
		j.Title, j.Company, orEmpty(locs, "not stated"), orEmpty(string(j.Workplace), "not stated"), j.Region,
		textutil.Truncate(j.Description, 6000))
}

// Audit runs the auditor on one job.
func (a *Auditor) Audit(ctx context.Context, j *job.Job) (*Verdict, error) {
	prompt := "CANDIDATE PROFILE (the only source of truth):\n" + ProfileText(a.CV, a.QA) +
		"\nJOB POSTING:\n" + jobText(j) + `

Think step by step in plain text:
1. List the job's must-have requirements.
2. For each one, cite the evidence in the candidate profile using the exact skill names written there, or mark it as a gap.
3. Check location, time-zone, citizenship, clearance and work-authorization constraints for a candidate based where the profile says.
4. Conclude with exactly one category:
   ALTA_ADERENCIA — meets essentially all must-haves and nothing blocks the candidate's location.
   REVISAO_MANUAL_GEO — strong technical fit, but location or work-authorization eligibility is unclear.
   GAP_PARCIAL — relevant, but one or more must-haves are missing.
   REJEITADA — wrong stack or seniority, or clearly ineligible.
Also state your confidence between 0 and 1.`
	if len(a.IgnoredGaps) > 0 {
		prompt += "\nThe candidate does not care about these requirements: never count them as gaps or let them lower the category: " +
			strings.Join(a.IgnoredGaps, ", ") + "."
	}
	var v Verdict
	analysis, err := a.LLM.TwoStep(ctx, auditSystem, prompt, verdictSchema, &v)
	if err != nil {
		return nil, err
	}
	v.Analysis = textutil.Truncate(analysis, 4000)
	a.validate(&v)
	return &v, nil
}

// validate applies the deterministic checks: the category must be known,
// every cited technology must exist in master_cv.yaml, the confidence must
// reach the threshold and a geographic concern blocks automatic approval.
func (a *Auditor) validate(v *Verdict) {
	switch v.Category {
	case AltaAderencia, RevisaoManualGeo, GapParcial, Rejeitada:
	default:
		v.Overridden = fmt.Sprintf("unknown category %q", v.Category)
		v.Category = GapParcial
		return
	}
	if v.Category != AltaAderencia {
		return
	}
	candidate := map[string]bool{}
	for _, s := range a.CV.Skills {
		candidate[strings.ToLower(s.Name)] = true
		for _, al := range s.Aliases {
			candidate[strings.ToLower(al)] = true
		}
	}
	cvSkills := CandidateSkills(a.Ontology, a.CV)
	var invented []string
	for _, e := range v.EvidenceSkills {
		e = strings.TrimSpace(e)
		if e == "" || candidate[strings.ToLower(e)] {
			continue
		}
		skills := a.Ontology.Extract(e)
		if canon, ok := a.Ontology.Canonical(e); ok {
			skills[canon]++
		}
		// Only technologies are checked; "5 years of experience" is not one.
		for s := range skills {
			if !cvSkills[s] && !candidate[strings.ToLower(s)] {
				invented = append(invented, e)
				break
			}
		}
	}
	switch {
	case len(invented) > 0:
		v.Overridden = "cited skills absent from master_cv.yaml: " + strings.Join(invented, ", ")
		v.Category = GapParcial
	case v.Confidence < a.MinConfidence:
		v.Overridden = fmt.Sprintf("confidence %.2f below %.2f", v.Confidence, a.MinConfidence)
		v.Category = GapParcial
	case v.GeoConcern:
		v.Overridden = "geographic concern"
		v.Category = RevisaoManualGeo
	}
}

// StatusFor maps an audit category to a job status.
func StatusFor(category string) job.Status {
	switch category {
	case AltaAderencia:
		return job.StatusQueued
	case RevisaoManualGeo:
		return job.StatusReviewGeo
	case GapParcial:
		return job.StatusGapPartial
	default:
		return job.StatusRejected
	}
}
