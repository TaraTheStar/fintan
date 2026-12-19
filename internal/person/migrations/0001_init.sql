-- SPDX-License-Identifier: AGPL-3.0-or-later
-- One person's store. This file and the memory beside it are everything the
-- box holds for them, and nothing of anybody else's is in either.

-- A persona: a character and, beside this file, the one memory it writes.
CREATE TABLE personas (
    id         TEXT PRIMARY KEY,
    name       TEXT NOT NULL,
    -- The character is the system prompt of every later conversation under
    -- this persona, which is why writing it needs a passkey touch.
    character  TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

-- A conversation names its persona when it is created and keeps it. There is
-- no statement anywhere that updates this column.
CREATE TABLE conversations (
    id         TEXT PRIMARY KEY,
    persona    TEXT NOT NULL REFERENCES personas(id),
    title      TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    -- Set when its person ends it. A finished conversation is read-only.
    ended_at   TEXT
);
CREATE INDEX idx_conversations_persona ON conversations(persona);

CREATE TABLE messages (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    conversation TEXT NOT NULL REFERENCES conversations(id) ON DELETE CASCADE,
    role         TEXT NOT NULL,             -- system | user | assistant | tool
    content      TEXT NOT NULL DEFAULT '',
    tool_calls   TEXT,                      -- JSON array, assistant messages only
    tool_call_id TEXT,                      -- tool messages only
    name         TEXT,                      -- tool messages only
    -- Non-zero marks a compaction boundary and holds the id of the last
    -- message its summary covers. The row is appended, so its own id is
    -- higher than the rows it precedes in the replay; the point the context
    -- starts from has to be stated, not derived from position.
    compaction   INTEGER NOT NULL DEFAULT 0,
    created_at   TEXT NOT NULL
);
CREATE INDEX idx_messages_conversation ON messages(conversation, id);
CREATE INDEX idx_messages_compaction ON messages(conversation, id) WHERE compaction > 0;

-- Search over what was said. Only the turns a person would recognise are
-- indexed: their own words and the replies that carried text. Tool output is
-- left out, since a fetched web page is not something they said.
CREATE VIRTUAL TABLE messages_fts USING fts5(
    content,
    content='messages',
    content_rowid='id'
);

CREATE TRIGGER messages_ai AFTER INSERT ON messages
WHEN new.role IN ('user', 'assistant') AND new.content <> '' AND new.compaction = 0
BEGIN
    INSERT INTO messages_fts(rowid, content) VALUES (new.id, new.content);
END;

CREATE TRIGGER messages_ad AFTER DELETE ON messages
WHEN old.role IN ('user', 'assistant') AND old.content <> '' AND old.compaction = 0
BEGIN
    INSERT INTO messages_fts(messages_fts, rowid, content) VALUES ('delete', old.id, old.content);
END;

-- A reminder is a body to deliver at a time. It has no prompt and no run:
-- nothing it holds can instruct a later conversation, which is the whole of
-- why a persona may set one without an approval.
CREATE TABLE reminders (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    -- The persona it was set under. A device narrowed away from that persona
    -- does not see the reminder or the notice it becomes.
    persona      TEXT NOT NULL,
    conversation TEXT NOT NULL DEFAULT '',
    body         TEXT NOT NULL,
    title        TEXT NOT NULL DEFAULT '',
    kind         TEXT NOT NULL,             -- once | every | daily | cron
    spec         TEXT NOT NULL DEFAULT '',
    tz           TEXT NOT NULL DEFAULT '',
    next_fire    TEXT NOT NULL,
    created_at   TEXT NOT NULL
);
CREATE INDEX idx_reminders_next ON reminders(next_fire);

-- A notice is something the box has to tell its person: today, a reminder
-- that came due. It is kept here and shown in an open page; what leaves the
-- box about it, when push exists, is a pointer.
CREATE TABLE notices (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    persona      TEXT NOT NULL,
    conversation TEXT NOT NULL DEFAULT '',
    kind         TEXT NOT NULL DEFAULT 'reminder',
    title        TEXT NOT NULL DEFAULT '',
    body         TEXT NOT NULL,
    created_at   TEXT NOT NULL,
    read_at      TEXT
);
CREATE INDEX idx_notices_unread ON notices(read_at, id);
