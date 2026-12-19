-- A disposable conversation: its persona has no tools in it, nothing said in
-- it is found by search, and it is deleted when its person ends it or when
-- it has sat idle. Set when the conversation is opened and never changed.
ALTER TABLE conversations ADD COLUMN disposable INTEGER NOT NULL DEFAULT 0;

-- The search index keeps its own copy of every word. This has it overwrite
-- an entry when its message is deleted, where it would otherwise only mark
-- the entry dead and leave the words in place until a later merge.
INSERT INTO messages_fts(messages_fts, rank) VALUES ('secure-delete', 1);
