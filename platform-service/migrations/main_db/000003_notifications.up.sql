-- 000003_notifications.up.sql — background job queue for the worker process.
--
-- The API and the worker are separate pods/containers; they don't talk to
-- each other directly. The API enqueues a row here (in the same
-- transaction as the work that triggered it, where possible) and the
-- worker polls this table and claims rows with FOR UPDATE SKIP LOCKED, so
-- multiple worker replicas can run safely without double-processing a job.

CREATE TABLE notifications.jobs (
    id           UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    job_type     TEXT        NOT NULL CHECK (char_length(job_type) <= 100),
    payload      JSONB       NOT NULL DEFAULT '{}'::jsonb,
    status       TEXT        NOT NULL DEFAULT 'pending'
                             CHECK (status IN ('pending', 'processing', 'done', 'failed')),
    attempts     INT         NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    max_attempts INT         NOT NULL DEFAULT 5 CHECK (max_attempts BETWEEN 1 AND 20),
    run_after    TIMESTAMPTZ NOT NULL DEFAULT now(), -- claimable once now() >= run_after; also used for backoff
    last_error   TEXT        CHECK (last_error IS NULL OR char_length(last_error) <= 2000),
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
    done_at      TIMESTAMPTZ,

    CHECK (attempts <= max_attempts)
);

-- What the worker's claim query scans: the next runnable pending jobs.
CREATE INDEX jobs_claim_idx ON notifications.jobs (run_after) WHERE status = 'pending';
