package db

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf16"
)

// ParseUSCIS reads a file exported from the USCIS H-1B Employer Data Hub.
// Both layouts are supported: the yearly files (Employer, Initial Approval,
// Continuing Approval, ...) and the current export (Employer (Petitioner)
// Name, New Employment Approval, Continuation Approval, ...), comma- or
// tab-separated, UTF-8 or UTF-16. Every "approval" column is summed per row.
func ParseUSCIS(r io.Reader) ([]VisaSponsor, error) {
	raw, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	text := decodeText(raw)
	sc := bufio.NewScanner(strings.NewReader(text))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	var headerLine string
	for sc.Scan() {
		if strings.TrimSpace(sc.Text()) != "" {
			headerLine = sc.Text()
			break
		}
	}
	if headerLine == "" {
		return nil, errors.New("uscis: empty file")
	}
	delim := ','
	if strings.Count(headerLine, "\t") > strings.Count(headerLine, ",") {
		delim = '\t'
	}
	cr := csv.NewReader(strings.NewReader(text))
	cr.Comma = delim
	cr.FieldsPerRecord = -1
	cr.LazyQuotes = true
	header, err := cr.Read()
	if err != nil {
		return nil, fmt.Errorf("uscis header: %w", err)
	}
	employer, year := -1, -1
	var approvals, denials []int
	for i, h := range header {
		n := strings.ToLower(strings.TrimSpace(strings.Trim(h, "\ufeff\"")))
		switch {
		case strings.Contains(n, "approval"):
			approvals = append(approvals, i)
		case strings.Contains(n, "denial"):
			denials = append(denials, i)
		case strings.Contains(n, "fiscal year"):
			year = i
		case strings.Contains(n, "employer") && employer < 0:
			employer = i
		}
	}
	if employer < 0 || len(approvals) == 0 {
		return nil, fmt.Errorf("uscis: unrecognized header %q", headerLine)
	}
	var out []VisaSponsor
	for {
		rec, err := cr.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return out, fmt.Errorf("uscis line: %w", err)
		}
		if employer >= len(rec) || strings.TrimSpace(rec[employer]) == "" {
			continue
		}
		v := VisaSponsor{Name: strings.TrimSpace(rec[employer])}
		if year >= 0 && year < len(rec) {
			v.FiscalYear, _ = strconv.Atoi(strings.TrimSpace(rec[year]))
		}
		for _, i := range approvals {
			v.Approvals += number(rec, i)
		}
		for _, i := range denials {
			v.Denials += number(rec, i)
		}
		out = append(out, v)
	}
	return out, nil
}

func number(rec []string, i int) int {
	if i >= len(rec) {
		return 0
	}
	n, _ := strconv.Atoi(strings.NewReplacer(",", "", " ", "", "\"", "").Replace(rec[i]))
	return n
}

// decodeText handles UTF-16 (with BOM) and UTF-8 BOMs.
func decodeText(b []byte) string {
	switch {
	case bytes.HasPrefix(b, []byte{0xFF, 0xFE}), bytes.HasPrefix(b, []byte{0xFE, 0xFF}):
		le := b[0] == 0xFF
		b = b[2:]
		u := make([]uint16, len(b)/2)
		for i := range u {
			if le {
				u[i] = uint16(b[2*i]) | uint16(b[2*i+1])<<8
			} else {
				u[i] = uint16(b[2*i])<<8 | uint16(b[2*i+1])
			}
		}
		return string(utf16.Decode(u))
	case bytes.HasPrefix(b, []byte{0xEF, 0xBB, 0xBF}):
		return string(b[3:])
	}
	return string(b)
}
