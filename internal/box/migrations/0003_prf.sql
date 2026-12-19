-- SPDX-License-Identifier: AGPL-3.0-or-later
-- What each passkey answers when asked for a secret (the WebAuthn PRF
-- extension), which is what a person's conversations are sealed with.
--
--   ''        not asked yet: the device has not been used since the box
--             began asking
--   yes       a secret came back
--   enabled   the passkey was made saying it can give one; none seen yet
--   no        the passkey answered, with no secret
--   ignored   the browser left the question out of its answer altogether
ALTER TABLE devices ADD COLUMN prf TEXT NOT NULL DEFAULT '';

-- Whether the passkey was made while asking. Some security keys give a
-- secret only from a passkey made that way, so one that was not and gives
-- none may give one if it is made again.
ALTER TABLE devices ADD COLUMN prf_asked INTEGER NOT NULL DEFAULT 0;
