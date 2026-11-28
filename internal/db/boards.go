package db

import (
	"context"
	"database/sql"
	"time"
)

// Board origins.
const (
	OriginConfig      = "config"
	OriginCommonCrawl = "commoncrawl"
	OriginDerived     = "derived" // learned from an ATS link found on a job board
)

// Board is a company job board on an ATS.
type Board struct {
	ATS            string
	Slug           string
	Origin         string
	Failures       int
	LastPolledAt   time.Time
	LastRelevantAt time.Time
}

// AddBoard registers a board; re-adding a config board reactivates it.
func (s *Store) AddBoard(ctx context.Context, ats, slug, origin string) (added bool, err error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO companies (ats, slug, origin, added_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(ats, slug) DO NOTHING`, ats, slug, origin, s.Now().Unix())
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	if n == 0 && origin == OriginConfig {
		_, err = s.db.ExecContext(ctx, `UPDATE companies SET origin = ?, active = 1, failures = 0 WHERE ats = ? AND slug = ?`,
			OriginConfig, ats, slug)
	}
	return n > 0, err
}

// dueBoards selects the boards of an ATS due this cycle: config seeds and
// boards with a relevant posting in the last 30 days ("hot") every cycle,
// the rest ("cold") once per coldEvery.
const dueBoards = `SELECT ats, slug, origin, failures, last_polled_at, last_relevant_at
		FROM companies
		WHERE ats = ? AND active = 1 AND (origin = ? OR last_relevant_at >= ? OR last_polled_at IS NULL OR last_polled_at <= ?)`

// BoardsToPoll selects the boards of an ATS to poll this cycle: config seeds
// and boards with a relevant posting in the last 30 days every cycle, the
// rest ("cold") once per coldEvery, least recently polled first.
func (s *Store) BoardsToPoll(ctx context.Context, ats string, coldEvery time.Duration, limit int) ([]Board, error) {
	hot, cold := s.pollCutoffs(coldEvery)
	return s.boards(ctx, dueBoards+`
		ORDER BY (origin = ?) DESC, (last_relevant_at >= ?) DESC, COALESCE(last_polled_at, 0) ASC
		LIMIT ?`, ats, OriginConfig, hot, cold, OriginConfig, hot, limit)
}

// BoardsInRotation selects the same due boards as BoardsToPoll for an ATS
// read in batches smaller than its hot boards: config seeds first, then the
// least recently polled, hot or not, so the boards left out of one run come
// first in the next.
func (s *Store) BoardsInRotation(ctx context.Context, ats string, coldEvery time.Duration, limit int) ([]Board, error) {
	hot, cold := s.pollCutoffs(coldEvery)
	return s.boards(ctx, dueBoards+`
		ORDER BY (origin = ?) DESC, COALESCE(last_polled_at, 0) ASC
		LIMIT ?`, ats, OriginConfig, hot, cold, OriginConfig, limit)
}

// pollCutoffs returns the Unix times since which a relevant posting makes a
// board hot and before which a cold board's last poll makes it due.
func (s *Store) pollCutoffs(coldEvery time.Duration) (hot, cold int64) {
	now := s.Now()
	return now.Add(-30 * 24 * time.Hour).Unix(), now.Add(-coldEvery).Unix()
}

func (s *Store) boards(ctx context.Context, query string, args ...any) ([]Board, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Board
	for rows.Next() {
		var b Board
		var polled, relevant sql.NullInt64
		if err := rows.Scan(&b.ATS, &b.Slug, &b.Origin, &b.Failures, &polled, &relevant); err != nil {
			return nil, err
		}
		b.LastPolledAt, b.LastRelevantAt = fromUnix(polled), fromUnix(relevant)
		out = append(out, b)
	}
	return out, rows.Err()
}

// PollOutcome is the result of polling one board.
type PollOutcome int

const (
	PollOK       PollOutcome = iota
	PollNotFound             // 404: the slug does not exist (anymore)
	PollError                // transient failure; counts nothing against the board
)

// MarkBoardPolled records a poll. Three consecutive 404s deactivate a board.
func (s *Store) MarkBoardPolled(ctx context.Context, ats, slug string, outcome PollOutcome, relevant bool) error {
	now := s.Now().Unix()
	var err error
	switch outcome {
	case PollOK:
		var rel any
		if relevant {
			rel = now
		}
		_, err = s.db.ExecContext(ctx, `UPDATE companies SET last_polled_at = ?, last_ok_at = ?, failures = 0,
			last_relevant_at = COALESCE(?, last_relevant_at) WHERE ats = ? AND slug = ?`, now, now, rel, ats, slug)
	case PollNotFound:
		_, err = s.db.ExecContext(ctx, `UPDATE companies SET last_polled_at = ?, failures = failures + 1,
			active = CASE WHEN failures + 1 >= 3 THEN 0 ELSE active END WHERE ats = ? AND slug = ?`, now, ats, slug)
	default:
		_, err = s.db.ExecContext(ctx, `UPDATE companies SET last_polled_at = ? WHERE ats = ? AND slug = ?`, now, ats, slug)
	}
	return err
}

// BoardSlugKnown reports whether an active board with this slug is registered
// on any ATS.
func (s *Store) BoardSlugKnown(ctx context.Context, slug string) (bool, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM companies WHERE slug = ? AND active = 1`, slug).Scan(&n)
	return n > 0, err
}

// BoardCounts returns active board counts per ATS.
func (s *Store) BoardCounts(ctx context.Context) (map[string]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT ats, COUNT(*) FROM companies WHERE active = 1 GROUP BY ats`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var ats string
		var n int
		if err := rows.Scan(&ats, &n); err != nil {
			return nil, err
		}
		out[ats] = n
	}
	return out, rows.Err()
}
