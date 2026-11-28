package cli

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/httpepo/kalico/internal/db"
	"github.com/httpepo/kalico/internal/job"
)

// mark-applied records applications made by hand: status lists them on the
// manual channel, outside the daily count. Applied jobs, unknown ids and bad
// arguments are refused.
func TestMarkAppliedRecordsApplicationsMadeByHand(t *testing.T) {
	dir := project(t)
	ctx := context.Background()
	store, err := db.Open(ctx, filepath.Join(dir, "data", "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range []*job.Job{
		{Posting: job.Posting{Source: "himalayas", ExternalID: "eleks", Company: "ELEKS", Title: "Senior iOS Developer"},
			Status: job.StatusSkippedDomain, Reason: "no automatic application channel"},
		{Posting: job.Posting{Source: "lever", ExternalID: "acme", Company: "Acme", Title: "iOS Engineer"}, Status: job.StatusConfirmed},
	} {
		if err := store.InsertJob(ctx, j); err != nil {
			t.Fatal(err)
		}
	}
	store.Close()

	out, err := run(t, dir, "mark-applied", "1")
	if err != nil || !strings.Contains(out, "#1 ELEKS — Senior iOS Developer: SUBMITTED by hand") || !strings.Contains(out, "cooldown until") {
		t.Fatalf("mark-applied 1 = %q, %v", out, err)
	}
	out, err = run(t, dir, "mark-applied", "1", "2", "99")
	if err == nil || err.Error() != "3 job(s) not marked" {
		t.Errorf("mark-applied 1 2 99: error %v", err)
	}
	for _, want := range []string{"#1: not marked: ELEKS — Senior iOS Developer is already SUBMITTED",
		"#2: not marked: Acme — iOS Engineer is already CONFIRMED", "#99: not marked: job #99 not found"} {
		if !strings.Contains(out, want) {
			t.Errorf("mark-applied 1 2 99 lacks %q:\n%s", want, out)
		}
	}
	for args, want := range map[string]string{"": "requires at least 1 arg", "abc": "not a job id"} {
		if _, err := run(t, dir, append([]string{"mark-applied"}, strings.Fields(args)...)...); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("mark-applied %s = %v, want an error about %q", args, err, want)
		}
	}

	out, err = run(t, dir, "status")
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if !strings.Contains(out, "0/20 applications submitted") || !strings.Contains(out, "SUBMITTED 1") {
		t.Errorf("status counts the application made by hand in the daily cap or misses it:\n%s", out)
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "ELEKS") && !(strings.Contains(line, "SUBMITTED") && strings.Contains(line, job.ChannelManual)) {
			t.Errorf("the ELEKS application is not listed as SUBMITTED on the manual channel: %q", line)
		}
	}
}
