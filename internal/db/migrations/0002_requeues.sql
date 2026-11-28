-- Times `job-engine requeue` put a FAILED job back in the queue.

ALTER TABLE jobs ADD COLUMN requeues INTEGER NOT NULL DEFAULT 0;
