-- name: UpsertBusinessMember :exec
-- chat's copy of "this account acts for this business" (see 000003).
INSERT INTO chat.business_members (business_id, user_id) VALUES ($1, $2)
ON CONFLICT (business_id, user_id) DO NOTHING;

-- name: UpsertParticipant :exec
INSERT INTO chat.participants (conversation_id, business_id, role) VALUES ($1, $2, $3)
ON CONFLICT (conversation_id, business_id) DO NOTHING;

-- name: GetParticipantForUser :one
-- The authorisation check: is this account on one side of the conversation?
SELECT p.* FROM chat.participants p
JOIN chat.business_members m ON m.business_id = p.business_id
WHERE p.conversation_id = $1 AND m.user_id = $2;

-- name: ListConversationUsers :many
-- Every account on either side: who a new message is pushed to.
SELECT DISTINCT m.user_id FROM chat.participants p
JOIN chat.business_members m ON m.business_id = p.business_id
WHERE p.conversation_id = $1;

-- name: ListPeerUsers :many
-- The accounts on the other side from business $2: who sees "typing".
SELECT DISTINCT m.user_id FROM chat.participants p
JOIN chat.business_members m ON m.business_id = p.business_id
WHERE p.conversation_id = $1 AND p.business_id <> $2;

-- name: TouchParticipants :exec
-- A message was written: both inbox rows move up, an archived conversation
-- comes back, and the sender (if any) has by definition read up to it.
UPDATE chat.participants
SET last_message_at = $2,
    archived_at = NULL,
    last_read_seq = CASE WHEN business_id = $3 THEN GREATEST(last_read_seq, $4::bigint) ELSE last_read_seq END
WHERE conversation_id = $1;

-- name: MarkRead :one
-- Moves the business's read position forward (never back, never past the
-- newest message). up_to = 0 means "everything so far".
UPDATE chat.participants p
SET last_read_seq = GREATEST(p.last_read_seq, LEAST(CASE WHEN @up_to::bigint = 0 THEN c.last_seq ELSE @up_to::bigint END, c.last_seq))
FROM chat.conversations c
WHERE p.conversation_id = @conversation_id AND p.business_id = @business_id AND c.id = p.conversation_id
RETURNING p.last_read_seq;

-- name: SetMuted :exec
UPDATE chat.participants SET muted_until = $3 WHERE conversation_id = $1 AND business_id = $2;

-- name: SetArchived :exec
UPDATE chat.participants SET archived_at = $3 WHERE conversation_id = $1 AND business_id = $2;
