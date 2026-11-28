package textutil

import (
	"reflect"
	"strings"
	"testing"
)

func TestHTMLToText(t *testing.T) {
	in := `<h2>Requirements</h2><ul><li>5+ years of <b>Swift</b></li><li>SwiftUI &amp; UIKit</li></ul><script>x()</script><p>Remote&nbsp;OK</p>`
	want := "Requirements\n- 5+ years of Swift\n- SwiftUI & UIKit\nRemote OK"
	if got := HTMLToText(in); got != want {
		t.Errorf("HTMLToText = %q\nwant %q", got, want)
	}
	if got := UnescapedHTMLToText("&lt;p&gt;Hello &amp;amp; bye&lt;/p&gt;"); got != "Hello & bye" {
		t.Errorf("UnescapedHTMLToText = %q", got)
	}
}

func TestNormalizeAndPhrases(t *testing.T) {
	if got := Normalize("Node.js, CI/CD & C++ in São Paulo"); got != "node js ci cd c++ in sao paulo" {
		t.Errorf("Normalize = %q", got)
	}
	p := Padded("We use SwiftUI, Swift Concurrency (async/await) and Objective-C.")
	for _, phrase := range []string{"SwiftUI", "async/await", "objective-c", "Swift Concurrency"} {
		if !ContainsPhrase(p, phrase) {
			t.Errorf("missing %q", phrase)
		}
	}
	if ContainsPhrase(Padded("SwiftUI only"), "Swift") {
		t.Error("Swift must not match inside SwiftUI")
	}
}

func TestExtractEmails(t *testing.T) {
	text := `Apply at jobs.acme.com or email hiring@acme.io. Also: ana [at] startup [dot] dev,
	bob (at) corp.com and carl at acme dot org; noreply@acme.io is ignored.`
	got := ExtractEmails(text)
	want := []string{"hiring@acme.io", "ana@startup.dev", "bob@corp.com", "carl@acme.org"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("ExtractEmails = %v, want %v", got, want)
	}
}

func TestSplitSections(t *testing.T) {
	text := strings.Join([]string{
		"Acme builds banking apps.",
		"What you'll do:",
		"- Ship features in SwiftUI",
		"Requirements",
		"- 5+ years with Swift",
		"Nice to have",
		"- Kotlin",
		"About Acme",
		"We are 200 people.",
	}, "\n")
	s := SplitSections(text)
	kinds := []SectionKind{}
	for _, sec := range s {
		kinds = append(kinds, sec.Kind)
	}
	want := []SectionKind{SectionIntro, SectionResponsibilities, SectionRequirements, SectionNiceToHave, SectionCompany}
	if !reflect.DeepEqual(kinds, want) {
		t.Fatalf("kinds = %v, want %v", kinds, want)
	}
	if got := Collect(s, SectionRequirements); got != "- 5+ years with Swift" {
		t.Errorf("requirements = %q", got)
	}
	if ClassifyHeading("We are looking for someone who loves Swift and has shipped apps.") != "" {
		t.Error("a sentence is not a heading")
	}
	if ClassifyHeading("Preferred Qualifications:") != SectionNiceToHave {
		t.Error("preferred qualifications should be nice-to-have")
	}
}

func TestWordsAndTruncate(t *testing.T) {
	if got := Words("The iOS team and the Android team"); !reflect.DeepEqual(got, []string{"ios", "team", "android", "team"}) {
		t.Errorf("Words = %v", got)
	}
	if got := Truncate("abcdef", 3); got != "abc…" {
		t.Errorf("Truncate = %q", got)
	}
}

func TestApplicationEmail(t *testing.T) {
	cases := map[string]string{
		"Interested? Send your CV to jobs@acme.io and tell us about an app you shipped.": "jobs@acme.io",
		"Para se candidatar, envie seu currículo para vagas@empresa.com.br":              "vagas@empresa.com.br",
		"Candidaturas: rh@empresa.pt":                                                                        "rh@empresa.pt",
		"To apply, email hiring [at] tiny [dot] dev with your GitHub.":                                       "hiring@tiny.dev",
		"Questions about how we use your application data? Contact privacy@acme.com.":                        "",
		"If you need an accommodation during the application process, email accommodations@acme.com.":        "",
		"Our office: hello@acme.com\n\nWe build apps.":                                                       "",
		"We are a remote team.\n\nApply below.\n\nPress inquiries: press@acme.com":                           "",
		"Apply via our careers page. Report recruitment scams to fraud@acme.com":                             "",
		"Bewerbungen bitte an karriere@firma.de":                                                             "karriere@firma.de",
		"Apply at jobs.lever.co/acme — questions? reach out to Ana at ana@acme.io":                           "ana@acme.io",
		"Send a short note about yourself and your resume to careers@startup.co. We read every application.": "careers@startup.co",
	}
	for text, want := range cases {
		if got := ApplicationEmail(text); got != want {
			t.Errorf("ApplicationEmail(%q) = %q, want %q", text, got, want)
		}
	}
}
