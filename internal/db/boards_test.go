package db

import (
	"context"
	"testing"
	"time"
)

// A rotation takes the same due boards as BoardsToPoll, config seeds first,
// then the least recently polled whether hot or not.
func TestBoardsInRotation(t *testing.T) {
	ctx := context.Background()
	s, now := newStore(t)
	start := *now
	for slug, origin := range map[string]string{"seed": OriginConfig, "cold": OriginCommonCrawl, "hot": OriginCommonCrawl,
		"fresh": OriginCommonCrawl, "new": OriginCommonCrawl} {
		s.AddBoard(ctx, "workable", slug, origin)
	}
	s.MarkBoardPolled(ctx, "workable", "cold", PollOK, false)
	*now = start.Add(20 * time.Hour)
	s.MarkBoardPolled(ctx, "workable", "hot", PollOK, true)
	s.MarkBoardPolled(ctx, "workable", "fresh", PollOK, false)
	s.MarkBoardPolled(ctx, "workable", "seed", PollOK, false)
	*now = start.Add(25 * time.Hour)
	slugs := func(boards []Board) (out []string) {
		for _, b := range boards {
			out = append(out, b.Slug)
		}
		return out
	}
	rotation, err := s.BoardsInRotation(ctx, "workable", 24*time.Hour, 3)
	if got := slugs(rotation); err != nil || len(got) != 3 || got[0] != "seed" || got[1] != "new" || got[2] != "cold" {
		t.Errorf("rotation = %v, %v; want seed, then never polled, then polled 25h ago", got, err)
	}
	if got, _ := s.BoardsInRotation(ctx, "workable", 24*time.Hour, 10); len(got) != 4 {
		t.Errorf("due boards = %v, want 4 (the cold board polled 5h ago is not due)", slugs(got))
	}
	if got, _ := s.BoardsToPoll(ctx, "workable", 24*time.Hour, 3); slugs(got)[1] != "hot" {
		t.Errorf("BoardsToPoll = %v, want hot boards right after the seeds as before", slugs(got))
	}
}

func TestBoardSlugKnown(t *testing.T) {
	ctx := context.Background()
	s, _ := newStore(t)
	if _, err := s.AddBoard(ctx, "lever", "raya", OriginDerived); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddBoard(ctx, "greenhouse", "gone", OriginDerived); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		s.MarkBoardPolled(ctx, "greenhouse", "gone", PollNotFound, false)
	}
	for slug, want := range map[string]bool{"raya": true, "bjak": false, "gone": false} {
		got, err := s.BoardSlugKnown(ctx, slug)
		if err != nil || got != want {
			t.Errorf("BoardSlugKnown(%q) = %v, %v; want %v", slug, got, err, want)
		}
	}
}
