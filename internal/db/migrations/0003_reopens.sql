-- Times a REJECTED job went back to matching (a new master_cv.yaml or
-- `job-engine requeue <id>`), counted apart from the FAILED requeues.

ALTER TABLE jobs ADD COLUMN reopens INTEGER NOT NULL DEFAULT 0;
