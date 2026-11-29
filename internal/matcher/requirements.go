package matcher

import (
	"fmt"
	"strings"

	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/job"
	"github.com/httpepo/kalico/internal/textutil"
)

const unmetRequirementPrefix = "requirement: "

type degreeLevel int

const (
	degreeUnknown degreeLevel = iota
	degreeBachelor
	degreeMaster
	degreeDoctorate
)

var degreeNames = map[degreeLevel]string{
	degreeBachelor:  "bachelor's",
	degreeMaster:    "master's",
	degreeDoctorate: "doctorate",
}

var (
	degreeAliases = map[degreeLevel][]string{
		degreeBachelor:  {"bachelor s", "bachelors", "bachelor degree", "bsc", "b sc", "undergraduate degree"},
		degreeMaster:    {"master s degree", "masters degree", "master degree", "master s in", "masters in", "msc", "m sc", "mba", "graduate degree"},
		degreeDoctorate: {"phd", "ph d", "doctorate", "doctoral degree"},
	}
	degreeAcronyms = map[degreeLevel][]string{
		degreeBachelor: {"bs", "b s", "ba", "b a"},
		degreeMaster:   {"ms", "m s", "ma", "m a", "master s"},
	}
	degreeEquivalence = []string{"equivalent", "or related experience", "or relevant experience"}
	sentenceBreaks    = strings.NewReplacer(". ", "\n", "; ", "\n")
)

// UnmetRequirement reports a mandatory degree or certification of the job
// that master_cv.yaml does not hold. Only the job's requirements section is
// read, and optional lines ("a plus", "preferred") are already dropped.
func UnmetRequirement(j *job.Job, cv *config.MasterCV) (string, bool) {
	text := requirementsSection(j)
	if strings.TrimSpace(text) == "" || cv == nil {
		return "", false
	}
	text = hardLines(text)
	if why := unmetDegree(text, cv); why != "" {
		return unmetRequirementPrefix + why, true
	}
	if why := unmetCredential(text, cv); why != "" {
		return unmetRequirementPrefix + why, true
	}
	return "", false
}

func unmetDegree(text string, cv *config.MasterCV) string {
	held := highestCVDegree(cv)
	if held == degreeUnknown {
		return ""
	}
	for _, sentence := range strings.Split(sentenceBreaks.Replace(text), "\n") {
		padded := textutil.Padded(sentence)
		if _, equivalent := textutil.ContainsAnyPhrase(padded, degreeEquivalence); equivalent {
			continue
		}
		need := lowestDegreeIn(padded)
		if need > held {
			return fmt.Sprintf("the job requires a %s degree; master_cv.yaml's highest is %s", degreeNames[need], degreeNames[held])
		}
	}
	return ""
}

func unmetCredential(text string, cv *config.MasterCV) string {
	held := scanCVCredentials(cv.Certifications)
	for _, c := range scanJobCredentials(text) {
		if !held[c.slug] {
			return fmt.Sprintf("the job requires the %s certification, which is not in master_cv.yaml", c.label)
		}
	}
	return ""
}

func lowestDegreeIn(padded string) degreeLevel {
	mentionsDegree := textutil.ContainsPhrase(padded, "degree")
	for _, level := range []degreeLevel{degreeBachelor, degreeMaster, degreeDoctorate} {
		if _, ok := textutil.ContainsAnyPhrase(padded, degreeAliases[level]); ok {
			return level
		}
		if _, ok := textutil.ContainsAnyPhrase(padded, degreeAcronyms[level]); ok && mentionsDegree {
			return level
		}
	}
	return degreeUnknown
}

func highestCVDegree(cv *config.MasterCV) degreeLevel {
	highest := degreeUnknown
	for _, e := range cv.Education {
		padded := textutil.Padded(e.Degree)
		for _, level := range []degreeLevel{degreeBachelor, degreeMaster, degreeDoctorate} {
			_, alias := textutil.ContainsAnyPhrase(padded, degreeAliases[level])
			_, acronym := textutil.ContainsAnyPhrase(padded, degreeAcronyms[level])
			if (alias || acronym) && level > highest {
				highest = level
			}
		}
	}
	return highest
}
