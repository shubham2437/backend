-- name: CreateUserSession :one
INSERT INTO auth.user_sessions (user_id, refresh_token_hash, device_name, platform, ip_address, user_agent, expires_at, absolute_expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
RETURNING *;

-- name: GetUserSessionByHash :one
-- Matches either the current token or the immediately-previous one, so the
-- caller can tell a normal refresh apart from reuse of an already-rotated
-- token (the standard signal of a stolen refresh token).
SELECT * FROM auth.user_sessions
WHERE refresh_token_hash = $1 OR previous_token_hash = $1;

-- name: RotateUserSession :one
-- The presented token becomes previous_token_hash (so reuse is still
-- detectable during the grace period) and a new current token is set.
UPDATE auth.user_sessions
SET refresh_token_hash = $2,
    previous_token_hash = refresh_token_hash,
    rotated_at = now(),
    last_used_at = now(),
    expires_at = $3
WHERE id = $1 AND revoked_at IS NULL
RETURNING *;

-- name: RevokeUserSession :exec
UPDATE auth.user_sessions
SET revoked_at = now(),
    revoke_reason = $2
WHERE id = $1 AND revoked_at IS NULL;

-- name: RevokeAllUserSessions :exec
-- Used on logout-all / password change / suspected compromise.
UPDATE auth.user_sessions
SET revoked_at = now(),
    revoke_reason = $2
WHERE user_id = $1 AND revoked_at IS NULL;
