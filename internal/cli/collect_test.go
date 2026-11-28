package cli

import (
	"errors"
	"strings"
	"testing"

	"github.com/httpepo/kalico/internal/collector"
	"github.com/httpepo/kalico/internal/config"
)

const workable429 = "GET https://apply.workable.com/api/v1/widget/accounts/acme?details=true: 429 Too Many Requests"

// The alert says what the engine already did and names the setting that asks
// the source for less, never the cycle interval, which is already set.
func TestRateLimitAlert(t *testing.T) {
	src := config.DefaultEngine().Sources
	paused := collector.SourceStats{Source: "workable", Boards: 100, RateLimited: 2, FirstRateLimit: workable429,
		Paused: true, Deferred: 98}
	subject, body := rateLimitAlert(paused, src)
	for _, want := range []string{"workable paused until the next cycle", workable429,
		"stopped asking workable for the rest of this cycle and tries again in the next one",
		"starting with the 98 boards it could not read",
		"at most 100 boards, one request every 2s", "sources.workable.max_boards_per_cycle (now 100)",
		"sources.workable.rate_per_second (now 0.5)"} {
		if !strings.Contains(subject+"\n"+body, want) {
			t.Errorf("paused alert lacks %q:\n%s\n%s", want, subject, body)
		}
	}
	subject, body = rateLimitAlert(collector.SourceStats{Source: "remoteok", RateLimited: 3,
		FirstRateLimit: "GET https://remoteok.com/api: 429 Too Many Requests"}, src)
	if !strings.Contains(subject, "remoteok is refusing requests (3 in the last cycle)") ||
		!strings.Contains(body, "raise sources.remoteok.min_interval_minutes (now 60)") {
		t.Errorf("job board alert:\n%s\n%s", subject, body)
	}
	for _, s := range []collector.SourceStats{paused, {Source: "greenhouse", RateLimited: 5}, {Source: "remoteok", Paused: true}} {
		if _, body := rateLimitAlert(s, src); strings.Contains(body, "launchd") || strings.Contains(body, "--interval") {
			t.Errorf("%s alert suggests the cycle interval:\n%s", s.Source, body)
		}
	}
}

func TestCollectErrorColumn(t *testing.T) {
	for _, c := range []struct {
		stats collector.SourceStats
		want  string
	}{
		{collector.SourceStats{Source: "workable", Boards: 100, RateLimited: 2, FirstRateLimit: workable429, Paused: true,
			Deferred: 98, Err: errors.New("2 error(s), first: " + workable429)},
			"paused until the next cycle (429), 98 boards left for it"},
		{collector.SourceStats{Source: "remoteok", Paused: true, Err: errors.New("1 error(s)")},
			"paused until the next cycle (429)"},
		{collector.SourceStats{Source: "ashby", Err: errors.New("3 error(s), first: x")}, "3 error(s), first: x"},
		{collector.SourceStats{Source: "lever", RateLimited: 1, FirstRateLimit: "y"}, "1 rate-limited: y"},
		{collector.SourceStats{Source: "greenhouse"}, ""},
	} {
		if got := errorText(c.stats); got != c.want {
			t.Errorf("%s: %q, want %q", c.stats.Source, got, c.want)
		}
	}
}
