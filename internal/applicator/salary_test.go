package applicator

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/job"
	"github.com/httpepo/kalico/internal/matcher"
)

// The question of the Proton form (29/11/2026), answered "48,000 GBP per
// year" by the model while Pedro's floor was GBP 70,000.
const protonSalaryQuestion = "What are your compensation expectations? Please share your expected annual gross base " +
	"salary in GBP and, if relevant, your expected total compensation including bonus and equity."

func pedroFloors() config.SalaryFloor {
	return config.SalaryFloor{
		Remote: map[string]float64{"USD": 72000, "EUR": 72000, "BRL": 156000, "CAD": 100000, "GBP": 70000},
		Onsite: map[string]float64{"USD": 200000, "EUR": 140000, "BRL": 156000, "CAD": 100000, "GBP": 70000},
	}
}

func salaryJob(region, location, salary string) *job.Job {
	return &job.Job{Posting: job.Posting{Company: "Acme", Title: "Senior iOS Engineer", Location: location, Salary: salary},
		Region: region}
}

func textField(label string) Field {
	return Field{ID: "s", Label: label, Tag: "input", Type: "text", Visible: true, Required: true}
}

func TestClassifySalaryExpectation(t *testing.T) {
	for _, label := range []string{protonSalaryQuestion, "What is your salary expectation?", "Desired salary",
		"Salary requirements", "Qual a sua pretensão salarial?", "Expectativas salariais", "Expected hourly rate in USD"} {
		if k := Classify(textField(label)); k != KindSalary {
			t.Errorf("Classify(%q) = %s, want %s", label, k, KindSalary)
		}
	}
	for _, label := range []string{"What is your current salary?", "Salary history", "Will you require visa sponsorship?"} {
		if k := Classify(textField(label)); k == KindSalary {
			t.Errorf("Classify(%q) = %s", label, k)
		}
	}
}

func TestSalaryAnswers(t *testing.T) {
	london := salaryJob("onsite:London", "London, United Kingdom", "")
	remoteUS := salaryJob("remote:United States", "Remote, US", "")
	bands := Field{ID: "b", Label: "Expected salary band", Tag: "select", Type: "select", Visible: true, Required: true,
		Options: []Option{{"", "Please select"}, {"a", "£50,000 - £60,000"}, {"b", "£60,001 - £75,000"}, {"c", "£75,001 - £90,000"}}}
	monthly := Field{ID: "m", Label: "Monthly salary expectation in GBP (numbers only)", Tag: "input", Type: "number", Visible: true, Required: true}
	cases := []struct {
		name string
		j    *job.Job
		f    Field
		want string
	}{
		{"plural phrasing in GBP for London", london, textField(protonSalaryQuestion), "GBP 70,000+ per year"},
		{"remote US without currency", remoteUS, textField("What is your salary expectation?"), "USD 72,000+ per year"},
		{"posting pays more than the floor", salaryJob("remote:United States", "Remote, US", "$150,000 - $180,000"),
			textField("What is your salary expectation?"), "USD 150,000+ per year"},
		{"currency named by the question", london, textField("Expected salary in EUR"), "EUR 140,000+ per year"},
		{"Portuguese question in BRL", salaryJob("remote:Brazil", "Brasil", ""), textField("Qual a sua pretensão salarial?"), "R$ 13.000+ por mês"},
		{"English question in BRL is monthly too", salaryJob("remote:Brazil", "Brasil", ""), textField("What is your salary expectation?"), "BRL 13,000+ per month"},
		{"hourly rate", remoteUS, textField("Expected hourly rate in USD"), "USD 35+ per hour"},
		{"number-only monthly field", london, monthly, "5834"},
		{"range that contains the floor", london, bands, "£60,001 - £75,000"},
	}
	for _, c := range cases {
		got, err := salaryContext{floor: pedroFloors(), job: c.j}.answer(c.f)
		if err != nil || got.Value != c.want {
			t.Errorf("%s: answer = %q, %v; want %q", c.name, got.Value, err, c.want)
		}
	}
}

func TestSalaryAnswerSkips(t *testing.T) {
	london := salaryJob("onsite:London", "London, United Kingdom", "")
	low := Field{ID: "b", Label: "Expected salary band", Tag: "select", Type: "select", Visible: true, Required: true,
		Options: []Option{{"", "Please select"}, {"a", "£40,000 - £50,000"}, {"b", "£50,001 - £60,000"}}}
	cases := []struct {
		name string
		j    *job.Job
		f    Field
		want string
	}{
		{"currency without a floor", london, textField("Expected salary in CHF"), "no salary floor for CHF"},
		{"no currency to resolve", salaryJob("remote:Europe", "Remote - Europe", ""), textField("What is your salary expectation?"), "no currency"},
		{"every range below the floor", london, low, "below the floor"},
	}
	for _, c := range cases {
		_, err := salaryContext{floor: pedroFloors(), job: c.j}.answer(c.f)
		check, skipped := asSkip(err)
		if !skipped || check.Status != job.StatusSkippedLowConfidence || !strings.Contains(check.Reason, c.want) {
			t.Errorf("%s: err = %v, want a low-confidence skip with %q", c.name, err, c.want)
		}
	}
}

func TestSalaryGuardRefusesAnswersBelowTheFloor(t *testing.T) {
	sc := salaryContext{floor: pedroFloors(), job: salaryJob("onsite:London", "London, United Kingdom", "")}
	escaped := textField("Tell us about your compensation thoughts for this role")
	if why := sc.guard([]Answer{{Field: escaped, Value: "48,000 GBP per year (gross base salary)", Source: "llm"}}); !strings.Contains(why, "GBP 48000") ||
		!strings.Contains(why, "GBP 70000") || !strings.Contains(why, "compensation thoughts") {
		t.Errorf("guard = %q, want the field, GBP 48000 and the floor GBP 70000", why)
	}
	monthly := Field{ID: "m", Label: "Monthly salary expectation in GBP (numbers only)", Tag: "input", Type: "number"}
	for _, a := range []Answer{
		{Field: textField(protonSalaryQuestion), Value: "GBP 70,000+ per year", Source: sourceSalaryFloor},
		{Field: monthly, Value: "5834", Source: sourceSalaryFloor},
		{Field: textField("How many years of Swift?"), Value: "5000", Source: "llm"},
	} {
		if why := sc.guard([]Answer{a}); why != "" {
			t.Errorf("%q = %q refused: %s", a.Field.Label, a.Value, why)
		}
	}
	if why := sc.guard([]Answer{{Field: monthly, Value: "4000", Source: "llm"}}); why == "" {
		t.Error("a monthly GBP 4,000 (48,000 a year) passed the guard")
	}
	bands := Field{ID: "b", Label: "Expected salary band", Tag: "select", Type: "select",
		Options: []Option{{"a", "£50,000 - £60,000"}, {"b", "£60,001 - £75,000"}}}
	if why := sc.guard([]Answer{{Field: bands, Value: "£60,001 - £75,000", Source: sourceSalaryFloor}}); why != "" {
		t.Errorf("the range that contains the floor was refused: %s", why)
	}
	if why := sc.guard([]Answer{{Field: bands, Value: "£50,000 - £60,000", Source: "llm"}}); why == "" {
		t.Error("a range below the floor passed the guard")
	}
}

func TestSalaryAnswerIsNotFreeText(t *testing.T) {
	f := Field{ID: "t", Label: protonSalaryQuestion, Tag: "textarea", Visible: true, Required: true}
	if n := RequiredFreeText([]Field{f}, []Answer{{Field: f, Value: "GBP 70,000+ per year", Source: sourceSalaryFloor}}); n != 0 {
		t.Errorf("a salary answer counted as %d free-text answer(s)", n)
	}
}

func TestReportShowsTheSalaryExpectationSent(t *testing.T) {
	notes := &Notes{}
	notes.SalarySent("GBP 70,000+ per year", "onsite")
	rep := applicationReport(salaryJob("onsite:London", "London, United Kingdom", ""), "greenhouse", "ok", Summary{}, notes)
	if !strings.Contains(rep.Body, "Salary expectation sent: GBP 70,000+ per year (salary_floor, onsite)") {
		t.Errorf("report:\n%s", rep.Body)
	}
}

// fixedLLM answers every form field with the same option.
type fixedLLM struct{ value string }

func (f fixedLLM) TwoStep(_ context.Context, _, prompt string, _ json.RawMessage, out any) (string, error) {
	start := strings.Index(prompt, "FORM FIELDS (JSON):\n")
	end := strings.Index(prompt, "\n\nFor each field")
	var fields []AXField
	json.Unmarshal([]byte(prompt[start+len("FORM FIELDS (JSON):\n"):end]), &fields)
	var answers []AXAnswer
	for _, fl := range fields {
		answers = append(answers, AXAnswer{ID: fl.ID, Value: f.value, Confidence: 0.95})
	}
	b, _ := json.Marshal(map[string]any{"answers": answers})
	return "analysis", json.Unmarshal(b, out)
}

// Every model answer goes through the floor, also the option the model picks
// when a saved answer fits no option of a dropdown (chooseWithModel).
func TestModelAnswersBelowTheFloorAreRefused(t *testing.T) {
	eng, _ := config.LoadEngine(filepath.Join(t.TempDir(), "none.yaml"))
	ont := matcher.NewOntology(testCV())
	r := &Runner{App: eng.Application, SalaryFloor: pedroFloors(),
		Fallback: &FallbackAnswerer{LLM: fixedLLM{"£40,000 - £50,000"}, CV: testCV(), QA: testQA(), Ontology: ont}}
	band := Field{ID: "c", Label: "Compensation band", Tag: "select", Type: "select", Required: true, Visible: true,
		Options: []Option{{"a", "£40,000 - £50,000"}, {"b", "£70,000 - £80,000"}}}
	ax := []AXField{{ID: "c", Role: "select", Name: "Compensation band", Required: true, Options: []string{"£40,000 - £50,000", "£70,000 - £80,000"}}}
	_, status, why := r.modelAnswers(context.Background(), salaryJob("onsite:London", "London, United Kingdom", ""), []Field{band}, ax)
	if status != job.StatusSkippedLowConfidence || !strings.Contains(why, "below the onsite floor") {
		t.Errorf("status = %q, why = %q", status, why)
	}
}

func TestPlainSalaryLabelIsAnExpectation(t *testing.T) {
	for _, label := range []string{"Salary", "Salary *", "* Salary", "Salary* Salary", "Compensation", "Pretensão"} {
		if k := Classify(textField(label)); k != KindSalary {
			t.Errorf("Classify(%q) = %s, want %s", label, k, KindSalary)
		}
	}
	if k := Classify(textField("* Current salary")); k == KindSalary {
		t.Errorf("Classify(%q) = %s, want another kind", "* Current salary", k)
	}
}
