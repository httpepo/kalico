package applicator

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/go-rod/rod"

	"github.com/httpepo/kalico/internal/job"
)

// greenhouseAdapter drives boards.greenhouse.io / job-boards.greenhouse.io
// single-page forms (the embed URL keeps them free of the company's own
// career-site chrome). After Submit, Greenhouse may ask for the 8-character
// security code e-mailed to the applicant: the runner reads it over IMAP
// (every 5 s, up to 2 min) and enterCode types it.
var greenhouseAdapter = Adapter{
	Name:        job.ATSGreenhouse,
	FormURL:     func(r job.ATSRef) string { return r.FormURL() },
	OpenForm:    []string{`^\s*apply( for this job| now)?\s*$`},
	Submit:      []string{"#submit_app", `button[type="submit"]`, `input[type="submit"]`},
	SubmitTexts: []string{`submit application`, `^\s*submit\s*$`},
}

// enterCode types the e-mailed security code: either into a single input or
// one character per box (the 8-box Greenhouse layout), then submits again.
func enterCode(ctx context.Context, page *rod.Page, h Human, a Adapter, code string) error {
	boxes, _ := page.Elements(`input[maxlength="1"]`)
	var visibleBoxes rod.Elements
	for _, b := range boxes {
		if v, _ := b.Visible(); v {
			visibleBoxes = append(visibleBoxes, b)
		}
	}
	if len(visibleBoxes) >= len(code) {
		for i, r := range code {
			if err := h.Type(ctx, page, visibleBoxes[i], string(r)); err != nil {
				return err
			}
		}
	} else {
		el, err := page.Timeout(3*time.Second).ElementR("input", `/code|security|verification/i`)
		if err != nil {
			el, err = codeInputByAttr(page)
			if err != nil {
				return fmt.Errorf("security code input not found")
			}
		}
		if err := h.Type(ctx, page, el, code); err != nil {
			return err
		}
	}
	h.Pause(ctx)
	btn, err := findSubmit(page, a)
	if err != nil {
		btn, err = page.Timeout(2*time.Second).ElementR("button", `/verify|confirm|submit|continue/i`)
		if err != nil {
			return err
		}
	}
	return clickLikeUser(btn)
}

func codeInputByAttr(page *rod.Page) (*rod.Element, error) {
	els, err := page.Elements("input")
	if err != nil {
		return nil, err
	}
	for _, el := range els {
		for _, attr := range []string{"name", "id", "placeholder", "aria-label", "autocomplete"} {
			if v, _ := el.Attribute(attr); v != nil && strings.Contains(strings.ToLower(*v), "code") {
				return el, nil
			}
		}
	}
	return nil, fmt.Errorf("no code input")
}
