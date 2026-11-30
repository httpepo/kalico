package applicator

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/job"
	"github.com/httpepo/kalico/internal/textutil"
)

// Kind is the semantic type of a form field.
type Kind string

const (
	KindUnknown       Kind = "unknown"
	KindFirstName     Kind = "first_name"
	KindLastName      Kind = "last_name"
	KindFullName      Kind = "full_name"
	KindPreferredName Kind = "preferred_name"
	KindEmail         Kind = "email"
	KindPhone         Kind = "phone"
	KindLocation      Kind = "location"
	KindCountry       Kind = "country"
	KindLinkedIn      Kind = "linkedin"
	KindGitHub        Kind = "github"
	KindWebsite       Kind = "website"
	KindCompany       Kind = "current_company"
	KindTitle         Kind = "current_title"
	KindYears         Kind = "years_experience"
	KindResume        Kind = "resume"
	KindCoverFile     Kind = "cover_letter_file"
	KindCoverText     Kind = "cover_letter_text"
	KindEEO           Kind = "eeo"
	KindConsent       Kind = "consent"
	KindSchool        Kind = "school"
	KindHeardAbout    Kind = "heard_about"
	KindSalary        Kind = "salary_expectation"
)

const greenhouseSchoolIDPrefix = "school--"

// Classify maps a field to a Kind from its label, name, id and autocomplete.
func Classify(f Field) Kind {
	t := textutil.Padded(f.Text() + " " + strings.ReplaceAll(f.Name, "_", " ") + " " + strings.ReplaceAll(f.ElemID, "_", " "))
	has := func(ps ...string) bool { _, ok := textutil.ContainsAnyPhrase(t, ps); return ok }
	ac := strings.ToLower(f.Autocomplete)
	switch {
	case f.Type == "file" && has("cover letter", "cover", "motivation letter"):
		return KindCoverFile
	case f.Type == "file":
		return KindResume
	case has("gender", "race", "ethnicity", "hispanic", "latino", "latinx", "veteran", "disability", "disabled",
		"sexual orientation", "transgender", "lgbtq", "eeo", "demographic",
		"raca", "etnia", "genero", "orientacao sexual", "deficiencia", "pcd", "diversidade"):
		return KindEEO
	case f.Type == "checkbox" && has("privacy", "consent", "agree", "terms", "gdpr", "data processing", "acknowledge",
		"accept", "certify", "confirm that"):
		return KindConsent
	case f.Tag == "textarea" && has("cover letter", "motivation letter"):
		return KindCoverText
	case isSalaryExpectation(f, t):
		return KindSalary
	case strings.HasPrefix(f.ElemID, greenhouseSchoolIDPrefix):
		return KindSchool
	case has("hear about", "heard about", "how did you find", "where did you find", "find out about", "learn about this",
		"learn about us", "descobriu", "como soube", "como voce soube", "onde soube", "como conheceu", "onde conheceu"):
		return KindHeardAbout
	case has("school", "university", "college", "institution", "degree", "reference", "referral", "referrer",
		"recruiter", "manager", "emergency", "spouse"):
		return KindUnknown // someone else's name/contact: never the candidate's
	case isQuestion(f.Label):
		return KindUnknown // "Are you willing to work from the office location?" is not a location field
	case ac == "given-name" || has("first name", "given name", "firstname", "fname"):
		return KindFirstName
	case ac == "family-name" || has("last name", "family name", "surname", "lastname", "lname"):
		return KindLastName
	case has("preferred name", "preferred first name", "nickname"):
		return KindPreferredName
	case f.Type == "email" || ac == "email" || has("email", "e mail"):
		return KindEmail
	case f.Type == "tel" || ac == "tel" || has("phone", "mobile", "telephone", "whatsapp", "cell"):
		return KindPhone
	case has("linkedin"):
		return KindLinkedIn
	case has("github"):
		return KindGitHub
	case has("portfolio", "website", "personal site", "blog", "other url", "urls other"):
		return KindWebsite
	case has("current company", "current employer", "company name", "employer", "org"):
		return KindCompany
	case has("current title", "job title", "current role", "current position"):
		return KindTitle
	case has("years of experience", "years experience", "how many years"):
		return KindYears
	case ac == "name" || has("full name", "your name", "legal name", "name"):
		return KindFullName
	case has("location", "city", "where are you based", "current location", "address"):
		return KindLocation
	case has("country"):
		return KindCountry
	}
	return KindUnknown
}

// Answer is a planned value for a field.
type Answer struct {
	Field      Field
	Kind       Kind
	Value      string
	Source     string // cv, qa, eeo, consent, resume, generated, llm
	Confidence float64
}

const (
	sourceResume      = "resume"
	sourceCoverLetter = "cover_letter" // the PDF of the letter Kalico wrote
)

// errWordOnly: the resume input refuses PDF and no Word copy can be made.
var errWordOnly = errors.New("the form only accepts Word resumes")

// wordOnly reports a file input that accepts Word documents but not PDF.
func wordOnly(accept string) bool {
	a := strings.ToLower(accept)
	if a == "" || strings.Contains(a, "pdf") || strings.Contains(a, "*/*") || strings.Contains(a, "application/*") {
		return false
	}
	return strings.Contains(a, ".doc") || strings.Contains(a, "msword") || strings.Contains(a, "wordprocessingml")
}

// Profile holds everything the engine may type into a form.
type Profile struct {
	CV         *config.MasterCV
	QA         *config.QAMemory
	ResumePath string
	// ResumeDOCX makes a Word copy of the resume for forms that refuse PDF
	// (documentation §5.5, optional .docx support through pandoc).
	ResumeDOCX func(ctx context.Context) (string, error)
	// CoverLetter writes a short, validated cover letter (LLM or template).
	CoverLetter func(ctx context.Context) (string, error)
	// CoverLetterFile lays the same letter out as a PDF in the upload
	// directory, for cover letter file inputs.
	CoverLetterFile func(ctx context.Context) (string, error)
	// Salary answers salary expectation fields from salary_floor; an error
	// (errSkip) ends the application.
	Salary func(f Field) (string, error)
}

func (p *Profile) fromCV(k Kind) string {
	pe := p.CV.Personal
	switch k {
	case KindFirstName, KindPreferredName:
		return pe.FirstName
	case KindLastName:
		return pe.LastName
	case KindFullName:
		return pe.Name
	case KindEmail:
		return pe.Email
	case KindPhone:
		return pe.Phone
	case KindLocation:
		if pe.Location != "" {
			return pe.Location
		}
		return strings.Trim(pe.City+", "+pe.Country, ", ")
	case KindCountry:
		return pe.Country
	case KindLinkedIn:
		return pe.Links.LinkedIn
	case KindGitHub:
		return pe.Links.GitHub
	case KindWebsite:
		if pe.Links.Portfolio != "" {
			return pe.Links.Portfolio
		}
		return pe.Links.Website
	case KindCompany:
		return pe.CurrentCompany
	case KindTitle:
		return pe.CurrentTitle
	case KindYears:
		if pe.YearsOfExperience > 0 {
			return fmt.Sprint(pe.YearsOfExperience)
		}
	case KindSchool:
		if len(p.CV.Education) > 0 {
			return p.CV.Education[0].Institution
		}
	}
	return ""
}

// Plan decides the deterministic answer of every visible field. Fields it
// cannot answer and that are required are returned as unknown (for the
// Accessibility Tree + LLM fallback), except file inputs: only the resume is
// uploaded, so a required upload of anything else ends the attempt
// (SKIPPED_FORMAT) and an optional one stays empty. Hidden fields are never
// touched: they are honeypots for bots.
func (p *Profile) Plan(ctx context.Context, fields []Field) (answers []Answer, unknown []Field, err error) {
	resumeTargets := resumeInputs(fields)
	for _, f := range fields {
		if !f.Visible {
			continue
		}
		k := Classify(f)
		question := strings.TrimSpace(f.Label + " " + f.Group)
		add := func(v, src string) bool {
			if strings.TrimSpace(v) == "" {
				return false
			}
			if hasChoices(f) {
				if _, ok := ChooseOption(f.Options, v); !ok {
					return false
				}
			}
			answers = append(answers, Answer{Field: f, Kind: k, Value: v, Source: src, Confidence: 1})
			return true
		}
		switch k {
		case KindResume:
			if !resumeTargets[f.ID] {
				continue // e.g. Ashby's "Autofill from resume" box, not the application's resume
			}
			path := p.ResumePath
			if wordOnly(f.Accept) {
				if p.ResumeDOCX == nil {
					return nil, nil, errWordOnly
				}
				if path, err = p.ResumeDOCX(ctx); err != nil {
					return nil, nil, err
				}
			}
			if add(path, sourceResume) {
				continue
			}
		case KindCoverFile:
			if p.CoverLetterFile != nil {
				if path, err := p.CoverLetterFile(ctx); err == nil && add(path, sourceCoverLetter) {
					continue
				}
			}
		case KindEEO:
			if (hasChoices(f) || f.Combobox) && add("decline", "eeo") {
				continue
			}
			if !f.Required {
				continue
			}
		case KindConsent:
			if f.Required && add("yes", "consent") {
				continue
			}
			if !f.Required {
				continue
			}
		case KindCoverText:
			if !f.Required {
				continue
			}
			if p.CoverLetter != nil {
				letter, cerr := p.CoverLetter(ctx)
				if cerr != nil {
					return nil, nil, cerr
				}
				if add(letter, "generated") {
					continue
				}
			}
		case KindSalary:
			if p.Salary != nil {
				v, err := p.Salary(f)
				switch {
				case err != nil && !f.Required:
					continue
				case err != nil:
					return nil, nil, err
				case add(v, sourceSalaryFloor):
					continue
				}
				return nil, nil, errSkip{Check{job.StatusSkippedLowConfidence, fmt.Sprintf("%q: the salary answer %q fits no option", fieldName(f), v)}}
			}
			if v, ok := p.QA.Lookup(question); ok && add(v, "qa") {
				continue
			}
		case KindHeardAbout:
			if hasChoices(f) && add(heardAboutChoice(f.Options), "heard_about") {
				continue
			}
			if v, ok := p.QA.Lookup(question); ok && add(v, "qa") {
				continue
			}
		case KindUnknown:
			if v, ok := p.QA.Lookup(question); ok && add(v, "qa") {
				continue
			}
		default:
			if v, ok := p.QA.Lookup(question); ok && (k == KindYears || hasChoices(f)) && add(v, "qa") {
				continue
			}
			if add(p.fromCV(k), "cv") {
				continue
			}
			if v, ok := p.QA.Lookup(question); ok && add(v, "qa") {
				continue
			}
		}
		if f.Type == "file" {
			if f.Required {
				return nil, nil, errSkip{requiredUploadSkip(f)}
			}
			continue
		}
		if f.Required {
			unknown = append(unknown, f)
		}
	}
	return answers, unknown, nil
}

// Pedro, 29/11/2026: the company's own site, else "Other", else any option
// but a referral, which asks for the referrer's name.
var (
	companySitePhrases = []string{"company website", "company site", "company careers", "careers page", "career page",
		"careers site", "career site", "careers website", "website", "site de carreiras", "site da empresa",
		"pagina de carreiras", "portal de carreiras"}
	otherPhrases    = []string{"other", "others", "outro", "outra", "outros"}
	referralPhrases = []string{"referral", "referred", "referrer", "indicacao", "indicado"}
)

// heardAboutChoice picks the answer to "where did you hear about us" among
// the options of the field ("" when it has none).
func heardAboutChoice(opts []Option) string {
	var usable []string
	for _, o := range opts {
		if t := textutil.Normalize(o.Text); t != "" && !strings.HasPrefix(t, "select") && t != "please select" && t != "choose" {
			usable = append(usable, o.Text)
		}
	}
	for _, phrases := range [][]string{companySitePhrases, otherPhrases} {
		for _, o := range usable {
			if _, ok := textutil.ContainsAnyPhrase(textutil.Padded(o), phrases); ok {
				return o
			}
		}
	}
	for _, o := range usable {
		if _, ok := textutil.ContainsAnyPhrase(textutil.Padded(o), referralPhrases); !ok {
			return o
		}
	}
	return ""
}

func requiredUploadSkip(f Field) Check {
	return Check{job.StatusSkippedFormat, fmt.Sprintf("required file upload %q: only the resume is uploaded automatically", f.Label)}
}

// resumeInputs picks the file inputs that take the resume: the required ones
// or those named after a resume/CV; failing that, the first file input.
func resumeInputs(fields []Field) map[string]bool {
	targets := map[string]bool{}
	var first string
	for _, f := range fields {
		if !f.Visible || Classify(f) != KindResume {
			continue
		}
		if first == "" {
			first = f.ID
		}
		t := textutil.Padded(f.Label + " " + f.Name + " " + strings.ReplaceAll(f.ElemID, "_", " "))
		if _, named := textutil.ContainsAnyPhrase(t, []string{"resume", "cv", "curriculum", "curriculo"}); f.Required || named {
			targets[f.ID] = true
		}
	}
	if len(targets) == 0 && first != "" {
		targets[first] = true
	}
	return targets
}

func hasChoices(f Field) bool {
	return f.Type == "select" || f.Tag == "select" || f.Type == "radio" || f.Type == "buttons" || f.Type == "checkboxes"
}

// RequiredFreeText counts required textareas not answered by qa_memory.yaml
// (documentation §7, item 6: more than two means SKIPPED_TEXTAREAS).
func RequiredFreeText(fields []Field, answers []Answer) int {
	byQA := map[string]bool{}
	for _, a := range answers {
		if a.Source == "qa" || a.Source == sourceSalaryFloor {
			byQA[a.Field.ID] = true
		}
	}
	n := 0
	for _, f := range fields {
		if f.Visible && f.Required && f.Tag == "textarea" && !byQA[f.ID] {
			n++
		}
	}
	return n
}

// questionStarts open yes/no and open questions whose words ("location",
// "country", "name") must not be mistaken for a profile field.
var questionStarts = []string{"are you", "do you", "will you", "would you", "have you", "can you", "could you",
	"did you", "were you", "is your", "is there", "are there", "should you", "voce", "você", "tem ", "possui"}

func isQuestion(label string) bool {
	l := strings.ToLower(strings.TrimSpace(label))
	for _, p := range questionStarts {
		if strings.HasPrefix(l, p) {
			return true
		}
	}
	return false
}
