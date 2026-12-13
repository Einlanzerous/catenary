# CANT-68 — backup, and the restore drill

This is the in-repo stub of the decision and its result. The decision is CANT-68's approved plan (revision 3). The drill ran on 2026-12-13 on `imperial-construct` (CANT-167).

## The decision

- **Backups are SERV-43's.** Catenary adds no dump, timer or encryption of its own. See `construct-server/docs/backups.md`.
- **Catenary adds one timed drill of its own**, because SERV-43's cluster-wide drill (SERV-217) never boots a service and knows nothing of the ordinals.
- **The regrowth window is recorded and not built here.** CANT-149 owns the log generation id.

## The result: it restored

| what | value |
|---|---|
| source database | `catenary_drill`, synthetic, seeded by `soakrig soak` (CANT-166) |
| capture | the timer-fired `construct-backup` run of 2026-12-13 02:31:22 CST |
| snapshot | hub `25433c88`, desktop copy `726d763d`; extracted from the desktop repository |
| dump size | 7,088,121 bytes |
| Postgres | `postgres:16.15-alpine@sha256:44c4ee9810eff91f7eab4d822642e01115b1a9eccce4bcbdde7604752d68eac6` |
| server | `ghcr.io/einlanzerous/catenary@sha256:eb42721a131529ad09a4e96fec06b094343114c1a04796de9ccce35fe06f980f` (0.25.0, `9df1ebd`) |
| **extraction start → restore complete** | **183 s** |
| **extraction start → health checks passing** | **190 s** |

Both times are upper bounds on the machine's work. They include typing the repository password twice and the pause between the extraction finishing and the operator saying so. The restore was not timed on its own.

**Counts** matched the seeding run's record exactly: 24 users, 24 devices, 1 conversation, 24 members, 24,633 messages, 0 attachments, `log_counter` 24,633, and `last_seq` = `max(seq)` = 24,633. The restored database is 18,209,815 bytes. The live `catenary` database at the same time was 9,616,407 bytes, with 5 users, 2 conversations, 14 messages and 3 attachments.

**Recipe.** `pg_dumpall --globals-only` output was filtered to role and membership statements with every password hash stripped, and loaded with `psql` (one error, `role "postgres" already exists`). `catenary` got a throwaway password. `pg_restore --create` exited 0 with no errors. `pg_restore -l` listed no ACL entries, so loading every role name was precaution and not necessity. SERV-43 had already run this recipe once, untimed, on `chronicle`; what CANT-68 adds is the timing and everything after the restore.

**Ordinal checks**, all passing:

- every conversation is dense (`count = max - min + 1`);
- `log_counter` is at or above every ordinal it issued;
- `last_seq` equals `max(seq)`;
- no `read_seq` is above its conversation's `last_seq`.

**Served.** `migrate status` listed 0001–0015, the 15 migrations in that image. `/healthz` and `/readyz` returned 200, on port 4112 with provisioning and media unconfigured.

**Probe** (`soakrig restoreprobe`):

- A client dialing 100 above the head got `cursor_ahead` (server WARN: `head` 24633, `cursor` 24733, `delta` -100), discarded once and wiped once.
- The next message was acked with `log_seq` 24634 and `seq` 24634, which is the counter and `last_seq` plus one.

**Teardown.** Both containers, the `--internal` network and the tmpfs directory holding every plaintext file were removed before this was written.

## How it differed from the plan

- `restic` is not installed on the host, so extraction used the nightly job's pinned `restic/restic:0.18.1` image and `restic dump --target`.
- The REST server login was read from `/etc/construct-backup/backup.env`. That file also holds the repository passwords for the nightly job; the extraction dropped them and the desktop password was typed from its off-box copy.
- The probe binary was built on the host from `554ccfc` and mounted into the `golang` container, since the drill network has no route to fetch modules.
- The desktop copy's `.original` was not re-read by hand. The nightly job checks it before recording a success.

## Known limits

- **Media is not backed up.** Attachment bytes are in the `catenary_media` volume, not in Postgres, and `construct-backup` does not read that volume (SERV-254). Production already holds attachments, so a restore today would return their rows and not their files. CANT-50 owns demonstrating a restored file.
- **A restore resurrects what was revoked after the backup:** deactivated accounts, refresh families ended by reuse detection, and revoked devices. Before clients are let back in, re-apply deactivations from Purser's record and every revocation that can be reconstructed.
- **A restore that predates a retention sweep resurrects swept rows** (CANT-67, unbuilt). Re-run the sweep before serving. It must never touch `last_seq`.
- **`cursor_ahead` covers only the window before the log regrows past a client's cursor** (CANT-149).
- **RPO is SERV-43's:** about 24 hours, up to 48 in its stated worst case.
- **The dataset is synthetic**, with one conversation and no attachments. The durations are for that size and are not extrapolated.
