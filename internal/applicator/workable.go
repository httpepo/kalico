package applicator

import "github.com/httpepo/kalico/internal/job"

// workableAdapter drives apply.workable.com/{company}/j/{shortcode}/apply.
var workableAdapter = Adapter{
	Name:        job.ATSWorkable,
	FormURL:     func(r job.ATSRef) string { return r.FormURL() },
	OpenForm:    []string{`^\s*apply for this job\s*$`, `^\s*apply now\s*$`},
	Submit:      []string{`button[type="submit"]`, `[data-ui="apply-button"]`},
	SubmitTexts: []string{`submit application`, `^\s*submit\s*$`},
}
