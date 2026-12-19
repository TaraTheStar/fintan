-- SPDX-License-Identifier: AGPL-3.0-or-later
-- A secret that is an SSH key the box made. It signs in for a container,
-- and the private half never leaves the box.

-- The public half, as a host is given it. It is shown to its person
-- whenever they want it.
ALTER TABLE secrets ADD COLUMN public TEXT NOT NULL DEFAULT '';
-- The key its host has to prove itself with, as its person approved it.
ALTER TABLE secrets ADD COLUMN host_key TEXT NOT NULL DEFAULT '';

ALTER TABLE task_secrets ADD COLUMN public TEXT NOT NULL DEFAULT '';
ALTER TABLE task_secrets ADD COLUMN host_key TEXT NOT NULL DEFAULT '';
