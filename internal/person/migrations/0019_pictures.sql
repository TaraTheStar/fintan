-- SPDX-License-Identifier: AGPL-3.0-or-later
-- The pictures in a conversation. The picture itself is a file in its
-- person's directory, sealed with a key of its own, and this is where that
-- key is. A deleted row leaves nothing that opens the file.
CREATE TABLE pictures (
    -- What the file is called.
    id           TEXT PRIMARY KEY,
    conversation TEXT NOT NULL,
    -- From 1 in each conversation. It is what a persona calls the picture.
    number       INTEGER NOT NULL,
    width        INTEGER NOT NULL,
    height       INTEGER NOT NULL,
    -- Sealed as the conversation's messages are, and plain base64 for a
    -- person with no key.
    key          NOT NULL,
    -- Where it was in a container, sealed the same way. Empty for one its
    -- person sent.
    origin       NOT NULL DEFAULT '',
    created_at   TEXT NOT NULL,
    UNIQUE (conversation, number)
);

-- Which messages hold which pictures: the one a picture came with, and any
-- result of a tool that looked at it again.
CREATE TABLE message_pictures (
    message INTEGER NOT NULL,
    picture TEXT NOT NULL,
    PRIMARY KEY (message, picture)
);
