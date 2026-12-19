-- SPDX-License-Identifier: AGPL-3.0-or-later
-- A secret that is a login for one host. The box uses it on a container's
-- behalf, and it never enters the container.

-- The host and port a login is for, and the only place it is sent.
ALTER TABLE secrets ADD COLUMN host TEXT NOT NULL DEFAULT '';
-- How a login is sent: 'bearer', 'basic' or 'header'.
ALTER TABLE secrets ADD COLUMN scheme TEXT NOT NULL DEFAULT '';
-- The user a 'basic' login is for, or the header a 'header' one is sent
-- in. Neither is secret.
ALTER TABLE secrets ADD COLUMN who TEXT NOT NULL DEFAULT '';

-- A task's copy says all of it too, as the approval did.
ALTER TABLE task_secrets ADD COLUMN kind TEXT NOT NULL DEFAULT 'variable';
ALTER TABLE task_secrets ADD COLUMN host TEXT NOT NULL DEFAULT '';
ALTER TABLE task_secrets ADD COLUMN scheme TEXT NOT NULL DEFAULT '';
ALTER TABLE task_secrets ADD COLUMN who TEXT NOT NULL DEFAULT '';
