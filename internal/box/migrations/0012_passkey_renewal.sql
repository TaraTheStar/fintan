-- SPDX-License-Identifier: AGPL-3.0-or-later
-- Whether a device has been taken through making a post-quantum passkey in
-- place of its P-256 one. Every device is, once; one whose authenticator
-- could not make one keeps its passkey, and is not asked again unless its
-- person asks.
ALTER TABLE devices ADD COLUMN pq_tried INTEGER NOT NULL DEFAULT 0;
