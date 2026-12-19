-- SPDX-License-Identifier: AGPL-3.0-or-later
-- The keys a person's conversations are sealed with.
--
-- A person has one data key and one key pair. The data key is never in this
-- file: it is held in memory while its person is signed in, and what is
-- kept here is copies of it that only something a device holds can open.
-- Reading this database therefore opens nothing.

CREATE TABLE person_keys (
    person         TEXT PRIMARY KEY REFERENCES people(id) ON DELETE CASCADE,
    -- What the box writes to when nobody is signed in: the result of a
    -- task's run. Anything can seal to it and only the private half opens.
    public_key     BLOB NOT NULL,
    -- The private half, sealed under the data key.
    private_sealed BLOB NOT NULL,
    created_at     TEXT NOT NULL
);

-- One copy of a person's data key per device, wrapped under a secret that
-- device gives and the box does not keep.
CREATE TABLE key_wraps (
    device     TEXT PRIMARY KEY REFERENCES devices(id) ON DELETE CASCADE,
    -- passkey: the secret is the passkey's own (the PRF extension).
    -- device: the secret comes from a key the device's browser keeps.
    kind       TEXT NOT NULL,
    wrapped    BLOB NOT NULL,
    created_at TEXT NOT NULL
);
