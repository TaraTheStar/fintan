-- SPDX-License-Identifier: AGPL-3.0-or-later
-- Outside calendars a person brought in by their links. Each is fetched on
-- a schedule with nobody signed in, so the link is kept readable here, as
-- events are.

CREATE TABLE calendar_links (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    -- What its person calls it. This is the only thing about a link that a
    -- persona is ever told.
    label         TEXT NOT NULL UNIQUE,
    -- The link is a secret: whoever holds it reads the calendar. It is read
    -- by the fetch and by nothing else, and no answer to a page or a model
    -- carries it. host is the part of it that is shown.
    url           TEXT NOT NULL,
    host          TEXT NOT NULL,
    -- Minutes before each of its events to tell its person, comma separated,
    -- unless an event has alerts of its own.
    alerts        TEXT NOT NULL DEFAULT '',
    created_at    TEXT NOT NULL,
    fetched_at    TEXT NOT NULL DEFAULT '',  -- the last time it was read whole
    tried_at      TEXT NOT NULL DEFAULT '',
    failing_since TEXT NOT NULL DEFAULT '',
    -- Why the last try failed, in words chosen here. Never the error's own
    -- text, which quotes the link.
    problem       TEXT NOT NULL DEFAULT '',
    told          INTEGER NOT NULL DEFAULT 0, -- its person was told it is failing
    etag          TEXT NOT NULL DEFAULT '',
    modified      TEXT NOT NULL DEFAULT '',
    every_s       INTEGER NOT NULL DEFAULT 0, -- how often the file asks to be fetched
    truncated     INTEGER NOT NULL DEFAULT 0
);

-- A number for each event of a link that stays the same from one fetch to
-- the next, which the events themselves do not: they are replaced whole.
-- It is what an alert set on one event hangs on.
CREATE TABLE outside_keys (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    link       INTEGER NOT NULL REFERENCES calendar_links(id) ON DELETE CASCADE,
    uid        TEXT NOT NULL,
    -- own_alerts 1: alerts holds this event's own, and '' is none at all.
    -- 0: the link's are used.
    own_alerts INTEGER NOT NULL DEFAULT 0,
    alerts     TEXT NOT NULL DEFAULT '',
    UNIQUE (link, uid)
);

-- The times each event happens, over the span that is kept. Replaced whole
-- on every fetch that reads the file.
CREATE TABLE outside_events (
    link       INTEGER NOT NULL REFERENCES calendar_links(id) ON DELETE CASCADE,
    key        INTEGER NOT NULL REFERENCES outside_keys(id) ON DELETE CASCADE,
    occurrence TEXT NOT NULL,              -- the start its file's repeat gives it
    title      TEXT NOT NULL,
    place      TEXT NOT NULL DEFAULT '',
    notes      TEXT NOT NULL DEFAULT '',
    all_day    INTEGER NOT NULL DEFAULT 0,
    -- An instant in UTC, 2006-01-02T15:04:05Z, or a date for a whole day,
    -- where ends is the last day. Both sort as text.
    starts     TEXT NOT NULL,
    ends       TEXT NOT NULL,
    tz         TEXT NOT NULL DEFAULT '',   -- the zone its file gave, for showing it
    busy       INTEGER NOT NULL DEFAULT 1,
    PRIMARY KEY (key, occurrence)
) WITHOUT ROWID;
CREATE INDEX idx_outside_events_starts ON outside_events(starts);

-- The alerts of outside events that are near. Rows still to come are made
-- again whenever the events or the alerts change; one that has come due
-- stays until it is delivered.
CREATE TABLE outside_alerts (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    key        INTEGER NOT NULL REFERENCES outside_keys(id) ON DELETE CASCADE,
    occurrence TEXT NOT NULL,
    minutes    INTEGER NOT NULL,
    fire_at    TEXT NOT NULL,
    UNIQUE (key, occurrence, minutes)
);
