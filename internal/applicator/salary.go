package applicator

import (
	"fmt"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/geo"
	"github.com/httpepo/kalico/internal/job"
	"github.com/httpepo/kalico/internal/textutil"
)

// Salary expectations come from profile_rules.yaml salary_floor only (Pedro,
// 29/11/2026): the Proton form got "48,000 GBP per year" from the model while
// the floor was GBP 70,000.
const sourceSalaryFloor = "salary_floor"

var (
	salaryExpectationPhrases = []string{"salary expectation", "salary expectations", "expected salary", "desired salary",
		"compensation expectation", "compensation expectations", "expected compensation", "desired compensation",
		"salary requirement", "salary requirements", "pay expectation", "pay expectations", "expected pay", "desired pay",
		"expected base salary", "expected annual", "expected gross", "expected hourly rate", "expected rate"}
	portugueseSalaryPhrases = []string{"pretensao salarial", "pretensoes salariais", "expectativa salarial",
		"expectativas salariais", "salario pretendido", "remuneracao pretendida", "expectativa de remuneracao",
		"expectativa de salario"}
	// salaryLabels are whole labels that ask for the expectation by themselves.
	salaryLabels = []string{"salary", "compensation", "desired pay", "salario", "remuneracao", "pretensao"}
	// salaryWords mark any field about pay, checked by the guard.
	salaryWords = []string{"salary", "salaries", "compensation", "remuneration", "pay", "wage", "wages", "salario",
		"salarios", "remuneracao", "pretensao"}
	bareNumber     = regexp.MustCompile(`^\s*\d[\d.,]*\s*$`)
	englishUnit    = map[job.SalaryPeriod]string{job.PerYear: "per year", job.PerMonth: "per month", job.PerHour: "per hour"}
	portugueseUnit = map[job.SalaryPeriod]string{job.PerYear: "por ano", job.PerMonth: "por mês", job.PerHour: "por hora"}
)

func isSalaryExpectation(f Field, padded string) bool {
	_, en := textutil.ContainsAnyPhrase(padded, salaryExpectationPhrases)
	_, pt := textutil.ContainsAnyPhrase(padded, portugueseSalaryPhrases)
	return en || pt || slices.Contains(salaryLabels, textutil.Normalize(fieldName(f)))
}

func isSalaryField(f Field) bool {
	_, ok := textutil.ContainsAnyPhrase(textutil.Padded(questionText(f)), salaryWords)
	return ok
}

func questionText(f Field) string {
	return strings.TrimSpace(f.Label + " " + f.Group + " " + f.Placeholder)
}

func isPortuguese(question string) bool {
	padded := textutil.Padded(question)
	_, phrase := textutil.ContainsAnyPhrase(padded, portugueseSalaryPhrases)
	_, word := textutil.ContainsAnyPhrase(padded, []string{"salario", "remuneracao", "pretensao", "mensal", "por mes"})
	return phrase || word
}

// salaryContext answers the salary questions of one job.
type salaryContext struct {
	floor config.SalaryFloor
	job   *job.Job
}

// salaryAnswer is what a salary expectation field receives.
type salaryAnswer struct {
	Value     string
	Workplace string // "remote" or "onsite", the floor used
}

func skipSalary(format string, args ...any) error {
	return errSkip{Check{job.StatusSkippedLowConfidence, fmt.Sprintf(format, args...)}}
}

// region is the rule that accepted the job, or its workplace for jobs
// stored without one; hybrid counts as on-site, as in the salary filter.
func (s salaryContext) region() string {
	switch {
	case s.job.Region != "":
		return s.job.Region
	case s.job.Workplace == job.Remote:
		return "remote"
	}
	return "onsite"
}

func (s salaryContext) workplace() string {
	if strings.HasPrefix(s.region(), "remote") {
		return "remote"
	}
	return "onsite"
}

func (s salaryContext) countries() []string {
	info := geo.Parse(s.job.AllLocations(), s.job.Countries)
	codes := make([]string, 0, len(info.Countries))
	for c := range info.Countries {
		codes = append(codes, c)
	}
	sort.Strings(codes)
	return codes
}

// currency is the one the question names (options included), else the
// posting's salary currency, else the job country's. Never converted.
func (s salaryContext) currency(f Field) (string, bool) {
	text := questionText(f)
	for _, o := range f.Options {
		text += " " + o.Text
	}
	if c, ok := job.CurrencyIn(text, s.countries()); ok {
		return c, true
	}
	if posted, ok := job.SalaryOf(&s.job.Posting); ok {
		return posted.Currency, true
	}
	return s.countryCurrency()
}

func (s salaryContext) countryCurrency() (string, bool) {
	if _, label, ok := strings.Cut(s.job.Region, ":"); ok {
		if c, ok := job.CountryCurrency(geo.CountryCode(label)); ok {
			return c, true
		}
	}
	found := ""
	for _, code := range s.countries() {
		c, ok := job.CountryCurrency(code)
		if !ok || (found != "" && found != c) {
			return "", false
		}
		found = c
	}
	return found, found != ""
}

// postedStart is the start of the posting's range per year in currency (0
// when the posting has none, or only a ceiling).
func (s salaryContext) postedStart(currency string) float64 {
	posted, ok := job.SalaryOf(&s.job.Posting)
	if !ok || posted.Currency != currency || posted.Min <= 0 {
		return 0
	}
	start, _ := posted.AnnualRange()
	return start
}

// period is the one the question names; otherwise monthly for Portuguese
// questions and BRL (salaries are quoted per month in Brazil, as ParseSalary
// already assumes), yearly for the rest.
func (s salaryContext) period(f Field, currency string) job.SalaryPeriod {
	question := questionText(f)
	if p, ok := job.PeriodIn(question); ok {
		return p
	}
	if isPortuguese(question) || currency == "BRL" {
		return job.PerMonth
	}
	return job.PerYear
}

// answer builds the expectation for a salary field: the greater of the floor
// and the posted range start, in the field's currency and period.
func (s salaryContext) answer(f Field) (salaryAnswer, error) {
	name := fieldName(f)
	currency, ok := s.currency(f)
	if !ok {
		return salaryAnswer{}, skipSalary("%q: no currency to answer in (the question, the posting and the job country name none)", name)
	}
	floor, ok := s.floor.For(s.region(), currency)
	if !ok {
		return salaryAnswer{}, skipSalary("%q: no salary floor for %s in profile_rules.yaml", name, currency)
	}
	annual := max(floor, s.postedStart(currency))
	if isChoice(f) {
		o, ok := salaryOption(f.Options, currency, annual, s.countries())
		if !ok {
			return salaryAnswer{}, skipSalary("%q: every option is below the floor of %s %.0f/year", name, currency, annual)
		}
		return salaryAnswer{Value: o.Text, Workplace: s.workplace()}, nil
	}
	period := s.period(f, currency)
	amount := math.Ceil(job.PerPeriod(annual, period))
	if f.Type == "number" {
		return salaryAnswer{Value: strconv.FormatFloat(amount, 'f', 0, 64), Workplace: s.workplace()}, nil
	}
	return salaryAnswer{Value: formatSalary(currency, amount, period, isPortuguese(questionText(f))), Workplace: s.workplace()}, nil
}

// salaryOption picks the option whose range contains annual, else the
// lowest range above it. Options without an amount in currency are ignored.
func salaryOption(opts []Option, currency string, annual float64, countries []string) (Option, bool) {
	var above Option
	aboveStart := math.Inf(1)
	for _, o := range opts {
		r, ok := job.ParseSalary(o.Text, countries)
		if !ok {
			r, ok = job.ParseSalary(currency+" "+o.Text, countries)
		}
		if !ok || r.Currency != currency {
			continue
		}
		lo, hi := r.AnnualRange()
		if lo <= annual && (hi == 0 || annual <= hi) {
			return o, true
		}
		if lo > annual && lo < aboveStart {
			above, aboveStart = o, lo
		}
	}
	return above, !math.IsInf(aboveStart, 1)
}

func formatSalary(currency string, amount float64, period job.SalaryPeriod, portuguese bool) string {
	if !portuguese {
		return fmt.Sprintf("%s %s+ %s", currency, groupDigits(amount, ","), englishUnit[period])
	}
	symbol := currency
	if currency == "BRL" {
		symbol = "R$"
	}
	return fmt.Sprintf("%s %s+ %s", symbol, groupDigits(amount, "."), portugueseUnit[period])
}

func groupDigits(amount float64, sep string) string {
	digits := strconv.FormatFloat(amount, 'f', 0, 64)
	var b strings.Builder
	for i, d := range digits {
		if i > 0 && (len(digits)-i)%3 == 0 {
			b.WriteString(sep)
		}
		b.WriteRune(d)
	}
	return b.String()
}

// guard refuses the answers that would ask for less than the floor: any
// field about pay, whoever answered it (salary_floor, qa_memory.yaml, the
// model). A typed amount must start at the floor; a chosen range only has to
// reach it, since the candidate cannot pick a figure inside it. It returns
// why ("" = every salary answer is fine).
func (s salaryContext) guard(answers []Answer) string {
	for _, a := range answers {
		if !isSalaryField(a.Field) {
			continue
		}
		asked, ok := s.amountOf(a)
		if !ok {
			continue
		}
		floor, ok := s.floor.For(s.region(), asked.Currency)
		if !ok {
			continue
		}
		got := asked.AnnualLowerBound()
		if lo, hi := asked.AnnualRange(); isChoice(a.Field) && lo > 0 {
			got = max(lo, hi)
		}
		if got < floor {
			return fmt.Sprintf("%q: salary answer %s %.0f/year is below the %s floor of %s %.0f/year",
				fieldName(a.Field), asked.Currency, got, s.workplace(), asked.Currency, floor)
		}
	}
	return ""
}

func isChoice(f Field) bool {
	return hasChoices(f) || (f.Combobox && len(f.Options) > 0)
}

// amountOf reads the amount of an answer; a bare number takes the field's
// currency and period.
func (s salaryContext) amountOf(a Answer) (job.Salary, bool) {
	if asked, ok := job.ParseSalary(a.Value, s.countries()); ok {
		return asked, true
	}
	if !bareNumber.MatchString(a.Value) {
		return job.Salary{}, false
	}
	currency, ok := s.currency(a.Field)
	if !ok {
		return job.Salary{}, false
	}
	return job.ParseSalary(currency+" "+strings.TrimSpace(a.Value)+" "+englishUnit[s.period(a.Field, currency)], s.countries())
}
