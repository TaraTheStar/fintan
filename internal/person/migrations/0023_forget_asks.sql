-- SPDX-License-Identifier: AGPL-3.0-or-later
-- Memories a persona has asked its person to have it forget. Asking removes
-- nothing. The row holds the memory's number and none of its words, which are
-- read from the memory itself when they are shown.
CREATE TABLE forget_asks (
    conversation TEXT NOT NULL REFERENCES conversations(id),
    -- A record in the memory of the conversation's persona. A number is
    -- never given to another record.
    record       INTEGER NOT NULL,
    asked_at     TEXT NOT NULL,
    PRIMARY KEY (conversation, record)
);
