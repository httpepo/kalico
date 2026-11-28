package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/httpepo/kalico/internal/job"
)

// VisaSponsor is one employer aggregated from the USCIS H-1B Employer Data Hub.
type VisaSponsor struct {
	Name       string
	FiscalYear int
	Approvals  int
	Denials    int
}

// ReplaceVisaSponsors swaps the whole us_visa_sponsors table in one
// transaction, merging rows that normalize to the same employer.
func (s *Store) ReplaceVisaSponsors(ctx context.Context, rows []VisaSponsor) (int, error) {
	merged := map[string]*VisaSponsor{}
	var order []string
	for _, r := range rows {
		key := job.CompanyKey(r.Name)
		if key == "" {
			continue
		}
		if m, ok := merged[key]; ok {
			m.Approvals += r.Approvals
			m.Denials += r.Denials
			if r.FiscalYear > m.FiscalYear {
				m.FiscalYear = r.FiscalYear
			}
			continue
		}
		c := r
		merged[key] = &c
		order = append(order, key)
	}
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM us_visa_sponsors`); err != nil {
			return err
		}
		stmt, err := tx.PrepareContext(ctx, `INSERT INTO us_visa_sponsors (company_key, name_norm, name, fiscal_year, approvals, denials)
			VALUES (?, ?, ?, ?, ?, ?)`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, key := range order {
			m := merged[key]
			if _, err := stmt.ExecContext(ctx, key, job.NormalizeCompany(m.Name), m.Name, m.FiscalYear, m.Approvals, m.Denials); err != nil {
				return err
			}
		}
		return nil
	})
	return len(order), err
}

// VisaApprovals looks an employer up by name: exact key first, then the
// employer whose normalized name starts with the company's name as whole
// words ("Meta" -> "META PLATFORMS INC"), preferring the most approvals.
func (s *Store) VisaApprovals(ctx context.Context, company string) (approvals int, found bool, err error) {
	key := job.CompanyKey(company)
	if key == "" {
		return 0, false, nil
	}
	err = s.db.QueryRowContext(ctx, `SELECT approvals FROM us_visa_sponsors WHERE company_key = ?`, key).Scan(&approvals)
	if err == nil {
		return approvals, true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return 0, false, err
	}
	name := job.NormalizeCompany(company)
	if len(name) < 4 {
		return 0, false, nil
	}
	err = s.db.QueryRowContext(ctx, `SELECT approvals FROM us_visa_sponsors WHERE name_norm LIKE ? ESCAPE '\'
		ORDER BY approvals DESC LIMIT 1`, escapeLike(name)+" %").Scan(&approvals)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	return approvals, err == nil, err
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// VisaSponsorCount returns the number of employers loaded.
func (s *Store) VisaSponsorCount(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM us_visa_sponsors`).Scan(&n)
	return n, err
}
