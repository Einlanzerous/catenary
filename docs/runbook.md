# Catenary runbook

How to run Catenary in production: deploy it, roll it back, restore it, rotate its credentials, and what to do when it breaks. Written for someone who has never seen this repository.

## Read this first

**Where things live.** Catenary is one container, `catenary`, on the server `imperial-construct`. This repository builds its image. The compose block that runs it, the proxy routes in front of it, the tunnel and the backups all live in the `construct-server` repository (`~/construct-server` on the server, `Einlanzerous/construct-server` on GitHub). This runbook points there and does not copy it, for the reason at the top of [`deploy/README.md`](../deploy/README.md): a second copy is the one that goes stale.

**What the marks mean.**

- **Ran** means the command was run read-only against production on 2026-12-30 and did what is written.
- **From source** means the command or behavior was read in the code or workflow that defines it, and was not run, because running it changes production.
- **Not tested** means nobody has done it. Treat it as a plan, not a procedure.

**Rules that apply to every step.**

- Never print a secret. Do not run `docker inspect catenary` without a `--format`, `docker exec catenary env`, or anything that prints a container's environment: the database password sits inside `CATENARY_DATABASE_URL`, and it has leaked this way once ([CANT-402](#credentials)).
- Do not `curl 127.0.0.1:4012`. Catenary has no host port, and that port on this machine is a different service that answers `/healthz` and looks like a pass.
- Secrets are generated in Signet by a person. This runbook names each secret and where it lives, and never a value.

## Who and what is involved

| Piece | Where it runs | Owned by |
|---|---|---|
| `catenary` container (web client, API, WebSocket) | the `catenary` service in construct-server's `docker-compose.yml`, port 4012 inside `construct_net` | image: this repo; compose block: construct-server |
| Provisioning listener | the same container, port 4013, `construct_net` only; only Purser calls it | this repo (`deploy/README.md`) |
| Postgres database `catenary`, role `catenary` | the shared `postgres` container | created once by `deploy/provision.sql` |
| Uploaded media | the `catenary_media` volume, mounted at `/data/media` | construct-server |
| Browser host `catenary.zerogravity.industries` | Cloudflare Access, then the tunnel (`cloudflared`), then Traefik | construct-server |
| App host `catenary-direct.zerogravity.industries` | straight to Traefik on the `public` entrypoint, no tunnel and no Access | construct-server (`config/traefik/dynamic/routers.yml`, routers `catenary-public*`) |
| Release pipeline | `promote.yml` and `deploy.yml` in construct-server | construct-server |

The web client is embedded in the same binary, so there is nothing else to deploy.

## Deploy

A release reaches production in five steps. Nothing here is run from this repository's checkout.

1. **A release exists.** Merging the release-please pull request cuts the tag `vX.Y.0`. Merging it is a person's act. The `publish` workflow then builds and pushes the image. Check that it finished and that the image exists before promoting, because CI does not build the image and a broken image build stays invisible until now (v0.12.0 never published one, CANT-184).

   ```sh
   gh run list -R Einlanzerous/catenary --workflow publish.yml --limit 3
   docker manifest inspect ghcr.io/einlanzerous/catenary:X.Y > /dev/null && echo image exists
   ```

   The second command ran and printed `image exists` for `0.34`. The first is from source.

2. **Dispatch the promote.** `X.Y` is major.minor, not the full tag. The `reason` is required and ends up in the commit.

   ```sh
   cd ~/construct-server
   gh workflow run promote.yml -f service=catenary -f version=X.Y -f kind=promote -f reason="what changed"
   ```

   From source: the inputs are `service`, `version`, `kind` (`promote` or `rollback`), `reason` and `requested_by`. Leave `requested_by` blank when a person runs it. An agent running it passes `-f requested_by=claude`. All promotes share one queue, and GitHub keeps one pending run, so a second dispatch while one is waiting cancels the first. Dispatch the next only after the previous has finished.

3. **Approve it.** The run waits at the `production-reviewed` environment for a required reviewer, who is the operator. An agent cannot approve its own dispatch. From source.

4. **The deploy fires by itself.** After approval the promote commits one line, `CATENARY_TAG=X.Y`, to `versions.env` in construct-server. That commit starts `deploy.yml`, which recreates only the `catenary` container. Do not also dispatch `deploy.yml`. Watch both runs to the end:

   ```sh
   gh run list -R Einlanzerous/construct-server --limit 5
   gh run watch <run-id> --exit-status
   ```

5. **Verify.** All three ran against production.

   ```sh
   docker inspect catenary --format '{{.Config.Image}} {{.State.Health.Status}}'
   docker exec catenary catenary version
   docker logs catenary 2>&1 | grep -E '"listening"|notify listener ready'
   ```

   Expect the new image tag with `healthy`, the new version, a `listening` line carrying `"version":"X.Y.0"`, and two `notify listener ready` lines (`catenary_message` and `catenary_device_revoked`). `make health-check svc=catenary`, run in `~/construct-server`, also passes when it is healthy (ran).

**Boot applies migrations.** The container migrates the database forward every time it starts. A promote therefore changes the schema, and rolling back does not undo that. Read the next section before rolling back.

**A patch release changes nothing by promoting.** The pin is major.minor and the image tag floats, so promoting `0.34` when `0.34` is already pinned writes no change and deploys nothing. A patch is picked up by a whole-stack deploy (`gh workflow run deploy.yml` in construct-server), which also pulls newer patches of other services and has no approval gate. Ask the operator before doing that.

**A release also builds the Android app.** The same `v*` tag starts `mobile-release`, which uploads the app to Play's internal testing track. It is separate from the server deploy. See failure 3.

**See what is pinned now.**

```sh
cd ~/construct-server && make versions svc=catenary
```

Ran. It printed `ghcr.io/einlanzerous/catenary:0.34`.

## Roll back

A rollback is the same workflow pointed at an older version.

```sh
cd ~/construct-server
gh workflow run promote.yml -f service=catenary -f version=X.Y -f kind=rollback -f reason="why"
```

From source, not run. Differences from a promote: the target must be older than the current pin, or the run refuses; a rollback waits at the `production-rollback` environment instead, which also needs the operator; and the workflow prints a warning that migrations do not roll back. To find the last good version, run `git log -p versions.env` in construct-server.

The pin is major.minor, so rolling back to `0.33` fetches the newest `0.33` patch, which is not necessarily the image that was running before. If the exact code matters, compare the image's `org.opencontainers.image.revision` label, not its digest (the workflow comments explain why).

### What a migration does to a rollback

The image goes back. The database does not.

- **Boot never goes backward.** A starting container applies migrations it has not seen and skips the ones already recorded. An older image started against a newer schema therefore boots without complaint. This is from reading `internal/store/migrate.go`, and it is not tested.
- **Whether the old code works on the new schema depends on the migration.** Before rolling back, list what changed: `git diff vOLD..vNEW --stat -- migrations/` in this repository. A migration that only adds a nullable column is usually harmless. One that renames, drops or tightens something is not. The latest migration is `0018_enrollment_minter`. Whether rolling back across any specific migration is safe was not tested.
- **Do not run `catenary migrate down` in production.** Its argument parsing is unsafe: `migrate down -1` is treated as "all" and rolls back the entire schema, and `0003` down drops the message log. This is CANT-417, being fixed now. Until that fix is in the running image, the only safe form is `migrate down` with no number, which rolls back one migration, and even that destroys whatever the migration created. Prefer the next bullet.
- **If the schema must go back, restore instead.** Restoring a backup from before the migration is the supported way back, and costs up to about a day of messages. See the next section.

## Restore

**What has been proven.** The restore drill (CANT-68, run as CANT-167 on 2026-12-13) restored a nightly backup into a scratch Postgres and a scratch Catenary beside production, and it worked: counts matched, the ordinal checks passed, the server served, and a client past the head was told to resync. The full record, with numbers, is [`docs/decisions/cant-68-backup-restore.md`](decisions/cant-68-backup-restore.md). It took 190 seconds from extraction to a healthy server, with a synthetic dataset of about 24,000 messages.

**What has not been done.** Nobody has restored into the production database. The steps below for doing so are the drill's recipe pointed at production. Not tested.

**Where backups come from.** construct-server's nightly job dumps every database, including `catenary`, into a local restic repository and copies it to a second machine. The design, the schedule and the passwords' custody are in construct-server's `docs/backups.md` (read it from `origin/main`; a stale local checkout will not have the media section). This runbook does not repeat it.

**Check last night's backup.**

```sh
cd ~/construct-server && make backup-status
```

Ran. Look for `failed_volumes: none`, `unavailable_clusters: none`, and a `last_success` within the day for the `desk` destination. The recovery point is that backup, about 24 hours old and up to 48 in the worst case.

**The recipe, in order.**

1. **Pick a pair.** Messages are in the database snapshot. Pictures and voice notes are in the `catenary-media` snapshot, which is separate. Restore a database snapshot together with the first `catenary-media` snapshot taken after it, never an earlier one, so no message points at a missing file. Media backup exists since SERV-254. Restoring a media file has never been drilled (CANT-50).
2. **Restore the database** with `pg_restore --create`, never a bare restore, so the permissions come back too. Roles come from the globals dump with every password hash removed, so the `catenary` role gets a new password, which then has to match `CATENARY_DB_PASSWORD`. The drill's exact recipe is in the record above.
3. **Check the ordinals** before serving. All four held in the drill: every conversation is dense (`count = max - min + 1`), `log_counter` is at or above every ordinal it issued, `last_seq` equals `max(seq)`, and no `read_seq` is above its conversation's `last_seq`.
4. **Re-apply what the backup undid.** A restore brings back what was revoked after the backup: deactivated accounts, refresh families ended by reuse detection, and revoked devices. Before letting clients in, re-apply deactivations from Purser's record and every revocation that can be reconstructed. A retention sweep would also need re-running (CANT-67, not built).
5. **Start Catenary and verify** as in the deploy section, then check that `/healthz` and `/readyz` both answer 200 through a probe inside the network.
6. **Expect clients to resync.** A client ahead of the restored head gets `cursor_ahead`, discards its cache once, and fetches again. This was probed in the drill. It covers only the window before the log grows past the old cursor (CANT-149).

## Credentials

Every secret is generated by a person in Signet. An agent does not write to Signet. Names are listed here and values are never written down.

The construct-server secrets below live in the Signet project `construct-server`, which renders them into the deployed environment (`PROD_ENV_FILE`) when `signet sync` runs. The container reads them from there. Change the value in the vault, sync, and let the deploy recreate the container. A plain `docker restart` keeps the old values. Construct-server's `docs/secrets-and-env.md` explains the render.

| Name | What it protects | Where it lives | Rotation |
|---|---|---|---|
| `CATENARY_DB_PASSWORD` | the `catenary` database role | Signet `construct-server`; also set inside Postgres | The operator, steps in CANT-402 (not yet done; blocked on guards against leaking it again). Single quotes in a generated value break the connection string without an error, so check the value first (see the comment in the compose block). |
| `CATENARY_PROVISION_TOKEN` | the account-creation listener on port 4013; whoever holds it can mint an enrollment token for any person | Signet `construct-server`; read by both `catenary` and `purser` | The operator. Change it in Signet, sync, and recreate **both** services so neither holds the old one. At least 32 bytes. Setting it also switches the listener on, and a short one refuses to boot. Not tested. |
| `CATENARY_MEDIA_URL_KEYS` | signs the picture and voice links | Signet `construct-server` | The operator. The format is `1=<hex>,2=<hex>`, each at least 64 hex characters. The last signs and all verify, so append a new key and old links keep working. A malformed value stops Catenary from booting. Not tested. |
| `CATENARY_ASR_TOKEN` | Catenary's login to the shared transcription service, under the client name `catenary` | Signet `construct-server`; the ASR service's own list of tokens, `ASR_CLIENT_TOKENS`, is derived from it | The operator. Keep the name `catenary`, because fairness between clients is computed by name. Afterward the check from CANT-71 is a request to the ASR service that answers 404 with the new token and 401 with a made-up one. Catenary does not read the token yet (CANT-58 is still open). Not tested. |
| `CATENARY_FCM_SERVICE_ACCOUNT` | sending push wakes through Firebase | Signet `construct-server`; base64 of the `catenary-service` key file | The operator, with a new key from the Firebase console. A value that does not parse refuses to boot, so set it from the key file as the compose comment shows. Not tested. |
| `SATLINK_CATENARY_BOT_TOKEN` | the bot that posts DOWN and RECOVERED messages | Signet `construct-server` | The operator. Minted with `catenary bot token satlink`; the exact steps are in construct-server's `docs/stack-service-notes.md` under `satlink`. `catenary bot revoke satlink` ends every live token, the new one too. |
| `ANDROID_KEYSTORE_BASE64`, `ANDROID_KEYSTORE_PASSWORD`, `ANDROID_KEY_ALIAS`, `ANDROID_KEY_PASSWORD`, `GOOGLE_SERVICES_JSON_BASE64`, `PLAY_SERVICE_ACCOUNT_JSON` | signing the Android app, and uploading it to Play | Signet project `catenary`, synced to GitHub secrets on `Einlanzerous/catenary` | The operator. The set-up steps are in [`app/android/RELEASE.md`](../app/android/RELEASE.md). The upload key can be reset in the Play Console if lost. `PLAY_SERVICE_ACCOUNT_JSON` is one account shared with other apps, so rotating it is an estate change. |
| Cloudflare tunnel token, release and promote tokens, backup repository passwords | the edge, the pipeline and the backups | construct-server | Not Catenary's. See construct-server's `docs/secrets-and-env.md`, `docs/zerogravity-edge.md` and `docs/backups.md`. |

**People's credentials are not rotated by hand.** A device's refresh token rotates itself on every use, and a replayed one ends the whole chain. To cut a device off, revoke it from the account view. To give someone a new device, the operator runs `purser reissue` as described in [`deploy/README.md`](../deploy/README.md) under "Another device for someone already on Catenary". The token it prints is the only copy and enrolls a device as that person, so it goes to them alone.

**A secret that leaked.** Rotate it using its row above and tell the operator. Rotating while another job uses it breaks that job: CANT-402 waits on the restore drill for exactly that reason.

## What each alert means

**The only alert that exists is Satlink's.** Neither this repository nor the Catenary container sends alerts, pages anyone or runs a monitor. The `catenary` service is on Satlink's watch list (in the Satlink repository, `server/src/alerts/watch.json`), which checks two things every 60 seconds: the container's Docker health, and a `GET /healthz` on `http://catenary:4012/healthz`. It posts to the operator as a direct message from the `satlink` bot in Catenary, in exactly two shapes (`server/src/alerts/judge.ts`):

- **`DOWN: catenary is failing: <detail>. Failing since at least <time>.`** Three checks in a row failed, about three minutes, so a deploy's restart does not post. Go to the failure sections below, and start with `docker logs catenary`.
- **`RECOVERED: catenary is healthy again. Down about <n> min, from <time> to <time>.`** Two good checks in a row.

Because Satlink delivers through Catenary, **a DOWN for Catenary cannot reach anyone while Catenary is the thing that is down.** The post is retried for 24 hours and arrives after recovery. The first signal of a Catenary outage is therefore usually a person, or `make health-check svc=catenary`. Satlink's own drill (SATL-189) showed posts arriving; the operator reported it and no screenshot was kept.

**No alert exists for any of these**, and the runbook does not invent one:

- a failed nightly backup, or a failed `catenary-media` snapshot (check with `make backup-status`; the alarm for it is SERV-218 and has not been built);
- a failed Android upload to Play;
- the tunnel dropping, or the app's host being unreachable (Satlink's check runs inside the network, so it does not see an edge problem);
- slow or dropped sockets, or an expired Access session.

## The three most likely failures

Chosen because the tickets show each one actually happening.

### 1. A browser tab says "Connection lost, reconnecting", or takes about a minute to connect

Evidence: CANT-400, CANT-350, CANT-374.

**What it is.** Usually not Catenary. The browser host sits behind Cloudflare Access, and when its sign-in expires, Access answers every request with a redirect to a login page. The page cannot follow it, so it retries forever (2,412 attempts in one report). Catenary's log shows nothing from that browser while this happens.

**What to do.**

1. Reload the tab. Since 0.29.0 the client detects the redirect and navigates through the Access login itself, so a tab that is open and visible recovers without anyone pressing anything (it navigates at most once every 3 minutes, and it throws away unsent composer text and a recording in progress). This was tested in headless Firefox, and the check against production, clearing the `CF_Authorization` cookie in a live tab, is still open on CANT-400.
2. If the page loads but the socket takes up to a minute, check the server first:

   ```sh
   docker logs catenary --since 15m 2>&1 | grep -E 'socket upgrade refused|"path":"/ws"'
   ```

   A `socket upgrade refused` line gives a reason. No line, with a slow load, means the dial never reached Catenary. Firefox holds back new WebSockets to a host after failed ones, up to about 60 seconds, and the delay survives a reload; restarting Firefox clears it. This was reproduced in Firefox and matches one production log (CANT-350). It is not proven for every report.
3. A web session that dies mid-life with no close, and reconnects within a second, is known (about 0.18 an hour in December). Each drop leaves a ghost session on the server for up to about 105 seconds. Nothing is lost, because the new session catches up from the head (CANT-374, a decision still open). About 10 of 26 drops in a sample lined up with the tunnel losing a connection; see "When the tunnel drops".

### 2. After a deploy the container is unhealthy or restarting

Evidence: the compose block's comments, CANT-184, and the boot rules in [`deploy/README.md`](../deploy/README.md).

**What to do.**

1. Read why it stopped. Catenary names the offending variable when it refuses to boot, and never prints the value:

   ```sh
   docker ps --filter name=catenary --format '{{.Names}} {{.Status}}'
   docker logs catenary --tail 50
   ```

2. Match the message to a cause. These are the ones the source documents:

   | Message names | Cause | Fix |
   |---|---|---|
   | a database error, or the database unreachable | Postgres is down, or the `catenary` role does not exist because the host was rebuilt (`provision.sql` is run by hand once and never self-heals) | Start Postgres; on a rebuilt host, run `deploy/provision.sql` as superuser |
   | `CATENARY_PROVISION_ADDR` or `CATENARY_PROVISION_TOKEN` | one of the pair is set and the other is not, or the token is under 32 bytes | fix the token in Signet and redeploy |
   | `CATENARY_MEDIA_URL_KEYS` or `CATENARY_MEDIA_DIR` | keys malformed or too short, or the volume is not writable by `nobody` | fix the value in Signet; the one-shot `catenary-media-init` container re-owns the volume on every `up` |
   | `CATENARY_FCM_SERVICE_ACCOUNT` | the value does not parse | reset it from the key file |
   | `CATENARY_ENROLL_ORIGIN` | not `https://host[:port]` | fix the literal in construct-server's compose block |
   | the container is killed at about 2 GiB | out of memory: a large image upload decodes to about 560 MiB, and the container's ceiling is 2 GiB (SERV-338) | it restarts itself and clients reconnect; if it repeats, the operator decides whether to raise the ceiling |
   | no log at all, the image will not pull | the tag was never published (CANT-184) | check the `publish` run; roll back to the previous version, or cut a fixed release |

3. If it is the latest promote and the cause is not quick, **roll back** (see the section above) and open a ticket. The health check is `/healthz` only, on purpose, because restarting for a database blip would drop every socket at once. A container that is `healthy` but cannot reach Postgres is `/readyz` failing; look at Postgres, not at Catenary.

### 3. An app release did not reach Google Play

Evidence: CANT-406. v0.32.0, v0.33.0 and v0.34.0 all failed at the "Play internal testing track" step. v0.34.0 uploaded after the operator answered a question in Play Console.

**What to do.**

1. Look at the failed step: `gh run list -R Einlanzerous/catenary --workflow mobile-release.yml --limit 5`, then `gh run view <run-id> --log-failed`.
2. If the text is `You must declare the use of advertising ID in Play Console` (or any other Play Console declaration), the operator has to answer it in the console under App content. The app has no ads and no `AD_ID` permission, so the answer is No. Nothing in this repository fixes it.
3. If the text is `The service is currently unavailable`, Google's API failed. Nothing was uploaded. Re-run it: `gh run rerun <run-id> --failed -R Einlanzerous/catenary`. That worked for 0.30.1.
4. If the four signing secrets are missing, every release tag gets a red run (see the Credentials section and `app/android/RELEASE.md`).
5. A release that never reached Play does not need its own re-run once a later one has uploaded: each bundle contains the earlier ones' changes.

The server release is not affected by any of this.

## When the tunnel drops

**What the tunnel carries.** Only the browser host, `catenary.zerogravity.industries`. The `cloudflared` container dials out to Cloudflare, and Cloudflare sends browser traffic to Traefik. The Android app uses `catenary-direct.zerogravity.industries`, which goes straight to Traefik on the open entrypoint and does not use the tunnel. A tunnel outage therefore stops the browser and leaves the app working. A full internet or Cloudflare outage stops both.

**What you will see.** The browser tab shows "Connection lost" and retries on its own. Catenary's log shows sessions closing with `heartbeat timeout`, because a lost tunnel never tells the origin. Nothing is lost: on reconnect each client resumes from where it was.

**What to do.** Look first. `cloudflared` has no health check on purpose (its only probe fails whenever the uplink does, and would turn every deploy red), so ask for its state and its log.

```sh
docker inspect cloudflared --format '{{.State.Status}}'
docker logs cloudflared --since 30m 2>&1 | tail -30
docker ps --filter name=traefik --format '{{.Names}} {{.Status}}'
```

All three ran. Look for connection loss and retry lines in the log. Cloudflare itself reconnects without help in most cases. The container has `restart: unless-stopped`.

- If `cloudflared` is running and the log shows it reconnecting, wait. Nothing needs doing.
- If the container is not running, start it from construct-server: `make recreate svc=cloudflared`. From source, not run. Only one connector may hold the tunnel token, so do not also run `cloudflared` on the host.
- If the app host still works and only the browser host is down, the fault is the tunnel, Access or Cloudflare. If both are down, check the machine's internet connection and Traefik.
- Do not restart `catenary` to fix this. Its health is not the problem, and a restart drops every socket.

Cloudflare Access sessions expiring is a different fault: see failure 1.

**Edge routes on the app host.** The app host only forwards an allow-list of paths (`/enroll`, `/refresh`, `/sync`, `/ws`, `/devices`, `/users`, `/conversations`, `/push-token`, `/device-media/`, `/uploads`, `/link-previews`, `/healthz`, `/readyz`); every other path is refused with a 403 by Traefik, and `/admin` is blocked. The last three route entries were added on 2026-12-30 (SERV-580). A new endpoint that works in the browser and fails from the app is most likely missing from that list: the rule is in construct-server's `config/traefik/dynamic/routers.yml`, router `catenary-public`. The check from outside the estate, with a really signed picture URL, is still owed on CANT-464. The public entrypoint now allows requests up to 600 seconds to read (for uploads), and a slow upload was not tested.

## Not tested

- Rolling back across a migration, and an older image booting on the newer schema.
- Any production restore, and a restored media file (CANT-50).
- The rotation steps for the provisioning token, the media keys, the ASR token and the FCM key. The database password rotation is CANT-402 and not yet done.
- A promote or rollback of Catenary through the current workflow (read, not dispatched).
- `catenary migrate status` against production. It looked harmless but creates its bookkeeping table if one is missing, so it was left alone.
- Whether a slow upload survives the 600-second read limit.
- That someone other than the author can follow this document. That reading belongs to the operator (CANT-70).
