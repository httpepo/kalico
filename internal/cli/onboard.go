package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/httpepo/kalico/internal/app"
	"github.com/httpepo/kalico/internal/applicator"
	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/db"
	"github.com/httpepo/kalico/internal/llm"
	"github.com/httpepo/kalico/internal/mail"
	"github.com/httpepo/kalico/internal/matcher"
)

func newOnboardCmd(g *globals) *cobra.Command {
	var checkMail bool
	cmd := &cobra.Command{
		Use:   "onboard",
		Short: "Prepare the local environment (configs, database, dependencies)",
		Long: `Creates the data/ directories, copies the config/*.example.yaml files that do not
exist yet, validates every configuration file, initializes the SQLite database
and checks the external dependencies (Google Chrome, typst, pdftotext, oMLX
and its models, the mailbox). Safe to run again at any time.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runOnboard(cmd, g, checkMail)
		},
	}
	cmd.Flags().BoolVar(&checkMail, "check-mail", false, "log in to the IMAP mailbox to verify the credentials")
	return cmd
}

type checklist struct {
	cmd     *cobra.Command
	pending int
}

func (c *checklist) ok(format string, args ...any) { printf(c.cmd, "  ✓ "+format+"\n", args...) }
func (c *checklist) bad(format string, args ...any) {
	c.pending++
	printf(c.cmd, "  ✗ "+format+"\n", args...)
}
func (c *checklist) info(format string, args ...any) { printf(c.cmd, "  • "+format+"\n", args...) }

func runOnboard(cmd *cobra.Command, g *globals, checkMail bool) error {
	ctx := cmd.Context()
	c := &checklist{cmd: cmd}
	dir := g.configDir

	printf(cmd, "Configuration (%s)\n", dir)
	for _, name := range []string{config.MasterCVFile, config.ProfileRulesFile, config.QAMemoryFile, config.EngineFile} {
		dst := filepath.Join(dir, name)
		src := filepath.Join(dir, strings.TrimSuffix(name, ".yaml")+".example.yaml")
		if fileExists(dst) {
			continue
		}
		data, err := os.ReadFile(src)
		if err != nil {
			c.bad("%s is missing and %s could not be read: %v", name, filepath.Base(src), err)
			continue
		}
		if err := os.WriteFile(dst, data, 0o600); err != nil {
			return err
		}
		c.info("created %s from the example — edit it", dst)
	}
	eng, err := config.LoadEngine(filepath.Join(dir, config.EngineFile))
	if err != nil {
		c.bad("%v", err)
		eng = config.DefaultEngine() // keep checking the rest with the defaults
	} else {
		c.ok("%s", config.EngineFile)
	}
	rulesCfg, err := config.LoadProfileRules(filepath.Join(dir, config.ProfileRulesFile))
	report(c, config.ProfileRulesFile, err)
	cv, err := config.LoadMasterCV(filepath.Join(dir, config.MasterCVFile))
	report(c, config.MasterCVFile, err)
	_, err = config.LoadQAMemory(filepath.Join(dir, config.QAMemoryFile))
	report(c, config.QAMemoryFile, err)

	printf(cmd, "\nData\n")
	if err := app.EnsureDirs(eng.Paths); err != nil {
		return err
	}
	c.ok("directories under %s", eng.Paths.DataDir)
	store, err := db.Open(ctx, eng.Paths.Database)
	if err != nil {
		c.bad("database %s: %v", eng.Paths.Database, err)
	} else {
		defer store.Close()
		c.ok("database %s (schema up to date)", eng.Paths.Database)
		seeds := 0
		for _, src := range []config.ATSSource{eng.Sources.Greenhouse, eng.Sources.Lever, eng.Sources.Ashby, eng.Sources.Workable,
			eng.Sources.SmartRecruiters, eng.Sources.Recruitee, eng.Sources.Personio, eng.Sources.Teamtailor} {
			if src.On() {
				seeds += len(src.Slugs)
			}
		}
		boards, _ := store.BoardCounts(ctx)
		total := 0
		for _, n := range boards {
			total += n
		}
		c.info("%d seed slugs in engine.yaml, %d company boards known (Common Crawl discovery adds more on `collect`)", seeds, total)
		if n, err := store.VisaSponsorCount(ctx); err == nil && n > 0 {
			c.ok("%d H-1B sponsors loaded", n)
		} else if rulesCfg != nil && needsVisa(rulesCfg) {
			c.bad("USCIS H-1B data not loaded: download the CSV from the H-1B Employer Data Hub and run `job-engine sync-visa-db --csv <file>`")
		}
	}
	checkESCO(c, eng.Matching.ESCOSkillsCSV, cv)

	printf(cmd, "\nTools\n")
	checkTool(ctx, c, "typst", []string{"--version"}, "brew install typst")
	checkTool(ctx, c, "pdftotext", []string{"-v"}, "brew install poppler")
	if _, err := exec.LookPath("pandoc"); err == nil {
		checkTool(ctx, c, "pandoc", []string{"--version"}, "")
	} else {
		c.info("pandoc not found: optional, only for forms that refuse PDF resumes (brew install pandoc)")
	}
	if bin := applicator.FindChrome(eng.Browser.ChromePath); bin != "" {
		c.ok("browser %s", bin)
	} else {
		c.info("no local Chrome found: go-rod will download Chromium on first use (or install Google Chrome)")
	}

	printf(cmd, "\nLocal AI (oMLX at %s)\n", eng.LLM.BaseURL)
	client := llm.New(eng.LLM.BaseURL, eng.LLM.ChatModel, eng.LLM.EmbeddingModel, eng.LLM.RerankerModel, 10*time.Second)
	client.APIKey = eng.LLM.APIKey
	models, err := client.Models(ctx)
	var apiErr *llm.APIError
	switch {
	case errors.As(err, &apiErr):
		c.bad("oMLX refused the request: %v", err)
	case err != nil:
		c.bad("oMLX not reachable: %v (open oMLX.app, or brew install jundot/omlx/omlx)", err)
	default:
		ready := true
		for _, m := range []string{eng.LLM.ChatModel, eng.LLM.EmbeddingModel, eng.LLM.RerankerModel} {
			switch {
			case m == "":
			case slices.Contains(models, m):
				c.ok("model %s", m)
			default:
				c.bad("model %s missing: download it in oMLX (%s/admin)", m, eng.LLM.BaseURL)
				ready = false
			}
		}
		if ready {
			printf(cmd, "    loading the models to read their memory...\n")
			client.HTTP.Timeout = 10 * time.Minute // a first load reads the weights from disk
			if err := client.Warm(ctx); err != nil {
				c.bad("could not load the models: %v", err)
			} else if mem, err := client.Memory(ctx); err != nil {
				c.info("no memory report (GET /v1/models/status is an oMLX extension): %v", err)
			} else {
				reportMemory(c, mem, eng.LLM)
			}
		}
	}

	printf(cmd, "\nMailbox\n")
	if !eng.Mail.Configured() {
		c.bad("mail.* not configured in engine.yaml: needed for e-mail applications and Greenhouse security codes")
	} else if pw, err := eng.Mail.Password(ctx); err != nil {
		c.bad("%v", err)
	} else if checkMail {
		mc := &mail.Client{Cfg: mail.Config{Address: eng.Mail.Address, Username: eng.Mail.Username, Password: pw,
			IMAPHost: eng.Mail.IMAPHost, IMAPPort: eng.Mail.IMAPPort}}
		if err := mc.CheckIMAP(ctx); err != nil {
			c.bad("IMAP login failed: %v", err)
		} else {
			c.ok("IMAP login as %s", eng.Mail.Username)
		}
	} else {
		c.ok("%s (password found; use --check-mail to test the login)", eng.Mail.Address)
	}

	printf(cmd, "\n")
	if c.pending == 0 {
		printf(cmd, "Ready. Next: job-engine collect && job-engine match, then job-engine apply --dry-run.\n")
		if cv != nil {
			printf(cmd, "Applying as %s <%s>.\n", cv.Personal.Name, cv.Personal.Email)
		}
		return nil
	}
	printf(cmd, "%d item(s) need attention (✗ above). Run `job-engine onboard` again after fixing them.\n", c.pending)
	return nil
}

// minContext is the context window the auditor prompt needs: the CV and the
// posting take about 5k tokens, plus room for the answer.
const minContext = 8192

// reportMemory prints what the engine's models take in oMLX against its
// memory ceiling, and flags a chat context window too small for the auditor.
func reportMemory(c *checklist, mem llm.Memory, l config.LLM) {
	for _, m := range mem.Models {
		if m.ID != l.ChatModel && m.ID != l.EmbeddingModel && m.ID != l.RerankerModel {
			continue
		}
		window := "context window not reported"
		if m.ContextWindow > 0 {
			window = fmt.Sprintf("%d-token context", m.ContextWindow)
		}
		c.info("%s: %.1f GB, %s", m.ID, float64(m.Bytes)/(1<<30), window)
		if m.ID == l.ChatModel && m.ContextWindow > 0 && m.ContextWindow < minContext {
			c.bad("%s has a %d-token context window and the auditor prompt needs %d: raise it in the oMLX model settings",
				m.ID, m.ContextWindow, minContext)
		}
	}
	if mem.CeilingBytes > 0 {
		c.ok("oMLX holds %.1f GB of its %.1f GB memory ceiling", float64(mem.UsedBytes)/(1<<30), float64(mem.CeilingBytes)/(1<<30))
	}
}

// checkESCO reports the optional ESCO v1.2.1 taxonomy (documentation §3).
func checkESCO(c *checklist, path string, cv *config.MasterCV) {
	switch {
	case path == "":
		c.info("ESCO taxonomy not configured (optional): set matching.esco_skills_csv")
	case !fileExists(path):
		c.info("ESCO taxonomy missing at %s (optional): esco.ec.europa.eu → Download → version \"ESCO dataset - v1.2.1\", "+
			"content \"classification\", language \"en\", file type \"csv\"; unzip and copy skills_en.csv there", path)
	default:
		n, err := matcher.NewOntology(cv).LoadESCO(path)
		if err != nil {
			c.bad("ESCO taxonomy %s: %v", path, err)
			return
		}
		c.ok("ESCO taxonomy: %d synonyms added from %s", n, path)
	}
}

func report(c *checklist, name string, err error) {
	if err != nil {
		c.bad("%v", err)
		return
	}
	c.ok("%s", name)
}

func needsVisa(r *config.ProfileRules) bool {
	for _, city := range r.WorkplaceRules.OnsiteOrHybrid.Allowed {
		if city.RequireVisaSponsorship && city.VisaCheckMode != config.VisaMentionOnly {
			return true
		}
	}
	return false
}

func checkTool(ctx context.Context, c *checklist, bin string, args []string, hint string) {
	path, err := exec.LookPath(bin)
	if err != nil {
		c.bad("%s not found: %s", bin, hint)
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.Run()
	line := strings.TrimSpace(strings.SplitN(out.String(), "\n", 2)[0])
	c.ok("%s (%s)", bin, line)
}
