-- SPDX-License-Identifier: AGPL-3.0-or-later
-- Push to a phone. The box's own key, made once, since a browser's
-- subscription is bound to its public half. And each device's subscription,
-- if it asked for one: where its browser is sent a pointer, the keys to
-- encrypt it to, and which kinds of notice it chose. A subscription its push
-- service said is gone is kept, marked, so the page can say so.
CREATE TABLE push_key (
    id  INTEGER PRIMARY KEY CHECK (id = 1),
    der BLOB NOT NULL
);
CREATE TABLE push_subscriptions (
    device     TEXT PRIMARY KEY REFERENCES devices(id) ON DELETE CASCADE,
    endpoint   TEXT NOT NULL,
    p256dh     BLOB NOT NULL,
    auth       BLOB NOT NULL,
    kinds      TEXT NOT NULL,
    gone       INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL
);
