-- Reverses 0018.
--
-- PENDING SELF-MINTED TOKENS ARE SUPERSEDED FIRST. Once the column is gone nothing can tell one from an invitation, so a token whose minting device is revoked would redeem. An unredeemed invitation from the provisioning surface is left alone.
--
-- What is lost is the record of which device added which (Device.added_by). Nothing authored is touched.

UPDATE enrollment_tokens SET superseded_at = now()
 WHERE minted_by_device IS NOT NULL AND redeemed_at IS NULL AND superseded_at IS NULL;

ALTER TABLE enrollment_tokens DROP COLUMN minted_by_device;
