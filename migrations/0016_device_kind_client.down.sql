-- Reverses 0016. A plain DROP of both columns. They hold only self-reported,
-- display-only values that every client re-sends on its next launch, so nothing
-- authored or authoritative is lost and the down does not refuse.

ALTER TABLE devices
    DROP COLUMN kind,
    DROP COLUMN client;
