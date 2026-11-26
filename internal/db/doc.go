// Package db owns the local SQLite database (modernc.org/sqlite: pure Go, no
// CGO): schema migrations, the job state machine (collected → matched →
// submitted → confirmed, or skipped with a reason), per-company application
// cooldowns (90–180 days) and the us_visa_sponsors table imported from the
// USCIS H-1B Employer Data Hub.
package db
