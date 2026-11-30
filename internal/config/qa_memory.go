package config

import (
	"strings"

	"github.com/httpepo/kalico/internal/textutil"
)

// QAMemory holds deterministic answers to recurring ATS questions.
type QAMemory struct {
	Answers []QAEntry `yaml:"answers"`
}

// QAEntry answers every question that contains one of Patterns
// (case- and accent-insensitive, whole words); with Companies, only on the
// jobs of those companies.
type QAEntry struct {
	Patterns  []string `yaml:"patterns"`
	Companies []string `yaml:"companies"`
	Answer    string   `yaml:"answer"`
}

// LoadQAMemory reads and validates qa_memory.yaml.
func LoadQAMemory(path string) (*QAMemory, error) {
	var q QAMemory
	if err := decodeStrict(path, &q); err != nil {
		return nil, err
	}
	v := &validationErrors{file: QAMemoryFile}
	for i, a := range q.Answers {
		if len(a.Patterns) == 0 {
			v.addf("answers[%d] has no patterns", i)
		}
		if isPlaceholder(a.Answer) {
			v.addf("answers[%d] (%s) still has a placeholder answer %q", i, strings.Join(a.Patterns, " / "), a.Answer)
		}
		for _, c := range a.Companies {
			if textutil.Normalize(c) == "" {
				v.addf("answers[%d] (%s) has an empty company", i, strings.Join(a.Patterns, " / "))
			}
		}
	}
	return &q, v.err()
}

// For returns the answers for a job of company: the entries naming it
// (matched like the patterns), first so they win a tie, then those without
// companies.
func (q *QAMemory) For(company string) *QAMemory {
	if q == nil {
		return nil
	}
	padded := textutil.Padded(company)
	var own, everyone []QAEntry
	for _, a := range q.Answers {
		if len(a.Companies) == 0 {
			everyone = append(everyone, a)
			continue
		}
		if _, ok := textutil.ContainsAnyPhrase(padded, a.Companies); ok {
			a.Companies = nil
			own = append(own, a)
		}
	}
	return &QAMemory{Answers: append(own, everyone...)}
}

// Lookup returns the answer of the entry whose pattern matches the question.
// When several match, the longest pattern wins (most specific). Entries for
// some companies only answer through For.
func (q *QAMemory) Lookup(question string) (string, bool) {
	if q == nil {
		return "", false
	}
	padded := textutil.Padded(question)
	best, bestLen := "", 0
	for _, a := range q.Answers {
		if len(a.Companies) > 0 {
			continue
		}
		for _, p := range a.Patterns {
			if textutil.ContainsPhrase(padded, p) && len(p) > bestLen {
				best, bestLen = a.Answer, len(p)
			}
		}
	}
	return best, bestLen > 0
}
