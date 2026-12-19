-- SPDX-License-Identifier: AGPL-3.0-or-later
-- The box: who is on it and which devices are theirs.
--
-- Nothing a person says or remembers is in this file. Conversations, memory
-- and reminders live in each person's own directory, so this database can be
-- read without reading anybody's content.

CREATE TABLE people (
    id         TEXT PRIMARY KEY,   -- also the name of the person's directory
    name       TEXT NOT NULL,
    -- The operator is whoever used the setup link. Only an operator invites.
    operator   INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL
);

-- A device is one passkey. Every device belongs to exactly one person.
CREATE TABLE devices (
    id            TEXT PRIMARY KEY,
    person        TEXT NOT NULL REFERENCES people(id) ON DELETE CASCADE,
    name          TEXT NOT NULL,
    -- full: a browser with a passkey, which can approve. No other class is
    -- created yet; the column exists so that adding one is not a migration
    -- of every row's meaning.
    class         TEXT NOT NULL DEFAULT 'full',
    credential_id BLOB NOT NULL UNIQUE,
    public_key    BLOB NOT NULL,   -- the COSE key, verbatim
    sign_count    INTEGER NOT NULL DEFAULT 0,
    -- 0: the device reaches every persona of its person, including ones
    -- made later. 1: only the personas listed in device_personas.
    narrowed      INTEGER NOT NULL DEFAULT 0,
    created_at    TEXT NOT NULL,
    last_seen_at  TEXT NOT NULL
);
CREATE INDEX idx_devices_person ON devices(person);

CREATE TABLE device_personas (
    device  TEXT NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    persona TEXT NOT NULL,
    PRIMARY KEY (device, persona)
);

-- A session is a signed-in device. Only the hash of its token is kept, so
-- reading this table does not yield a cookie that works.
CREATE TABLE sessions (
    token_hash BLOB PRIMARY KEY,
    device     TEXT NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    created_at TEXT NOT NULL,
    expires_at TEXT NOT NULL
);
CREATE INDEX idx_sessions_device ON sessions(device);

-- A one-time link: the setup link a fresh box prints, an invitation to a new
-- person, or a link that adds a device to an existing person. Hashed for the
-- reason sessions are.
CREATE TABLE links (
    token_hash BLOB PRIMARY KEY,
    kind       TEXT NOT NULL,              -- setup | invite | device
    -- device: whose device it becomes. invite: who sent it. setup: empty.
    person     TEXT NOT NULL DEFAULT '',
    -- invite: the name the inviter gave, offered back as a default.
    note       TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    expires_at TEXT NOT NULL,
    used_at    TEXT
);
