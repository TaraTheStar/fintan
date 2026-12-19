-- SPDX-License-Identifier: AGPL-3.0-or-later
-- What a conversation's container may reach. A host is granted by its
-- person's touch, for one conversation, and is a host and a port as the
-- broker compares them.
CREATE TABLE conversation_hosts (
    conversation TEXT NOT NULL REFERENCES conversations(id),
    host         TEXT NOT NULL,
    granted_at   TEXT NOT NULL,
    PRIMARY KEY (conversation, host)
);

-- Hosts waiting for their person's answer: asked for by the persona, or
-- tried by the container and refused. Asking grants nothing.
CREATE TABLE host_asks (
    conversation TEXT NOT NULL REFERENCES conversations(id),
    host         TEXT NOT NULL,
    -- 1 when the container tried it and was refused, 0 when the persona
    -- asked before trying.
    tried        INTEGER NOT NULL DEFAULT 0,
    asked_at     TEXT NOT NULL,
    PRIMARY KEY (conversation, host)
);

-- Hosts this person has granted before, in any conversation. Being here
-- opens nothing: a later conversation that asks for one still takes a
-- touch, and is told its person has granted it before.
CREATE TABLE known_hosts (
    host        TEXT PRIMARY KEY,
    approved_at TEXT NOT NULL
);
