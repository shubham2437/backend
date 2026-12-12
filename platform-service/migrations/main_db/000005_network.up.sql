-- 000005_network.up.sql — invites, seller<->buyer connections, and the access rule.

-- Invites can target someone not registered yet (phone/email) or be a share
-- link anyone with the token can accept.
CREATE TABLE network.invites (
    id               UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    seller_id        UUID        NOT NULL REFERENCES business.businesses(id) ON DELETE CASCADE,
    created_by       UUID        REFERENCES auth.users(id) ON DELETE SET NULL,
    channel          TEXT        NOT NULL CHECK (channel IN ('phone','email','link')),
    invitee_phone    TEXT        CHECK (invitee_phone IS NULL OR invitee_phone ~ '^\+[1-9][0-9]{7,14}$'), -- E.164, same as auth.users.phone
    invitee_email    CITEXT      CHECK (invitee_email IS NULL OR char_length(invitee_email) <= 254),     -- same type as auth.users.email
    invitee_name     TEXT        CHECK (invitee_name IS NULL OR char_length(invitee_name) <= 100),
    token_hash       BYTEA       NOT NULL,           -- sha256 of the token in the link; never store the raw token
    max_uses         INT         NOT NULL DEFAULT 1 CHECK (max_uses BETWEEN 1 AND 1000),
    use_count        INT         NOT NULL DEFAULT 0 CHECK (use_count >= 0),
    message          TEXT        CHECK (message IS NULL OR char_length(message) <= 500),
    status           TEXT        NOT NULL DEFAULT 'pending'
                                 CHECK (status IN ('pending','accepted','declined','revoked','expired')),
    expires_at       TIMESTAMPTZ NOT NULL,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),

    CHECK (channel <> 'phone' OR invitee_phone IS NOT NULL),
    CHECK (channel <> 'email' OR invitee_email IS NOT NULL),
    CHECK (channel =  'link'  OR max_uses = 1),       -- personal invites are single use
    CHECK (use_count <= max_uses)
);
CREATE UNIQUE INDEX invites_token_idx ON network.invites (token_hash);
-- no duplicate pending invite to the same phone/email from the same seller
CREATE UNIQUE INDEX invites_pending_phone_idx ON network.invites (seller_id, invitee_phone)
    WHERE status = 'pending' AND invitee_phone IS NOT NULL;
CREATE UNIQUE INDEX invites_pending_email_idx ON network.invites (seller_id, invitee_email)
    WHERE status = 'pending' AND invitee_email IS NOT NULL;
-- "invites waiting for me" when a user signs up / logs in with this phone or email
CREATE INDEX invites_phone_lookup_idx ON network.invites (invitee_phone)        WHERE status = 'pending';
CREATE INDEX invites_email_lookup_idx ON network.invites (invitee_email)        WHERE status = 'pending';
CREATE INDEX invites_seller_idx       ON network.invites (seller_id, status, created_at DESC);
CREATE INDEX invites_expiry_idx       ON network.invites (expires_at)           WHERE status = 'pending';

-- One row per (seller, buyer) pair, for life. Disconnect/reconnect change
-- `status` on the same row; history goes to iam_binding_events.
CREATE TABLE network.iam_binding (
    id                 UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    seller_id          UUID        NOT NULL REFERENCES business.businesses(id) ON DELETE RESTRICT,
    buyer_id           UUID        NOT NULL REFERENCES business.businesses(id) ON DELETE RESTRICT,
    status             TEXT        NOT NULL DEFAULT 'active'
                                   CHECK (status IN ('active','disconnected','blocked')),
    invite_id          UUID        REFERENCES network.invites(id) ON DELETE SET NULL,  -- how it started
    -- seller-side settings for this buyer
    seller_label       TEXT        CHECK (seller_label IS NULL OR char_length(seller_label) <= 100), -- "Sharma Traders - Pune"
    seller_note        TEXT        CHECK (seller_note  IS NULL OR char_length(seller_note)  <= 500), -- private to seller
    -- lifecycle
    connected_at       TIMESTAMPTZ NOT NULL DEFAULT now(),   -- latest (re)connect
    disconnected_at    TIMESTAMPTZ,
    disconnected_by    UUID        REFERENCES business.businesses(id) ON DELETE SET NULL, -- which side ended it
    disconnect_reason  TEXT        CHECK (disconnect_reason IS NULL OR char_length(disconnect_reason) <= 300),
    created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at         TIMESTAMPTZ NOT NULL DEFAULT now(),

    CHECK (seller_id <> buyer_id),
    CHECK (status = 'active' OR disconnected_at IS NOT NULL),
    CHECK (status <> 'active' OR disconnected_at IS NULL),
    CHECK (disconnected_by IS NULL OR disconnected_by IN (seller_id, buyer_id))
);
CREATE UNIQUE INDEX iam_binding_pair_idx ON network.iam_binding (seller_id, buyer_id);
-- buyer's "my sellers" list and the access check
CREATE INDEX iam_binding_buyer_active_idx  ON network.iam_binding (buyer_id, seller_id) WHERE status = 'active';
-- seller's "my buyers" list
CREATE INDEX iam_binding_seller_status_idx ON network.iam_binding (seller_id, status, connected_at DESC);

-- Append-only audit of everything that happened to a connection.
CREATE TABLE network.iam_binding_events (
    id             UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    binding_id     UUID        NOT NULL REFERENCES network.iam_binding(id) ON DELETE CASCADE,
    event          TEXT        NOT NULL CHECK (event IN
                       ('connected','disconnected','reconnected','blocked','unblocked')),
    actor_business UUID        REFERENCES business.businesses(id) ON DELETE SET NULL,
    actor_user     UUID        REFERENCES auth.users(id) ON DELETE SET NULL,
    invite_id      UUID        REFERENCES network.invites(id) ON DELETE SET NULL,
    note           TEXT        CHECK (note IS NULL OR char_length(note) <= 300),
    created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX iam_binding_events_binding_idx ON network.iam_binding_events (binding_id, created_at DESC);

-- The access rule, in one place. Every buyer-facing query for products, media
-- or orders goes through this, so it is never re-implemented differently.
CREATE FUNCTION network.buyer_can_view_store(p_buyer UUID, p_store UUID)
RETURNS BOOLEAN LANGUAGE sql STABLE AS $$
    SELECT EXISTS (
        SELECT 1
        FROM   store.stores s
        JOIN   network.iam_binding c
               ON c.seller_id = s.business_id
              AND c.buyer_id  = p_buyer
              AND c.status    = 'active'
        JOIN   business.businesses sb ON sb.id = s.business_id   -- seller
        JOIN   business.businesses bb ON bb.id = c.buyer_id      -- buyer
        WHERE  s.id = p_store
          AND  s.status = 'active'
          AND  s.deleted_at IS NULL
          AND  sb.status = 'active' AND sb.deleted_at IS NULL
          AND  bb.status = 'active' AND bb.deleted_at IS NULL
    );
$$;
