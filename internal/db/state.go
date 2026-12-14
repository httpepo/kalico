package db

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// SourceRun is one execution of a collector.
type SourceRun struct {
	Source     string
	StartedAt  time.Time
	FinishedAt time.Time
	Fetched    int
	Inserted   int
	Error      string
}

// StartSourceRun records the start of a collector run.
func (s *Store) StartSourceRun(ctx context.Context, source string) (int64, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO source_runs (source, started_at) VALUES (?, ?)`, source, s.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// FinishSourceRun records the end of a collector run.
func (s *Store) FinishSourceRun(ctx context.Context, id int64, fetched, inserted int, runErr error) error {
	msg := ""
	if runErr != nil {
		msg = runErr.Error()
	}
	_, err := s.db.ExecContext(ctx, `UPDATE source_runs SET finished_at = ?, fetched = ?, inserted = ?, error = ? WHERE id = ?`,
		s.Now().Unix(), fetched, inserted, msg, id)
	return err
}

// LastSourceRun returns when the source last ran (any outcome).
func (s *Store) LastSourceRun(ctx context.Context, source string) (time.Time, bool, error) {
	var t sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT MAX(started_at) FROM source_runs WHERE source = ?`, source).Scan(&t)
	if err != nil || !t.Valid {
		return time.Time{}, false, err
	}
	return time.Unix(t.Int64, 0), true, nil
}

// LastSourceRunFailedWith returns when the source last started a run whose
// error begins with prefix.
func (s *Store) LastSourceRunFailedWith(ctx context.Context, source, prefix string) (time.Time, bool, error) {
	var t sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT MAX(started_at) FROM source_runs WHERE source = ? AND substr(error, 1, ?) = ?`,
		source, len(prefix), prefix).Scan(&t)
	if err != nil || !t.Valid {
		return time.Time{}, false, err
	}
	return time.Unix(t.Int64, 0), true, nil
}

// SourceRunsSince counts runs of a source started at or after since.
func (s *Store) SourceRunsSince(ctx context.Context, source string, since time.Time) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM source_runs WHERE source = ? AND started_at >= ?`, source, since.Unix()).Scan(&n)
	return n, err
}

// LatestSourceRuns returns the most recent run of every source.
func (s *Store) LatestSourceRuns(ctx context.Context) ([]SourceRun, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT r.source, r.started_at, r.finished_at, r.fetched, r.inserted, r.error
		FROM source_runs r JOIN (SELECT source, MAX(id) AS id FROM source_runs GROUP BY source) last ON last.id = r.id
		ORDER BY r.source`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SourceRun
	for rows.Next() {
		var r SourceRun
		var started int64
		var finished sql.NullInt64
		if err := rows.Scan(&r.Source, &started, &finished, &r.Fetched, &r.Inserted, &r.Error); err != nil {
			return nil, err
		}
		r.StartedAt, r.FinishedAt = time.Unix(started, 0), fromUnix(finished)
		out = append(out, r)
	}
	return out, rows.Err()
}

// AdapterState is the circuit breaker state of an applicator adapter.
type AdapterState struct {
	Adapter             string
	ConsecutiveFailures int
	Paused              bool
	PausedAt            time.Time
	LastError           string
}

// GetAdapterState returns the breaker state (zero value when never used).
func (s *Store) GetAdapterState(ctx context.Context, adapter string) (AdapterState, error) {
	st := AdapterState{Adapter: adapter}
	var paused int
	var pausedAt sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT consecutive_failures, paused, paused_at, last_error FROM adapter_state WHERE adapter = ?`,
		adapter).Scan(&st.ConsecutiveFailures, &paused, &pausedAt, &st.LastError)
	if errors.Is(err, sql.ErrNoRows) {
		return st, nil
	}
	st.Paused, st.PausedAt = paused == 1, fromUnix(pausedAt)
	return st, err
}

// RecordAdapterResult updates the breaker: a success resets it, a failure
// increments the streak and pauses the adapter once threshold is reached.
func (s *Store) RecordAdapterResult(ctx context.Context, adapter string, success bool, errText string, threshold int) (AdapterState, error) {
	st, err := s.GetAdapterState(ctx, adapter)
	if err != nil {
		return st, err
	}
	now := s.Now()
	if success {
		st.ConsecutiveFailures, st.Paused, st.PausedAt, st.LastError = 0, false, time.Time{}, ""
	} else {
		st.ConsecutiveFailures++
		st.LastError = errText
		if st.ConsecutiveFailures >= threshold {
			st.Paused, st.PausedAt = true, now
		}
	}
	_, err = s.db.ExecContext(ctx, `INSERT INTO adapter_state (adapter, consecutive_failures, paused, paused_at, last_error, updated_at)
		VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT(adapter) DO UPDATE SET consecutive_failures = excluded.consecutive_failures,
		paused = excluded.paused, paused_at = excluded.paused_at, last_error = excluded.last_error, updated_at = excluded.updated_at`,
		adapter, st.ConsecutiveFailures, boolInt(st.Paused), unix(st.PausedAt), st.LastError, now.Unix())
	return st, err
}

// ResetAdapters clears every circuit breaker.
func (s *Store) ResetAdapters(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `UPDATE adapter_state SET consecutive_failures = 0, paused = 0, paused_at = NULL, updated_at = ?`, s.Now().Unix())
	return err
}

// AdapterStates lists every breaker.
func (s *Store) AdapterStates(ctx context.Context) ([]AdapterState, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT adapter FROM adapter_state ORDER BY adapter`)
	if err != nil {
		return nil, err
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			rows.Close()
			return nil, err
		}
		names = append(names, n)
	}
	rows.Close()
	var out []AdapterState
	for _, n := range names {
		st, err := s.GetAdapterState(ctx, n)
		if err != nil {
			return nil, err
		}
		out = append(out, st)
	}
	return out, nil
}

// applyPausedKey (kv) is set while `job-engine pause` holds the apply daemon;
// its updated_at is when applying paused.
const applyPausedKey = "apply:paused"

// PauseApplying holds the apply daemon before its next application. Pausing
// again keeps the first time.
func (s *Store) PauseApplying(ctx context.Context) error {
	now := s.Now()
	_, err := s.db.ExecContext(ctx, `INSERT INTO kv (key, value, updated_at) VALUES (?, ?, ?) ON CONFLICT(key) DO NOTHING`,
		applyPausedKey, now.Format(time.RFC3339), now.Unix())
	return err
}

// ResumeApplying lets the apply daemon apply again.
func (s *Store) ResumeApplying(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM kv WHERE key = ?`, applyPausedKey)
	return err
}

// ApplyingPausedSince returns when applying paused; ok is false when it is
// not paused.
func (s *Store) ApplyingPausedSince(ctx context.Context) (since time.Time, ok bool, err error) {
	var at int64
	err = s.db.QueryRowContext(ctx, `SELECT updated_at FROM kv WHERE key = ?`, applyPausedKey).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	return time.Unix(at, 0), true, nil
}
