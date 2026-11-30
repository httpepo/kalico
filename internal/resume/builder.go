package resume

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/job"
	"github.com/httpepo/kalico/internal/matcher"
	"github.com/httpepo/kalico/internal/textutil"
)

// MaxPDFBytes is the documented size ceiling for uploaded resumes.
const MaxPDFBytes = 2_500_000

// Builder compiles one tailored, ATS-proof PDF per job.
type Builder struct {
	CV           *config.MasterCV
	Ontology     *matcher.Ontology
	LLM          matcher.TwoStepLLM // nil = deterministic tailoring only
	TemplatePath string
	OutDir       string
	TypstBin     string // default "typst"
	PdftotextBin string // default "pdftotext"
	Paper        string // "a4" (default) or "us-letter"
	Log          *slog.Logger
	// MaxProjects is how many projects, the closest to the job, a resume
	// shows (engine.yaml resume.max_projects); 0 shows them all.
	MaxProjects int
	// IgnoredGaps are the job skills never reported as missing
	// (profile_rules.yaml ignored_gaps).
	IgnoredGaps []string
}

// Data is what the Typst template reads from data.json.
type Data struct {
	Name           string       `json:"name"`
	Headline       string       `json:"headline"`
	Contact        Contact      `json:"contact"`
	Summary        string       `json:"summary"`
	Skills         []string     `json:"skills"`
	Experience     []Experience `json:"experience"`
	Education      []Education  `json:"education"`
	Awards         []string     `json:"awards"`
	Volunteering   []Volunteer  `json:"volunteering"`
	Languages      []string     `json:"languages"`
	Certifications []string     `json:"certifications"`
	Projects       []Project    `json:"projects"`
	Paper          string       `json:"paper"`
}

// Project is one rendered project: a published app with its store link.
type Project struct {
	Name      string `json:"name"`
	Role      string `json:"role"`
	Platforms string `json:"platforms"`
	URL       string `json:"url"`
	Dates     string `json:"dates"`
	Summary   string `json:"summary"`
}

// Contact is rendered as plain text ("Email: ..."), never icons.
type Contact struct {
	Email     string `json:"email"`
	Phone     string `json:"phone"`
	Location  string `json:"location"`
	LinkedIn  string `json:"linkedin"`
	GitHub    string `json:"github"`
	Portfolio string `json:"portfolio"`
}

// Experience is one rendered position.
type Experience struct {
	Title    string   `json:"title"`
	Company  string   `json:"company"`
	Location string   `json:"location"`
	Dates    string   `json:"dates"`
	Bullets  []string `json:"bullets"`
}

// Volunteer is one rendered leadership or volunteer role.
type Volunteer struct {
	Role         string `json:"role"`
	Organization string `json:"organization"`
	Dates        string `json:"dates"`
}

// Education is one rendered degree.
type Education struct {
	Degree      string `json:"degree"`
	Institution string `json:"institution"`
	Dates       string `json:"dates"`
}

// Build tailors, compiles and validates the resume of a job and returns the
// PDF path (data/resumes/<company>_<title>.pdf).
func (b *Builder) Build(ctx context.Context, j *job.Job, v *matcher.Verdict) (string, error) {
	var proposal *Tailoring
	if b.LLM != nil {
		p, err := propose(ctx, b.LLM, b.CV, j)
		if err != nil {
			b.logger().Warn("tailoring model failed, using deterministic tailoring", "job", j.ID, "err", err)
		} else {
			proposal = p
		}
	}
	sel := tailor{cv: b.CV, ont: b.Ontology, ignored: b.IgnoredGaps}.apply(j, proposal)
	data := b.render(sel, j)
	pdf, err := b.Compile(ctx, data)
	if err != nil {
		return "", err
	}
	text, err := b.validated(ctx, pdf, data)
	if err != nil {
		return "", err
	}
	notes := sel.Notes
	for _, k := range missingKeywords(text, data.Skills) {
		notes = append(notes, fmt.Sprintf("job keyword %q is not extractable from the PDF", k))
	}
	for _, n := range notes {
		b.logger().Info("tailoring corrected", "job", j.ID, "note", n)
	}
	if v != nil {
		v.ResumeNotes = append(v.ResumeNotes, notes...)
		v.ResumeCV = b.CV.Version
	}
	if err := os.MkdirAll(b.OutDir, 0o755); err != nil {
		return "", err
	}
	dst := uniquePath(filepath.Join(b.OutDir, FileName(j.Company, j.Title)))
	if err := os.WriteFile(dst, pdf, 0o644); err != nil {
		return "", err
	}
	return dst, nil
}

func (b *Builder) logger() *slog.Logger {
	if b.Log == nil {
		return slog.Default()
	}
	return b.Log
}

var unsafeChars = regexp.MustCompile(`[^A-Za-z0-9]+`)

// FileName builds "<Company>_<Title>.pdf" with filesystem-safe characters.
func FileName(company, title string) string {
	clean := func(s string) string {
		s = strings.Trim(unsafeChars.ReplaceAllString(textutil.Fold(s), "_"), "_")
		return textutil.Truncate(orEmpty(s, "x"), 60)
	}
	return strings.TrimSuffix(clean(company)+"_"+clean(title), "…") + ".pdf"
}

func uniquePath(p string) string {
	if _, err := os.Stat(p); errors.Is(err, os.ErrNotExist) {
		return p
	}
	ext := filepath.Ext(p)
	for i := 2; ; i++ {
		c := fmt.Sprintf("%s_%d%s", strings.TrimSuffix(p, ext), i, ext)
		if _, err := os.Stat(c); errors.Is(err, os.ErrNotExist) {
			return c
		}
	}
}

// DisplaySkill mirrors acronyms next to full names:
// "Swift Package Manager (SPM)".
// DisplaySkillFor shows a skill with the alias the job uses, if any
// ("Swift Concurrency (async/await)"), else as DisplaySkill does.
func DisplaySkillFor(s config.Skill, jobPadded string) string {
	for _, a := range s.Aliases {
		if textutil.ContainsPhrase(jobPadded, a) {
			return s.Name + " (" + a + ")"
		}
	}
	return DisplaySkill(s)
}

// DisplaySkill shows a skill with its upper-case acronym, if it has one.
func DisplaySkill(s config.Skill) string {
	for _, a := range s.Aliases {
		if len(a) >= 2 && len(a) <= 6 && strings.ToUpper(a) == a && !strings.ContainsAny(a, " /") {
			return s.Name + " (" + a + ")"
		}
	}
	return s.Name
}

// projectDates shows when a project was published, and when it ended only
// if it did: "– present" would claim ongoing work on every published app.
func projectDates(start, end string) string {
	if end == "" {
		return start
	}
	return dates(start, end)
}

func (b *Builder) render(sel Selection, j *job.Job) Data {
	cv := b.CV
	p := cv.Personal
	d := Data{
		Name: p.Name, Headline: sel.Title, Summary: sel.Summary, Paper: orEmpty(b.Paper, "a4"),
		Contact: Contact{Email: p.Email, Phone: p.Phone, Location: p.Location, LinkedIn: p.Links.LinkedIn,
			GitHub: p.Links.GitHub, Portfolio: orEmpty(p.Links.Portfolio, p.Links.Website)},
		Awards: cv.Awards, Certifications: cv.Certifications,
	}
	skills := map[string]config.Skill{}
	for _, s := range cv.Skills {
		skills[s.Name] = s
	}
	jobPadded := textutil.Padded(j.Title + "\n" + j.Requirements + "\n" + j.Description)
	for _, name := range sel.Skills {
		d.Skills = append(d.Skills, DisplaySkillFor(skills[name], jobPadded))
	}
	for i, p := range sel.Projects {
		if b.MaxProjects > 0 && i == b.MaxProjects {
			break
		}
		d.Projects = append(d.Projects, Project{Name: p.Name, Role: p.Role, Platforms: strings.Join(p.Platforms, ", "),
			URL: p.URL, Dates: projectDates(p.Start, p.End), Summary: p.Summary})
	}
	for i, e := range cv.Experience {
		x := Experience{Title: e.Title, Company: e.Company, Location: e.Location, Dates: dates(e.Start, e.End)}
		if i < len(sel.Bullets) {
			for _, bl := range sel.Bullets[i] {
				x.Bullets = append(x.Bullets, bl.Text)
			}
		}
		d.Experience = append(d.Experience, x)
	}
	for _, e := range cv.Education {
		d.Education = append(d.Education, Education{Degree: e.Degree, Institution: e.Institution, Dates: dates(e.Start, e.End)})
	}
	for _, r := range cv.Volunteering {
		d.Volunteering = append(d.Volunteering, Volunteer{Role: r.Role, Organization: r.Organization, Dates: dates(r.Start, r.End)})
	}
	for _, l := range cv.Languages {
		d.Languages = append(d.Languages, strings.TrimSpace(l.Name+" ("+l.Level+")"))
	}
	// The template expects arrays, never null.
	for _, s := range []*[]string{&d.Skills, &d.Awards, &d.Languages, &d.Certifications} {
		if *s == nil {
			*s = []string{}
		}
	}
	if d.Experience == nil {
		d.Experience = []Experience{}
	}
	if d.Education == nil {
		d.Education = []Education{}
	}
	if d.Volunteering == nil {
		d.Volunteering = []Volunteer{}
	}
	if d.Projects == nil {
		d.Projects = []Project{}
	}
	for i := range d.Experience {
		if d.Experience[i].Bullets == nil {
			d.Experience[i].Bullets = []string{}
		}
	}
	return d
}

func dates(start, end string) string {
	switch {
	case start == "" && end == "":
		return ""
	case start == "":
		return end
	case end == "":
		return start + " – present"
	}
	return start + " – " + end
}

// Compile runs the typst CLI on a private copy of the template next to
// data.json and returns the PDF bytes.
func (b *Builder) Compile(ctx context.Context, data Data) ([]byte, error) {
	tmpl, err := os.ReadFile(b.TemplatePath)
	if err != nil {
		return nil, fmt.Errorf("resume template: %w", err)
	}
	return b.compile(ctx, tmpl, data)
}

// letterTemplate lays out the cover letter. Its text comes from data.json, so
// nothing the model wrote is read as Typst markup.
const letterTemplate = `#let data = json("data.json")
#set page(paper: data.paper, margin: (x: 2.2cm, y: 2cm))
#set text(font: ("Helvetica Neue", "Helvetica", "Arial", "Liberation Sans", "DejaVu Sans"), size: 11pt, lang: "en")
#set par(leading: 0.7em, spacing: 1.2em)
#text(size: 16pt, weight: "bold", data.name)
#linebreak()
#text(size: 9.5pt, data.contact)
#v(1.4em)
#for paragraph in data.paragraphs {
  par(paragraph.join(linebreak()))
}
`

// letterData is what letterTemplate reads.
type letterData struct {
	Name       string     `json:"name"`
	Contact    string     `json:"contact"`
	Paragraphs [][]string `json:"paragraphs"`
	Paper      string     `json:"paper"`
}

// CoverLetterPDF lays out a cover letter under the candidate's name and
// contact line.
func (b *Builder) CoverLetterPDF(ctx context.Context, body string) ([]byte, error) {
	p := b.CV.Personal
	var contact []string
	for _, c := range []string{p.Email, p.Phone, p.Location, p.Links.LinkedIn} {
		if strings.TrimSpace(c) != "" {
			contact = append(contact, c)
		}
	}
	var paragraphs [][]string
	for _, block := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n\n") {
		var lines []string
		for _, l := range strings.Split(block, "\n") {
			if l = strings.TrimSpace(l); l != "" {
				lines = append(lines, l)
			}
		}
		if len(lines) > 0 {
			paragraphs = append(paragraphs, lines)
		}
	}
	return b.compile(ctx, []byte(letterTemplate), letterData{Name: p.Name, Contact: strings.Join(contact, " · "),
		Paragraphs: paragraphs, Paper: orEmpty(b.Paper, "a4")})
}

// compile runs typst on source with data as data.json in a private
// directory and returns the PDF bytes.
func (b *Builder) compile(ctx context.Context, source []byte, data any) ([]byte, error) {
	dir, err := os.MkdirTemp("", "kalico-resume-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	raw, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, "data.json"), raw, 0o600); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(dir, "main.typ"), source, 0o600); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, orEmpty(b.TypstBin, "typst"), "compile", "main.typ", "resume.pdf")
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return nil, fmt.Errorf("typst not found: install it with `brew install typst`")
		}
		return nil, fmt.Errorf("typst compile: %v: %s", err, textutil.Truncate(stderr.String(), 800))
	}
	return os.ReadFile(filepath.Join(dir, "resume.pdf"))
}

// Validate checks the ATS guarantees: size under 2.5 MB and fully
// extractable text (pdftotext) containing the name, the e-mail and the skills.
func (b *Builder) Validate(ctx context.Context, pdf []byte, data Data) error {
	_, err := b.validated(ctx, pdf, data)
	return err
}

// missingKeywords returns the listed skills that pdftotext could not find in
// text.
func missingKeywords(text string, skills []string) []string {
	padded := textutil.Padded(text)
	var out []string
	for _, s := range skills {
		if !textutil.ContainsPhrase(padded, s) {
			out = append(out, s)
		}
	}
	return out
}

// validated runs the Validate checks and returns the PDF text.
func (b *Builder) validated(ctx context.Context, pdf []byte, data Data) (string, error) {
	if len(pdf) == 0 {
		return "", errors.New("resume: empty PDF")
	}
	if len(pdf) > MaxPDFBytes {
		return "", fmt.Errorf("resume: PDF is %d bytes, above the 2.5 MB limit", len(pdf))
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, orEmpty(b.PdftotextBin, "pdftotext"), "-layout", "-", "-")
	cmd.Stdin = bytes.NewReader(pdf)
	out, err := cmd.Output()
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return "", fmt.Errorf("pdftotext not found: install poppler with `brew install poppler`")
		}
		return "", fmt.Errorf("pdftotext: %w", err)
	}
	text := textutil.Padded(string(out))
	var missing []string
	for _, want := range []string{data.Name, data.Contact.Email} {
		if want != "" && !strings.Contains(strings.ReplaceAll(text, " ", ""), strings.ReplaceAll(textutil.Normalize(want), " ", "")) {
			missing = append(missing, want)
		}
	}
	found := 0
	for _, s := range data.Skills {
		if textutil.ContainsPhrase(text, s) {
			found++
		}
	}
	if len(data.Skills) > 0 && float64(found)/float64(len(data.Skills)) < 0.9 {
		missing = append(missing, fmt.Sprintf("%d of %d skills", len(data.Skills)-found, len(data.Skills)))
	}
	if len(missing) > 0 {
		return "", fmt.Errorf("resume: text not extractable by ATS parsers (missing %s)", strings.Join(missing, ", "))
	}
	return string(out), nil
}
