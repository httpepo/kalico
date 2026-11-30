package config

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strings"

	"go.yaml.in/yaml/v3"
)

// MasterCV is the immutable single source of truth about the candidate.
type MasterCV struct {
	Personal       Personal     `yaml:"personal"`
	Summary        string       `yaml:"summary"`
	Titles         []string     `yaml:"titles"` // title variants the resume may use
	Skills         []Skill      `yaml:"skills"`
	Experience     []Experience `yaml:"experience"`
	Education      []Education  `yaml:"education"`
	Awards         []string     `yaml:"awards"`
	Volunteering   []Volunteer  `yaml:"volunteering"` // leadership and volunteer roles
	Languages      []Language   `yaml:"languages"`
	Certifications []string     `yaml:"certifications"`
	Projects       []Project    `yaml:"projects"` // published apps and side projects
	// Version is the SHA-256 of the master_cv.yaml bytes this CV was loaded
	// from: a new version reevaluates the jobs rejected for missing skills.
	Version string `yaml:"-"`
}

// Personal holds identity and contact data used on resumes and forms.
type Personal struct {
	FirstName string `yaml:"first_name"`
	LastName  string `yaml:"last_name"`
	Name      string `yaml:"name"`
	Headline  string `yaml:"headline"`
	Email     string `yaml:"email"`
	Phone     string `yaml:"phone"`
	Location  string `yaml:"location"`
	City      string `yaml:"city"`
	Region    string `yaml:"region"`
	Country   string `yaml:"country"`
	Links     Links  `yaml:"links"`
	// YearsOfExperience answers "how many years of experience" questions.
	YearsOfExperience int `yaml:"years_of_experience"`
	// CurrentCompany / CurrentTitle default to the first experience entry.
	CurrentCompany string `yaml:"current_company"`
	CurrentTitle   string `yaml:"current_title"`
}

// Links are rendered as plain text ("GitHub: ...") — never icons.
type Links struct {
	GitHub    string `yaml:"github"`
	LinkedIn  string `yaml:"linkedin"`
	Portfolio string `yaml:"portfolio"`
	Website   string `yaml:"website"`
}

// Skill is a canonical skill name plus synonyms ("SPM" for "Swift Package Manager").
type Skill struct {
	Name    string   `yaml:"name"`
	Aliases []string `yaml:"aliases"`
	Years   float64  `yaml:"years"`
}

// Experience is one position with its bullets.
type Experience struct {
	Company  string   `yaml:"company"`
	Title    string   `yaml:"title"`
	Location string   `yaml:"location"`
	Start    string   `yaml:"start"`
	End      string   `yaml:"end"`
	Bullets  []Bullet `yaml:"bullets"`
}

// Bullet is an achievement line. In YAML it may be a plain string or a
// mapping {text, skills}. ID is assigned at load time ("e0b1") and is what the
// LLM refers to when selecting bullets — it never writes bullet text.
type Bullet struct {
	ID     string   `yaml:"-"`
	Text   string   `yaml:"text"`
	Skills []string `yaml:"skills"`
}

// UnmarshalYAML accepts both "- text" and "- {text: ..., skills: [...]}".
func (b *Bullet) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		b.Text = n.Value
		return nil
	}
	type plain Bullet
	var p plain
	if err := n.Decode(&p); err != nil {
		return err
	}
	*b = Bullet(p)
	return nil
}

// Education is a degree.
type Education struct {
	Institution string `yaml:"institution"`
	Degree      string `yaml:"degree"`
	Start       string `yaml:"start"`
	End         string `yaml:"end"`
}

// Volunteer is a leadership or volunteer role (student government,
// communities, teaching assistance), printed on one line as written.
type Volunteer struct {
	Role         string `yaml:"role"`
	Organization string `yaml:"organization"`
	Start        string `yaml:"start"`
	End          string `yaml:"end"`
}

// Project is a published app or side project, printed with its store link
// and the one line written here.
type Project struct {
	Name      string   `yaml:"name"`
	Role      string   `yaml:"role"` // "Developer", "Contributor"...
	Platforms []string `yaml:"platforms"`
	URL       string   `yaml:"url"`
	Start     string   `yaml:"start"`
	End       string   `yaml:"end"`
	Summary   string   `yaml:"summary"`
	Skills    []string `yaml:"skills"`
}

// Language is a spoken language and level.
type Language struct {
	Name  string `yaml:"name"`
	Level string `yaml:"level"`
}

// LoadMasterCV reads, completes and validates master_cv.yaml.
func LoadMasterCV(path string) (*MasterCV, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cv MasterCV
	if err := decodeStrictData(path, data, &cv); err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	cv.Version = hex.EncodeToString(sum[:])
	cv.complete()
	return &cv, cv.validate()
}

func (cv *MasterCV) complete() {
	p := &cv.Personal
	if p.Name == "" {
		p.Name = strings.TrimSpace(p.FirstName + " " + p.LastName)
	}
	if p.FirstName == "" && p.Name != "" {
		f := strings.Fields(p.Name)
		p.FirstName = f[0]
		if len(f) > 1 {
			p.LastName = strings.Join(f[1:], " ")
		}
	}
	if len(cv.Experience) > 0 {
		if p.CurrentCompany == "" {
			p.CurrentCompany = cv.Experience[0].Company
		}
		if p.CurrentTitle == "" {
			p.CurrentTitle = cv.Experience[0].Title
		}
	}
	if p.Headline == "" && p.CurrentTitle != "" {
		p.Headline = p.CurrentTitle
	}
	if len(cv.Titles) == 0 && p.Headline != "" {
		cv.Titles = []string{p.Headline}
	}
	for i := range cv.Experience {
		for j := range cv.Experience[i].Bullets {
			cv.Experience[i].Bullets[j].ID = fmt.Sprintf("e%db%d", i, j)
		}
	}
}

func (cv *MasterCV) validate() error {
	v := &validationErrors{file: MasterCVFile}
	p := cv.Personal
	if p.Name == "" || p.Name == "Your Name" {
		v.addf("personal.name (or first_name/last_name) must be filled in")
	}
	if p.Email == "" || !strings.Contains(p.Email, "@") || strings.HasSuffix(p.Email, "@example.com") {
		v.addf("personal.email must be a real address")
	}
	if len(cv.Skills) == 0 {
		v.addf("at least one skill is required")
	}
	seen := map[string]bool{}
	for i, s := range cv.Skills {
		key := strings.ToLower(strings.TrimSpace(s.Name))
		if key == "" {
			v.addf("skills[%d].name is empty", i)
		} else if seen[key] {
			v.addf("skill %q is listed twice", s.Name)
		}
		seen[key] = true
	}
	for i, p := range cv.Projects {
		if strings.TrimSpace(p.Name) == "" || strings.TrimSpace(p.Summary) == "" {
			v.addf("projects[%d] needs name and summary", i)
		}
		if p.URL != "" && !strings.HasPrefix(p.URL, "https://") {
			v.addf("projects[%d].url must start with https://", i)
		}
	}
	for i, e := range cv.Experience {
		if e.Company == "" || e.Title == "" {
			v.addf("experience[%d] needs company and title", i)
		}
		for j, b := range e.Bullets {
			if strings.TrimSpace(b.Text) == "" {
				v.addf("experience[%d].bullets[%d] is empty", i, j)
			}
			if hasPlaceholder(b.Text) {
				v.addf("experience[%d].bullets[%d] still has <placeholders>", i, j)
			}
		}
	}
	for i, a := range cv.Awards {
		if strings.TrimSpace(a) == "" {
			v.addf("awards[%d] is empty", i)
		} else if hasPlaceholder(a) {
			v.addf("awards[%d] still has <placeholders>", i)
		}
	}
	for i, r := range cv.Volunteering {
		if r.Role == "" || r.Organization == "" {
			v.addf("volunteering[%d] needs role and organization", i)
		} else if hasPlaceholder(r.Role + r.Organization) {
			v.addf("volunteering[%d] still has <placeholders>", i)
		}
	}
	return v.err()
}

// hasPlaceholder reports template text such as "<feature>" left unfilled.
func hasPlaceholder(s string) bool { return strings.Contains(s, "<") && strings.Contains(s, ">") }

// SkillNames returns the canonical skill names in master CV order.
func (cv *MasterCV) SkillNames() []string {
	out := make([]string, len(cv.Skills))
	for i, s := range cv.Skills {
		out[i] = s.Name
	}
	return out
}

// Bullet looks a bullet up by ID.
func (cv *MasterCV) Bullet(id string) (Bullet, bool) {
	for _, e := range cv.Experience {
		for _, b := range e.Bullets {
			if b.ID == id {
				return b, true
			}
		}
	}
	return Bullet{}, false
}
