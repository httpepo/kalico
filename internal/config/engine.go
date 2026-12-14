package config

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"strings"
	"time"
)

// Engine mirrors config/engine.yaml. Every field has a default taken from the
// documentation, so the file is optional.
type Engine struct {
	Paths       Paths       `yaml:"paths"`
	Sources     Sources     `yaml:"sources"`
	LLM         LLM         `yaml:"llm"`
	Mail        Mail        `yaml:"mail"`
	Browser     Browser     `yaml:"browser"`
	Matching    Matching    `yaml:"matching"`
	Application Application `yaml:"application"`
	Alerts      Alerts      `yaml:"alerts"`
	Resume      Resume      `yaml:"resume"`
}

// Resume shapes the tailored resume.
type Resume struct {
	// MaxProjects is how many master CV projects, the closest to the job,
	// each resume shows.
	MaxProjects int `yaml:"max_projects"`
}

// Pedro, 29/11/2026: three projects per resume.
const resumeMaxProjects = 3

// Alerts tell the candidate what happened without reading logs: one e-mail
// (and a macOS banner) per application sent and per problem.
type Alerts struct {
	// Email sends alerts to To (default: mail.address) when the mailbox is
	// configured; `email: false` turns them off.
	Email *bool  `yaml:"email"`
	To    string `yaml:"to"`
	// MacNotification shows a Notification Center banner (default on).
	MacNotification *bool `yaml:"mac_notification"`
	// RepeatMinutes: the same problem is reported at most this often.
	RepeatMinutes int `yaml:"repeat_minutes"`
}

// EmailOn reports whether e-mail alerts are enabled (default true).
func (a Alerts) EmailOn() bool { return a.Email == nil || *a.Email }

// MacOn reports whether macOS banners are enabled (default true).
func (a Alerts) MacOn() bool { return a.MacNotification == nil || *a.MacNotification }

// Paths are relative to the working directory (the project root).
type Paths struct {
	DataDir        string `yaml:"data_dir"`
	Database       string `yaml:"database"`
	ResumesDir     string `yaml:"resumes_dir"`
	BrowserProfile string `yaml:"browser_profile"`
	LogsDir        string `yaml:"logs_dir"`
	Template       string `yaml:"template"`
}

// Sources configures the collectors.
type Sources struct {
	Concurrency    int    `yaml:"concurrency"`
	TimeoutSeconds int    `yaml:"timeout_seconds"`
	UserAgent      string `yaml:"user_agent"`
	// MaxBoardsPerCycle bounds the company boards polled per collect run.
	MaxBoardsPerCycle int `yaml:"max_boards_per_cycle"`
	// ColdPollHours is how often boards without a relevant posting in the
	// last 30 days are polled; "hot" boards are polled every cycle.
	ColdPollHours int `yaml:"cold_poll_hours"`
	// RateLimitCooldownMinutes is how long a source whose host answered 429
	// is left alone, across restarts and forced runs.
	RateLimitCooldownMinutes int `yaml:"rate_limit_cooldown_minutes"`

	Greenhouse      ATSSource `yaml:"greenhouse"`
	Lever           ATSSource `yaml:"lever"`
	Ashby           ATSSource `yaml:"ashby"`
	Workable        ATSSource `yaml:"workable"`
	SmartRecruiters ATSSource `yaml:"smartrecruiters"`
	Recruitee       ATSSource `yaml:"recruitee"`
	Personio        ATSSource `yaml:"personio"`
	Teamtailor      ATSSource `yaml:"teamtailor"`

	Himalayas      BoardSource `yaml:"himalayas"`
	RemoteOK       BoardSource `yaml:"remoteok"`
	Jobicy         BoardSource `yaml:"jobicy"`
	Arbeitnow      BoardSource `yaml:"arbeitnow"`
	WorkingNomads  BoardSource `yaml:"workingnomads"`
	WeWorkRemotely BoardSource `yaml:"weworkremotely"`
	HackerNews     BoardSource `yaml:"hackernews"`
	Remotive       BoardSource `yaml:"remotive"`

	Discovery Discovery `yaml:"discovery"`
}

// ATSSource is a per-company ATS (one request per company slug).
type ATSSource struct {
	Enabled       *bool    `yaml:"enabled"`
	Slugs         []string `yaml:"slugs"`
	RatePerSecond float64  `yaml:"rate_per_second"`
	// MaxBoardsPerCycle, when set, caps the boards of this ATS per collect
	// run (never above sources.max_boards_per_cycle) and reads them in
	// rotation: least recently polled first, hot or not.
	MaxBoardsPerCycle int `yaml:"max_boards_per_cycle"`
	// MinIntervalMinutes is the least time between two runs of this ATS, so
	// a daemon restarting mid-interval does not poll its boards again.
	MinIntervalMinutes int `yaml:"min_interval_minutes"`
}

// On reports whether the source is enabled (default true).
func (s ATSSource) On() bool { return s.Enabled == nil || *s.Enabled }

// Workable's public widget API refused most requests (HTTP 429) for hours
// after five cycles of 600 boards at 5 req/s, while about 120 boards per
// cycle had run for ten hours without a refusal.
const (
	workableBoardsPerCycle = 100
	workableRatePerSecond  = 0.5
)

// A binary or config change restarts the 30-minute cycle at once: 25 minutes
// between ATS runs keeps that restart off the boards just polled. On
// 2026-11-29 a restart 10 minutes after a Workable run got a 429, and Workable
// refused requests for hours after the 28/11 block.
const (
	atsMinIntervalMinutes    = 25
	rateLimitCooldownMinutes = 240
)

// BoardsPerCycle is how many boards of the ATS one collect run polls.
func (s Sources) BoardsPerCycle(a ATSSource) int {
	if a.MaxBoardsPerCycle > 0 && a.MaxBoardsPerCycle < s.MaxBoardsPerCycle {
		return a.MaxBoardsPerCycle
	}
	return s.MaxBoardsPerCycle
}

// ATS returns the settings of the ATS source named as in engine.yaml.
func (s Sources) ATS(name string) (ATSSource, bool) {
	switch name {
	case "greenhouse":
		return s.Greenhouse, true
	case "lever":
		return s.Lever, true
	case "ashby":
		return s.Ashby, true
	case "workable":
		return s.Workable, true
	case "smartrecruiters":
		return s.SmartRecruiters, true
	case "recruitee":
		return s.Recruitee, true
	case "personio":
		return s.Personio, true
	case "teamtailor":
		return s.Teamtailor, true
	}
	return ATSSource{}, false
}

// Board returns the settings of the job board source named as in engine.yaml.
func (s Sources) Board(name string) (BoardSource, bool) {
	switch name {
	case "himalayas":
		return s.Himalayas, true
	case "remoteok":
		return s.RemoteOK, true
	case "jobicy":
		return s.Jobicy, true
	case "arbeitnow":
		return s.Arbeitnow, true
	case "workingnomads":
		return s.WorkingNomads, true
	case "weworkremotely":
		return s.WeWorkRemotely, true
	case "hackernews":
		return s.HackerNews, true
	case "remotive":
		return s.Remotive, true
	}
	return BoardSource{}, false
}

// BoardSource is an aggregated remote job board.
type BoardSource struct {
	Enabled            *bool    `yaml:"enabled"`
	MinIntervalMinutes int      `yaml:"min_interval_minutes"`
	Queries            []string `yaml:"queries"`
	Feeds              []string `yaml:"feeds"`
	MaxPages           int      `yaml:"max_pages"`
	RatePerSecond      float64  `yaml:"rate_per_second"`
}

// On reports whether the source is enabled (default true).
func (s BoardSource) On() bool { return s.Enabled == nil || *s.Enabled }

// Discovery finds new company slugs in the Common Crawl index.
type Discovery struct {
	Enabled            *bool `yaml:"enabled"`
	IntervalDays       int   `yaml:"interval_days"`
	MaxPagesPerPattern int   `yaml:"max_pages_per_pattern"`
}

// On reports whether discovery is enabled (default true).
func (d Discovery) On() bool { return d.Enabled == nil || *d.Enabled }

// LLM configures the local oMLX server, reached through its OpenAI API. oMLX
// owns the context window and the memory its models take.
type LLM struct {
	BaseURL        string `yaml:"base_url"`
	EmbeddingModel string `yaml:"embedding_model"`
	ChatModel      string `yaml:"chat_model"`
	// RerankerModel is an optional cross-encoder served by the same oMLX,
	// such as bge-reranker-v2-m3 (stage 4). Empty skips reranking.
	RerankerModel  string `yaml:"reranker_model"`
	TimeoutSeconds int    `yaml:"timeout_seconds"`
	// The API key is never stored in YAML: APIKeyEnv names an environment
	// variable and APIKeyCommand prints the key (e.g. the macOS Keychain
	// `security` tool). With neither, requests carry no key.
	APIKeyEnv     string `yaml:"api_key_env"`
	APIKeyCommand string `yaml:"api_key_command"`
}

// APIKey resolves the oMLX key from the environment variable or by running
// APIKeyCommand. It returns "" when neither is set.
func (l LLM) APIKey(ctx context.Context) (string, error) {
	return secret(ctx, l.APIKeyEnv, l.APIKeyCommand, "llm.api_key_command")
}

// Mail configures the dedicated mailbox (never the personal one).
type Mail struct {
	Address         string `yaml:"address"`
	FromName        string `yaml:"from_name"`
	Username        string `yaml:"username"`
	IMAPHost        string `yaml:"imap_host"`
	IMAPPort        int    `yaml:"imap_port"`
	SMTPHost        string `yaml:"smtp_host"`
	SMTPPort        int    `yaml:"smtp_port"`
	PasswordEnv     string `yaml:"password_env"`
	PasswordCommand string `yaml:"password_command"`
}

// Configured reports whether enough settings exist to use the mailbox.
func (m Mail) Configured() bool {
	return m.Address != "" && m.IMAPHost != "" && m.SMTPHost != "" &&
		!strings.HasSuffix(m.Address, "@example.com")
}

// Password resolves the app password from the environment variable or by
// running PasswordCommand (e.g. the macOS Keychain `security` tool). It is
// never stored in YAML.
func (m Mail) Password(ctx context.Context) (string, error) {
	p, err := secret(ctx, m.PasswordEnv, m.PasswordCommand, "mail.password_command")
	if err == nil && p == "" {
		err = fmt.Errorf("mail password not found: set $%s or mail.password_command", m.PasswordEnv)
	}
	return p, err
}

// secret reads a credential from the environment variable env or, when that
// is empty, from the output of command; setting names command in errors.
func secret(ctx context.Context, env, command, setting string) (string, error) {
	if env != "" {
		if v := os.Getenv(env); v != "" {
			return v, nil
		}
	}
	if command == "" {
		return "", nil
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/bin/sh", "-c", command).Output()
	if err != nil {
		return "", fmt.Errorf("%s: %w", setting, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// Browser configures go-rod.
type Browser struct {
	ChromePath string `yaml:"chrome_path"` // empty = auto-detect
	Headless   *bool  `yaml:"headless"`
}

// IsHeadless defaults to true.
func (b Browser) IsHeadless() bool { return b.Headless == nil || *b.Headless }

// Matching holds the constants of the matching funnel (documentation §3).
type Matching struct {
	DedupJaccard       float64       `yaml:"dedup_jaccard"`
	TverskyAlpha       float64       `yaml:"tversky_alpha"`
	TverskyBeta        float64       `yaml:"tversky_beta"`
	MinTversky         float64       `yaml:"min_tversky"`
	MinCoverage        float64       `yaml:"min_must_have_coverage"`
	RRFK               float64       `yaml:"rrf_k"`
	FreshBoost         float64       `yaml:"fresh_boost"`
	RerankTop          int           `yaml:"rerank_top"`
	Finalists          int           `yaml:"finalists"`
	MinAuditConfidence float64       `yaml:"min_audit_confidence"`
	BM25F              BM25FSettings `yaml:"bm25f"`
	ESCOSkillsCSV      string        `yaml:"esco_skills_csv"`
}

// BM25FSettings are the per-field weights and BM25 parameters.
type BM25FSettings struct {
	TitleWeight        float64 `yaml:"title_weight"`
	RequirementsWeight float64 `yaml:"requirements_weight"`
	BodyWeight         float64 `yaml:"body_weight"`
	CompanyWeight      float64 `yaml:"company_weight"`
	K1                 float64 `yaml:"k1"`
	B                  float64 `yaml:"b"`
}

// Application holds the applicator constants (documentation §6–§8).
type Application struct {
	MaxPerDay            int     `yaml:"max_per_day"`
	MinIntervalMinutes   int     `yaml:"min_interval_minutes"`
	MaxIntervalMinutes   int     `yaml:"max_interval_minutes"`
	CooldownDays         int     `yaml:"company_cooldown_days"`
	MaxAgeHours          float64 `yaml:"max_age_hours"`
	KeystrokeMinMs       int     `yaml:"keystroke_min_ms"`
	KeystrokeMaxMs       int     `yaml:"keystroke_max_ms"`
	MinAnswerConfidence  float64 `yaml:"min_answer_confidence"`
	MaxRequiredTextareas int     `yaml:"max_required_textareas"`
	BreakerThreshold     int     `yaml:"breaker_threshold"`
	BreakerCooldownHours int     `yaml:"breaker_cooldown_hours"`
	CodeTimeoutSeconds   int     `yaml:"code_timeout_seconds"`
	CodePollSeconds      int     `yaml:"code_poll_seconds"`
	PageTimeoutSeconds   int     `yaml:"page_timeout_seconds"`
	// KeepAwake keeps the Mac from sleeping while the apply daemon runs and
	// the Mac is on power (caffeinate -s), so the launchd schedule is not
	// skipped while nobody uses it. Default on; on battery it sleeps as usual.
	KeepAwake *bool `yaml:"keep_awake"`
}

// KeepAwakeOn reports whether the daemon keeps the Mac awake on power.
func (a Application) KeepAwakeOn() bool { return a.KeepAwake == nil || *a.KeepAwake }

// DefaultEngine returns the engine settings used when engine.yaml is absent.
func DefaultEngine() *Engine {
	e := &Engine{}
	e.applyDefaults()
	return e
}

// LoadEngine reads engine.yaml; a missing file yields the defaults.
func LoadEngine(path string) (*Engine, error) {
	e := &Engine{}
	if err := decodeStrict(path, e); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	e.applyDefaults()
	return e, e.validate()
}

func setStr(p *string, v string) {
	if strings.TrimSpace(*p) == "" {
		*p = v
	}
}

func setInt(p *int, v int) {
	if *p <= 0 {
		*p = v
	}
}

func setF(p *float64, v float64) {
	if *p <= 0 {
		*p = v
	}
}

func (e *Engine) applyDefaults() {
	setInt(&e.Alerts.RepeatMinutes, 120)
	p := &e.Paths
	setStr(&p.DataDir, "data")
	setStr(&p.Database, p.DataDir+"/jobs.db")
	setStr(&p.ResumesDir, p.DataDir+"/resumes")
	setStr(&p.BrowserProfile, p.DataDir+"/browser_profile")
	setStr(&p.LogsDir, p.DataDir+"/logs")
	setStr(&p.Template, "config/templates/ats_resume.typ")

	s := &e.Sources
	setInt(&s.Concurrency, 16)
	setInt(&s.TimeoutSeconds, 30)
	setStr(&s.UserAgent, "job-engine/1.0 (+https://github.com/httpepo/kalico)")
	setInt(&s.MaxBoardsPerCycle, 600)
	setInt(&s.ColdPollHours, 24)
	setInt(&s.RateLimitCooldownMinutes, rateLimitCooldownMinutes)
	setInt(&s.Workable.MaxBoardsPerCycle, workableBoardsPerCycle)
	setF(&s.Workable.RatePerSecond, workableRatePerSecond)
	for _, a := range []*ATSSource{&s.Greenhouse, &s.Lever, &s.Ashby, &s.Workable, &s.SmartRecruiters, &s.Recruitee, &s.Personio, &s.Teamtailor} {
		setF(&a.RatePerSecond, 5)
		setInt(&a.MinIntervalMinutes, atsMinIntervalMinutes)
	}
	boards := []struct {
		b        *BoardSource
		interval int
		rate     float64
	}{
		{&s.Himalayas, 360, 1}, // data refreshed every 24h
		{&s.RemoteOK, 60, 1},
		{&s.Jobicy, 60, 1}, // 1 req/s (doc §1.2)
		{&s.Arbeitnow, 60, 1},
		{&s.WorkingNomads, 60, 1},
		{&s.WeWorkRemotely, 60, 1},
		{&s.HackerNews, 60, 1},
		{&s.Remotive, 360, 0.02}, // max 4 calls/day (doc §1.2), < 2/min
	}
	for _, x := range boards {
		setInt(&x.b.MinIntervalMinutes, x.interval)
		setF(&x.b.RatePerSecond, x.rate)
		setInt(&x.b.MaxPages, 5)
	}
	if len(s.Himalayas.Queries) == 0 {
		s.Himalayas.Queries = []string{"iOS", "Swift"}
	}
	if len(s.Jobicy.Queries) == 0 {
		s.Jobicy.Queries = []string{"ios", "swift"}
	}
	if len(s.Remotive.Queries) == 0 {
		s.Remotive.Queries = []string{"ios"}
	}
	if len(s.WeWorkRemotely.Feeds) == 0 {
		s.WeWorkRemotely.Feeds = []string{"https://weworkremotely.com/categories/remote-programming-jobs.rss"}
	}
	setInt(&s.Discovery.IntervalDays, 7)
	setInt(&s.Discovery.MaxPagesPerPattern, 3)

	l := &e.LLM
	setStr(&l.BaseURL, "http://127.0.0.1:8000")
	setStr(&l.EmbeddingModel, "Qwen3-Embedding-0.6B-8bit")
	setStr(&l.ChatModel, "gemma-4-26b-a4b-it-4bit")
	setInt(&l.TimeoutSeconds, 300)
	setStr(&l.APIKeyEnv, "JOB_ENGINE_LLM_API_KEY")

	m := &e.Mail
	setInt(&m.IMAPPort, 993)
	setInt(&m.SMTPPort, 587)
	setStr(&m.PasswordEnv, "JOB_ENGINE_MAIL_PASSWORD")
	if m.Username == "" {
		m.Username = m.Address
	}

	mt := &e.Matching
	setF(&mt.DedupJaccard, 0.80)
	setF(&mt.TverskyAlpha, 0.1)
	setF(&mt.TverskyBeta, 0.9)
	setF(&mt.MinCoverage, 0.75)
	setF(&mt.RRFK, 60)
	setF(&mt.FreshBoost, 1.25)
	setInt(&mt.RerankTop, 60)
	setInt(&mt.Finalists, 35)
	setF(&mt.MinAuditConfidence, 0.80)
	w := &mt.BM25F
	setF(&w.TitleWeight, 4)
	setF(&w.RequirementsWeight, 2)
	setF(&w.BodyWeight, 1)
	setF(&w.CompanyWeight, 0.3)
	setF(&w.K1, 1.2)
	setF(&w.B, 0.75)

	setInt(&e.Resume.MaxProjects, resumeMaxProjects)

	a := &e.Application
	setInt(&a.MaxPerDay, 20)
	setInt(&a.MinIntervalMinutes, 20)
	setInt(&a.MaxIntervalMinutes, 40)
	setInt(&a.CooldownDays, 120) // doc: 90–180 days
	setF(&a.MaxAgeHours, 24)     // pre-flight: "idade > 1 dia"
	setInt(&a.KeystrokeMinMs, 45)
	setInt(&a.KeystrokeMaxMs, 110)
	setF(&a.MinAnswerConfidence, 0.80)
	setInt(&a.MaxRequiredTextareas, 2)
	setInt(&a.BreakerThreshold, 3)
	setInt(&a.BreakerCooldownHours, 24)
	setInt(&a.CodeTimeoutSeconds, 120)
	setInt(&a.CodePollSeconds, 5)
	setInt(&a.PageTimeoutSeconds, 60)
}

func (e *Engine) validate() error {
	v := &validationErrors{file: EngineFile}
	a := e.Application
	if a.MaxIntervalMinutes < a.MinIntervalMinutes {
		v.addf("application.max_interval_minutes must be >= min_interval_minutes")
	}
	if a.KeystrokeMaxMs < a.KeystrokeMinMs {
		v.addf("application.keystroke_max_ms must be >= keystroke_min_ms")
	}
	if a.CooldownDays < 90 {
		v.addf("application.company_cooldown_days below 90 triggers ATS spam filters (doc §7)")
	}
	if e.Matching.MinCoverage > 1 || e.Matching.DedupJaccard > 1 {
		v.addf("matching ratios must be between 0 and 1")
	}
	return v.err()
}
