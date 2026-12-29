-- CANT-427 · 0018_enrollment_minter — which device asked for an enrollment token.
--
-- ADDITIVE: one nullable column, no default, no backfill, no table rewrite. The foreign key locks enrollment_tokens and devices briefly and validates the constraint; both hold a few rows per person.
--
-- NULL means the token came from the provisioning surface or a host command, which is every row that exists today. A value means a signed-in person minted it from that device, and store.RedeemEnrollment refuses it once the device is revoked (CANT-366 ruling 2).
--
-- RESTRICT, like redeemed_by_device beside it: a device row is never deleted, and this says so.

ALTER TABLE enrollment_tokens
    ADD COLUMN minted_by_device UUID REFERENCES devices (id) ON DELETE RESTRICT;

COMMENT ON COLUMN enrollment_tokens.minted_by_device IS
    'CANT-366. The device whose signed-in person minted this token; NULL for the provisioning surface or a host command. Redemption refuses a token whose minter is revoked.';
