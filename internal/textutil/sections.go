package textutil

import "strings"

// SectionKind classifies a block of a job description.
type SectionKind string

const (
	SectionIntro            SectionKind = "intro"
	SectionRequirements     SectionKind = "requirements"
	SectionNiceToHave       SectionKind = "nice_to_have"
	SectionResponsibilities SectionKind = "responsibilities"
	SectionCompany          SectionKind = "company"
	SectionBenefits         SectionKind = "benefits"
	SectionOther            SectionKind = "other"
)

// Section is a heading and the text below it.
type Section struct {
	Kind    SectionKind
	Heading string
	Body    string
}

// headingPatterns are matched against the normalized heading line, longest
// first, so "preferred qualifications" wins over "qualifications".
var headingPatterns = []struct {
	kind     SectionKind
	patterns []string
}{
	{SectionNiceToHave, []string{"nice to have", "nice to haves", "bonus points", "bonus", "preferred qualifications",
		"preferred skills", "preferred", "pluses", "plus", "good to have", "it s a plus", "extra credit", "desirable",
		"would be great", "even better", "diferenciais", "desejavel", "desejaveis", "sera um diferencial"}},
	{SectionRequirements, []string{"requirements", "required qualifications", "minimum qualifications",
		"basic qualifications", "qualifications", "what you ll need", "what you need", "what we re looking for",
		"what we are looking for", "who you are", "about you", "you have", "you ll have", "you bring", "what you bring",
		"must have", "must haves", "required skills", "skills", "your profile", "profile", "your experience",
		"experience", "we expect", "you should have", "key qualifications", "essential", "the ideal candidate",
		"ideal candidate", "who we re looking for", "is this you", "requisitos", "requisitos obrigatorios",
		"o que esperamos", "o que buscamos", "o que procuramos", "qualificacoes", "perfil"}},
	{SectionResponsibilities, []string{"responsibilities", "key responsibilities", "what you ll do", "what you will do",
		"the role", "your role", "in this role", "day to day", "your mission", "about the role", "the opportunity",
		"what you ll be doing", "you will", "atividades", "responsabilidades", "o que voce vai fazer"}},
	{SectionCompany, []string{"about us", "about the company", "who we are", "our company", "company description",
		"our mission", "our story", "sobre nos", "quem somos", "sobre a empresa"}},
	{SectionBenefits, []string{"benefits", "perks", "what we offer", "compensation", "why join us", "why us",
		"our benefits", "salary", "beneficios", "o que oferecemos"}},
}

// ClassifyHeading returns the section kind of a heading line, or "" when the
// line does not look like a heading.
func ClassifyHeading(line string) SectionKind {
	l := strings.TrimSpace(line)
	if l == "" || len(l) > 70 || strings.HasSuffix(l, ".") || strings.HasPrefix(l, "- ") {
		return ""
	}
	n := Normalize(l)
	if n == "" || len(strings.Fields(n)) > 9 {
		return ""
	}
	best, bestLen := SectionKind(""), 0
	for _, hp := range headingPatterns {
		for _, p := range hp.patterns {
			if (n == p || strings.HasPrefix(n, p+" ") || strings.HasSuffix(n, " "+p)) && len(p) > bestLen {
				best, bestLen = hp.kind, len(p)
			}
		}
	}
	if best == "" && strings.HasPrefix(n, "about ") && len(strings.Fields(n)) <= 4 {
		return SectionCompany // "About Acme"
	}
	return best
}

// SplitSections splits plain text (as produced by HTMLToText) into sections
// using heading lines. Text before the first heading is the intro.
func SplitSections(text string) []Section {
	cur := Section{Kind: SectionIntro}
	var out []Section
	var body []string
	flush := func() {
		cur.Body = strings.TrimSpace(strings.Join(body, "\n"))
		if cur.Body != "" || cur.Heading != "" {
			out = append(out, cur)
		}
		body = body[:0]
	}
	for _, line := range strings.Split(text, "\n") {
		if kind := ClassifyHeading(line); kind != "" {
			flush()
			cur = Section{Kind: kind, Heading: strings.TrimSpace(line)}
			continue
		}
		body = append(body, line)
	}
	flush()
	return out
}

// Collect concatenates the bodies of all sections of the given kinds.
func Collect(sections []Section, kinds ...SectionKind) string {
	var parts []string
	for _, s := range sections {
		for _, k := range kinds {
			if s.Kind == k && s.Body != "" {
				parts = append(parts, s.Body)
				break
			}
		}
	}
	return strings.Join(parts, "\n")
}
