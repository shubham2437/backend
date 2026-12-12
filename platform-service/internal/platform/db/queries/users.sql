-- name: RegisterUser :one
INSERT INTO auth.users (full_name, email, phone, password_hash)
VALUES ($1, $2, $3, $4)
RETURNING *;

-- name: GetUserByID :one
SELECT * FROM auth.users
WHERE id = $1 AND deleted_at IS NULL;

-- name: GetUserByEmail :one
SELECT * FROM auth.users
WHERE email = $1 AND deleted_at IS NULL;

-- name: GetUserByPhone :one
SELECT * FROM auth.users
WHERE phone = $1;

-- name: SetEmailVerified :exec
UPDATE auth.users
SET email_verified_at = now()
WHERE id = $1;

-- name: SetPhoneVerified :exec
UPDATE auth.users
SET phone_verified_at = now()
WHERE id = $1;

-- name: RecordLoginSuccess :exec
UPDATE auth.users
SET last_login_at = now()
WHERE id = $1;

-- name: BumpTokenVersion :exec
-- Invalidates every previously issued access token for this user instantly
-- (used on password change / suspected compromise), independent of refresh
-- token revocation.
UPDATE auth.users
SET token_version = token_version + 1
WHERE id = $1;

-- name: SetUserStatus :exec
UPDATE auth.users
SET status = $2
WHERE id = $1;

-- name: UpdatePasswordHash :exec
-- Lazy cost upgrade after a successful login (authkit.NeedsRehash). Does not
-- bump token_version: the password itself hasn't changed.
UPDATE auth.users
SET password_hash = $2,
    updated_at = now()
WHERE id = $1;

-- name: SetPassword :exec
-- Password change/reset: stores the new hash and bumps token_version in the
-- same statement, so every access token issued before this instantly dies.
UPDATE auth.users
SET password_hash = $2,
    token_version = token_version + 1,
    updated_at = now()
WHERE id = $1;

-- name: SetUserAvatar :exec
UPDATE auth.users
SET avatar_url = $2,
    updated_at = now()
WHERE id = $1;

-- name: UpdateUserContact :one
-- Sets the display name and mobile number. A changed number is unverified
-- again (phone_verified_at cleared); re-saving the same one keeps it.
UPDATE auth.users
SET full_name         = $2,
    phone             = $3,
    phone_verified_at = CASE WHEN phone IS DISTINCT FROM $3::text THEN NULL ELSE phone_verified_at END,
    updated_at        = now()
WHERE id = $1 AND deleted_at IS NULL
RETURNING *;
