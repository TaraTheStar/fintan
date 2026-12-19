-- SPDX-License-Identifier: AGPL-3.0-or-later
-- A person's calendar. It is the person's and not a persona's: every one of
-- their personas reads it and adds to it.

-- An event is literal, as a reminder is: a title, a time and some notes.
-- Nothing in it is a prompt and nothing runs when it comes round, which is
-- why a persona may add one without an approval.
CREATE TABLE events (
    id           INTEGER PRIMARY KEY AUTOINCREMENT,
    title        TEXT NOT NULL,
    place        TEXT NOT NULL DEFAULT '',
    notes        TEXT NOT NULL DEFAULT '',
    all_day      INTEGER NOT NULL DEFAULT 0,
    -- The wall clock of the first occurrence, read in tz: 2006-01-02T15:04,
    -- or 2006-01-02 for a whole day, where ends is the last day it covers.
    -- A wall clock and a zone are kept, not an instant, so that a weekly
    -- 09:00 stays 09:00 across a change of clocks.
    starts       TEXT NOT NULL,
    ends         TEXT NOT NULL,
    tz           TEXT NOT NULL DEFAULT '',   -- '' is the box's own zone
    repeat       TEXT NOT NULL DEFAULT '',   -- '' | daily | weekly | monthly | yearly
    until        TEXT NOT NULL DEFAULT '',   -- the last day a repeat may start on
    alerts       TEXT NOT NULL DEFAULT '',   -- minutes before the start, comma separated
    -- Which persona added it, and in which conversation. Provenance only:
    -- neither decides who sees the event. Both are empty when its person
    -- added it in the page.
    persona      TEXT NOT NULL DEFAULT '',
    conversation TEXT NOT NULL DEFAULT '',
    created_at   TEXT NOT NULL,
    updated_at   TEXT NOT NULL
);
CREATE INDEX idx_events_starts ON events(starts);

-- The alerts still to come: at most one row for each alert of each event,
-- for its next occurrence. A row is replaced, with a new id, when it has
-- been delivered or its event changes.
CREATE TABLE event_alerts (
    id         INTEGER PRIMARY KEY AUTOINCREMENT,
    event      INTEGER NOT NULL REFERENCES events(id) ON DELETE CASCADE,
    minutes    INTEGER NOT NULL,
    occurrence TEXT NOT NULL,                -- the start it is an alert for
    fire_at    TEXT NOT NULL
);
CREATE INDEX idx_event_alerts_event ON event_alerts(event);
