-- 000002_read_cursors.up.sql — how far each participant has read a conversation.
--
-- One row per (conversation, user): last_read_id is the id of the newest
-- message that user has seen. Unread = the other side's messages with a larger
-- id, so nothing is stored per message and "mark as read" is one upsert.
CREATE TABLE chat.read_cursors (
    conversation_id UUID        NOT NULL REFERENCES chat.conversations(id) ON DELETE CASCADE,
    user_id         UUID        NOT NULL,
    last_read_id    BIGINT      NOT NULL DEFAULT 0 CHECK (last_read_id >= 0),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (conversation_id, user_id)
);
