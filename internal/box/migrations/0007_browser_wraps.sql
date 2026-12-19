-- SPDX-License-Identifier: AGPL-3.0-or-later
-- A passkey is not one browser. A security key is carried between them,
-- and a browser that passes on the passkey's secret may sit beside one
-- that does not and keeps a key of its own instead. A device therefore
-- has at most one copy of the data key under its passkey's secret, and
-- one more for each browser that keeps a key, none of which replaces
-- another.
CREATE TABLE key_wraps_new (
    id         INTEGER PRIMARY KEY,
    device     TEXT NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
    -- passkey: the secret is the passkey's own (the PRF extension).
    -- device: the secret comes from a key one browser keeps.
    kind       TEXT NOT NULL,
    wrapped    BLOB NOT NULL,
    created_at TEXT NOT NULL,
    -- When it last opened the key: the browsers a passkey was used in and
    -- left behind are forgotten oldest first.
    used_at    TEXT NOT NULL
);
INSERT INTO key_wraps_new (device, kind, wrapped, created_at, used_at)
    SELECT device, kind, wrapped, created_at, created_at FROM key_wraps;
DROP TABLE key_wraps;
ALTER TABLE key_wraps_new RENAME TO key_wraps;
CREATE UNIQUE INDEX key_wraps_passkey ON key_wraps(device) WHERE kind = 'passkey';
CREATE INDEX key_wraps_device ON key_wraps(device);
