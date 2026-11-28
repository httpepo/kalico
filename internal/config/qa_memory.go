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
// (case- and accent-insensitive, whole words).
type QAEntry struct {
	Patterns []string `yaml:"patterns"`
	Answer   string   `yaml:"answer"`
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
	}
	return &q, v.err()
}

// Lookup returns the answer of the entry whose pattern matches the question.
// When several match, the longest pattern wins (most specific).
func (q *QAMemory) Lookup(question string) (string, bool) {
	if q == nil {
		return "", false
	}
	padded := textutil.Padded(question)
	best, bestLen := "", 0
	for _, a := range q.Answers {
		for _, p := range a.Patterns {
			if textutil.ContainsPhrase(padded, p) && len(p) > bestLen {
				best, bestLen = a.Answer, len(p)
			}
		}
	}
	return best, bestLen > 0
}
