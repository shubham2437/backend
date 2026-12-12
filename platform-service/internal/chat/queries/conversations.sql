-- name: GetConversation :one
SELECT * FROM chat.conversations WHERE id = $1;

-- name: GetConversationByBindingForUpdate :one
SELECT * FROM chat.conversations WHERE binding_id = $1 FOR UPDATE;

-- name: CreateConversation :one
INSERT INTO chat.conversations (binding_id, seller_id, buyer_id, status, status_synced_at)
VALUES ($1, $2, $3, $4, $5)
RETURNING *;

-- name: SetConversationStatus :one
-- Applies a binding change from main_db. The caller has already checked that
-- $3 is newer than status_synced_at, so an old sync can never undo a new one.
UPDATE chat.conversations
SET status = $2, status_synced_at = $3, updated_at = now()
WHERE id = $1
RETURNING *;

-- name: NextSeq :one
-- Allocates the next message number. The UPDATE takes the row lock, so two
-- senders in one conversation are numbered one after the other with no gaps.
-- read_only conversations refuse everything except system messages (@system); no
-- row comes back in that case.
UPDATE chat.conversations
SET last_seq = last_seq + 1, last_message_at = now(), last_message_preview = sqlc.narg('preview')::text, updated_at = now()
WHERE id = @id AND (status = 'active' OR @system::bool)
RETURNING last_seq, last_message_at;

-- name: ListInbox :many
-- The caller's conversations, latest first, each from the caller's side:
-- who they are, who the peer business is, and how many messages they have not
-- read (last_seq - last_read_seq; sending advances your own read position).
-- Pass conversation_id and/or binding_id to fetch one row instead of the list;
-- archived = false is the inbox, true the archive, null both.
SELECT c.id, c.binding_id, c.seller_id, c.buyer_id, c.status, c.last_seq,
       c.last_message_at, c.last_message_preview, c.created_at,
       me.business_id AS my_business_id,
       me.role        AS my_role,
       (c.last_seq - me.last_read_seq)::int AS unread,
       me.muted_until,
       me.archived_at,
       (SELECT m.sender_business_id FROM chat.messages m WHERE m.conversation_id = c.id AND m.seq = c.last_seq) AS last_sender_business_id,
       peer.business_id AS peer_business_id,
       COALESCE((SELECT array_agg(pm.user_id) FROM chat.business_members pm WHERE pm.business_id = peer.business_id), '{}')::uuid[] AS peer_user_ids
FROM chat.business_members mm
JOIN chat.participants me   ON me.business_id = mm.business_id
JOIN chat.conversations c   ON c.id = me.conversation_id
JOIN chat.participants peer ON peer.conversation_id = c.id AND peer.business_id <> me.business_id
WHERE mm.user_id = @user_id
  AND (sqlc.narg('archived')::bool IS NULL OR (me.archived_at IS NOT NULL) = sqlc.narg('archived')::bool)
  AND (sqlc.narg('conversation_id')::uuid IS NULL OR c.id = sqlc.narg('conversation_id')::uuid)
  AND (sqlc.narg('binding_id')::uuid IS NULL OR c.binding_id = sqlc.narg('binding_id')::uuid)
ORDER BY me.last_message_at DESC NULLS LAST, c.created_at DESC;

-- name: GetConversationByBinding :one
SELECT * FROM chat.conversations WHERE binding_id = $1;
