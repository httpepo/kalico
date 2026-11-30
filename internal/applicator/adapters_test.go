package applicator

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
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
	fields := discoverHTML(t, `<!doctype html><html><body><form>
<label for="first">First name<span>*</span><span class="sr-only">Required</span></label><input type="text" id="first" name="first">
<fieldset><legend>Are you comfortable working in English?* <span class="sr-only">Required</span></legend>
<label><input type="radio" name="lang" id="lang-yes" value="true"> Yes</label>
<label><input type="radio" name="lang" id="lang-no" value="false"> No</label></fieldset>
<fieldset><legend>Are you legally permitted to work here?* <span class="sr-only">Required</span> If yes, upload your permit.</legend>
<label><input type="radio" name="permit" value="yes"> Yes</label>
<label><input type="radio" name="permit" value="no"> No</label></fieldset>
<label for="nick">Nickname</label><input type="text" id="nick" name="nick">
</form></body></html>`)
	required := map[string]bool{}
	for _, f := range fields {
		required[f.Name] = f.Required
	}
	if !required["first"] || !required["lang"] || !required["permit"] || required["nick"] {
		t.Errorf("required = %v, want first, lang and permit required, nick optional", required)
	}
}

func TestWorkableQuestionLabel(t *testing.T) {
	question := "Tell us about a mobile application or feature you have developed using React Native."
	fields := discoverHTML(t, `<!doctype html><html><body><form><div data-ui="section-fields"><div>
<label><span><span aria-hidden="true">* </span><span id="QA_1_label"><strong>`+question+`</strong></span></span>
<div data-role="illustrated-input"><div><textarea id="QA_1" name="QA_1" aria-labelledby="QA_1_label" aria-required="true" required rows="5"></textarea></div></div></label>
</div></div></form></body></html>`)
	if len(fields) != 1 {
		t.Fatalf("fields = %+v", fields)
	}
	if got := fields[0].Label; got != "* "+question {
		t.Errorf("label = %q, want the question once", got)
	}
	if got := fieldName(fields[0]); got != question {
		t.Errorf("field name = %q, want %q", got, question)
	}
}

func TestFieldNameWithoutRequiredMarkers(t *testing.T) {
	cases := map[string]string{
		"* Is your Right to Work visa dependent?":                                    "Is your Right to Work visa dependent?",
		"Why are you interested in this role?* Why are you interested in this role?": "Why are you interested in this role?",
		"First name✱": "First name",
		"Phone *":     "Phone",
		"Nickname":    "Nickname",
		"":            "QA_9",
	}
	for label, want := range cases {
		if got := fieldName(Field{Label: label, Name: "QA_9"}); got != want {
			t.Errorf("fieldName(%q) = %q, want %q", label, got, want)
		}
	}
}

func TestOptionKeepsItsOwnLabel(t *testing.T) {
	fields := discoverHTML(t, `<!doctype html><html><body><form>
<fieldset><legend id="q">Do you prefer Remote work?</legend>
<label><input type="radio" name="workplace" value="remote" aria-labelledby="q"> Remote</label>
<label><input type="radio" name="workplace" value="office" aria-labelledby="q"> Office</label></fieldset>
</form></body></html>`)
	if len(fields) != 1 || len(fields[0].Options) != 2 {
		t.Fatalf("fields = %+v", fields)
	}
	for i, want := range []string{"Remote", "Office"} {
		if got := fields[0].Options[i].Text; !strings.HasPrefix(got, want) {
			t.Errorf("option %d = %q, want it to start with %q", i, got, want)
		}
	}
}

func discoverHTML(t *testing.T, html string) []Field {
	t.Helper()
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
	return fields
}
