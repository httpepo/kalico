package resume

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/job"
	"github.com/httpepo/kalico/internal/matcher"
)

func cv() *config.MasterCV {
	return &config.MasterCV{
		Personal: config.Personal{Name: "Ana Souza", Email: "ana@souza.dev", Location: "Curitiba, Brazil", YearsOfExperience: 8},
		Summary:  "iOS engineer with 8 years shipping Swift apps.",
		Titles:   []string{"Senior iOS Engineer", "Mobile Engineer (iOS)"},
		Skills: []config.Skill{{Name: "Swift"}, {Name: "UIKit"}, {Name: "SwiftUI"},
			{Name: "Swift Package Manager", Aliases: []string{"SPM"}}, {Name: "GraphQL"}},
		Experience: []config.Experience{{Company: "Acme", Title: "Senior iOS Engineer", Start: "2022-01", Bullets: []config.Bullet{
			{ID: "e0b0", Text: "Maintained the UIKit settings screens."},
			{ID: "e0b1", Text: "Built the checkout in SwiftUI, cutting crashes by 40%."},
			{ID: "e0b2", Text: "Introduced GraphQL with Apollo."},
			{ID: "e0b3", Text: "Mentored 3 engineers."},
		}}},
		Awards:       []string{"Invited by Apple to WWDC26 at Apple Park"},
		Volunteering: []config.Volunteer{{Role: "Class Ambassador", Organization: "Apple Developer Academy", Start: "Mar 2025", End: "Mar 2026"}},
	}
}

func testJob() *job.Job {
	return &job.Job{ID: 7, Posting: job.Posting{Company: "Nubank S.A.", Title: "Senior iOS Engineer (SwiftUI)",
		Requirements: "- SwiftUI and Swift\n- GraphQL"}}
}

func TestApplyKeepsOnlyCVContent(t *testing.T) {
	c := cv()
	ont := matcher.NewOntology(c)
	p := &Tailoring{Title: "Staff iOS Architect", Summary: "Kotlin expert with 12 years of SwiftUI.",
		SkillsOrder: []string{"SwiftUI", "Rust", "spm"}}
	p.Experience = append(p.Experience, struct {
		Index     int      `json:"index"`
		BulletIDs []string `json:"bullet_ids"`
	}{0, []string{"e0b1", "e9b9"}})
	sel := applyTo(c, ont, testJob(), p)
	if sel.Title != "Senior iOS Engineer" {
		t.Errorf("title = %q", sel.Title)
	}
	if sel.Summary != c.Summary {
		t.Errorf("invented summary accepted: %q", sel.Summary)
	}
	want := []string{"SwiftUI", "Swift", "GraphQL"} // only what the job asks; UIKit and SPM are not asked
	if strings.Join(sel.Skills, ",") != strings.Join(want, ",") {
		t.Errorf("skills = %v", sel.Skills)
	}
	if ids := bulletIDs(sel.Bullets[0]); ids != "e0b1,e0b0,e0b2" {
		t.Errorf("bullets = %s", ids)
	}
	good := &Tailoring{Title: "mobile engineer (ios)", Summary: "SwiftUI and Swift engineer with 8 years of iOS apps."}
	sel = applyTo(c, ont, testJob(), good)
	if sel.Title != "Mobile Engineer (iOS)" || sel.Summary != good.Summary {
		t.Errorf("valid proposal rejected: %+v", sel)
	}
	det := applyTo(c, ont, testJob(), nil)
	if strings.Join(det.Skills[:3], ",") != "Swift,SwiftUI,GraphQL" || bulletIDs(det.Bullets[0])[:4] != "e0b1" {
		t.Errorf("deterministic tailoring = %v %s", det.Skills, bulletIDs(det.Bullets[0]))
	}
}

func bulletIDs(bs []config.Bullet) string {
	var ids []string
	for _, b := range bs {
		ids = append(ids, b.ID)
	}
	return strings.Join(ids, ",")
}

func TestApplyKeepsAgileAtProposedPosition(t *testing.T) {
	c := &config.MasterCV{Titles: []string{"iOS Engineer"},
		Skills: []config.Skill{{Name: "Swift"}, {Name: "Agile"}, {Name: "Scrum"}}}
	sel := applyTo(c, matcher.NewOntology(c), &job.Job{Posting: job.Posting{Requirements: "Swift, Agile and Scrum"}},
		&Tailoring{SkillsOrder: []string{"Agile", "Scrum", "Swift"}})
	want := []string{"Agile", "Scrum", "Swift"}
	if !reflect.DeepEqual(sel.Skills, want) {
		t.Fatalf("got %v, want %v", sel.Skills, want)
	}
}

func TestApplyResolvesCanonicalNameToFamilyMember(t *testing.T) {
	c := &config.MasterCV{Titles: []string{"iOS Engineer"},
		Skills: []config.Skill{{Name: "Swift"}, {Name: "Scrum"}}}
	sel := applyTo(c, matcher.NewOntology(c), &job.Job{Posting: job.Posting{Requirements: "Agile teams writing Swift"}},
		&Tailoring{SkillsOrder: []string{"Agile", "Swift"}})
	want := []string{"Scrum", "Swift"}
	if !reflect.DeepEqual(sel.Skills, want) {
		t.Fatalf("got %v, want %v", sel.Skills, want)
	}
}

func TestNamesAndSkills(t *testing.T) {
	if got := FileName("Itaú Unibanco S.A.", "Sr. iOS Engineer / Payments"); got != "Itau_Unibanco_S_A_Sr_iOS_Engineer_Payments.pdf" {
		t.Errorf("FileName = %q", got)
	}
	if got := DisplaySkill(config.Skill{Name: "Swift Package Manager", Aliases: []string{"SPM"}}); got != "Swift Package Manager (SPM)" {
		t.Errorf("DisplaySkill = %q", got)
	}
	if got := DisplaySkill(config.Skill{Name: "Swift Concurrency", Aliases: []string{"async/await"}}); got != "Swift Concurrency" {
		t.Errorf("DisplaySkill = %q", got)
	}
}

func TestBuildCompilesAndValidates(t *testing.T) {
	for _, bin := range []string{"typst", "pdftotext"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not installed", bin)
		}
	}
	c := cv()
	out := t.TempDir()
	b := &Builder{CV: c, Ontology: matcher.NewOntology(c), TemplatePath: filepath.Join("..", "..", "config", "templates", "ats_resume.typ"), OutDir: out}
	path, err := b.Build(context.Background(), testJob(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(path) != "Nubank_S_A_Senior_iOS_Engineer_SwiftUI.pdf" {
		t.Errorf("path = %s", path)
	}
	info, err := os.Stat(path)
	if err != nil || info.Size() == 0 || info.Size() > MaxPDFBytes {
		t.Errorf("pdf = %v, %v", info, err)
	}
	text, err := exec.Command("pdftotext", "-layout", path, "-").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"AWARDS", "Invited by Apple to WWDC26 at Apple Park", "LEADERSHIP & VOLUNTEERING",
		"Class Ambassador", "Apple Developer Academy", "Mar 2025 – Mar 2026"} {
		if !strings.Contains(string(text), want) {
			t.Errorf("resume misses %q:\n%s", want, text)
		}
	}
	if err := b.Validate(context.Background(), []byte("%PDF-1.4 broken"), Data{Name: "Ana"}); err == nil {
		t.Error("a broken PDF must not validate")
	}
}

func TestCoverLetterPDF(t *testing.T) {
	for _, bin := range []string{"typst", "pdftotext"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not installed", bin)
		}
	}
	b := &Builder{CV: cv()}
	body := "Dear hiring team,\n\nI am applying for the Senior iOS Engineer role. #set text(red) $x$ [link]\n\nBest,\nAna"
	pdf, err := b.CoverLetterPDF(context.Background(), body)
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("pdftotext", writeTemp(t, pdf), "-").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Dear hiring team", "Senior iOS Engineer role. #set text(red) $x$ [link]", cv().Personal.Name} {
		if !strings.Contains(string(out), want) {
			t.Errorf("cover letter PDF lacks %q:\n%s", want, out)
		}
	}
}

func writeTemp(t *testing.T, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "letter.pdf")
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}
