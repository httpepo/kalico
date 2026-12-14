package cli

import (
	"errors"
	"strings"
	"testing"

	"github.com/httpepo/kalico/internal/job"
	"github.com/httpepo/kalico/internal/matcher"
)

func TestSampleByCategoryKeepsTheFirstNOfEach(t *testing.T) {
	var jobs []*job.Job
	for i, c := range []string{"REJEITADA", "GAP_PARCIAL", "REJEITADA", "REJEITADA", "GAP_PARCIAL"} {
		jobs = append(jobs, &job.Job{ID: int64(i + 1), AuditCategory: c})
	}
	var ids []int64
	for _, j := range sampleByCategory(jobs, 2) {
		ids = append(ids, j.ID)
	}
	if len(ids) != 4 || ids[0] != 1 || ids[1] != 2 || ids[2] != 3 || ids[3] != 5 {
		t.Errorf("sample = %v, want [1 2 3 5]", ids)
	}
}

func TestLeakedFindsReasoningMarkers(t *testing.T) {
	for text, want := range map[string]bool{
		"The candidate fits.":                false,
		"<think>hmm</think> fits":            true,
		"<|channel|>analysis<|message|>fits": true,
		"fits<end_of_turn>":                  true,
		"a | b > c":                          false,
	} {
		if got := leaked(text); got != want {
			t.Errorf("leaked(%q) = %v, want %v", text, got, want)
		}
	}
}

func TestReplayTotalsCountsAgreementLeaksAndFailures(t *testing.T) {
	var tot replayTotals
	tot.add("REJEITADA", &matcher.Verdict{Category: "REJEITADA", Analysis: "ok"}, nil, 10)
	tot.add("REJEITADA", &matcher.Verdict{Category: "GAP_PARCIAL", Analysis: "<think>x</think>"}, nil, 30)
	tot.add("GAP_PARCIAL", &matcher.Verdict{Category: "GAP_PARCIAL"}, nil, 20)
	tot.add("GAP_PARCIAL", nil, errors.New("llm: invalid JSON from step 2"), 50)
	got := tot.summary()
	for _, want := range []string{"audited 4: 1 failed", "1 with an empty analysis", "1 with a reasoning marker",
		"2 of 3 valid verdicts agree", "p50 30", "max 50"} {
		if !strings.Contains(got, want) {
			t.Errorf("summary %q lacks %q", got, want)
		}
	}
}
