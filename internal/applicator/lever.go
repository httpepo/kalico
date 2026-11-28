package applicator

import "github.com/httpepo/kalico/internal/job"

// leverAdapter drives jobs.lever.co/{company}/{id}/apply (single page, no
// login). EU-hosted companies live on jobs.eu.lever.co (ATSRef.EU).
var leverAdapter = Adapter{
	Name:        job.ATSLever,
	FormURL:     func(r job.ATSRef) string { return r.FormURL() },
	OpenForm:    []string{`^\s*apply for this job\s*$`},
	Submit:      []string{"#btn-submit", `button[type="submit"]`, `[data-qa="btn-submit"]`},
	SubmitTexts: []string{`submit application`},
}
