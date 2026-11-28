package applicator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-rod/rod"

	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/job"
)

const pucpr = "Pontifical Catholic University of Paraná (PUCPR)"

type ghItem struct {
	ID   int    `json:"id"`
	Text string `json:"text"`
}

const ghPerPage = 100

func loadGreenhouseItems(t *testing.T, name string) []ghItem {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	var items []ghItem
	if err := json.Unmarshal(data, &items); err != nil {
		t.Fatal(err)
	}
	return items
}

func ghOptions(items []ghItem) []Option {
	out := make([]Option, len(items))
	for i, it := range items {
		out[i] = Option{Value: strconv.Itoa(it.ID), Text: it.Text}
	}
	return out
}

func textOptions(texts ...string) []Option {
	out := make([]Option, len(texts))
	for i, s := range texts {
		out[i] = Option{Value: s, Text: s}
	}
	return out
}

func greenhouseSearch(items []ghItem, term string, page int) []ghItem {
	hits := []ghItem{}
	needle := strings.ToLower(term)
	for _, it := range items {
		if strings.Contains(strings.ToLower(it.Text), needle) {
			hits = append(hits, it)
		}
	}
	start := (page - 1) * ghPerPage
	if start >= len(hits) {
		return []ghItem{}
	}
	return hits[start:min(len(hits), start+ghPerPage)]
}

func withoutSchool(items []ghItem, text string) []ghItem {
	var out []ghItem
	for _, it := range items {
		if it.Text != text {
			out = append(out, it)
		}
	}
	return out
}

func withSchool(items []ghItem, text string) []ghItem {
	return append([]ghItem{{ID: 1, Text: text}}, items...)
}

func realCV(t *testing.T) *config.MasterCV {
	t.Helper()
	cv, err := config.LoadMasterCV(filepath.Join("..", "..", "config", "master_cv.yaml"))
	if err != nil {
		t.Skip("real master_cv.yaml not available: ", err)
	}
	return cv
}

func realQA(t *testing.T) *config.QAMemory {
	t.Helper()
	qa, err := config.LoadQAMemory(filepath.Join("..", "..", "config", "qa_memory.yaml"))
	if err != nil {
		t.Skip("real qa_memory.yaml not available: ", err)
	}
	return qa
}

func realInstitution(t *testing.T) string {
	t.Helper()
	cv := realCV(t)
	if len(cv.Education) == 0 {
		t.Skip("master_cv.yaml has no education")
	}
	return cv.Education[0].Institution
}

type educationForm struct {
	mu        sync.Mutex
	schools   []ghItem
	degrees   []ghItem
	submitted map[string]any
}

func (ef *educationForm) server(t *testing.T) *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/gh-edu", func(w http.ResponseWriter, r *http.Request) {
		b, err := os.ReadFile(filepath.Join("testdata", "greenhouse_education.html"))
		if err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(b)
	})
	mux.HandleFunc("/v1/boards/stripe/education/", func(w http.ResponseWriter, r *http.Request) {
		items := map[string][]ghItem{"schools": ef.schools, "degrees": ef.degrees}[path.Base(r.URL.Path)]
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		hits := greenhouseSearch(items, r.URL.Query().Get("term"), max(page, 1))
		json.NewEncoder(w).Encode(map[string]any{"items": hits, "meta": map[string]int{"per_page": ghPerPage}})
	})
	mux.HandleFunc("/v1/boards/acme/jobs/1", func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"id":1,"questions":[]}`)
	})
	mux.HandleFunc("/gh-edu-submit", func(w http.ResponseWriter, r *http.Request) {
		ef.mu.Lock()
		defer ef.mu.Unlock()
		json.NewDecoder(r.Body).Decode(&ef.submitted)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func newStripeEducationForm(t *testing.T) *educationForm {
	return &educationForm{schools: loadGreenhouseItems(t, "stripe_schools.json"), degrees: loadGreenhouseItems(t, "stripe_degrees.json")}
}

func openEducationPage(t *testing.T, srv *httptest.Server) (*rod.Page, []Field) {
	t.Helper()
	b, err := Launch(LaunchOptions{Bin: chromeBin(t), ProfileDir: filepath.Join(t.TempDir(), "profile"), Headless: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Close)
	page, err := b.StealthPage()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)
	page = page.Context(ctx)
	return page, reloadEducationPage(t, page, srv)
}

func reloadEducationPage(t *testing.T, page *rod.Page, srv *httptest.Server) []Field {
	t.Helper()
	if err := page.Navigate(srv.URL + "/gh-edu"); err != nil {
		t.Fatal(err)
	}
	if err := page.WaitLoad(); err != nil {
		t.Fatal(err)
	}
	fields, err := Discover(page)
	if err != nil {
		t.Fatal(err)
	}
	return fields
}

func fieldByElemID(t *testing.T, fields []Field, id string) Field {
	t.Helper()
	for _, f := range fields {
		if f.ElemID == id {
			return f
		}
	}
	t.Fatalf("no field with id %q", id)
	return Field{}
}

func selectedOption(t *testing.T, page *rod.Page, id string) string {
	t.Helper()
	res, err := page.Eval(`(id) => window.selected[id] || ''`, id)
	if err != nil {
		t.Fatal(err)
	}
	return res.Value.Str()
}

func prefillSchool(t *testing.T, page *rod.Page, school string, required bool) {
	t.Helper()
	_, err := page.Eval(`(school, required) => {
		const input = document.getElementById('school--0'), box = input.closest('.select');
		window.selected['school--0'] = school;
		box.querySelector('.select__single-value').textContent = school;
		box.querySelector('.req-shadow').value = '1';
		input.setAttribute('aria-required', String(required));
		if (!required) { box.querySelector('label span').remove(); box.querySelector('.req-shadow').removeAttribute('required'); }
	}`, school, required)
	if err != nil {
		t.Fatal(err)
	}
}

func plannedSchool(t *testing.T, page *rod.Page) (answer *Answer, sentToModel bool) {
	t.Helper()
	fields, err := Discover(page)
	if err != nil {
		t.Fatal(err)
	}
	profile := &Profile{CV: realCV(t), QA: realQA(t), ResumePath: filepath.Join(t.TempDir(), "r.pdf")}
	answers, unknown, err := profile.Plan(context.Background(), fields)
	if err != nil {
		t.Fatal(err)
	}
	for i := range answers {
		if answers[i].Field.ElemID == "school--0" {
			answer = &answers[i]
		}
	}
	for _, f := range unknown {
		sentToModel = sentToModel || f.ElemID == "school--0"
	}
	return answer, sentToModel
}

type scriptedLLM struct {
	answers map[string]string
	seen    *[]string
}

func (l scriptedLLM) TwoStep(_ context.Context, _, prompt string, _ json.RawMessage, out any) (string, error) {
	start := strings.Index(prompt, "FORM FIELDS (JSON):\n")
	end := strings.Index(prompt, "\n\nFor each field")
	var fields []AXField
	if start >= 0 && end > start {
		json.Unmarshal([]byte(prompt[start+len("FORM FIELDS (JSON):\n"):end]), &fields)
	}
	var answers []AXAnswer
	for _, f := range fields {
		if l.seen != nil {
			*l.seen = append(*l.seen, fmt.Sprintf("%s (%d options)", f.Name, len(f.Options)))
		}
		value := ""
		for prefix, v := range l.answers {
			if strings.HasPrefix(f.Name, prefix) {
				value = v
			}
		}
		answers = append(answers, AXAnswer{ID: f.ID, Value: value, Confidence: 0.95})
	}
	b, _ := json.Marshal(map[string]any{"answers": answers})
	return "analysis", json.Unmarshal(b, out)
}

func useRealProfile(t *testing.T, r *Runner, llm scriptedLLM) {
	t.Helper()
	cv, qa := realCV(t), realQA(t)
	r.CV, r.QA = cv, qa
	r.Fallback = &FallbackAnswerer{LLM: llm, CV: cv, QA: qa, Ontology: r.Fallback.Ontology}
}

func TestChooseSchoolNeverSettlesForASimilarName(t *testing.T) {
	stripe := ghOptions(loadGreenhouseItems(t, "stripe_schools.json"))
	cases := []struct {
		name, school string
		opts         []Option
		want         string
	}{
		{"not on the Stripe list: Other", pucpr, stripe, otherSchool},
		{"similar names and no Other", pucpr, textOptions("Pontifical Catholic University of Puerto Rico", "Pontifical College Josephinum"), ""},
		{"same name without the abbreviation", pucpr, textOptions("Pontifical Catholic University of Puerto Rico",
			"Pontifical Catholic University of Paraná", otherSchool), "Pontifical Catholic University of Paraná"},
		{"same name with the abbreviation", pucpr, textOptions("PUCPR", pucpr), pucpr},
		{"the abbreviation alone is not the school", pucpr, textOptions("PUCPR", otherSchool), otherSchool},
		{"another university in Paraná", pucpr, textOptions("Universidade Federal do Paraná (UFPR)", otherSchool), otherSchool},
		{"listed with an abbreviation the CV lacks", "American University of Beirut",
			textOptions("American University of Beirut (AUB)", otherSchool), "American University of Beirut (AUB)"},
		{"another campus is not the school", "BITS Pilani (Goa Campus)", textOptions("BITS Pilani (Hyderabad Campus)", otherSchool), otherSchool},
		{"the institution without the campus", "BITS Pilani (Goa Campus)", textOptions("BITS Pilani (Hyderabad Campus)", "BITS Pilani"), "BITS Pilani"},
	}
	for _, c := range cases {
		got, ok := chooseSchool(c.opts, c.school)
		chosen := ""
		if ok {
			chosen = got.Text
		}
		if chosen != c.want {
			t.Errorf("%s: chooseSchool = %q, want %q", c.name, chosen, c.want)
		}
	}
}

func TestQAMemoryEducationAnswers(t *testing.T) {
	const degreeInProgress = "Bachelor's Degree (in progress, expected July 2028)"
	qa := realQA(t)
	for question, want := range map[string]string{
		"Degree* Degree":                              degreeInProgress,
		"Discipline* Discipline":                      "Computer Science",
		"What is your field of study?":                "Computer Science",
		"Do you have a bachelor's degree?":            "No",
		"Bachelor's degree or equivalent experience?": "Yes",
		"What is your highest degree?":                "High school",
		"Are you currently pursuing a degree?":        "Yes",
		"Expected graduation date of your degree":     "July 2028",
	} {
		if got, _ := qa.Lookup(question); got != want {
			t.Errorf("Lookup(%q) = %q, want %q", question, got, want)
		}
	}
	degrees := ghOptions(loadGreenhouseItems(t, "stripe_degrees.json"))
	if got, ok := ChooseOption(degrees, degreeInProgress); !ok || got.Text != "Bachelor's Degree" {
		t.Errorf("ChooseOption(Stripe degrees, %q) = %q, %v", degreeInProgress, got.Text, ok)
	}
}

func TestClassifyGreenhouseSchool(t *testing.T) {
	for _, c := range []struct {
		f    Field
		want Kind
	}{
		{Field{ElemID: "school--0", Label: "School* School", Type: "text", Combobox: true}, KindSchool},
		{Field{ElemID: "school--1", Label: "School* School", Type: "text", Combobox: true}, KindSchool},
		{Field{Label: "School name", Type: "text", Tag: "input"}, KindUnknown},
		{Field{ElemID: "degree--0", Label: "Degree* Degree", Type: "text", Combobox: true}, KindUnknown},
	} {
		if got := Classify(c.f); got != c.want {
			t.Errorf("Classify(%s %q) = %s, want %s", c.f.ElemID, c.f.Label, got, c.want)
		}
	}
}

func TestPlanAnswersSchoolFromCV(t *testing.T) {
	ef := newStripeEducationForm(t)
	srv := ef.server(t)
	page, _ := openEducationPage(t, srv)
	answer, sentToModel := plannedSchool(t, page)
	if answer == nil || sentToModel {
		t.Fatalf("school planned=%v sentToModel=%v", answer != nil, sentToModel)
	}
	if answer.Kind != KindSchool || answer.Source != "cv" || answer.Value != realInstitution(t) {
		t.Errorf("school answer = %s %s %q", answer.Kind, answer.Source, answer.Value)
	}
}

func TestFillSchoolPicksTheSameNameOrOther(t *testing.T) {
	stripe := loadGreenhouseItems(t, "stripe_schools.json")
	cases := []struct {
		name    string
		schools []ghItem
		want    string
	}{
		{"Stripe list", stripe, otherSchool},
		{"Stripe list plus PUCPR", withSchool(stripe, "Pontifical Catholic University of Paraná"), "Pontifical Catholic University of Paraná"},
		{"Stripe list without Other", withoutSchool(stripe, otherSchool), ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ef := newStripeEducationForm(t)
			ef.schools = c.schools
			srv := ef.server(t)
			page, fields := openEducationPage(t, srv)
			school := fieldByElemID(t, fields, "school--0")
			err := Fill(context.Background(), page, Human{Fast: true}, Answer{Field: school, Kind: KindSchool, Value: pucpr, Source: "cv"}, "")
			got := selectedOption(t, page, "school--0")
			if got != c.want {
				t.Errorf("selected %q (err %v), want %q", got, err, c.want)
			}
			if c.want == "" && !errors.Is(err, errNoOption) {
				t.Errorf("err = %v, want errNoOption", err)
			}
		})
	}
}

func TestPrefilledSchoolIsReplaced(t *testing.T) {
	const wrong = "Pontifical Catholic University of Puerto Rico"
	ef := newStripeEducationForm(t)
	srv := ef.server(t)
	page, _ := openEducationPage(t, srv)
	for _, required := range []bool{true, false} {
		reloadEducationPage(t, page, srv)
		prefillSchool(t, page, wrong, required)
		answer, sentToModel := plannedSchool(t, page)
		if answer == nil || sentToModel {
			t.Fatalf("required=%v: planned=%v sentToModel=%v", required, answer != nil, sentToModel)
		}
		if err := Fill(context.Background(), page, Human{Fast: true}, *answer, ""); err != nil {
			t.Fatal(err)
		}
		if got := selectedOption(t, page, "school--0"); got != otherSchool {
			t.Errorf("required=%v: selected %q, want %q", required, got, otherSchool)
		}
	}
}

func TestStripeEducationApplyFixed(t *testing.T) {
	stripe := loadGreenhouseItems(t, "stripe_schools.json")
	cases := []struct {
		name       string
		schools    []ghItem
		wantStatus job.Status
		wantSchool string
	}{
		{"Stripe list", stripe, job.StatusSubmitted, otherSchool},
		{"Stripe list without Other", withoutSchool(stripe, otherSchool), job.StatusSkippedLowConfidence, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ef := newStripeEducationForm(t)
			ef.schools = c.schools
			srv := ef.server(t)
			r, _, j, _ := newRunner(t, srv, "/gh-edu")
			var seen []string
			useRealProfile(t, r, scriptedLLM{answers: map[string]string{"School": "Pontifical Catholic University of Puerto Rico"}, seen: &seen})
			ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
			defer cancel()
			out := r.Apply(ctx, j)
			ef.mu.Lock()
			defer ef.mu.Unlock()
			if len(seen) != 0 {
				t.Errorf("the model was asked about %v", seen)
			}
			if out.Status != c.wantStatus {
				t.Errorf("status = %s (%s), want %s", out.Status, out.Detail, c.wantStatus)
			}
			if got, _ := ef.submitted["school--0"].(string); got != c.wantSchool {
				t.Errorf("submitted school = %q, want %q", got, c.wantSchool)
			}
			if c.wantStatus == job.StatusSubmitted && ef.submitted["degree--0"] != "Bachelor's Degree" {
				t.Errorf("submitted degree = %v", ef.submitted["degree--0"])
			}
			if c.wantStatus == job.StatusSkippedLowConfidence && !strings.Contains(out.Detail, "School") {
				t.Errorf("detail = %q, want the School field", out.Detail)
			}
		})
	}
}
