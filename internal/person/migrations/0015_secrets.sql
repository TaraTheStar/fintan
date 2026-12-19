-- SPDX-License-Identifier: AGPL-3.0-or-later
-- A person's secrets: what a container of theirs is handed, or uses, so
-- that it can sign in somewhere.

-- name is what the secret is called and the variable it is handed over
-- under. It is shown, logged and told to a persona; the value never is.
CREATE TABLE secrets (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    name       TEXT NOT NULL UNIQUE,
    -- How it reaches a container. 'variable' is handed to a command.
    kind       TEXT NOT NULL DEFAULT 'variable',
    -- Sealed to its person's devices, as what they say is: the box opens it
    -- only while they are there.
    value      NOT NULL,
    created_at TEXT NOT NULL
);

-- The secrets a conversation's container may be handed. Granted by a
-- touch, for that conversation alone.
CREATE TABLE conversation_secrets (
    conversation TEXT NOT NULL,
    secret       INTEGER NOT NULL,
    PRIMARY KEY (conversation, secret)
);

-- The secrets a task is handed. A task runs with nobody there, when the
-- box cannot open what is sealed, so the approval that named a secret left
-- a copy here that the box can read. It is the task's own: it goes with
-- the task, and changing the secret does not change it.
--
-- value is NULL once the secret it was copied from has been removed. The
-- row stays, so that the task knows it lacks something and runs nothing.
CREATE TABLE task_secrets (
    task  INTEGER NOT NULL,
    name  TEXT NOT NULL,
    value TEXT,
    PRIMARY KEY (task, name)
);

-- The secrets a proposed task names. Names only: nothing is copied until
-- its person approves.
ALTER TABLE task_proposals ADD COLUMN secrets TEXT NOT NULL DEFAULT '';
