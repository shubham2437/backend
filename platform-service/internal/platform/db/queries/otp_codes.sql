-- name: CreateOTPCode :one
INSERT INTO auth.otp_codes (user_id, channel, destination, purpose, code_hash, expires_at, request_ip)
VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING *;

-- name: GetLatestOTPCode :one
-- The live code for a destination+purpose — callers check expires_at,
-- consumed_at, and attempts vs. max_attempts themselves before accepting it.
SELECT * FROM auth.otp_codes
WHERE destination = $1 AND purpose = $2
ORDER BY created_at DESC
LIMIT 1;

-- name: CountRecentOTPCodes :one
-- Backs per-destination send-rate limiting (e.g. "5 per hour") without any
-- extra table — count rows already in otp_codes rather than a separate counter.
SELECT count(*) FROM auth.otp_codes
WHERE destination = $1 AND purpose = $2 AND created_at > $3;

-- name: IncrementOTPAttempts :one
UPDATE auth.otp_codes
SET attempts = attempts + 1
WHERE id = $1
RETURNING *;

-- name: ConsumeOTPCode :exec
UPDATE auth.otp_codes
SET consumed_at = now(),
    consumed_reason = $2
WHERE id = $1;
