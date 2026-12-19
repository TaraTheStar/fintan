-- SPDX-License-Identifier: AGPL-3.0-or-later
-- Tasks: a prompt a persona runs at a time.

-- A task instructs later runs, which is why a row here is only ever written
-- behind a passkey touch that showed its prompt. A persona cannot write one.
CREATE TABLE tasks (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    -- The persona it runs under. A device narrowed away from that persona
    -- sees neither the task nor its runs.
    persona    TEXT NOT NULL,
    name       TEXT NOT NULL,
    prompt     TEXT NOT NULL,
    kind       TEXT NOT NULL,             -- once | every | daily | cron
    spec       TEXT NOT NULL DEFAULT '',
    tz         TEXT NOT NULL DEFAULT '',
    next_fire  TEXT NOT NULL,
    -- Paused by its person, by three failures in a row, or because it was a
    -- one-shot that has run. A paused task keeps its row and does nothing.
    paused     INTEGER NOT NULL DEFAULT 0,
    failures   INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL
);

-- A proposal is a task a persona suggested. It does nothing. It becomes a
-- task only if its person approves it, and is dropped when it expires.
CREATE TABLE task_proposals (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    persona      TEXT NOT NULL,
    conversation TEXT NOT NULL DEFAULT '',
    name         TEXT NOT NULL,
    prompt       TEXT NOT NULL,
    -- The schedule as asked for: exactly one of these is set.
    every        TEXT NOT NULL DEFAULT '',
    daily        TEXT NOT NULL DEFAULT '',
    cron         TEXT NOT NULL DEFAULT '',
    at           TEXT NOT NULL DEFAULT '',
    tz           TEXT NOT NULL DEFAULT '',
    -- The notice that told its person about it, so that settling the
    -- proposal settles the notice too.
    notice       INTEGER NOT NULL DEFAULT 0,
    created_at   TEXT NOT NULL,
    expires_at   TEXT NOT NULL
);

-- A run of a task is a conversation, marked with the task it ran. Zero is an
-- ordinary conversation.
ALTER TABLE conversations ADD COLUMN task INTEGER NOT NULL DEFAULT 0;
CREATE INDEX idx_conversations_task ON conversations(task) WHERE task > 0;
