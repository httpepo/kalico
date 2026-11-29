package applicator

import "github.com/httpepo/kalico/internal/job"

// teamtailorAdapter drives {company}.teamtailor.com/jobs/{id}/applications/new,
// a single page Rails form; the "Log in" link is optional.
var teamtailorAdapter = Adapter{
	Name:        job.ATSTeamtailor,
	FormURL:     func(r job.ATSRef) string { return r.FormURL() },
	Submit:      []string{`input[type="submit"][name="commit"]`, `button[type="submit"]`},
	SubmitTexts: []string{`submit application`},
}
