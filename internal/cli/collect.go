package cli

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/httpepo/kalico/internal/app"
	"github.com/httpepo/kalico/internal/collector"
	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/matcher"
	"github.com/httpepo/kalico/internal/notify"
	"github.com/httpepo/kalico/internal/textutil"
)

func newCollectCmd(g *globals) *cobra.Command {
	var discover bool
	var only []string
	cmd := &cobra.Command{
		Use:   "collect",
		Short: "Fetch new postings from ATS endpoints and remote job boards",
		Long: `Queries public ATS endpoints (Greenhouse, Lever, Ashby, Workable,
SmartRecruiters, Recruitee, Personio, Teamtailor) and open remote job boards
(Himalayas, RemoteOK, Jobicy, Arbeitnow, Working Nomads, We Work Remotely,
Hacker News "Who is hiring?", Remotive) concurrently, applies
profile_rules.yaml (same-day freshness, geography, language, visa) and stores
the surviving postings in SQLite, deduplicated (MinHash/LSH). Company slugs
are discovered periodically in the Common Crawl index. Meant to run every hour.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return collectOnce(cmd, g, collector.Options{ForceDiscovery: discover, Only: only})
		},
	}
	cmd.Flags().BoolVar(&discover, "discover", false, "force Common Crawl slug discovery now")
	cmd.Flags().StringSliceVar(&only, "source", nil, "only run these sources (e.g. --source greenhouse,remoteok); ignores their minimum interval")
	return cmd
}

// minRefusalsToAlert is how many refused requests in a cycle make an alert
// when the source was not paused.
const minRefusalsToAlert = 3

// alertRateLimits warns (at most every alerts.repeat_minutes per source) when
// a source refused several requests as too many or was paused for the rest
// of the cycle: searching too much can get this machine blocked.
func alertRateLimits(cmd *cobra.Command, a *app.App, stats collector.Stats) {
	var n *notify.Notifier
	for _, s := range stats.Sources {
		if s.RateLimited < minRefusalsToAlert && !s.Paused {
			continue
		}
		if n == nil {
			n = a.Notifier(cmd.Context())
		}
		subject, body := rateLimitAlert(s, a.Engine().Sources)
		n.Send(cmd.Context(), "ratelimit:"+s.Source, subject, body)
	}
}

// rateLimitAlert says what the engine already did about a source refusing
// requests as too many and which setting asks the source for less.
func rateLimitAlert(s collector.SourceStats, src config.Sources) (subject, body string) {
	var b strings.Builder
	switch {
	case s.Paused:
		subject = fmt.Sprintf("%s paused for %d minutes (too many requests)", s.Source, src.RateLimitCooldownMinutes)
		fmt.Fprintf(&b, "%s refused requests as too many (HTTP 429%s).\n\n", s.Source, firstRefusal(s))
		fmt.Fprintf(&b, "Kalico stopped asking %s and leaves it alone for %d minutes, even across restarts and forced runs",
			s.Source, src.RateLimitCooldownMinutes)
		if s.Deferred > 0 {
			fmt.Fprintf(&b, ", then starts with the %d boards it could not read", s.Deferred)
		}
	default:
		subject = fmt.Sprintf("%s is refusing requests (%d in the last cycle)", s.Source, s.RateLimited)
		fmt.Fprintf(&b, "%s refused %d requests in the last search as too many (HTTP 429 or 403%s).\n\n",
			s.Source, s.RateLimited, firstRefusal(s))
		b.WriteString("Kalico waited longer after each 429")
		if s.Deferred > 0 {
			fmt.Fprintf(&b, "; the %d boards it could not read go first in the next cycle", s.Deferred)
		}
	}
	b.WriteString(".")
	if ats, ok := src.ATS(s.Source); ok {
		fmt.Fprintf(&b, " Each cycle asks %s for at most %d boards, one request every %s.\n\n"+
			"If this alert keeps coming, ask %s for less in config/engine.yaml: lower "+
			"sources.%s.max_boards_per_cycle (now %d) or sources.%s.rate_per_second (now %s); "+
			"sources.%s.enabled: false stops asking it.\n",
			s.Source, src.BoardsPerCycle(ats), requestInterval(ats.RatePerSecond),
			s.Source, s.Source, src.BoardsPerCycle(ats), s.Source, strconv.FormatFloat(ats.RatePerSecond, 'g', -1, 64),
			s.Source)
	} else if board, ok := src.Board(s.Source); ok {
		fmt.Fprintf(&b, " It is asked again at most every %d min.\n\n"+
			"If this alert keeps coming, raise sources.%s.min_interval_minutes (now %d) in config/engine.yaml.\n",
			board.MinIntervalMinutes, s.Source, board.MinIntervalMinutes)
	}
	return subject, b.String()
}

func firstRefusal(s collector.SourceStats) string {
	if s.FirstRateLimit == "" {
		return ""
	}
	return "; first: " + s.FirstRateLimit
}

// requestInterval is the time between two requests at perSecond.
func requestInterval(perSecond float64) time.Duration {
	if perSecond <= 0 {
		return 0
	}
	return time.Duration(float64(time.Second) / perSecond).Round(100 * time.Millisecond)
}

// errorText is the ERROR column of a source in the collect table.
func errorText(s collector.SourceStats) string {
	switch {
	case s.Paused && s.Deferred > 0:
		return fmt.Sprintf("paused after a 429, %d boards left for it", s.Deferred)
	case s.Paused:
		return "paused after a 429"
	case s.Err != nil:
		return s.Err.Error()
	case s.RateLimited > 0:
		return fmt.Sprintf("%d rate-limited: %s", s.RateLimited, s.FirstRateLimit)
	}
	return ""
}

// collectOnce runs one collection with the current configuration and prints
// the per-source table (the collect command and each cycle).
func collectOnce(cmd *cobra.Command, g *globals, opts collector.Options) error {
	a, err := g.open(cmd, config.Needs{Rules: true})
	if err != nil {
		return err
	}
	defer a.Close()
	start := time.Now()
	stats, err := a.Collector().Run(cmd.Context(), opts)
	if err != nil {
		return err
	}
	merged, err := matcher.Dedup(cmd.Context(), a.Store, 7*24*time.Hour, a.Engine().Matching.DedupJaccard)
	if err != nil {
		return err
	}
	w := table(cmd.OutOrStdout())
	fmt.Fprintln(w, "SOURCE\tBOARDS\tFETCHED\tNEW\tACCEPTED\tERROR")
	for _, s := range stats.Sources {
		fmt.Fprintf(w, "%s\t%d\t%d\t%d\t%d\t%s\n", s.Source, s.Boards, s.Fetched, s.New, s.Accepted, textutil.Truncate(errorText(s), 80))
	}
	w.Flush()
	fetched, newJobs, accepted := stats.Totals()
	printf(cmd, "\n%d postings fetched, %d new relevant, %d accepted by the rules, %d duplicates merged, %d boards discovered, %d apply links resolved (%s)\n",
		fetched, newJobs, accepted, merged, stats.Discovered, stats.Resolved, time.Since(start).Round(time.Second))
	alertRateLimits(cmd, a, stats)
	return nil
}
