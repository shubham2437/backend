-- name: EnqueueJob :one
INSERT INTO notifications.jobs (job_type, payload)
VALUES ($1, $2)
RETURNING *;

-- name: ClaimJobs :many
-- Atomically claims up to $1 runnable jobs for this worker: the inner
-- SELECT locks rows with FOR UPDATE SKIP LOCKED so concurrent worker
-- replicas never grab the same job, and the outer UPDATE flips them to
-- 'processing' in the same statement.
UPDATE notifications.jobs
SET status = 'processing', updated_at = now()
WHERE id IN (
    SELECT id FROM notifications.jobs
    WHERE status = 'pending' AND run_after <= now()
    ORDER BY run_after
    LIMIT $1
    FOR UPDATE SKIP LOCKED
)
RETURNING *;

-- name: CompleteJob :exec
UPDATE notifications.jobs
SET status = 'done', done_at = now(), updated_at = now()
WHERE id = $1;

-- name: FailJob :exec
-- Retries with a linear backoff (attempts * $3) until max_attempts is hit,
-- then the job is marked 'failed' for good and the worker stops retrying it.
UPDATE notifications.jobs
SET status = CASE WHEN attempts + 1 >= max_attempts THEN 'failed' ELSE 'pending' END,
    attempts = attempts + 1,
    last_error = $2,
    run_after = now() + (sqlc.arg(backoff_step)::interval * (attempts + 1)),
    updated_at = now()
WHERE id = $1;
