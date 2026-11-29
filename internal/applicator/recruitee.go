package applicator

import "github.com/httpepo/kalico/internal/job"

// recruiteeAdapter drives {company}.recruitee.com/o/{offer}/c/new, a single
// page React form (full name, email, phone, CV, cover letter, questions).
var recruiteeAdapter = Adapter{
	Name:        job.ATSRecruitee,
	FormURL:     func(r job.ATSRef) string { return r.FormURL() },
	Submit:      []string{`[data-testid="submit-application-form-button"]`, `#offer-application-form button[type="submit"]`},
	SubmitTexts: []string{`^\s*send\s*$`, `submit application`},
}
