package matcher

import (
	"strings"
	"testing"

	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/job"
)

func bachelorCV() *config.MasterCV {
	cv := testCV()
	cv.Education = []config.Education{{Institution: "UFPR", Degree: "B.Sc. in Computer Science"}}
	return cv
}

func TestUnmetRequirementDegree(t *testing.T) {
	cases := []struct {
		name   string
		req    string
		unmet  bool
		reason string
	}{
		{"master required", "- 5+ years of Swift\n- Master's degree in Computer Science", true, "master"},
		{"phd required", "- PhD in Machine Learning or a related field", true, "doctorate"},
		{"or equivalent", "- Master's degree or equivalent experience", false, ""},
		{"equivalent practical experience", "- MS in Computer Science, or equivalent practical experience", false, ""},
		{"bachelor or master", "- Bachelor's or Master's degree in Computer Science", false, ""},
		{"master preferred", "- Master's degree preferred", false, ""},
		{"master is a plus", "- A master's degree is a plus", false, ""},
		{"bachelor only", "- Bachelor's degree in Computer Science", false, ""},
		{"scrum master", "- Experience working with a Scrum Master and product owners", false, ""},
		{"ms without degree word", "- Latency under 100 ms on older devices", false, ""},
	}
	for _, c := range cases {
		j := &job.Job{Posting: job.Posting{Title: "iOS Engineer", Requirements: c.req}}
		why, unmet := UnmetRequirement(j, bachelorCV())
		if unmet != c.unmet || (c.reason != "" && !strings.Contains(why, c.reason)) {
			t.Errorf("%s: got unmet=%v why=%q", c.name, unmet, why)
		}
	}
}

func TestUnmetRequirementDegreeNeedsCVEvidence(t *testing.T) {
	j := &job.Job{Posting: job.Posting{Title: "iOS Engineer", Requirements: "- Master's degree in Computer Science"}}
	if why, unmet := UnmetRequirement(j, testCV()); unmet {
		t.Errorf("a CV without a parseable degree must not be blocked: %q", why)
	}
	cv := testCV()
	cv.Education = []config.Education{{Degree: "M.Sc. in Software Engineering"}}
	if why, unmet := UnmetRequirement(j, cv); unmet {
		t.Errorf("a master's CV meets a master's requirement: %q", why)
	}
}

func TestUnmetRequirementCertification(t *testing.T) {
	required := &job.Job{Posting: job.Posting{Title: "iOS Engineer",
		Requirements: "- Swift and SwiftUI\n- AWS Certified Solutions Architect"}}
	if why, unmet := UnmetRequirement(required, bachelorCV()); !unmet || !strings.Contains(why, "AWS Certified Solutions Architect") {
		t.Errorf("required certification missing from the CV: unmet=%v why=%q", unmet, why)
	}
	held := bachelorCV()
	held.Certifications = []string{"AWS Certified Solutions Architect – Associate (2023)"}
	if why, unmet := UnmetRequirement(required, held); unmet {
		t.Errorf("certification held: %q", why)
	}
	for name, j := range map[string]*job.Job{
		"plus": {Posting: job.Posting{Title: "iOS Engineer", Requirements: "- An AWS Certified Solutions Architect certification is a plus"}},
		"prose outside requirements": {Posting: job.Posting{Title: "iOS Engineer",
			Description: "About us\nWe partner with AWS solutions architects every day.\nRequirements\n- Swift"}},
		"ambiguous acronym": {Posting: job.Posting{Title: "iOS Engineer", Requirements: "- You are one of the A+ players"}},
	} {
		if why, unmet := UnmetRequirement(j, bachelorCV()); unmet {
			t.Errorf("%s: must not block: %q", name, why)
		}
	}
}

func TestRejectedByUnmetRequirementIsDecidedByTheCV(t *testing.T) {
	j := &job.Job{Posting: job.Posting{Title: "iOS Engineer", Requirements: "- PhD in Computer Science"}}
	why, unmet := UnmetRequirement(j, bachelorCV())
	if !unmet {
		t.Fatal("the PhD requirement passed")
	}
	if !RejectedBySkills(&job.Job{Status: job.StatusRejected, Reason: why}) {
		t.Errorf("a job rejected by an unmet requirement must be re-evaluated when master_cv.yaml changes: %q", why)
	}
}

func TestProfileTextStatesEducationAndCertifications(t *testing.T) {
	cv := bachelorCV()
	cv.Certifications = []string{"AWS Certified Developer – Associate"}
	text := ProfileText(cv, nil)
	for _, want := range []string{"B.Sc. in Computer Science", "UFPR", "AWS Certified Developer"} {
		if !strings.Contains(text, want) {
			t.Errorf("the auditor's profile omits %q:\n%s", want, text)
		}
	}
}
