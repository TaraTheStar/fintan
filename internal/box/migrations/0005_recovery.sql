-- SPDX-License-Identifier: AGPL-3.0-or-later
-- What gets a person back in after losing every device. Each person
-- chooses when their key is made, and may change it.
--
--   ''        not chosen yet
--   passkey   a second passkey: another device that unlocks by itself
--   key       a recovery key, shown once and written down
--   none      neither: losing every device loses what was said
ALTER TABLE person_keys ADD COLUMN recovery TEXT NOT NULL DEFAULT '';

-- The data key wrapped under the person's recovery key. The recovery key
-- itself was shown to them once and is not kept.
ALTER TABLE person_keys ADD COLUMN recovery_wrapped BLOB;

-- A recovery key that has been made and shown and not yet typed back. It
-- opens nothing until it is: a key nobody copied down correctly is worse
-- than none, because its person believes they have one.
ALTER TABLE person_keys ADD COLUMN recovery_pending BLOB;
