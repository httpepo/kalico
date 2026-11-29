package job

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/httpepo/kalico/internal/textutil"
)

// SalaryPeriod is the time unit a salary is quoted in.
type SalaryPeriod int

const (
	PeriodUnknown SalaryPeriod = iota
	PerHour
	PerMonth
	PerYear
)

const (
	hoursPerYear  = 2080
	monthsPerYear = 12
	// minAnnualFigure is the smallest amount read as yearly when the text
	// names no period ("$140" alone may be hourly).
	minAnnualFigure = 1000
)

// Salary is a posted pay range. A zero Min or Max is an open bound ("up to",
// "from").
type Salary struct {
	Currency string
	Min, Max float64
	Period   SalaryPeriod
}

// AnnualLowerBound is the lower bound of the range per year (the upper bound
// when only a ceiling is posted).
func (s Salary) AnnualLowerBound() float64 {
	amount := s.Min
	if amount == 0 {
		amount = s.Max
	}
	switch s.Period {
	case PerHour:
		return amount * hoursPerYear
	case PerMonth:
		return amount * monthsPerYear
	}
	return amount
}

var (
	moneyToken = regexp.MustCompile(`(?i)(us\$|ca\$|c\$|a\$|r\$|usd|cad|aud|brl|eur|gbp|€|£|\$)?\s?(\d[\d.,]*\d|\d)\s?(mil|k|m)?\b\s?(usd|cad|aud|brl|eur|gbp)?`)
	currencyOf = map[string]string{"us$": "USD", "usd": "USD", "$": "$", "ca$": "CAD", "c$": "CAD", "cad": "CAD",
		"a$": "AUD", "aud": "AUD", "r$": "BRL", "brl": "BRL", "€": "EUR", "eur": "EUR", "£": "GBP", "gbp": "GBP"}
	scaleOf       = map[string]float64{"k": 1e3, "mil": 1e3, "m": 1e6}
	dollarCountry = map[string]string{"CA": "CAD", "AU": "AUD", "NZ": "NZD", "SG": "SGD", "HK": "HKD"}
	periodWords   = map[SalaryPeriod][]string{
		PerYear:  {"per year", "per annum", "a year", "year", "yr", "annual", "annually", "yearly", "por ano", "ao ano", "anual"},
		PerMonth: {"per month", "a month", "month", "mo", "monthly", "por mes", "ao mes", "mes", "mensal"},
		PerHour:  {"per hour", "an hour", "hour", "hr", "hourly", "por hora"},
	}
	ceilingWords = []string{"up to", "ate"}
	floorWords   = []string{"from", "starting at", "a partir de"}
	salaryLabels = []string{"salary range", "salary", "pay", "compensation", "remuneration", "base salary",
		"faixa salarial", "salario", "remuneracao"}
)

// ParseSalary reads a pay range from a salary field or a labeled salary line.
// countries (ISO 3166-1 alpha-2) resolve a bare "$". Anything ambiguous (two
// currencies, two periods, three amounts, no period on a small figure) is
// refused rather than guessed.
func ParseSalary(text string, countries []string) (Salary, bool) {
	amounts, currency, ok := moneyAmounts(text)
	if !ok {
		return Salary{}, false
	}
	if currency == "$" {
		currency = resolveDollar(countries)
	}
	s := Salary{Currency: currency}
	padded := textutil.Padded(text)
	switch {
	case len(amounts) == 2:
		s.Min, s.Max = min(amounts[0], amounts[1]), max(amounts[0], amounts[1])
	case startsWithAny(padded, ceilingWords):
		s.Max = amounts[0]
	case startsWithAny(padded, floorWords) || strings.HasSuffix(strings.TrimSpace(text), "+"):
		s.Min = amounts[0]
	default:
		s.Min, s.Max = amounts[0], amounts[0]
	}
	period, ok := salaryPeriod(padded, currency, max(s.Min, s.Max))
	if !ok {
		return Salary{}, false
	}
	s.Period = period
	return s, true
}

// SalaryOf returns the posting's structured salary, else the first labeled
// salary line of its description ("Salary: ...", "Remuneração: ...").
func SalaryOf(p *Posting) (Salary, bool) {
	if strings.TrimSpace(p.Salary) != "" {
		return ParseSalary(p.Salary, p.Countries)
	}
	lines := strings.Split(p.Description, "\n")
	for i, line := range lines {
		value, labeled := afterSalaryLabel(line)
		if !labeled {
			continue
		}
		if value == "" {
			value = nextNonEmpty(lines[i+1:])
		}
		if s, ok := ParseSalary(value, p.Countries); ok {
			return s, true
		}
	}
	return Salary{}, false
}

func moneyAmounts(text string) ([]float64, string, bool) {
	var amounts []float64
	currency := ""
	for _, m := range moneyToken.FindAllStringSubmatchIndex(text, -1) {
		if strings.HasPrefix(strings.TrimSpace(text[m[1]:]), "%") {
			continue
		}
		value, ok := parseAmount(text[m[4]:m[5]])
		if !ok {
			return nil, "", false
		}
		if m[6] >= 0 {
			value *= scaleOf[strings.ToLower(text[m[6]:m[7]])]
		}
		for _, g := range [][2]int{{m[2], m[3]}, {m[8], m[9]}} {
			if g[0] < 0 {
				continue
			}
			c := currencyOf[strings.ToLower(text[g[0]:g[1]])]
			if currency != "" && currency != c {
				return nil, "", false
			}
			currency = c
		}
		amounts = append(amounts, value)
	}
	if len(amounts) == 0 || len(amounts) > 2 || currency == "" {
		return nil, "", false
	}
	return amounts, currency, true
}

func parseAmount(s string) (float64, bool) {
	lastDot, lastComma := strings.LastIndex(s, "."), strings.LastIndex(s, ",")
	switch {
	case lastDot >= 0 && lastComma >= 0:
		decimal, thousands := ".", ","
		if lastComma > lastDot {
			decimal, thousands = ",", "."
		}
		s = strings.ReplaceAll(strings.ReplaceAll(s, thousands, ""), decimal, ".")
	case lastComma >= 0:
		s = groupedOrDecimal(s, ",")
	case lastDot >= 0:
		s = groupedOrDecimal(s, ".")
	}
	v, err := strconv.ParseFloat(s, 64)
	return v, err == nil && v > 0
}

func groupedOrDecimal(s, sep string) string {
	parts := strings.Split(s, sep)
	for _, p := range parts[1:] {
		if len(p) != 3 {
			return strings.Replace(s, sep, ".", 1)
		}
	}
	return strings.Join(parts, "")
}

func resolveDollar(countries []string) string {
	resolved := ""
	for _, c := range countries {
		code, ok := dollarCountry[strings.ToUpper(c)]
		if !ok || (resolved != "" && resolved != code) {
			return "USD"
		}
		resolved = code
	}
	if resolved == "" {
		return "USD"
	}
	return resolved
}

func salaryPeriod(padded, currency string, figure float64) (SalaryPeriod, bool) {
	found := PeriodUnknown
	for _, period := range []SalaryPeriod{PerYear, PerMonth, PerHour} {
		if _, ok := textutil.ContainsAnyPhrase(padded, periodWords[period]); !ok {
			continue
		}
		if found != PeriodUnknown {
			return PeriodUnknown, false
		}
		found = period
	}
	switch {
	case found != PeriodUnknown:
		return found, true
	case currency == "BRL":
		return PerMonth, true
	case figure >= minAnnualFigure:
		return PerYear, true
	}
	return PeriodUnknown, false
}

func startsWithAny(padded string, words []string) bool {
	for _, w := range words {
		if strings.HasPrefix(padded, " "+textutil.Normalize(w)+" ") {
			return true
		}
	}
	return false
}

func afterSalaryLabel(line string) (string, bool) {
	label, value, found := strings.Cut(line, ":")
	if !found {
		return "", false
	}
	normalized := textutil.Normalize(label)
	for _, l := range salaryLabels {
		if normalized == l {
			return strings.TrimSpace(value), true
		}
	}
	return "", false
}

func nextNonEmpty(lines []string) string {
	for _, l := range lines {
		if s := strings.TrimSpace(l); s != "" {
			return s
		}
	}
	return ""
}
