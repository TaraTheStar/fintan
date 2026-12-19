-- SPDX-License-Identifier: AGPL-3.0-or-later
-- One time round of a repeating event that is not as its repeat has it:
-- left out, or moved. "Not this Thursday" is then a row here and the event
-- stays one event.
CREATE TABLE event_exceptions (
    event      INTEGER NOT NULL REFERENCES events(id) ON DELETE CASCADE,
    -- The start the repeat gives this time round, as the event's own wall
    -- clock is written: 2006-01-02T15:04, or 2006-01-02 for a whole day.
    occurrence TEXT NOT NULL,
    -- Where it was moved to, in the same form. Both empty: it is left out.
    starts     TEXT NOT NULL DEFAULT '',
    ends       TEXT NOT NULL DEFAULT '',
    PRIMARY KEY (event, occurrence)
) WITHOUT ROWID;
