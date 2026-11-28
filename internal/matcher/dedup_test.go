package matcher

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/httpepo/kalico/internal/db"
	"github.com/httpepo/kalico/internal/job"
)

// Seen on 27/11 (Bjak, Coinbase): a job board copy of a posting yields to the
// copy collected from the employer's ATS, even when the rules skipped that one,
// and the deduplication never overwrites a rules decision, so a newer posting
// skipped only for its age can still be reopened.
func TestDedupKeepsTheATSCopyAndRuleDecisions(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now()
	store.Now = func() time.Time { return now }
	desc := "Build the iOS app of our AI finance agent in Swift and SwiftUI. You will own features from design to the App Store, " +
		"work with product and backend engineers on secure banking integrations, write unit and UI tests with XCTest, " +
		"improve performance, accessibility and reliability for millions of customers across Asia and Europe, and mentor " +
		"other engineers. Five years of professional iOS development and fluent English are required."
	add := func(j job.Job) *job.Job {
		if err := store.InsertJob(ctx, &j); err != nil {
			t.Fatal(err)
		}
		return &j
	}
	ats := add(job.Job{Posting: job.Posting{Source: "ashby", ATS: "ashby", ExternalID: "bjakcareer:1", CompanySlug: "bjakcareer",
		Company: "Bjakcareer", Title: "iOS Developer - AI Finance Agent", Description: desc,
		ApplyURL: "https://jobs.ashbyhq.com/bjakcareer/1/application", PublishedAt: now.Add(-100 * time.Hour)},
		Status: job.StatusSkippedRules, Reason: "freshness: published 2026-11-23 04:09, older than 48h"})
	board := add(job.Job{Posting: job.Posting{Source: "himalayas", ExternalID: "himalayas:1", Company: "Bjak",
		Title: "iOS Developer - AI Finance Agent", Description: desc, URL: "https://himalayas.app/companies/bjak/jobs/ios-1",
		ApplyURL: "https://himalayas.app/companies/bjak/jobs/ios-1", PublishedAt: now.Add(-2 * time.Hour)}, Status: job.StatusNew})
	coinbase := func(id string, age time.Duration) job.Job {
		return job.Job{Posting: job.Posting{Source: "greenhouse", ATS: "greenhouse", ExternalID: id, CompanySlug: "coinbase",
			Company: "Coinbase", Title: "Staff Software Engineer, Native Mobile", Description: "Swift at scale, posting " + id,
			ApplyURL: "https://boards.greenhouse.io/embed/job_app?for=coinbase&token=" + id, PublishedAt: now.Add(-age)},
			Status: job.StatusSkippedRules, Reason: "freshness: published earlier, not today"}
	}
	older := add(coinbase("1", 60*24*time.Hour))
	newer := add(coinbase("2", 30*time.Hour))

	merged, err := Dedup(ctx, store, 7*24*time.Hour, 0.8)
	if err != nil {
		t.Fatal(err)
	}
	if merged != 1 {
		t.Errorf("merged = %d, want 1 (the job board copy)", merged)
	}
	stored := func(j *job.Job) *job.Job {
		g, err := store.GetJob(ctx, j.ID)
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	if b := stored(board); b.Status != job.StatusDuplicate || b.CanonicalID != ats.ID {
		t.Errorf("job board copy: %s of #%d, want DUPLICATE of the ATS copy #%d", b.Status, b.CanonicalID, ats.ID)
	}
	for _, j := range []*job.Job{ats, older, newer} {
		if g := stored(j); g.Status != job.StatusSkippedRules || g.Reason != j.Reason || g.ApplyURL != j.ApplyURL {
			t.Errorf("#%d: %s %q %s; the rules decision and the ATS link must stay", j.ID, g.Status, g.Reason, g.ApplyURL)
		}
	}
}

// Two open postings of the same role: the newest one is kept.
func TestDedupKeepsTheNewestPostingOfARole(t *testing.T) {
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	now := time.Now()
	store.Now = func() time.Time { return now }
	add := func(id string, age time.Duration) *job.Job {
		j := &job.Job{Posting: job.Posting{Source: "greenhouse", ATS: "greenhouse", ExternalID: id, CompanySlug: "coinbase",
			Company: "Coinbase", Title: "Senior iOS Engineer", Description: "Swift and SwiftUI, posting " + id,
			ApplyURL: "https://boards.greenhouse.io/embed/job_app?for=coinbase&token=" + id, PublishedAt: now.Add(-age)},
			Status: job.StatusNew}
		if err := store.InsertJob(ctx, j); err != nil {
			t.Fatal(err)
		}
		return j
	}
	older, newer := add("1", 40*time.Hour), add("2", 3*time.Hour)
	if _, err := Dedup(ctx, store, 7*24*time.Hour, 0.8); err != nil {
		t.Fatal(err)
	}
	if g, _ := store.GetJob(ctx, older.ID); g.Status != job.StatusDuplicate || g.CanonicalID != newer.ID {
		t.Errorf("older posting: %s of #%d, want DUPLICATE of #%d", g.Status, g.CanonicalID, newer.ID)
	}
	if g, _ := store.GetJob(ctx, newer.ID); g.Status != job.StatusNew {
		t.Errorf("newest posting: %s, want NEW", g.Status)
	}
}
