package applicator

import "github.com/httpepo/kalico/internal/job"

// ashbyAdapter drives jobs.ashbyhq.com/{company}/{id}/application. Ashby is a
// React SPA: its dropdowns are React-Select comboboxes (role="combobox"),
// which the shared form engine fills by typing the option text and pressing
// Enter, and its Yes/No questions are button groups (see form.go).
var ashbyAdapter = Adapter{
	Name:        job.ATSAshby,
	FormURL:     func(r job.ATSRef) string { return r.FormURL() },
	OpenForm:    []string{`^\s*apply for this job\s*$`, `^\s*application\s*$`},
	Submit:      []string{`button[type="submit"]`, `[class*="submit-button"]`},
	SubmitTexts: []string{`submit application`},
}
