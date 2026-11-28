-- Kalico schema v1. All timestamps are Unix seconds (UTC).

CREATE TABLE jobs (
  id               INTEGER PRIMARY KEY,
  source           TEXT    NOT NULL,
  external_id      TEXT    NOT NULL,
  ats              TEXT    NOT NULL DEFAULT '',
  company_slug     TEXT    NOT NULL DEFAULT '',
  company          TEXT    NOT NULL DEFAULT '',
  company_key      TEXT    NOT NULL DEFAULT '',
  title            TEXT    NOT NULL,
  location         TEXT    NOT NULL DEFAULT '',
  locations_json   TEXT    NOT NULL DEFAULT '[]',
  countries_json   TEXT    NOT NULL DEFAULT '[]',
  workplace        TEXT    NOT NULL DEFAULT '',
  url              TEXT    NOT NULL DEFAULT '',
  apply_url        TEXT    NOT NULL DEFAULT '',
  apply_email      TEXT    NOT NULL DEFAULT '',
  description_html TEXT    NOT NULL DEFAULT '',
  description      TEXT    NOT NULL DEFAULT '',
  requirements     TEXT    NOT NULL DEFAULT '',
  company_info     TEXT    NOT NULL DEFAULT '',
  salary           TEXT    NOT NULL DEFAULT '',
  tags_json        TEXT    NOT NULL DEFAULT '[]',
  language         TEXT    NOT NULL DEFAULT '',
  region           TEXT    NOT NULL DEFAULT '',
  published_at     INTEGER,
  date_only        INTEGER NOT NULL DEFAULT 0,
  first_seen_at    INTEGER NOT NULL,
  last_seen_at     INTEGER NOT NULL,
  status           TEXT    NOT NULL,
  reason           TEXT    NOT NULL DEFAULT '',
  canonical_id     INTEGER REFERENCES jobs(id),
  score            REAL    NOT NULL DEFAULT 0,
  audit_category   TEXT    NOT NULL DEFAULT '',
  audit_json       TEXT    NOT NULL DEFAULT '',
  resume_path      TEXT    NOT NULL DEFAULT '',
  updated_at       INTEGER NOT NULL,
  UNIQUE (source, external_id)
);
CREATE INDEX jobs_status ON jobs (status);
CREATE INDEX jobs_company_key ON jobs (company_key);
CREATE INDEX jobs_first_seen ON jobs (first_seen_at);

CREATE TABLE applications (
  id           INTEGER PRIMARY KEY,
  job_id       INTEGER NOT NULL REFERENCES jobs(id),
  channel      TEXT    NOT NULL,
  status       TEXT    NOT NULL,
  detail       TEXT    NOT NULL DEFAULT '',
  company_key  TEXT    NOT NULL DEFAULT '',
  started_at   INTEGER NOT NULL,
  finished_at  INTEGER,
  confirmed_at INTEGER
);
CREATE INDEX applications_company ON applications (company_key, status);
CREATE INDEX applications_started ON applications (started_at);

-- Company boards polled by the ATS collectors (config seeds + Common Crawl).
CREATE TABLE companies (
  ats              TEXT    NOT NULL,
  slug             TEXT    NOT NULL,
  origin           TEXT    NOT NULL,
  active           INTEGER NOT NULL DEFAULT 1,
  failures         INTEGER NOT NULL DEFAULT 0,
  added_at         INTEGER NOT NULL,
  last_polled_at   INTEGER,
  last_ok_at       INTEGER,
  last_relevant_at INTEGER,
  PRIMARY KEY (ats, slug)
);

-- USCIS H-1B Employer Data Hub, aggregated per employer.
CREATE TABLE us_visa_sponsors (
  company_key TEXT    PRIMARY KEY,
  name_norm   TEXT    NOT NULL,
  name        TEXT    NOT NULL,
  fiscal_year INTEGER NOT NULL,
  approvals   INTEGER NOT NULL,
  denials     INTEGER NOT NULL
);
CREATE INDEX us_visa_sponsors_name ON us_visa_sponsors (name_norm);

CREATE TABLE source_runs (
  id          INTEGER PRIMARY KEY,
  source      TEXT    NOT NULL,
  started_at  INTEGER NOT NULL,
  finished_at INTEGER,
  fetched     INTEGER NOT NULL DEFAULT 0,
  inserted    INTEGER NOT NULL DEFAULT 0,
  error       TEXT    NOT NULL DEFAULT ''
);
CREATE INDEX source_runs_source ON source_runs (source, started_at);

-- Circuit breaker per applicator adapter.
CREATE TABLE adapter_state (
  adapter              TEXT    PRIMARY KEY,
  consecutive_failures INTEGER NOT NULL DEFAULT 0,
  paused               INTEGER NOT NULL DEFAULT 0,
  paused_at            INTEGER,
  last_error           TEXT    NOT NULL DEFAULT '',
  updated_at           INTEGER NOT NULL
);

CREATE TABLE embeddings (
  job_id INTEGER NOT NULL REFERENCES jobs(id) ON DELETE CASCADE,
  model  TEXT    NOT NULL,
  vector BLOB    NOT NULL,
  PRIMARY KEY (job_id, model)
);

CREATE TABLE kv (
  key        TEXT    PRIMARY KEY,
  value      TEXT    NOT NULL,
  updated_at INTEGER NOT NULL
);
