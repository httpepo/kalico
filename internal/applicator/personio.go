package applicator

import "github.com/httpepo/kalico/internal/job"

// personioAdapter drives {company}.jobs.personio.de/job/{id}/apply, a single
// page form whose submit button stays disabled until the required fields
// are filled.
var personioAdapter = Adapter{
	Name:        job.ATSPersonio,
	FormURL:     func(r job.ATSRef) string { return r.FormURL() },
	Submit:      []string{`button.career-submit-application-btn`, `button[type="submit"]`},
	SubmitTexts: []string{`submit application`, `send application`},
}
