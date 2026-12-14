package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/httpepo/kalico/internal/app"
	"github.com/httpepo/kalico/internal/applicator"
	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/job"
	"github.com/httpepo/kalico/internal/textutil"
)

// statusOrder is the display order of the pipeline counters.
var statusOrder = []job.Status{
	job.StatusNew, job.StatusQueued, job.StatusSubmitted, job.StatusConfirmed,
	job.StatusReviewGeo, job.StatusGapPartial, job.StatusRejected, job.StatusSkippedRules, job.StatusDuplicate,
	job.StatusSkippedCooldown, job.StatusSkippedDomain, job.StatusSkippedCaptcha, job.StatusSkippedLogin,
	job.StatusSkippedMedia, job.StatusSkippedTextareas, job.StatusSkippedLowConfidence, job.StatusSkippedClosed, job.StatusSkippedFormat,
	job.StatusFailed,
}

func newStatusCmd(g *globals) *cobra.Command {
	var o statusOptions
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show pipeline counters, today's quota, the queue and recent applications",
		Long: `Prints today's application quota, whether job-engine pause holds the apply
daemon, the job counters per pipeline status, the next queued jobs (fresh < 4h
first), the FAILED jobs with their requeues, the latest applications, the last
run of every source, the circuit breakers and the size of the company/visa
tables.

--review lists the jobs the auditor sent to manual review (REVIEW_GEO and
GAP_PARTIAL) with their links, so you can apply to them by hand.
--reset-breakers resumes adapters paused after 3 consecutive failures.
--json prints the same report as one JSON object (schema 1) for the macOS
app: every queued, review and FAILED job, and the latest --limit applications.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			a, err := g.open(cmd, config.Needs{})
			if err != nil {
				return err
			}
			defer a.Close()
			return printStatus(cmd, a, o)
		},
	}
	cmd.Flags().IntVar(&o.limit, "limit", 10, "rows per table")
	cmd.Flags().BoolVar(&o.review, "review", false, "list the jobs waiting for manual review")
	cmd.Flags().BoolVar(&o.reset, "reset-breakers", false, "resume every paused applicator adapter")
	cmd.Flags().BoolVar(&o.json, "json", false, "print the report as JSON")
	return cmd
}

type statusOptions struct {
	limit               int
	review, reset, json bool
}

func printStatus(cmd *cobra.Command, a *app.App, o statusOptions) error {
	ctx := cmd.Context()
	if o.reset {
		if err := a.Store.ResetAdapters(ctx); err != nil {
			return err
		}
		notice := cmd.OutOrStdout()
		if o.json {
			notice = cmd.ErrOrStderr()
		}
		fmt.Fprint(notice, "circuit breakers reset\n\n")
	}
	r, err := buildStatus(ctx, a, o.limit)
	if err != nil {
		return err
	}
	if o.json {
		enc := json.NewEncoder(cmd.OutOrStdout())
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		return enc.Encode(r)
	}
	writeStatusText(cmd.OutOrStdout(), r, o)
	return nil
}

// statusSchema versions the JSON of status: a change that breaks its readers
// (the macOS app) bumps it.
const statusSchema = 1

// statusReport is everything status shows; the text and the JSON both render
// it. Times are in the timezone of profile_rules.yaml, to the second.
type statusReport struct {
	Schema       int                 `json:"schema"`
	GeneratedAt  time.Time           `json:"generated_at"`
	Timezone     string              `json:"timezone"`
	PausedSince  *time.Time          `json:"paused_since"` // null while applying (job-engine pause)
	Quota        statusQuota         `json:"quota"`
	Counts       []statusCount       `json:"counts"` // display order, no zero counts
	Queue        []statusJob         `json:"queue"`  // next first
	Review       []statusJob         `json:"review"`
	Failed       []failedJob         `json:"failed"`
	Applications []statusApplication `json:"applications"` // newest first, up to --limit
	Sources      []statusSource      `json:"sources"`
	Breakers     []statusBreaker     `json:"breakers"`
	Boards       map[string]int      `json:"boards"`
	VisaSponsors int                 `json:"visa_sponsors"`
	LLM          statusLLM           `json:"llm"`
}

type statusQuota struct {
	Day       string `json:"day"` // the local day the cap counts, 2006-01-02
	Submitted int    `json:"submitted"`
	MaxPerDay int    `json:"max_per_day"`
}

type statusJob struct {
	ID       int64      `json:"id"`
	Status   job.Status `json:"status"`
	Company  string     `json:"company"`
	Title    string     `json:"title"`
	Score    float64    `json:"score"`
	Region   string     `json:"region"`
	Link     string     `json:"link"`      // application link, posting or application e-mail
	PostedAt time.Time  `json:"posted_at"` // publication, or first seen when unknown
	Reason   string     `json:"reason"`
}

type failedJob struct {
	statusJob
	Requeues int `json:"requeues"`
	// AfterSubmit marks a failure after the form was submitted: the
	// application may have reached the company.
	AfterSubmit bool   `json:"after_submit"`
	Screenshot  string `json:"screenshot,omitempty"` // newest in logs_dir
}

type statusApplication struct {
	ID         int64      `json:"id"`
	JobID      int64      `json:"job_id"`
	Company    string     `json:"company"`
	Title      string     `json:"title"`
	StartedAt  time.Time  `json:"started_at"`
	Channel    string     `json:"channel"`
	Status     job.Status `json:"status"`
	Detail     string     `json:"detail"`
	ResumePath string     `json:"resume_path,omitempty"`
}

type statusSource struct {
	Source    string    `json:"source"`
	StartedAt time.Time `json:"started_at"`
	Fetched   int       `json:"fetched"`
	Inserted  int       `json:"inserted"`
	Error     string    `json:"error"`
}

// statusBreaker is the circuit breaker of an adapter: open (paused) when
// PausedAt is set, until the half-open retry at RetryAt.
type statusBreaker struct {
	Adapter             string     `json:"adapter"`
	ConsecutiveFailures int        `json:"consecutive_failures"`
	PausedAt            *time.Time `json:"paused_at,omitempty"`
	RetryAt             *time.Time `json:"retry_at,omitempty"`
	LastError           string     `json:"last_error"`
}

type statusLLM struct {
	BaseURL        string `json:"base_url"`
	ChatModel      string `json:"chat_model"`
	EmbeddingModel string `json:"embedding_model"`
}

// buildStatus reads the report from the database at the store's clock.
func buildStatus(ctx context.Context, a *app.App, limit int) (*statusReport, error) {
	loc, fresh := time.Local, 4.0
	if r, err := config.LoadProfileRules(a.Config.Path(config.ProfileRulesFile)); err == nil {
		loc, fresh = r.Freshness.Location(), r.Freshness.IdealMaxAgeHours
	}
	now := a.Store.Now().In(loc).Truncate(time.Second)
	in := func(t time.Time) time.Time { return t.In(loc) }
	eng := a.Engine()
	r := &statusReport{Schema: statusSchema, GeneratedAt: now, Timezone: loc.String(),
		LLM: statusLLM{BaseURL: eng.LLM.BaseURL, ChatModel: eng.LLM.ChatModel, EmbeddingModel: eng.LLM.EmbeddingModel}}

	midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	today, err := a.Store.SubmittedSince(ctx, midnight)
	if err != nil {
		return nil, err
	}
	r.Quota = statusQuota{Day: now.Format(time.DateOnly), Submitted: today, MaxPerDay: eng.Application.MaxPerDay}
	if since, paused, err := a.Store.ApplyingPausedSince(ctx); err != nil {
		return nil, err
	} else if paused {
		since = in(since)
		r.PausedSince = &since
	}
	counts, err := a.Store.CountByStatus(ctx)
	if err != nil {
		return nil, err
	}
	r.Counts = orderedCounts(counts)

	summary := func(j *job.Job) statusJob {
		return statusJob{ID: j.ID, Status: j.Status, Company: j.Company, Title: j.Title, Score: j.Score, Region: j.Region,
			Link: firstNonEmpty(j.ApplyURL, j.URL, j.ApplyEmail), PostedAt: in(j.EffectivePublishedAt()), Reason: j.Reason}
	}
	review, err := a.Store.JobsByStatus(ctx, job.StatusReviewGeo, job.StatusGapPartial)
	if err != nil {
		return nil, err
	}
	r.Review = make([]statusJob, len(review))
	for i, j := range review {
		r.Review[i] = summary(j)
	}

	queued, err := a.Store.JobsByStatus(ctx, job.StatusQueued)
	if err != nil {
		return nil, err
	}
	sort.SliceStable(queued, func(i, k int) bool {
		fi := now.Sub(queued[i].EffectivePublishedAt()).Hours() <= fresh
		fk := now.Sub(queued[k].EffectivePublishedAt()).Hours() <= fresh
		if fi != fk {
			return fi
		}
		return queued[i].Score > queued[k].Score
	})
	r.Queue = make([]statusJob, len(queued))
	for i, j := range queued {
		r.Queue[i] = summary(j)
	}

	failed, err := a.Store.JobsByStatus(ctx, job.StatusFailed)
	if err != nil {
		return nil, err
	}
	shots := applicator.Screenshots(eng.Paths.LogsDir)
	r.Failed = make([]failedJob, len(failed))
	for i, j := range failed {
		r.Failed[i] = failedJob{statusJob: summary(j), Requeues: j.Requeues, AfterSubmit: applicator.Unconfirmed(j.Reason),
			Screenshot: shots[j.ID]}
	}

	apps, err := a.Store.RecentApplications(ctx, limit)
	if err != nil {
		return nil, err
	}
	r.Applications = make([]statusApplication, len(apps))
	for i, ap := range apps {
		r.Applications[i] = statusApplication{ID: ap.ID, JobID: ap.JobID, Company: ap.Company, Title: ap.Title,
			StartedAt: in(ap.StartedAt), Channel: ap.Channel, Status: ap.Status, Detail: ap.Detail, ResumePath: ap.ResumePath}
	}

	runs, err := a.Store.LatestSourceRuns(ctx)
	if err != nil {
		return nil, err
	}
	r.Sources = make([]statusSource, len(runs))
	for i, run := range runs {
		r.Sources[i] = statusSource{Source: run.Source, StartedAt: in(run.StartedAt), Fetched: run.Fetched,
			Inserted: run.Inserted, Error: run.Error}
	}

	states, err := a.Store.AdapterStates(ctx)
	if err != nil {
		return nil, err
	}
	r.Breakers = make([]statusBreaker, len(states))
	for i, s := range states {
		b := statusBreaker{Adapter: s.Adapter, ConsecutiveFailures: s.ConsecutiveFailures, LastError: s.LastError}
		if s.Paused {
			paused, retry := in(s.PausedAt), in(s.PausedAt.Add(time.Duration(eng.Application.BreakerCooldownHours)*time.Hour))
			b.PausedAt, b.RetryAt = &paused, &retry
		}
		r.Breakers[i] = b
	}

	if r.Boards, err = a.Store.BoardCounts(ctx); err != nil {
		return nil, err
	}
	if r.VisaSponsors, err = a.Store.VisaSponsorCount(ctx); err != nil {
		return nil, err
	}
	return r, nil
}

// writeStatusText prints the report for a terminal: --limit rows per table,
// the review list only with --review.
func writeStatusText(out io.Writer, r *statusReport, o statusOptions) {
	now := r.GeneratedAt
	fmt.Fprintf(out, "Today (%s, %s): %d/%d applications submitted\n", now.Format("Mon 02 Jan 15:04"), r.Timezone, r.Quota.Submitted,
		r.Quota.MaxPerDay)
	if r.PausedSince != nil {
		fmt.Fprintf(out, "Applying PAUSED since %s (job-engine resume applies again)\n", r.PausedSince.Format("Jan 02 15:04"))
	}
	fmt.Fprintf(out, "\nPipeline\n  %s\n", formatCounts(r.Counts))

	if o.review {
		fmt.Fprintf(out, "\nManual review (%d)\n", len(r.Review))
		if len(r.Review) == 0 {
			fmt.Fprintf(out, "  nothing waiting\n")
		} else {
			w := table(out)
			fmt.Fprintln(w, "  ID\tCATEGORY\tAGE\tCOMPANY\tTITLE\tLINK\tWHY")
			for _, j := range r.Review {
				fmt.Fprintf(w, "  %d\t%s\t%s\t%s\t%s\t%s\t%s\n", j.ID, j.Status, age(now, j.PostedAt),
					textutil.Truncate(j.Company, 24), textutil.Truncate(j.Title, 40), j.Link, textutil.Truncate(j.Reason, 70))
			}
			w.Flush()
		}
	}

	fmt.Fprintf(out, "\nQueue (%d; next first)\n", len(r.Queue))
	if len(r.Queue) > 0 {
		w := table(out)
		fmt.Fprintln(w, "  ID\tAGE\tSCORE\tCOMPANY\tTITLE\tREGION")
		for _, j := range upTo(r.Queue, o.limit) {
			fmt.Fprintf(w, "  %d\t%s\t%.4f\t%s\t%s\t%s\n", j.ID, age(now, j.PostedAt), j.Score,
				textutil.Truncate(j.Company, 24), textutil.Truncate(j.Title, 48), j.Region)
		}
		w.Flush()
	}

	if len(r.Failed) > 0 {
		fmt.Fprintf(out, "\nFailed (%d)\n", len(r.Failed))
		w := table(out)
		fmt.Fprintln(w, "  ID\tCOMPANY\tTITLE\tREQUEUES\tWHY")
		for _, j := range upTo(r.Failed, o.limit) {
			fmt.Fprintf(w, "  %d\t%s\t%s\t%d\t%s\n", j.ID, textutil.Truncate(j.Company, 24), textutil.Truncate(j.Title, 40),
				j.Requeues, textutil.Truncate(j.Reason, 70))
		}
		w.Flush()
		fmt.Fprintf(out, "  (job-engine requeue <id> sends one again after the fix; a new build requeues them by itself,\n"+
			"   up to %d times each, but never the \"unconfirmed after submit\" ones: check the mailbox or the ATS first)\n",
			applicator.RequeueLimit)
	}

	fmt.Fprintf(out, "\nRecent applications\n")
	if len(r.Applications) == 0 {
		fmt.Fprintf(out, "  none yet\n")
	} else {
		w := table(out)
		fmt.Fprintln(w, "  WHEN\tSTATUS\tCHANNEL\tCOMPANY\tTITLE\tDETAIL")
		for _, ap := range r.Applications {
			fmt.Fprintf(w, "  %s\t%s\t%s\t%s\t%s\t%s\n", ap.StartedAt.Format("Jan 02 15:04"), ap.Status, ap.Channel,
				textutil.Truncate(ap.Company, 24), textutil.Truncate(ap.Title, 40), textutil.Truncate(ap.Detail, 60))
		}
		w.Flush()
	}

	fmt.Fprintf(out, "\nSources (last run)\n")
	if len(r.Sources) == 0 {
		fmt.Fprintf(out, "  never collected: run `job-engine collect`\n")
	} else {
		w := table(out)
		fmt.Fprintln(w, "  SOURCE\tLAST RUN\tFETCHED\tNEW\tERROR")
		for _, s := range r.Sources {
			fmt.Fprintf(w, "  %s\t%s\t%d\t%d\t%s\n", s.Source, age(now, s.StartedAt)+" ago", s.Fetched, s.Inserted,
				textutil.Truncate(s.Error, 70))
		}
		w.Flush()
	}

	var breakers []string
	for _, b := range r.Breakers {
		switch {
		case b.PausedAt != nil:
			breakers = append(breakers, fmt.Sprintf("%s PAUSED since %s (half-open retry after %s): %s", b.Adapter,
				b.PausedAt.Format("Jan 02 15:04"), b.RetryAt.Format("Jan 02 15:04"), textutil.Truncate(b.LastError, 80)))
		case b.ConsecutiveFailures > 0:
			breakers = append(breakers, fmt.Sprintf("%s %d consecutive failure(s): %s", b.Adapter, b.ConsecutiveFailures,
				textutil.Truncate(b.LastError, 80)))
		}
	}
	fmt.Fprintf(out, "\nCircuit breakers\n")
	if len(breakers) == 0 {
		fmt.Fprintf(out, "  all adapters closed (healthy)\n")
	} else {
		fmt.Fprintf(out, "  %s\n  (job-engine status --reset-breakers resumes them now)\n", strings.Join(breakers, "\n  "))
	}

	fmt.Fprintf(out, "\nCompany boards: %s\nH-1B sponsors: %d\n", formatMap(r.Boards), r.VisaSponsors)
}

// upTo returns the first n rows, all of them when n is negative (as SQL LIMIT
// does for the applications).
func upTo[T any](rows []T, n int) []T {
	if n >= 0 && n < len(rows) {
		return rows[:n]
	}
	return rows
}

// statusCount is the number of jobs in one status.
type statusCount struct {
	Status job.Status `json:"status"`
	Count  int        `json:"count"`
}

// orderedCounts lists the non-zero counts in statusOrder, then the statuses
// it lacks by name.
func orderedCounts(counts map[job.Status]int) []statusCount {
	out := []statusCount{}
	for _, st := range statusOrder {
		if n := counts[st]; n > 0 {
			out = append(out, statusCount{st, n})
		}
	}
	var extra []statusCount
	for st, n := range counts {
		if n > 0 && !slices.Contains(statusOrder, st) {
			extra = append(extra, statusCount{st, n})
		}
	}
	slices.SortFunc(extra, func(a, b statusCount) int { return strings.Compare(string(a.Status), string(b.Status)) })
	return append(out, extra...)
}

func formatCounts(counts []statusCount) string {
	if len(counts) == 0 {
		return "no jobs yet"
	}
	parts := make([]string, len(counts))
	for i, c := range counts {
		parts[i] = fmt.Sprintf("%s %d", c.Status, c.Count)
	}
	return strings.Join(parts, " · ")
}

func formatMap(m map[string]int) string {
	if len(m) == 0 {
		return "none yet"
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%s %d", k, m[k])
	}
	return strings.Join(parts, " · ")
}

// age formats the time elapsed since t compactly: 45m, 3h12m, 2d4h.
func age(now, t time.Time) string {
	if t.IsZero() {
		return "?"
	}
	d := now.Sub(t)
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh%02dm", int(d.Hours()), int(d.Minutes())%60)
	default:
		return fmt.Sprintf("%dd%dh", int(d.Hours())/24, int(d.Hours())%24)
	}
}

func table(w io.Writer) *tabwriter.Writer { return tabwriter.NewWriter(w, 0, 2, 2, ' ', 0) }

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
