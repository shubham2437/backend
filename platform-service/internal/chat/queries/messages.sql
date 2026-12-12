-- name: InsertMessage :one
INSERT INTO chat.messages (conversation_id, seq, sender_business_id, sender_user_id, client_msg_id, kind, body, payload, reply_to_id)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
RETURNING *;

-- name: GetMessage :one
SELECT * FROM chat.messages WHERE id = $1;

-- name: GetMessageByClientID :one
-- A retry of a send finds the original here instead of storing a duplicate.
SELECT * FROM chat.messages
WHERE conversation_id = $1 AND sender_business_id = $2 AND client_msg_id = $3;

-- name: ListMessagesBefore :many
-- History, newest first. before_seq = 0 for the first page, then the smallest
-- seq of the previous page to walk back.
SELECT * FROM chat.messages
WHERE conversation_id = @conversation_id AND (@before_seq::bigint = 0 OR seq < @before_seq::bigint)
ORDER BY seq DESC
LIMIT @page_size::int;

-- name: ListMessagesAfter :many
-- Sync, oldest first: everything the client has not seen since after_seq.
SELECT * FROM chat.messages
WHERE conversation_id = @conversation_id AND seq > @after_seq::bigint
ORDER BY seq ASC
LIMIT @page_size::int;

-- name: ListAttachments :many
SELECT * FROM chat.attachments WHERE message_id = ANY($1::uuid[]) ORDER BY message_id, sort_order;

-- name: InsertAttachment :one
INSERT INTO chat.attachments (message_id, file_key, mime_type, size_bytes, width, height, sort_order)
VALUES ($1, $2, $3, $4, $5, $6, $7)
RETURNING *;

-- name: CreateReport :one
-- One report per (message, reporter); reporting twice returns no row.
INSERT INTO chat.message_reports (message_id, reporter_business_id, reason, note)
VALUES ($1, $2, $3, $4)
ON CONFLICT (message_id, reporter_business_id) DO NOTHING
RETURNING *;
