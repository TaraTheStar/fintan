-- SPDX-License-Identifier: AGPL-3.0-or-later
-- What was said is sealed with its person's key, so the database cannot
-- index it: the search index is built in memory while the key is held and
-- goes when the key does.
--
-- A sealed value is stored as a BLOB in the column that held the text, and
-- a value still in the clear is TEXT, so each value says which it is. An
-- empty value stays empty either way: the queries that ask whether a
-- message carried any text go on working without the key.
DROP TRIGGER messages_ai;
DROP TRIGGER messages_ad;
DROP TABLE messages_fts;
