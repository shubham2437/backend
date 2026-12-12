-- Back to the v1 user-to-user tables (data is not carried over).
DROP TABLE IF EXISTS chat.business_members;
DROP TABLE IF EXISTS chat.message_reports;
DROP TABLE IF EXISTS chat.attachments;
DROP TABLE IF EXISTS chat.messages;
DROP TABLE IF EXISTS chat.participants;
DROP TABLE IF EXISTS chat.conversations;

-- 000001_chat.up.sql — one-to-one conversations and their messages.
--
-- Runs as chat_owner; schema `chat` is created by
-- deploy/postgres/init/04_grants_chat_db.sh, which also grants chat_svc DML
-- on everything created here.
--
-- user_a / user_b are auth.users ids from main_db. There is deliberately no
-- foreign key: chat_db is a separate database, and the chat service trusts
-- the user id inside the verified JWT instead of reading main_db.

CREATE TABLE chat.conversations (
    id         UUID        PRIMARY KEY DEFAULT gen_random_uuid(),
    user_a     UUID        NOT NULL,
    user_b     UUID        NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),

    -- Store each pair once, smaller id first, so (a,b) and (b,a) are one row.
    CHECK (user_a < user_b),
    UNIQUE (user_a, user_b)
);
CREATE INDEX conversations_user_b_idx ON chat.conversations (user_b);

CREATE TABLE chat.messages (
    id              BIGSERIAL   PRIMARY KEY,
    conversation_id UUID        NOT NULL REFERENCES chat.conversations(id) ON DELETE CASCADE,
    sender_id       UUID        NOT NULL,
    body            TEXT        NOT NULL CHECK (char_length(body) BETWEEN 1 AND 4000),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);
-- History pages: newest first within one conversation.
CREATE INDEX messages_conversation_idx ON chat.messages (conversation_id, id DESC);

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
