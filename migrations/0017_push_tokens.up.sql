-- CANT-51 · 0017_push_tokens — where a wake is sent, one row per device.
--
-- ADDITIVE, a new empty table. The key is the DEVICE, so a registration rotates
-- with the device: a platform that rotates its token overwrites the row, and a
-- re-enrolled install is a new device with a new row. The token is UNIQUE
-- because it names one install: the newest registration of it takes it over, so
-- the device row left behind by a re-enrollment stops being addressed.
--
-- REVOCATION IS NOT RECORDED HERE. A revoked device (devices.revoked_at) is
-- left out by every read that addresses a wake, which is one predicate in one
-- place rather than a delete in each of the paths that revoke.
--
-- A push token is not a credential to this service: it authorizes nothing here,
-- and only the holder of the FCM service account can send to it.

CREATE TABLE push_tokens (
    device_id  UUID        PRIMARY KEY REFERENCES devices (id) ON DELETE CASCADE,
    token      TEXT        NOT NULL UNIQUE CHECK (octet_length(token) BETWEEN 1 AND 4096),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

COMMENT ON TABLE push_tokens IS
    'The platform push registration token of one device (CANT-51). Never logged.';
