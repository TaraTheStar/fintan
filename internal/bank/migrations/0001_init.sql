-- SPDX-License-Identifier: AGPL-3.0-or-later
-- A bank: one self-contained file of memory.
--
-- Everything here is *derived from or is* the records this bank holds, and
-- nothing here reaches outside the file. That is the whole point: the FTS
-- index, like anything else derived from these rows, lives beside the rows it
-- describes, so no derived artifact can ever be folded across the wall a bank
-- exists to be.

CREATE TABLE records (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    kind        TEXT NOT NULL DEFAULT 'note',  -- note | word | digest
    title       TEXT NOT NULL,
    body        TEXT NOT NULL DEFAULT '',
    url         TEXT NOT NULL DEFAULT '',
    created_at  TEXT NOT NULL,

    -- Provenance. origin_bank is the bank a record was *first* added to,
    -- which is this bank for everything captured normally.
    -- origin_session names what added it — conv:<id>, or person — and is
    -- empty when unknown, never guessed.
    origin_bank    TEXT NOT NULL DEFAULT '',
    origin_session TEXT NOT NULL DEFAULT ''
);
CREATE INDEX idx_records_created ON records(created_at);

-- Full-text search over records: an FTS5 virtual table shadowing
-- records(title, body), so recall ranks by relevance instead of scanning
-- with LIKE. External-content ('content=records') keeps the text stored
-- once — the index holds only the inverted terms, pointing at records.id.
CREATE VIRTUAL TABLE records_fts USING fts5(
    title,
    body,
    content='records',
    content_rowid='id'
);

-- Keep the index in step with the table. Records are append-only, so only
-- the insert trigger fires in practice; the delete/update pair is the
-- canonical external-content contract, present so a struck or rewritten row
-- never leaves orphaned index terms.
CREATE TRIGGER records_ai AFTER INSERT ON records BEGIN
    INSERT INTO records_fts(rowid, title, body)
        VALUES (new.id, new.title, new.body);
END;

CREATE TRIGGER records_ad AFTER DELETE ON records BEGIN
    INSERT INTO records_fts(records_fts, rowid, title, body)
        VALUES ('delete', old.id, old.title, old.body);
END;

CREATE TRIGGER records_au AFTER UPDATE ON records BEGIN
    INSERT INTO records_fts(records_fts, rowid, title, body)
        VALUES ('delete', old.id, old.title, old.body);
    INSERT INTO records_fts(rowid, title, body)
        VALUES (new.id, new.title, new.body);
END;
