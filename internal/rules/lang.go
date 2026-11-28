package rules

import (
	"strings"
	"sync"

	"github.com/pemistahl/lingua-go"
)

// Lingua detects the language of job descriptions offline with lingua-go.
// Besides English and Portuguese it knows the main European languages, so a
// German or French posting is recognized as such instead of being forced into
// en/pt. Models load lazily on first use.
type Lingua struct {
	once     sync.Once
	detector lingua.LanguageDetector
}

func (l *Lingua) init() {
	l.detector = lingua.NewLanguageDetectorBuilder().
		FromLanguages(lingua.English, lingua.Portuguese, lingua.Spanish, lingua.German, lingua.French,
			lingua.Italian, lingua.Dutch, lingua.Polish, lingua.Swedish, lingua.Danish).
		WithLowAccuracyMode().
		Build()
}

// Detect returns the ISO 639-1 code ("en", "pt", ...) or "" when unsure.
func (l *Lingua) Detect(text string) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	l.once.Do(l.init)
	lang, ok := l.detector.DetectLanguageOf(text)
	if !ok {
		return ""
	}
	return strings.ToLower(lang.IsoCode639_1().String())
}
