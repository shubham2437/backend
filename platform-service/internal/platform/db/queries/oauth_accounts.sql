-- name: GetOAuthAccount :one
-- Only identities whose user still exists (soft-deleted users are ignored).
SELECT oa.* FROM auth.oauth_accounts oa
JOIN auth.users u ON u.id = oa.user_id AND u.deleted_at IS NULL
WHERE oa.provider = $1 AND oa.provider_user_id = $2;

-- name: CreateOAuthAccount :one
-- ON CONFLICT only fires for an identity whose previous owner was
-- soft-deleted (GetOAuthAccount ignores those), and hands it to the new user.
INSERT INTO auth.oauth_accounts (user_id, provider, provider_user_id, email, last_login_at)
VALUES ($1, $2, $3, $4, now())
ON CONFLICT (provider, provider_user_id)
DO UPDATE SET user_id = EXCLUDED.user_id, email = EXCLUDED.email, last_login_at = now()
RETURNING *;

-- name: TouchOAuthAccount :exec
UPDATE auth.oauth_accounts
SET last_login_at = now()
WHERE id = $1;
