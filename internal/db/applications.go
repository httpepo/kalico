package db

import (
	"context"
	"database/sql"
	"time"

	"github.com/httpepo/kalico/internal/job"
)

// Application is one attempt to apply to a job.
type Application struct {
	ID          int64
	JobID       int64
	Channel     string
	Status      job.Status
	Detail      string
	CompanyKey  string
	StartedAt   time.Time
	FinishedAt  time.Time
	ConfirmedAt time.Time
	// Joined from jobs for reporting and confirmation matching.
	Company    string
	Title      string
	ResumePath string
}

// StartApplication records the beginning of an attempt.
func (s *Store) StartApplication(ctx context.Context, jobID int64, channel, companyKey string) (int64, error) {
	res, err := s.db.ExecContext(ctx, `INSERT INTO applications (job_id, channel, status, company_key, started_at)
		VALUES (?, ?, 'IN_PROGRESS', ?, ?)`, jobID, channel, companyKey, s.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// FinishApplication records the outcome of an attempt and mirrors it on the job.
func (s *Store) FinishApplication(ctx context.Context, appID, jobID int64, status job.Status, detail string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		now := s.Now().Unix()
		if _, err := tx.ExecContext(ctx, `UPDATE applications SET status = ?, detail = ?, finished_at = ? WHERE id = ?`,
			string(status), detail, now, appID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE jobs SET status = ?, reason = ?, updated_at = ? WHERE id = ?`,
			string(status), detail, now, jobID)
		return err
	})
}

// ConfirmApplication marks a submitted application as confirmed by e-mail.
func (s *Store) ConfirmApplication(ctx context.Context, appID, jobID int64) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		now := s.Now().Unix()
		if _, err := tx.ExecContext(ctx, `UPDATE applications SET status = ?, confirmed_at = ? WHERE id = ?`,
			string(job.StatusConfirmed), now, appID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE jobs SET status = ?, updated_at = ? WHERE id = ?`,
			string(job.StatusConfirmed), now, jobID)
		return err
	})
}

// SubmittedSince counts the engine's successful submissions started at or
// after since (the daily cap); applications made by hand do not count.
func (s *Store) SubmittedSince(ctx context.Context, since time.Time) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM applications WHERE status IN (?, ?) AND channel != ? AND started_at >= ?`,
		string(job.StatusSubmitted), string(job.StatusConfirmed), job.ChannelManual, since.Unix()).Scan(&n)
	return n, err
}

// MarkApplied records an application made by hand (channel manual) to a job
// that is not SUBMITTED or CONFIRMED yet, and marks the job SUBMITTED: the
// company cooldown counts it, the daily cap does not.
func (s *Store) MarkApplied(ctx context.Context, jobID int64, detail string) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		now := s.Now().Unix()
		res, err := tx.ExecContext(ctx, `UPDATE jobs SET status = ?, reason = ?, updated_at = ? WHERE id = ? AND status NOT IN (?, ?)`,
			string(job.StatusSubmitted), detail, now, jobID, string(job.StatusSubmitted), string(job.StatusConfirmed))
		if err != nil {
			return err
		}
		changed, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if changed == 0 {
			return ErrStatusChanged
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO applications (job_id, channel, status, detail, company_key, started_at, finished_at)
			SELECT id, ?, ?, ?, company_key, ?, ? FROM jobs WHERE id = ?`,
			job.ChannelManual, string(job.StatusSubmitted), detail, now, now, jobID)
		return err
	})
}

// LastSubmissionTo returns when the company last received an application.
func (s *Store) LastSubmissionTo(ctx context.Context, companyKey string) (time.Time, bool, error) {
	var t sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT MAX(started_at) FROM applications WHERE company_key = ? AND status IN (?, ?)`,
		companyKey, string(job.StatusSubmitted), string(job.StatusConfirmed)).Scan(&t)
	if err != nil || !t.Valid {
		return time.Time{}, false, err
	}
	return time.Unix(t.Int64, 0), true, nil
}

// PendingConfirmations lists submitted, unconfirmed applications since a time.
func (s *Store) PendingConfirmations(ctx context.Context, since time.Time) ([]Application, error) {
	return s.applications(ctx, `WHERE a.status = ? AND a.started_at >= ?`, string(job.StatusSubmitted), since.Unix())
}

// RecentApplications lists the latest attempts for status reporting.
func (s *Store) RecentApplications(ctx context.Context, limit int) ([]Application, error) {
	return s.applications(ctx, `ORDER BY a.started_at DESC LIMIT ?`, limit)
}

func (s *Store) applications(ctx context.Context, where string, args ...any) ([]Application, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT a.id, a.job_id, a.channel, a.status, a.detail, a.company_key,
		a.started_at, a.finished_at, a.confirmed_at, j.company, j.title, j.resume_path
		FROM applications a JOIN jobs j ON j.id = a.job_id `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Application
	for rows.Next() {
		var a Application
		var status string
		var started int64
		var finished, confirmed sql.NullInt64
		if err := rows.Scan(&a.ID, &a.JobID, &a.Channel, &status, &a.Detail, &a.CompanyKey, &started, &finished,
			&confirmed, &a.Company, &a.Title, &a.ResumePath); err != nil {
			return nil, err
		}
		a.Status = job.Status(status)
		a.StartedAt, a.FinishedAt, a.ConfirmedAt = time.Unix(started, 0), fromUnix(finished), fromUnix(confirmed)
		out = append(out, a)
	}
	return out, rows.Err()
}
