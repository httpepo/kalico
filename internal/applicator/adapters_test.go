package applicator

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/httpepo/kalico/internal/job"
)

func TestSubdomainATSAdaptersOpenTheApplicationForm(t *testing.T) {
	for ats, ref := range map[string]job.ATSRef{
		job.ATSRecruitee:  {ATS: job.ATSRecruitee, Slug: "box8", JobID: "ios-developer"},
		job.ATSPersonio:   {ATS: job.ATSPersonio, Slug: "sensorberg", JobID: "2538655"},
		job.ATSTeamtailor: {ATS: job.ATSTeamtailor, Slug: "maersk", JobID: "1764885"},
	} {
		a, ok := Adapters[ats]
		if !ok {
			t.Errorf("no adapter for %s", ats)
			continue
		}
		if a.Name != ats || a.FormURL(ref) != ref.FormURL() || len(a.Submit) == 0 {
			t.Errorf("%s adapter = %+v", ats, a)
		}
	}
}

func TestRequiredMarkerFollowedByScreenReaderText(t *testing.T) {
	html := `<!doctype html><html><body><form>
<label for="first">First name<span>*</span><span class="sr-only">Required</span></label><input type="text" id="first" name="first">
<fieldset><legend>Are you comfortable working in English?* <span class="sr-only">Required</span></legend>
<label><input type="radio" name="lang" id="lang-yes" value="true"> Yes</label>
<label><input type="radio" name="lang" id="lang-no" value="false"> No</label></fieldset>
<fieldset><legend>Are you legally permitted to work here?* <span class="sr-only">Required</span> If yes, upload your permit.</legend>
<label><input type="radio" name="permit" value="yes"> Yes</label>
<label><input type="radio" name="permit" value="no"> No</label></fieldset>
<label for="nick">Nickname</label><input type="text" id="nick" name="nick">
</form></body></html>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, html)
	}))
	t.Cleanup(srv.Close)
	b, err := Launch(LaunchOptions{Bin: chromeBin(t), ProfileDir: filepath.Join(t.TempDir(), "profile"), Headless: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	page, err := b.StealthPage()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	t.Cleanup(cancel)
	page = page.Context(ctx)
	if err := page.Navigate(srv.URL); err != nil {
		t.Fatal(err)
	}
	page.WaitLoad()
	fields, err := Discover(page)
	if err != nil {
		t.Fatal(err)
	}
	required := map[string]bool{}
	for _, f := range fields {
		required[f.Name] = f.Required
	}
	if !required["first"] || !required["lang"] || !required["permit"] || required["nick"] {
		t.Errorf("required = %v, want first, lang and permit required, nick optional", required)
	}
}
