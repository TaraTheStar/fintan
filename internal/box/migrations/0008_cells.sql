-- SPDX-License-Identifier: AGPL-3.0-or-later
-- Which people the operator has let run code in containers, and which of
-- the account's ranges of host users each one's containers are mapped to.
-- A range is given the first time and kept when containers are taken back:
-- what a person's containers wrote is owned by it.
CREATE TABLE cells (
    person      TEXT PRIMARY KEY REFERENCES people(id) ON DELETE CASCADE,
    users_range INTEGER NOT NULL UNIQUE,
    enabled     INTEGER NOT NULL DEFAULT 0
);
