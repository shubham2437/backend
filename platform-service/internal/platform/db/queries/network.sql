-- ---------------------------------------------------------------------
-- Invites
-- ---------------------------------------------------------------------

-- name: CreateInvite :one
INSERT INTO network.invites
    (seller_id, created_by, channel, invitee_phone, invitee_email, invitee_name, token_hash, max_uses, message, expires_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
RETURNING *;

-- name: ListInvitesForSeller :many
SELECT * FROM network.invites
WHERE seller_id = @seller_id
  AND (sqlc.narg('status')::text IS NULL OR status = sqlc.narg('status')::text)
ORDER BY created_at DESC, id
LIMIT 200;

-- name: GetInviteForUpdate :one
SELECT * FROM network.invites WHERE id = $1 FOR UPDATE;

-- name: GetInviteByTokenForUpdate :one
SELECT * FROM network.invites WHERE token_hash = $1 FOR UPDATE;

-- name: SetInviteStatus :one
UPDATE network.invites SET status = $2, updated_at = now() WHERE id = $1 RETURNING *;

-- name: UseInvite :one
-- One acceptance: a personal invite is finished at once; a link invite
-- stays pending until it has been used max_uses times.
UPDATE network.invites
SET use_count = use_count + 1,
    status = CASE WHEN use_count + 1 >= max_uses THEN 'accepted' ELSE status END,
    updated_at = now()
WHERE id = $1
RETURNING *;

-- name: ListPendingInvitesFor :many
-- Open invites addressed to this person: by a verified phone and / or email.
SELECT i.id, i.channel, i.message, i.expires_at, i.created_at,
       b.id AS seller_business_id, b.display_name AS seller_name
FROM network.invites i
JOIN business.businesses b ON b.id = i.seller_id AND b.status = 'active' AND b.deleted_at IS NULL
WHERE i.status = 'pending' AND i.expires_at > now() AND i.use_count < i.max_uses
  AND ( (sqlc.narg('phone')::text  IS NOT NULL AND i.invitee_phone = sqlc.narg('phone')::text)
     OR (sqlc.narg('email')::citext IS NOT NULL AND i.invitee_email = sqlc.narg('email')::citext) )
ORDER BY i.created_at DESC
LIMIT 100;

-- name: GetActiveBusinessByID :one
SELECT * FROM business.businesses WHERE id = $1 AND status = 'active' AND deleted_at IS NULL;

-- ---------------------------------------------------------------------
-- Connections (network.iam_binding), seen from the seller
-- ---------------------------------------------------------------------

-- name: GetBindingByPair :one
SELECT * FROM network.iam_binding WHERE seller_id = $1 AND buyer_id = $2;

-- name: GetBindingByPairForUpdate :one
SELECT * FROM network.iam_binding WHERE seller_id = $1 AND buyer_id = $2 FOR UPDATE;

-- name: GetBindingForSellerForUpdate :one
SELECT * FROM network.iam_binding WHERE id = $1 AND seller_id = $2 FOR UPDATE;

-- name: CreateBinding :one
INSERT INTO network.iam_binding (seller_id, buyer_id, invite_id) VALUES ($1, $2, $3) RETURNING *;

-- name: ReactivateBinding :one
-- Back to active on the same row, so notes and history survive.
UPDATE network.iam_binding
SET status = 'active', disconnected_at = NULL, disconnected_by = NULL, disconnect_reason = NULL,
    connected_at = now(), invite_id = COALESCE(sqlc.narg('invite_id')::uuid, invite_id), updated_at = now()
WHERE id = @id
RETURNING *;

-- name: DeactivateBinding :one
-- status is 'disconnected' (removed) or 'blocked' (suspended).
UPDATE network.iam_binding
SET status = $2, disconnected_at = now(), disconnected_by = $3, disconnect_reason = $4, updated_at = now()
WHERE id = $1
RETURNING *;

-- name: UpdateBindingNotes :one
UPDATE network.iam_binding SET seller_label = $2, seller_note = $3, updated_at = now() WHERE id = $1 RETURNING *;

-- name: InsertBindingEvent :exec
INSERT INTO network.iam_binding_events (binding_id, event, actor_business, actor_user, invite_id, note)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: ListSellerBuyers :many
SELECT d.id, d.buyer_id, d.status, d.seller_label, d.seller_note, d.connected_at, d.disconnected_at,
       b.display_name, b.business_phone, b.owner_id AS buyer_user_id, u.full_name AS owner_name,
       a.city AS city, a.state AS state
FROM network.iam_binding d
JOIN business.businesses b ON b.id = d.buyer_id
JOIN auth.users u          ON u.id = b.owner_id
LEFT JOIN business.business_addresses a ON a.business_id = b.id AND a.is_primary AND a.deleted_at IS NULL
WHERE d.seller_id = @seller_id
  AND d.status = ANY(@statuses::text[])
  AND (sqlc.narg('q')::text IS NULL
       OR b.display_name ILIKE '%' || sqlc.narg('q')::text || '%'
       OR b.business_phone ILIKE '%' || sqlc.narg('q')::text || '%'
       OR d.seller_label ILIKE '%' || sqlc.narg('q')::text || '%'
       OR u.full_name ILIKE '%' || sqlc.narg('q')::text || '%')
ORDER BY d.connected_at DESC, d.id
LIMIT @row_limit OFFSET @row_offset;

-- name: GetSellerBuyer :one
SELECT d.id, d.buyer_id, d.status, d.seller_label, d.seller_note, d.connected_at, d.disconnected_at,
       b.display_name, b.business_phone, b.owner_id AS buyer_user_id, u.full_name AS owner_name,
       a.city AS city, a.state AS state
FROM network.iam_binding d
JOIN business.businesses b ON b.id = d.buyer_id
JOIN auth.users u          ON u.id = b.owner_id
LEFT JOIN business.business_addresses a ON a.business_id = b.id AND a.is_primary AND a.deleted_at IS NULL
WHERE d.id = $1 AND d.seller_id = $2;

-- name: ListBuyerSellers :many
-- The sellers a buyer is connected to. Suspended and removed connections are
-- shown only when include_ended is set (the chat inbox needs their names), and
-- then only as "ended": the buyer is never told which of the two it was.
SELECT d.id, d.seller_id, d.connected_at, (d.status = 'active')::bool AS is_active,
       s.display_name, s.business_phone, s.owner_id AS seller_user_id,
       a.city AS city, a.state AS state
FROM network.iam_binding d
JOIN business.businesses s ON s.id = d.seller_id AND s.status = 'active' AND s.deleted_at IS NULL
LEFT JOIN business.business_addresses a ON a.business_id = s.id AND a.is_primary AND a.deleted_at IS NULL
WHERE d.buyer_id = @buyer_id AND (d.status = 'active' OR @include_ended::bool)
ORDER BY d.connected_at DESC, d.id
LIMIT 200;

-- name: ExpireInvites :execrows
-- The worker's periodic sweep: a pending invite past its date becomes expired.
UPDATE network.invites SET status = 'expired', updated_at = now()
WHERE status = 'pending' AND expires_at <= now();

-- name: GetBindingForSync :one
-- A connection plus the two owner accounts, for the chat service's copy
-- (internal/chatsync).
SELECT d.id, d.seller_id, d.buyer_id, d.status, d.updated_at,
       s.owner_id AS seller_user_id, b.owner_id AS buyer_user_id
FROM network.iam_binding d
JOIN business.businesses s ON s.id = d.seller_id
JOIN business.businesses b ON b.id = d.buyer_id
WHERE d.id = $1;

-- name: ListBindingsForSync :many
SELECT d.id, d.seller_id, d.buyer_id, d.status, d.updated_at,
       s.owner_id AS seller_user_id, b.owner_id AS buyer_user_id
FROM network.iam_binding d
JOIN business.businesses s ON s.id = d.seller_id
JOIN business.businesses b ON b.id = d.buyer_id
ORDER BY d.created_at;
