package resume

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/job"
	"github.com/httpepo/kalico/internal/matcher"
	"github.com/httpepo/kalico/internal/textutil"
)

// Tailoring is the LLM's proposal for the top third of the resume. It only
// references content of master_cv.yaml: a title variant, skill names and
// bullet IDs. The summary is the only free text and is validated.
type Tailoring struct {
	Title       string   `json:"title"`
	Summary     string   `json:"summary"`
	SkillsOrder []string `json:"skills_order"`
	Experience  []struct {
		Index     int      `json:"index"`
		BulletIDs []string `json:"bullet_ids"`
	} `json:"experience"`
}

var tailoringSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "title": {"type": "string"},
    "summary": {"type": "string"},
    "skills_order": {"type": "array", "items": {"type": "string"}},
    "experience": {"type": "array", "items": {"type": "object",
      "properties": {"index": {"type": "integer"}, "bullet_ids": {"type": "array", "items": {"type": "string"}}},
      "required": ["index", "bullet_ids"]}}
  },
  "required": ["title", "summary", "skills_order", "experience"]
}`)

const tailorSystem = `You tailor resumes for ATS systems without ever inventing anything. You may only choose a
title from the allowed list, reorder the listed skills, pick existing bullets by their IDs, and write a
two-line summary using only facts present in the profile.`

// propose asks the model for a tailoring (two-step pattern).
func propose(ctx context.Context, model matcher.TwoStepLLM, cv *config.MasterCV, j *job.Job) (*Tailoring, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "ALLOWED TITLES: %s\n", strings.Join(cv.Titles, " | "))
	fmt.Fprintf(&b, "SKILLS: %s\n", strings.Join(cv.SkillNames(), ", "))
	fmt.Fprintf(&b, "CURRENT SUMMARY: %s\n", strings.TrimSpace(cv.Summary))
	for i, e := range cv.Experience {
		fmt.Fprintf(&b, "EXPERIENCE %d: %s at %s\n", i, e.Title, e.Company)
		for _, bl := range e.Bullets {
			fmt.Fprintf(&b, "  [%s] %s\n", bl.ID, bl.Text)
		}
	}
	prompt := b.String() + "\nJOB:\nTitle: " + j.Title + "\nCompany: " + j.Company + "\nRequirements:\n" +
		textutil.Truncate(orEmpty(j.Requirements, j.Description), 3000) + `

Plan the tailoring in plain text:
1. Which allowed title fits best.
2. A summary of at most two lines that mirrors the job's vocabulary using only facts above
   (no new technologies, numbers or employers).
3. The skills ordered by relevance to the job (only names from SKILLS).
4. For each experience index, the most relevant bullet IDs in order (only IDs shown above, at most 6).`
	var t Tailoring
	if _, err := model.TwoStep(ctx, tailorSystem, prompt, tailoringSchema, &t); err != nil {
		return nil, err
	}
	return &t, nil
}

func orEmpty(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}

// Selection is the validated tailoring applied to the master CV.
type Selection struct {
	Title   string
	Summary string
	Skills  []string // master CV names, reordered (none dropped)
	Bullets [][]config.Bullet
	Notes   []string // what the validation corrected
}

var numberRe = regexp.MustCompile(`\d+(?:[.,]\d+)?`)

// apply validates a proposal against master_cv.yaml. Anything that is not
// already in the CV is discarded and replaced by the original content.
func apply(cv *config.MasterCV, ont *matcher.Ontology, j *job.Job, t *Tailoring) Selection {
	sel := Selection{Title: cv.Titles[0], Summary: strings.TrimSpace(cv.Summary)}
	jobSkills := ont.Set(j.Title + "\n" + j.Requirements + "\n" + j.Description)
	if t == nil {
		t = &Tailoring{}
		sel.Notes = append(sel.Notes, "deterministic tailoring (no model output)")
	}
	// Title: one of the allowed variants.
	for _, title := range cv.Titles {
		if strings.EqualFold(strings.TrimSpace(t.Title), title) {
			sel.Title = title
		}
	}
	if t.Title != "" && sel.Title != t.Title && !strings.EqualFold(sel.Title, t.Title) {
		sel.Notes = append(sel.Notes, fmt.Sprintf("title %q is not an allowed variant", t.Title))
	}
	// Summary: at most ~2 lines, only technologies and numbers present in the CV.
	if s := strings.TrimSpace(t.Summary); s != "" {
		if why := checkSummary(cv, ont, s); why == "" {
			sel.Summary = s
		} else {
			sel.Notes = append(sel.Notes, "summary rejected: "+why)
		}
	}
	// Skills: proposed order first, the rest after — never dropped, never added.
	byName := map[string]string{}
	for _, s := range cv.Skills {
		byName[strings.ToLower(s.Name)] = s.Name
		if c, ok := ont.Canonical(s.Name); ok {
			key := strings.ToLower(c)
			if _, taken := byName[key]; !taken {
				byName[key] = s.Name
			}
		}
		for _, a := range s.Aliases {
			byName[strings.ToLower(a)] = s.Name
		}
	}
	seen := map[string]bool{}
	for _, name := range t.SkillsOrder {
		if n, ok := byName[strings.ToLower(strings.TrimSpace(name))]; ok && !seen[n] {
			sel.Skills = append(sel.Skills, n)
			seen[n] = true
		}
	}
	if len(t.SkillsOrder) == 0 {
		sel.Skills = relevanceOrder(cv, ont, jobSkills)
	} else {
		for _, s := range cv.Skills {
			if !seen[s.Name] {
				sel.Skills = append(sel.Skills, s.Name)
			}
		}
	}
	// Bullets: existing IDs of the same experience; at least three kept.
	proposed := map[int][]string{}
	for _, e := range t.Experience {
		proposed[e.Index] = e.BulletIDs
	}
	for i, e := range cv.Experience {
		var chosen []config.Bullet
		used := map[string]bool{}
		for _, id := range proposed[i] {
			for _, bl := range e.Bullets {
				if bl.ID == id && !used[id] && len(chosen) < 6 {
					chosen = append(chosen, bl)
					used[id] = true
				}
			}
		}
		if len(proposed[i]) == 0 {
			chosen = rankBullets(e.Bullets, ont, jobSkills)
			if len(chosen) > 6 {
				chosen = chosen[:6]
			}
		}
		for _, bl := range e.Bullets {
			if len(chosen) >= min(3, len(e.Bullets)) {
				break
			}
			if !used[bl.ID] && !contains(chosen, bl.ID) {
				chosen = append(chosen, bl)
			}
		}
		sel.Bullets = append(sel.Bullets, chosen)
	}
	return sel
}

func contains(list []config.Bullet, id string) bool {
	for _, b := range list {
		if b.ID == id {
			return true
		}
	}
	return false
}

// checkSummary enforces the deterministic rules on the rewritten summary.
func checkSummary(cv *config.MasterCV, ont *matcher.Ontology, s string) string {
	if len([]rune(s)) > 330 {
		return "longer than two lines"
	}
	cand := matcher.CandidateSkills(ont, cv)
	for skill := range ont.Extract(s) {
		if !cand[skill] {
			return "mentions " + skill + ", which is not in master_cv.yaml"
		}
	}
	var corpus strings.Builder
	corpus.WriteString(cv.Summary)
	fmt.Fprintf(&corpus, " %d ", cv.Personal.YearsOfExperience)
	for _, e := range cv.Experience {
		corpus.WriteString(" " + e.Start + " " + e.End)
		for _, b := range e.Bullets {
			corpus.WriteString(" " + b.Text)
		}
	}
	for _, s := range cv.Skills {
		fmt.Fprintf(&corpus, " %g ", s.Years)
	}
	known := corpus.String()
	for _, n := range numberRe.FindAllString(s, -1) {
		if !strings.Contains(known, n) {
			return "uses the number " + n + ", which is not in master_cv.yaml"
		}
	}
	return ""
}

// relevanceOrder puts the CV skills the job mentions first.
func relevanceOrder(cv *config.MasterCV, ont *matcher.Ontology, jobSkills map[string]bool) []string {
	type ranked struct {
		name string
		hit  bool
		pos  int
	}
	var list []ranked
	for i, s := range cv.Skills {
		hit := jobSkills[s.Name]
		if c, ok := ont.Canonical(s.Name); ok && jobSkills[c] {
			hit = true
		}
		list = append(list, ranked{s.Name, hit, i})
	}
	sort.SliceStable(list, func(a, b int) bool { return list[a].hit && !list[b].hit })
	out := make([]string, len(list))
	for i, r := range list {
		out[i] = r.name
	}
	return out
}

// rankBullets orders bullets by how many job skills they mention.
func rankBullets(bullets []config.Bullet, ont *matcher.Ontology, jobSkills map[string]bool) []config.Bullet {
	score := func(b config.Bullet) int {
		n := 0
		for s := range ont.Extract(b.Text + " " + strings.Join(b.Skills, ", ")) {
			if jobSkills[s] {
				n++
			}
		}
		return n
	}
	out := append([]config.Bullet(nil), bullets...)
	sort.SliceStable(out, func(a, b int) bool { return score(out[a]) > score(out[b]) })
	return out
}
