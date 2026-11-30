package job

import "testing"

func TestParseSalary(t *testing.T) {
	cases := []struct {
		in        string
		countries []string
		want      Salary
		ok        bool
	}{
		{"$200K - $268K", nil, Salary{"USD", 200000, 268000, PerYear}, true},
		{"CA$70K - CA$80K", nil, Salary{"CAD", 70000, 80000, PerYear}, true},
		{"€36K - €46K", nil, Salary{"EUR", 36000, 46000, PerYear}, true},
		{"$134,400 - $220,500", nil, Salary{"USD", 134400, 220500, PerYear}, true},
		{"USD 120000–150000 per-year-salary", nil, Salary{"USD", 120000, 150000, PerYear}, true},
		{"USD 50–70 per-hour-wage", nil, Salary{"USD", 50, 70, PerHour}, true},
		{"EUR 4600–5900 per-month-salary", nil, Salary{"EUR", 4600, 5900, PerMonth}, true},
		{"USD 104000–213000", nil, Salary{"USD", 104000, 213000, PerYear}, true},
		{"$150k-$200k + equity", nil, Salary{"USD", 150000, 200000, PerYear}, true},
		{"$150k-$200k + 15% bonus", nil, Salary{"USD", 150000, 200000, PerYear}, true},
		{"Up to $120,000 per year", nil, Salary{"USD", 0, 120000, PerYear}, true},
		{"From €60,000", nil, Salary{"EUR", 60000, 0, PerYear}, true},
		{"$90,000+", nil, Salary{"USD", 90000, 0, PerYear}, true},
		{"$60/hr", nil, Salary{"USD", 60, 60, PerHour}, true},
		{"R$ 13.000,00", nil, Salary{"BRL", 13000, 13000, PerMonth}, true},
		{"R$ 15.000 a R$ 18.000 por mês", nil, Salary{"BRL", 15000, 18000, PerMonth}, true},
		{"R$ 13 mil - 18 mil", nil, Salary{"BRL", 13000, 18000, PerMonth}, true},
		{"£55,000 - £65,000 per annum", nil, Salary{"GBP", 55000, 65000, PerYear}, true},
		{"$120,000 - $150,000", []string{"CA"}, Salary{"CAD", 120000, 150000, PerYear}, true},
		{"$120,000 - $150,000", []string{"US", "CA"}, Salary{"USD", 120000, 150000, PerYear}, true},
		{"USD 11–11", nil, Salary{}, false},
		{"Competitive", nil, Salary{}, false},
		{"$100,000 - €120,000", nil, Salary{}, false},
		{"$100,000 per year or $50 per hour", nil, Salary{}, false},
		{"$100,000, $120,000 or $140,000", nil, Salary{}, false},
	}
	for _, c := range cases {
		got, ok := ParseSalary(c.in, c.countries)
		if ok != c.ok || (ok && got != c.want) {
			t.Errorf("ParseSalary(%q, %v) = %+v, %v; want %+v, %v", c.in, c.countries, got, ok, c.want, c.ok)
		}
	}
}

func TestAnnualFloorOfTheRange(t *testing.T) {
	cases := []struct {
		s    Salary
		want float64
	}{
		{Salary{"USD", 200000, 268000, PerYear}, 200000},
		{Salary{"BRL", 13000, 18000, PerMonth}, 156000},
		{Salary{"USD", 60, 60, PerHour}, 124800},
		{Salary{"USD", 0, 120000, PerYear}, 120000},
	}
	for _, c := range cases {
		if got := c.s.AnnualLowerBound(); got != c.want {
			t.Errorf("%+v.AnnualLowerBound() = %v, want %v", c.s, got, c.want)
		}
	}
}

func TestSalaryOfPosting(t *testing.T) {
	structured := &Posting{Salary: "$200K - $268K", Description: "Salary: $50,000 per year"}
	if s, ok := SalaryOf(structured); !ok || s.Min != 200000 {
		t.Errorf("the structured salary wins: %+v %v", s, ok)
	}
	labeled := &Posting{Description: "About us\nWe raised $50M last year.\nSalary range:\n$90,000 - $110,000 per year\nBenefits"}
	if s, ok := SalaryOf(labeled); !ok || s != (Salary{"USD", 90000, 110000, PerYear}) {
		t.Errorf("labeled salary line: %+v %v", s, ok)
	}
	brazil := &Posting{Description: "Benefícios\nRemuneração: R$ 12.000,00 a R$ 14.000,00\nVR e VA"}
	if s, ok := SalaryOf(brazil); !ok || s != (Salary{"BRL", 12000, 14000, PerMonth}) {
		t.Errorf("Portuguese label: %+v %v", s, ok)
	}
	unlabeled := &Posting{Description: "We raised $50M and pay $120,000 to the right person."}
	if s, ok := SalaryOf(unlabeled); ok {
		t.Errorf("a number outside a salary label is not a salary: %+v", s)
	}
}

func TestCurrencyIn(t *testing.T) {
	cases := []struct {
		text      string
		countries []string
		want      string
	}{
		{"Please share your expected annual gross base salary in GBP", nil, "GBP"},
		{"Expected salary (£)", nil, "GBP"},
		{"Pretensão salarial (R$)", nil, "BRL"},
		{"Expected salary ($)", []string{"CA"}, "CAD"},
		{"Expected salary in USD or EUR", nil, ""},
		{"Expected salary in CHF", nil, "CHF"},
		{"Expected salary in GBP (we pay in CHF)", nil, ""},
		{"What is your salary expectation?", nil, ""},
	}
	for _, c := range cases {
		got, ok := CurrencyIn(c.text, c.countries)
		if got != c.want || ok != (c.want != "") {
			t.Errorf("CurrencyIn(%q) = %q %v, want %q", c.text, got, ok, c.want)
		}
	}
}

func TestCountryCurrency(t *testing.T) {
	for code, want := range map[string]string{"US": "USD", "GB": "GBP", "IE": "EUR", "PT": "EUR", "CA": "CAD", "BR": "BRL", "CH": ""} {
		if got, ok := CountryCurrency(code); got != want || ok != (want != "") {
			t.Errorf("CountryCurrency(%s) = %q %v, want %q", code, got, ok, want)
		}
	}
}

func TestPeriodIn(t *testing.T) {
	cases := map[string]SalaryPeriod{
		"Please share your expected annual gross base salary in GBP": PerYear,
		"Monthly salary expectation in GBP":                          PerMonth,
		"Expected hourly rate in USD":                                PerHour,
		"Qual a sua pretensão salarial por mês?":                     PerMonth,
		"What is your salary expectation?":                           PeriodUnknown,
	}
	for text, want := range cases {
		got, ok := PeriodIn(text)
		if got != want || ok != (want != PeriodUnknown) {
			t.Errorf("PeriodIn(%q) = %v %v, want %v", text, got, ok, want)
		}
	}
}

func TestAnnualRange(t *testing.T) {
	if lo, hi := (Salary{Currency: "GBP", Min: 4000, Max: 5000, Period: PerMonth}).AnnualRange(); lo != 48000 || hi != 60000 {
		t.Errorf("monthly range = %v %v", lo, hi)
	}
	if lo, hi := (Salary{Currency: "GBP", Min: 100000, Period: PerYear}).AnnualRange(); lo != 100000 || hi != 0 {
		t.Errorf("open range = %v %v", lo, hi)
	}
}
