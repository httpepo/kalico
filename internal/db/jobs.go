package db

import (
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/httpepo/kalico/internal/job"
)

const jobColumns = `id, source, external_id, ats, company_slug, company, company_key, title, location,
	locations_json, countries_json, workplace, url, apply_url, apply_email, description_html, description,
	requirements, company_info, salary, tags_json, language, region, published_at, date_only, first_seen_at,
	last_seen_at, status, reason, canonical_id, score, audit_category, audit_json, resume_path, updated_at, requeues, reopens`

// effectivePublished mirrors job.Posting.PublishedTime in SQL.
const effectivePublished = `(CASE WHEN published_at IS NOT NULL AND date_only = 0 THEN published_at ELSE first_seen_at END)`

func encodeList(l []string) string {
	if len(l) == 0 {
		return "[]"
	}
	b, _ := json.Marshal(l)
	return string(b)
}

func decodeList(s string) []string {
	var l []string
	if s != "" && s != "[]" {
		json.Unmarshal([]byte(s), &l)
	}
	return l
}

type scanner interface{ Scan(dest ...any) error }

func scanJob(row scanner) (*job.Job, error) {
	var (
		j                              job.Job
		locations, countries, tags     string
		workplace, status              string
		published, canonical           sql.NullInt64
		firstSeen, lastSeen, updatedAt int64
		dateOnly                       int
	)
	err := row.Scan(&j.ID, &j.Source, &j.ExternalID, &j.ATS, &j.CompanySlug, &j.Company, &j.CompanyKey, &j.Title,
		&j.Location, &locations, &countries, &workplace, &j.URL, &j.ApplyURL, &j.ApplyEmail, &j.DescriptionHTML,
		&j.Description, &j.Requirements, &j.CompanyInfo, &j.Salary, &tags, &j.Language, &j.Region, &published,
		&dateOnly, &firstSeen, &lastSeen, &status, &j.Reason, &canonical, &j.Score, &j.AuditCategory, &j.AuditJSON,
		&j.ResumePath, &updatedAt, &j.Requeues, &j.Reopens)
	if err != nil {
		return nil, err
	}
	j.Locations, j.Countries, j.Tags = decodeList(locations), decodeList(countries), decodeList(tags)
	j.Workplace, j.Status = job.Workplace(workplace), job.Status(status)
	j.PublishedAt, j.DateOnly = fromUnix(published), dateOnly == 1
	j.FirstSeenAt, j.LastSeenAt, j.UpdatedAt = time.Unix(firstSeen, 0), time.Unix(lastSeen, 0), time.Unix(updatedAt, 0)
	j.CanonicalID = canonical.Int64
	return &j, nil
}

func (s *Store) queryJobs(ctx context.Context, where string, args ...any) ([]*job.Job, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+jobColumns+` FROM jobs `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*job.Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// FindJob returns the stored job for a source posting, or nil.
func (s *Store) FindJob(ctx context.Context, source, externalID string) (*job.Job, error) {
	j, err := scanJob(s.db.QueryRowContext(ctx, `SELECT `+jobColumns+` FROM jobs WHERE source = ? AND external_id = ?`, source, externalID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return j, err
}

// GetJob returns a job by id.
func (s *Store) GetJob(ctx context.Context, id int64) (*job.Job, error) {
	j, err := scanJob(s.db.QueryRowContext(ctx, `SELECT `+jobColumns+` FROM jobs WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	return j, err
}

// InsertJob stores a new job and sets its ID.
func (s *Store) InsertJob(ctx context.Context, j *job.Job) error {
	now := s.Now()
	if j.FirstSeenAt.IsZero() {
		j.FirstSeenAt = now
	}
	if j.LastSeenAt.IsZero() {
		j.LastSeenAt = j.FirstSeenAt
	}
	if j.CompanyKey == "" {
		j.CompanyKey = job.CompanyKey(j.Company)
	}
	var canonical any
	if j.CanonicalID > 0 {
		canonical = j.CanonicalID
	}
	res, err := s.db.ExecContext(ctx, `INSERT INTO jobs (source, external_id, ats, company_slug, company, company_key,
		title, location, locations_json, countries_json, workplace, url, apply_url, apply_email, description_html,
		description, requirements, company_info, salary, tags_json, language, region, published_at, date_only,
		first_seen_at, last_seen_at, status, reason, canonical_id, score, audit_category, audit_json, resume_path,
		updated_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		j.Source, j.ExternalID, j.ATS, j.CompanySlug, j.Company, j.CompanyKey, j.Title, j.Location,
		encodeList(j.Locations), encodeList(j.Countries), string(j.Workplace), j.URL, j.ApplyURL, j.ApplyEmail,
		j.DescriptionHTML, j.Description, j.Requirements, j.CompanyInfo, j.Salary, encodeList(j.Tags), j.Language,
		j.Region, unix(j.PublishedAt), boolInt(j.DateOnly), j.FirstSeenAt.Unix(), j.LastSeenAt.Unix(), string(j.Status),
		j.Reason, canonical, j.Score, j.AuditCategory, j.AuditJSON, j.ResumePath, now.Unix())
	if err != nil {
		return err
	}
	j.ID, err = res.LastInsertId()
	return err
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// TouchJob records that a posting was seen again.
func (s *Store) TouchJob(ctx context.Context, id int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET last_seen_at = ? WHERE id = ?`, s.Now().Unix(), id)
	return err
}

// Reopen puts a job the rules had skipped back in the pipeline (status NEW)
// with the language, region and application e-mail of the new evaluation.
func (s *Store) Reopen(ctx context.Context, j *job.Job) error {
	now := s.Now().Unix()
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET status = ?, reason = '', language = ?, region = ?, apply_email = ?,
		last_seen_at = ?, updated_at = ? WHERE id = ?`, string(job.StatusNew), j.Language, j.Region, j.ApplyEmail, now, now, j.ID)
	if err == nil {
		j.Status, j.Reason = job.StatusNew, ""
	}
	return err
}

// SetStatus changes the status and reason of a job.
func (s *Store) SetStatus(ctx context.Context, id int64, status job.Status, reason string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET status = ?, reason = ?, updated_at = ? WHERE id = ?`,
		string(status), reason, s.Now().Unix(), id)
	return err
}

// ErrStatusChanged means the job was no longer in the status the change
// expected (another process moved it first): nothing was changed.
var ErrStatusChanged = errors.New("the job is no longer in the expected status")

// SetStatusFrom changes the status and reason of a job that is still in
// status from.
func (s *Store) SetStatusFrom(ctx context.Context, id int64, from, to job.Status, reason string) error {
	res, err := s.db.ExecContext(ctx, `UPDATE jobs SET status = ?, reason = ?, updated_at = ? WHERE id = ? AND status = ?`,
		string(to), reason, s.Now().Unix(), id, string(from))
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
	return nil
}

// Requeueing is the status a job leaves for the queue, the resume to send and
// why it goes back.
type Requeueing struct {
	From               job.Status
	ResumePath, Reason string
}

// Requeue puts a job that is still in r.From back in the queue with the resume
// to send, and returns how many times it was requeued.
func (s *Store) Requeue(ctx context.Context, id int64, r Requeueing) (int, error) {
	var requeues int
	err := s.db.QueryRowContext(ctx, `UPDATE jobs SET status = ?, reason = ?, resume_path = ?, requeues = requeues + 1,
		updated_at = ? WHERE id = ? AND status = ? RETURNING requeues`, string(job.StatusQueued), r.Reason, r.ResumePath,
		s.Now().Unix(), id, string(r.From)).Scan(&requeues)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrStatusChanged
	}
	return requeues, err
}

// Reopening is why a REJECTED job goes back to matching and the language and
// region its new evaluation gave.
type Reopening struct {
	Reason, Language, Region string
}

// ReopenRejected sends a job that is still REJECTED back to matching (NEW),
// without its old audit, and returns how many times it was reopened.
func (s *Store) ReopenRejected(ctx context.Context, id int64, r Reopening) (int, error) {
	var reopens int
	err := s.db.QueryRowContext(ctx, `UPDATE jobs SET status = ?, reason = ?, language = ?, region = ?, audit_category = '',
		audit_json = '', reopens = reopens + 1, updated_at = ? WHERE id = ? AND status = ? RETURNING reopens`,
		string(job.StatusNew), r.Reason, r.Language, r.Region, s.Now().Unix(), id, string(job.StatusRejected)).Scan(&reopens)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrStatusChanged
	}
	return reopens, err
}

// MarkDuplicate merges a job into its canonical posting, carrying over any
// application channel the canonical one lacks.
func (s *Store) MarkDuplicate(ctx context.Context, dup, canonical *job.Job) error {
	return s.tx(ctx, func(tx *sql.Tx) error {
		now := s.Now().Unix()
		if _, err := tx.ExecContext(ctx, `UPDATE jobs SET status = ?, canonical_id = ?, reason = ?, updated_at = ? WHERE id = ?`,
			string(job.StatusDuplicate), canonical.ID, "duplicate of #"+strconv.FormatInt(canonical.ID, 10), now, dup.ID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE jobs SET
			apply_email = CASE WHEN apply_email = '' THEN ? ELSE apply_email END,
			apply_url = CASE WHEN apply_url = '' THEN ? ELSE apply_url END,
			ats = CASE WHEN ats = '' THEN ? ELSE ats END,
			company_slug = CASE WHEN company_slug = '' THEN ? ELSE company_slug END,
			updated_at = ? WHERE id = ?`, dup.ApplyEmail, dup.ApplyURL, dup.ATS, dup.CompanySlug, now, canonical.ID)
		return err
	})
}

// MatchResult is what the matcher records about a job.
type MatchResult struct {
	Status        job.Status
	Reason        string
	Score         float64
	AuditCategory string
	AuditJSON     string
	ResumePath    string
}

// SaveMatch stores the outcome of the matching funnel for a job.
func (s *Store) SaveMatch(ctx context.Context, id int64, m MatchResult) error {
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET status = ?, reason = ?, score = ?, audit_category = ?,
		audit_json = ?, resume_path = ?, updated_at = ? WHERE id = ?`,
		string(m.Status), m.Reason, m.Score, m.AuditCategory, m.AuditJSON, m.ResumePath, s.Now().Unix(), id)
	return err
}

// SetResume stores the resume a job is sent with and the audit that holds its
// tailoring notes, without changing its status.
func (s *Store) SetResume(ctx context.Context, id int64, path, auditJSON string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET resume_path = ?, audit_json = ?, updated_at = ? WHERE id = ?`,
		path, auditJSON, s.Now().Unix(), id)
	return err
}

// SetScore stores the ranking score of a job without changing its status.
func (s *Store) SetScore(ctx context.Context, id int64, score float64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE jobs SET score = ?, updated_at = ? WHERE id = ?`, score, s.Now().Unix(), id)
	return err
}

// JobsByStatus lists jobs in the given statuses, newest first.
// AuditedJobs returns the jobs that have a stored auditor verdict, by id.
func (s *Store) AuditedJobs(ctx context.Context) ([]*job.Job, error) {
	return s.queryJobs(ctx, `WHERE audit_category <> '' ORDER BY id`)
}

func (s *Store) JobsByStatus(ctx context.Context, statuses ...job.Status) ([]*job.Job, error) {
	if len(statuses) == 0 {
		return nil, nil
	}
	args := make([]any, len(statuses))
	for i, st := range statuses {
		args[i] = string(st)
	}
	return s.queryJobs(ctx, `WHERE status IN (`+placeholders(len(statuses))+`) ORDER BY `+effectivePublished+` DESC`, args...)
}

// JobsSeenSince lists non-duplicate jobs first seen at or after since (the
// deduplication window).
func (s *Store) JobsSeenSince(ctx context.Context, since time.Time) ([]*job.Job, error) {
	return s.queryJobs(ctx, `WHERE status != ? AND first_seen_at >= ? ORDER BY id`, string(job.StatusDuplicate), since.Unix())
}

// NextQueued returns the next job to apply to: postings published at or after
// freshCutoff first (the < 4h priority lane), then by score.
func (s *Store) NextQueued(ctx context.Context, freshCutoff time.Time, exclude []int64) (*job.Job, error) {
	where := `WHERE status = ?`
	args := []any{string(job.StatusQueued)}
	if len(exclude) > 0 {
		where += ` AND id NOT IN (` + placeholders(len(exclude)) + `)`
		for _, id := range exclude {
			args = append(args, id)
		}
	}
	args = append(args, freshCutoff.Unix())
	jobs, err := s.queryJobs(ctx, where+` ORDER BY (`+effectivePublished+` >= ?) DESC, score DESC, `+effectivePublished+` DESC LIMIT 1`, args...)
	if err != nil || len(jobs) == 0 {
		return nil, err
	}
	return jobs[0], nil
}

// CountByStatus returns how many jobs are in each status.
func (s *Store) CountByStatus(ctx context.Context) (map[job.Status]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT status, COUNT(*) FROM jobs GROUP BY status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[job.Status]int{}
	for rows.Next() {
		var st string
		var n int
		if err := rows.Scan(&st, &n); err != nil {
			return nil, err
		}
		out[job.Status(st)] = n
	}
	return out, rows.Err()
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// GetEmbedding returns a cached embedding.
func (s *Store) GetEmbedding(ctx context.Context, jobID int64, model string) ([]float32, bool, error) {
	var blob []byte
	err := s.db.QueryRowContext(ctx, `SELECT vector FROM embeddings WHERE job_id = ? AND model = ?`, jobID, model).Scan(&blob)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	v := make([]float32, len(blob)/4)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(blob[i*4:]))
	}
	return v, true, nil
}

// PutEmbedding caches an embedding.
func (s *Store) PutEmbedding(ctx context.Context, jobID int64, model string, v []float32) error {
	blob := make([]byte, len(v)*4)
	for i, f := range v {
		binary.LittleEndian.PutUint32(blob[i*4:], math.Float32bits(f))
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO embeddings (job_id, model, vector) VALUES (?, ?, ?)
		ON CONFLICT(job_id, model) DO UPDATE SET vector = excluded.vector`, jobID, model, blob)
	return err
}
