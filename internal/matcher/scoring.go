package matcher

import (
	"math"
	"sort"
	"strings"

	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/job"
	"github.com/httpepo/kalico/internal/textutil"
)

// Tversky computes the asymmetric Tversky index
//
//	T(C, R) = |C∩R| / (|C∩R| + α|C\R| + β|R\C|)
//
// with C the candidate skills and R the job requirements. With α = 0.1 and
// β = 0.9 extra candidate skills barely matter while missing requirements
// weigh heavily.
func Tversky(c, r map[string]bool, alpha, beta float64) float64 {
	inter, cOnly, rOnly := 0.0, 0.0, 0.0
	for s := range c {
		if r[s] {
			inter++
		} else {
			cOnly++
		}
	}
	for s := range r {
		if !c[s] {
			rOnly++
		}
	}
	den := inter + alpha*cOnly + beta*rOnly
	if den == 0 {
		return 0
	}
	return inter / den
}

// Coverage is the weighted share of required skills the candidate has.
// It is 1 when the posting names no recognizable requirement.
func Coverage(c map[string]bool, weights map[string]float64) (float64, []string) {
	total, got := 0.0, 0.0
	var missing []string
	for s, w := range weights {
		total += w
		if c[s] {
			got += w
		} else {
			missing = append(missing, s)
		}
	}
	sort.Strings(missing)
	if total == 0 {
		return 1, nil
	}
	return got / total, missing
}

// softMarkers flag optional requirements ("a plus", "nice to have").
var softMarkers = []string{"plus", "bonus", "nice to have", "nice to haves", "preferred", "ideally", "familiarity",
	"exposure to", "would be great", "desirable", "is an advantage", "advantageous", "not required", "optional",
	"diferencial", "desejavel"}

// hardLines keeps the lines of text that do not read as optional.
func hardLines(text string) string {
	var keep []string
	for _, line := range strings.Split(text, "\n") {
		if _, soft := textutil.ContainsAnyPhrase(textutil.Padded(line), softMarkers); !soft {
			keep = append(keep, line)
		}
	}
	return strings.Join(keep, "\n")
}

// mustHaveText returns the text holding the job's mandatory requirements:
// the structured requirements, else the requirements sections, else the
// whole description minus optional/company/benefits content.
func mustHaveText(j *job.Job) string {
	if req := requirementsSection(j); req != "" {
		return hardLines(req)
	}
	sections := textutil.SplitSections(j.Description)
	return hardLines(textutil.Collect(sections, textutil.SectionIntro, textutil.SectionResponsibilities, textutil.SectionOther))
}

// requirementsSection returns the structured requirements, else the
// requirements sections of the description ("" when there are none).
func requirementsSection(j *job.Job) string {
	if strings.TrimSpace(j.Requirements) != "" {
		return j.Requirements
	}
	return textutil.Collect(textutil.SplitSections(j.Description), textutil.SectionRequirements)
}

// Requirements extracts the weighted required skills of a job: skills in the
// title weigh 2, skills in the must-have text weigh 1.
func Requirements(o *Ontology, j *job.Job) map[string]float64 {
	w := map[string]float64{}
	for s := range o.Extract(mustHaveText(j)) {
		w[s] = 1
	}
	for s := range o.Extract(j.Title) {
		w[s] = 2
	}
	return w
}

// CandidateSkills is C: declared skills (canonicalized) plus every known skill
// mentioned in the CV's headline, titles, summary and bullets — all of it
// already in master_cv.yaml.
func CandidateSkills(o *Ontology, cv *config.MasterCV) map[string]bool {
	c := map[string]bool{}
	for _, s := range cv.Skills {
		if canon, ok := o.Canonical(s.Name); ok {
			c[canon] = true
		} else {
			c[s.Name] = true
		}
	}
	var b strings.Builder
	b.WriteString(cv.Personal.Headline + "\n" + strings.Join(cv.Titles, "\n") + "\n" + cv.Summary + "\n")
	for _, e := range cv.Experience {
		b.WriteString(e.Title + "\n")
		for _, bl := range e.Bullets {
			b.WriteString(bl.Text + "\n" + strings.Join(bl.Skills, ", ") + "\n")
		}
	}
	for s := range o.Extract(b.String()) {
		c[s] = true
	}
	for _, pair := range equivalentSkills {
		if c[pair[0]] || c[pair[1]] {
			c[pair[0]], c[pair[1]] = true, true
		}
	}
	return c
}

// equivalentSkills are distinct skills that satisfy each other in matching
// (documentation §3: AppKit <-> macOS). Pure spelling variants such as
// SPM / Swift Package Manager are synonyms of one skill in the vocabulary.
var equivalentSkills = [][2]string{{"AppKit", "macOS"}}

// NegativeGate rejects jobs whose title or mandatory requirements demand a
// stack the candidate does not have (React Native, Flutter, Kotlin...).
func NegativeGate(o *Ontology, j *job.Job, candidate map[string]bool, terms []string) (string, bool) {
	title := o.Set(j.Title)
	must := o.Set(mustHaveText(j))
	tPadded, mPadded := textutil.Padded(j.Title), textutil.Padded(mustHaveText(j))
	for _, term := range terms {
		canon, ok := o.Canonical(term)
		if !ok {
			canon = term
		}
		if candidate[canon] {
			continue
		}
		if title[canon] || textutil.ContainsPhrase(tPadded, term) {
			return negativeGatePrefix + "the title requires " + term, true
		}
		if must[canon] || textutil.ContainsPhrase(mPadded, term) {
			return negativeGatePrefix + "the requirements demand " + term, true
		}
	}
	return "", false
}

// --- BM25F ------------------------------------------------------------------

type fieldDoc struct {
	tf  [4]map[string]int
	len [4]float64
}

// BM25F scores jobs against the query terms with per-field weights (title,
// requirements, body, company description) and length normalization.
func BM25F(jobs []*job.Job, query []string, w config.BM25FSettings) []float64 {
	weights := [4]float64{w.TitleWeight, w.RequirementsWeight, w.BodyWeight, w.CompanyWeight}
	docs := make([]fieldDoc, len(jobs))
	var avg [4]float64
	df := map[string]int{}
	for i, j := range jobs {
		req := mustHaveText(j)
		fields := [4]string{j.Title, req, j.Description, j.CompanyInfo}
		seen := map[string]bool{}
		for f, text := range fields {
			words := textutil.Words(text)
			docs[i].tf[f] = map[string]int{}
			for _, t := range words {
				docs[i].tf[f][t]++
				seen[t] = true
			}
			docs[i].len[f] = float64(len(words))
			avg[f] += float64(len(words))
		}
		for t := range seen {
			df[t]++
		}
	}
	n := float64(len(jobs))
	for f := range avg {
		if n > 0 {
			avg[f] /= n
		}
		if avg[f] == 0 {
			avg[f] = 1
		}
	}
	terms := map[string]bool{}
	for _, q := range query {
		for _, t := range textutil.Words(q) {
			terms[t] = true
		}
	}
	scores := make([]float64, len(jobs))
	for i := range docs {
		for t := range terms {
			if df[t] == 0 {
				continue
			}
			tf := 0.0
			for f := 0; f < 4; f++ {
				if c := docs[i].tf[f][t]; c > 0 {
					tf += weights[f] * float64(c) / (1 - w.B + w.B*docs[i].len[f]/avg[f])
				}
			}
			idf := math.Log(1 + (n-float64(df[t])+0.5)/(float64(df[t])+0.5))
			scores[i] += idf * tf / (w.K1 + tf)
		}
	}
	return scores
}

// Ranks converts scores into 1-based ranks (higher score = rank 1).
func Ranks(scores []float64) []int {
	idx := make([]int, len(scores))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool { return scores[idx[a]] > scores[idx[b]] })
	ranks := make([]int, len(scores))
	for r, i := range idx {
		ranks[i] = r + 1
	}
	return ranks
}

// RRF fuses rankings with Reciprocal Rank Fusion: Σ 1/(k + rank).
func RRF(k float64, rankings ...[]int) []float64 {
	if len(rankings) == 0 {
		return nil
	}
	out := make([]float64, len(rankings[0]))
	for _, r := range rankings {
		for i, rank := range r {
			out[i] += 1 / (k + float64(rank))
		}
	}
	return out
}

// Cosine similarity of two vectors.
func Cosine(a, b []float32) float64 {
	if len(a) != len(b) || len(a) == 0 {
		return 0
	}
	var dot, na, nb float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		na += float64(a[i]) * float64(a[i])
		nb += float64(b[i]) * float64(b[i])
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}
