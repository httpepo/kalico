package applicator

import (
	"context"
	"fmt"
	"time"

	"github.com/go-rod/rod"

	"github.com/httpepo/kalico/internal/job"
)

// Adapter holds what differs between ATS single-page forms; filling itself
// is shared (label-driven, see form.go).
type Adapter struct {
	Name string
	// FormURL returns the application form of a reference.
	FormURL func(ref job.ATSRef) string
	// OpenForm clicks through to the form when the page shows the job first.
	OpenForm []string // button texts (regexp, case-insensitive)
	// Submit lists submit button selectors, tried in order, then texts.
	Submit      []string
	SubmitTexts []string
}

// Adapters are the deterministic adapters of the whitelisted ATS, one file
// each (greenhouse.go, lever.go, ashby.go, workable.go, recruitee.go,
// personio.go, teamtailor.go).
var Adapters = map[string]Adapter{
	job.ATSGreenhouse: greenhouseAdapter,
	job.ATSLever:      leverAdapter,
	job.ATSAshby:      ashbyAdapter,
	job.ATSWorkable:   workableAdapter,
	job.ATSRecruitee:  recruiteeAdapter,
	job.ATSPersonio:   personioAdapter,
	job.ATSTeamtailor: teamtailorAdapter,
}

var cookieButtons = `^\s*(accept( all)?( cookies)?|allow all( cookies)?|i agree|agree|got it|ok)\s*$`

// dismissCookies clicks a consent banner button when one is visible.
func dismissCookies(page *rod.Page) {
	p := page.Timeout(1500 * time.Millisecond)
	if el, err := p.ElementR("button, a[role=button]", "/"+cookieButtons+"/i"); err == nil {
		if v, _ := el.Visible(); v {
			clickLikeUser(el)
		}
	}
}

// openForm reveals the application form when the page shows the job first.
func openForm(ctx context.Context, page *rod.Page, a Adapter, h Human) {
	for _, txt := range a.OpenForm {
		p := page.Timeout(1500 * time.Millisecond)
		if el, err := p.ElementR("button, a", "/"+txt+"/i"); err == nil {
			if v, _ := el.Visible(); v {
				clickLikeUser(el)
				h.Pause(ctx)
				page.WaitLoad()
				return
			}
		}
	}
}

// findSubmit locates the submit control.
func findSubmit(page *rod.Page, a Adapter) (*rod.Element, error) {
	for _, sel := range a.Submit {
		els, err := page.Elements(sel)
		if err != nil {
			continue
		}
		for _, el := range els {
			if v, _ := el.Visible(); v {
				return el, nil
			}
		}
	}
	for _, txt := range a.SubmitTexts {
		p := page.Timeout(1500 * time.Millisecond)
		if el, err := p.ElementR("button, input[type=submit], a[role=button]", "/"+txt+"/i"); err == nil {
			return el, nil
		}
	}
	return nil, fmt.Errorf("%s: submit button not found", a.Name)
}
