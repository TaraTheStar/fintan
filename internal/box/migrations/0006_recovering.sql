-- SPDX-License-Identifier: AGPL-3.0-or-later
-- A device that arrived by a recover link was vouched for by the operator
-- and by nothing of its person's. Until it has opened their key itself,
-- with their recovery key or by starting again, it reads nothing: it does
-- not ride on another of their devices unlocking, as a device they added
-- themselves does.
ALTER TABLE devices ADD COLUMN recovering INTEGER NOT NULL DEFAULT 0;
