-- 000001_auth.up.sql — identity: users, OTP codes, sessions, OAuth links, admins.
--
-- Runs as main_owner. Schema `auth` is created (AUTHORIZATION main_owner) by
-- deploy/postgres/init/03_grants_main_db.sh; main_svc gets DML on its tables
-- through ALTER DEFAULT PRIVILEGES there, so nothing is granted here.

-- Case-insensitive email column type. Created by the init script as superuser
-- (it lives in `public`); a no-op here.
CREATE EXTENSION IF NOT EXISTS citext;

-- users: one row per person. Every user has an email; phone is optional.
CREATE TABLE auth.users (
    id                    UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    full_name             TEXT        NOT NULL DEFAULT '' CHECK (char_length(full_name) <= 100),
    email                 CITEXT      NOT NULL CHECK (char_length(email) <= 254),
    phone                 TEXT        CHECK (phone IS NULL OR phone ~ '^\+[1-9][0-9]{7,14}$'), -- E.164
    password_hash         TEXT,                     -- bcrypt hash; NULL for OTP-only / Google-only users
    avatar_url            TEXT        CHECK (avatar_url IS NULL OR char_length(avatar_url) <= 2048),
    email_verified_at     TIMESTAMPTZ,
    phone_verified_at     TIMESTAMPTZ,
    account_type          TEXT        NOT NULL DEFAULT 'user'
                                      CHECK (account_type IN ('user', 'admin')),
    status                TEXT        NOT NULL DEFAULT 'active'
                                      CHECK (status IN ('active', 'disabled')),
    token_version         INT         NOT NULL DEFAULT 0, -- bump to invalidate every access token instantly
    last_login_at         TIMESTAMPTZ,
    created_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at            TIMESTAMPTZ NOT NULL DEFAULT now(),
    deleted_at            TIMESTAMPTZ
);

-- email/phone uniqueness must exclude soft-deleted users, so a deleted
-- account's email/phone can be reused by a new signup.
CREATE UNIQUE INDEX users_email_unique_idx ON auth.users (email) WHERE deleted_at IS NULL;
CREATE UNIQUE INDEX users_phone_unique_idx ON auth.users (phone) WHERE deleted_at IS NULL AND phone IS NOT NULL;

-- otp_codes: one-time codes sent by SMS or email. Only an HMAC of the code
-- is stored, never the code itself.
CREATE TABLE auth.otp_codes (
    id              UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id         UUID        REFERENCES auth.users(id) ON DELETE CASCADE, -- NULL when signing up a new phone
    channel         TEXT        NOT NULL CHECK (channel IN ('sms', 'email')),
    destination     TEXT        NOT NULL,             -- normalised phone (E.164) or lower-case email
    purpose         TEXT        NOT NULL CHECK (purpose IN
                                    ('phone_login', 'verify_email', 'password_reset', 'link_email', 'link_phone')),
    code_hash       TEXT        NOT NULL,             -- HMAC-SHA256(server_secret, purpose|destination|code)
    attempts        INT         NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    max_attempts    INT         NOT NULL DEFAULT 5 CHECK (max_attempts BETWEEN 1 AND 10),
    expires_at      TIMESTAMPTZ NOT NULL,
    consumed_at     TIMESTAMPTZ,
    consumed_reason TEXT        CHECK (consumed_reason IN ('verified', 'superseded', 'max_attempts')),
    request_ip      INET,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    deleted_at      TIMESTAMPTZ,

    CHECK (attempts <= max_attempts),
    CHECK (expires_at > created_at),
    CHECK ((consumed_at IS NULL) = (consumed_reason IS NULL)),

    -- destination format must match the channel
    CHECK (
        (channel = 'sms'   AND destination ~ '^\+[1-9][0-9]{7,14}$') OR
        (channel = 'email' AND destination ~ '^[^@\s]+@[^@\s]+\.[^@\s]+$' AND destination = lower(destination))
    ),

    -- purpose must match the channel
    CHECK (
        (purpose IN ('phone_login', 'link_phone')   AND channel = 'sms')   OR
        (purpose IN ('verify_email', 'link_email')  AND channel = 'email') OR
        (purpose = 'password_reset')
    )
);

-- Verify: newest active code for this destination + purpose
CREATE INDEX otp_codes_active_idx
    ON auth.otp_codes (destination, purpose, created_at DESC)
    WHERE consumed_at IS NULL AND deleted_at IS NULL;

-- Rate limiting: how many codes sent to this destination recently
CREATE INDEX otp_codes_rate_idx
    ON auth.otp_codes (destination, created_at DESC)
    WHERE deleted_at IS NULL;

-- Clean-up jobs and per-user lookups
CREATE INDEX otp_codes_user_idx ON auth.otp_codes (user_id) WHERE user_id IS NOT NULL;

-- user_sessions: long-lived sessions, stored as a hash of the refresh token.
-- Rotated on every use; reuse of the previous token revokes the session.
CREATE TABLE auth.user_sessions (
    id                   UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id              UUID        NOT NULL REFERENCES auth.users(id) ON DELETE CASCADE,
    refresh_token_hash   BYTEA       NOT NULL UNIQUE,     -- current token
    previous_token_hash  BYTEA,                           -- last rotated token (reuse check)
    rotated_at           TIMESTAMPTZ,                     -- for the short grace period
    device_name          TEXT        CHECK (device_name IS NULL OR char_length(device_name) <= 100),
    platform             TEXT        CHECK (platform IN ('web', 'android', 'ios')),
    ip_address           INET,
    user_agent           TEXT        CHECK (user_agent IS NULL OR char_length(user_agent) <= 500),
    expires_at           TIMESTAMPTZ NOT NULL,            -- sliding: moves forward on refresh
    absolute_expires_at  TIMESTAMPTZ NOT NULL,            -- hard limit: never moves
    last_used_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    revoked_at           TIMESTAMPTZ,
    revoke_reason        TEXT        CHECK (revoke_reason IN ('logout', 'logout_all', 'token_reuse',
                                                              'password_change', 'admin', 'session_limit')),
    created_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
    deleted_at           TIMESTAMPTZ,
    CHECK ((revoked_at IS NULL) = (revoke_reason IS NULL)),
    CHECK (expires_at <= absolute_expires_at)
);
CREATE INDEX user_sessions_user_active_idx ON auth.user_sessions (user_id, last_used_at DESC) WHERE revoked_at IS NULL AND deleted_at IS NULL;
CREATE INDEX user_sessions_prev_hash_idx   ON auth.user_sessions (previous_token_hash) WHERE previous_token_hash IS NOT NULL;

-- oauth_accounts: third-party sign-in identities (Google).
--
-- provider_user_id is the provider's stable subject id (Google's "sub"), NOT
-- the email: emails can change or be recycled, the subject cannot. A user may
-- have a password and/or linked providers. No provider refresh_token column on
-- purpose: sign-in only needs the ID token.
CREATE TABLE auth.oauth_accounts (
    id               UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id          UUID        NOT NULL REFERENCES auth.users(id) ON DELETE CASCADE,
    provider         TEXT        NOT NULL CHECK (provider IN ('google')),
    provider_user_id TEXT        NOT NULL CHECK (char_length(provider_user_id) BETWEEN 1 AND 255),
    email            CITEXT      CHECK (email IS NULL OR char_length(email) <= 254), -- as the provider reported it at link time
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_login_at    TIMESTAMPTZ,

    UNIQUE (provider, provider_user_id),  -- one external identity -> one user
    UNIQUE (user_id, provider)            -- one Google identity per user
);

-- iam_admins: back-office users with elevated access.
CREATE TABLE auth.iam_admins (
    id          UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id     UUID        NOT NULL REFERENCES auth.users(id) ON DELETE CASCADE,
    role        TEXT        NOT NULL DEFAULT 'reviewer'
                            CHECK (role IN ('super_admin', 'reviewer', 'support')),
    status      TEXT        NOT NULL DEFAULT 'active'
                            CHECK (status IN ('active', 'disabled')),
    created_by  UUID        REFERENCES auth.iam_admins(id) ON DELETE SET NULL,
    created_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    deleted_at  TIMESTAMPTZ
);

-- one admin row per user, excluding soft-deleted rows
CREATE UNIQUE INDEX iam_admins_user_unique_idx ON auth.iam_admins (user_id) WHERE deleted_at IS NULL;
