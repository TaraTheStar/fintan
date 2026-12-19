-- When a conversation's container was last used, and NULL when it has none
-- that the box knows of.
ALTER TABLE conversations ADD COLUMN container_used_at TEXT;

-- 1 once the box has removed a container for going unused, until the
-- conversation's persona has been told.
ALTER TABLE conversations ADD COLUMN container_gone INTEGER NOT NULL DEFAULT 0;
