-- CANT-393 (CANT-365 row 0, ruling 2 option 0) · 0016_device_kind_client — what
-- kind of install a device is and the short label it gave itself, both
-- self-reported by the install on launch.
--
-- ADDITIVE, NO BACKFILL. Two nullable columns with no default, a catalog-only
-- change in Postgres 16. NULL means the install has never reported (an older
-- build, or a device that has not launched since this existed); every existing
-- row keeps it and there is no UPDATE in this file. The CHECKs are validated
-- against `devices`, which holds a few rows per person for a group of about 30,
-- under a brief ACCESS EXCLUSIVE lock when the migrator runs at boot.
--
-- The 64-byte bound on client is a server policy beside MaxDeviceNameBytes, not
-- a wire bound. last_seen_at already exists from 0001 and stays as it is.

ALTER TABLE devices
    ADD COLUMN kind   TEXT CHECK (kind IN ('web', 'android', 'desktop')),
    ADD COLUMN client TEXT CHECK (client IS NULL OR octet_length(client) <= 64);

COMMENT ON COLUMN devices.kind IS
    'Self-reported by the install on launch (web, android or desktop). Display-only: nothing authorizes on it. NULL means never reported.';
COMMENT ON COLUMN devices.client IS
    'Self-reported short label (such as FIREFOX · LINUX). Display-only, at most 64 bytes. NULL means never reported.';
