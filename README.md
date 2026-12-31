# Catenary

A self-hosted chat service for a small trusted group. Text, images, voice notes and server-side transcription of them, across web, Android and, planned, Linux desktop; iOS deferred until there is hardware and a willing collaborator. What is shipped today is under Status.

> *Catenary:* the overhead wire that delivers continuous power to electric rail. Sits alongside Switchyard.

**The core idea: this is an append-only log with a sync protocol, not a chat app.** Every message gets a server-assigned monotonic `seq`, scoped per conversation, plus a server-global `log_seq`; clients send with an idempotency key and resync with "everything after N". Offline queueing, strict ordering, multi-device convergence and crash recovery all fall out of that one decision, and everything else is features on top of it.

Graduated from **IDEA-23** with all six P0 gates cleared on measured evidence, on real hardware and through the real edge. Tracked in Switchyard under **CANT**. Start with `CLAUDE.md` for the invariants and the working agreement.

## Status

The server is built and deployed: one static Go binary serving the REST and WebSocket surface, with its own Postgres database, enrollment, per-device tokens, conversations, messages, image upload and link previews, and web push. Shipped clients:

- **Web** (`web/`, Vue 3), served by the Go binary.
- **Android** (`app/`, Flutter), over the Dart client in `dart-client/`.

Not shipped yet:

- **Linux desktop.** The Flutter app has no `linux/` target; it is `CANT-45` and needs a toolchain that has not been set up.
- **Sending voice notes.** The server accepts them and marks the transcript pending, but recording is switched off in both clients (`VOICE_SEND_ENABLED = false` in `web/src/recorder.ts`, `voiceSendEnabled = false` in `app/lib/store/voice.dart`).
- **Transcription.** The server has no client for the estate ASR service yet, so no transcript is produced. That is the voice epic, E8, which is unbuilt.
- **iOS.** Deferred.

Run everything checkable without hardware:

```bash
./verify.sh
```

## Layout

| path | what |
|---|---|
| `CLAUDE.md` | **the invariants and the working agreement — read this first** |
| `SPIKE-RESULTS.md` | the P0 summary: all six gates, and the evidence behind each |
| `verify.sh` | one command, every offline check |
| `schema/` | **the wire contract** — schema, generator, the conformance vectors all three languages must agree on |
| `web/` | the Vue 3 web client, plus the generated TS |
| `app/` | the Flutter client (Android today; Linux desktop is planned) |
| `dart-client/` | the Dart client's protocol half: journal, transport, credentials, outbox |
| `internal/`, `cmd/catenary/` | the service: store, API, hub, media, push; the binary and its subcommands |
| `migrations/` | embedded SQL migrations, applied on boot |
| `deploy/` | Dockerfile and deployment notes |
| `docs/` | the runbook, decision records and the architecture map |
| `dart/` | generated Dart wire package + its conformance runner |
| `internal/wire/` | generated Go wire package — here rather than under `server/` so the service can import it |
| `server/` | the Go conformance runner and the R1/R2 spike binaries |
| `spike/r1-websocket/` | **R1** — tunnel rig, kill/resume test, results |
| `spike/r2-push/` | **R2** — FCM probe, collector, per-send latency data |
| `spike/r3-whisper/` | **R3** — whisper.cpp benchmarks and build recipes |
| `spike/r6-purser/` | **R6** — Purser connector stub and its findings |
| `spike/r2-r5-push-and-distribution/` | **R2 + R5** — the joint decision memo |

Each gate directory has its own `FINDINGS.md`. `schema/FINDINGS.md` is the longest and the most consequential, because R4's output is what every later phase is built on.

## The decisions that are closed

Recorded here so they are not re-litigated when the work gets hard. The reasoning is in `CLAUDE.md` and on IDEA-23.

| | |
|---|---|
| **D1 — E2EE** | **Declined**, signed off 2026-08-17. Buys server-side search, server-side transcription, trivial device-add, and history that survives a phone hitting a lake. Mitigations — TLS, encrypted disk, tight backup handling, honesty about what the server can see — are now the whole security story. |
| **D2 — Auth** | Catenary owns its own tokens: short-lived access, per-device rotating refresh. Cloudflare Access stays in front of `/admin` and metrics **only**. |
| **D3 — Clients** | Vue on web, Flutter on Android (Linux desktop planned, CANT-45). Flutter web draws text as pixels, which is disqualifying for an app about reading and copying text. |
| **D4 — Data model** | Everything is a conversation. A DM is `type = 'direct'` with two members; a room is `type = 'group'`. |
| **Transcription** | Client two of the shared estate ASR service, never a second whisper queue. |

## The six gates, cleared

| gate | verdict |
|---|---|
| **R1** WebSocket through the tunnel | **cleared** — 1h20m idle at 9 ms RTT, `kill -9` resumed with zero loss and zero duplication |
| **R2** push to a cold Doze device | **cleared** — 60/60 across two vendors over ~6 h, p50 0.86 s / 0.64 s, worst 6.07 s |
| **R3** whisper.cpp on the R9700 | **cleared** — 60 s note in 1.0 s on Vulkan; HIP rejected at 4.8× slower |
| **R4** one wire schema, two clients | **cleared** — TS + Dart + Go from one generator, 41 shared vectors |
| **R5** Android distribution | **cleared** — Play internal testing, on Argosy and Lyceum's precedent |
| **R6** Purser connector fit | **cleared** — `connector.Connector` accepts Catenary unmodified |

## Configuration

Env-only, `CATENARY_`-prefixed, no config files. `catenary --help` is the copy of record; a test asserts it names every variable `config.Load` reads, so the two cannot drift.

| variable | default | |
|---|---|---|
| `CATENARY_DATABASE_URL` | — | pgx DSN. Falls back to `DATABASE_URL`. **Required.** |
| `CATENARY_PORT` | `4012` | Next free in the estate's 40xx block, read off `construct-server`'s compose: 4000-4009 are allocated, 4010 the Signet host daemon, 4011 the shared ASR service. Catenary will most likely publish no port at all — like Chronicle and ASR it sits behind Traefik on `construct_net` — so the number only has to be unique to be legible. |
| `CATENARY_LOG_LEVEL` | `info` | `debug` \| `info` \| `warn` \| `error` |
| `CATENARY_LOG_FORMAT` | `json` | `json` \| `text`. JSON by default because Datadog parses it into attributes with no pipeline config and Dozzle renders it fine. |
| `CATENARY_SHUTDOWN_GRACE` | `20s` | In-flight grace on SIGTERM. |

Credentials never live in a compose file — they come from Signet.

### The two probes answer different questions

`GET /healthz` is dependency-free: if it answers, the process is alive. `GET /readyz` pings the database and answers 503 naming the failing check when it cannot be reached. They are two routes because collapsing them would make a Postgres restart restart every Catenary instance, turning a recoverable dependency outage into a reconnect storm across every open socket.

Successful probe requests log at `debug` — they are polled forever and would otherwise be the log by volume. A probe answering 4xx or 5xx keeps its level, because a `/readyz` 503 is the most important line this service emits.

## Toolchain notes

The Dart SDK is not on `PATH` by default. `verify.sh` looks in `~/tools/dart-sdk/bin`; override with `DART=/path/to/dart-sdk/bin`.

whisper.cpp lives in `~/tools/whisper.cpp` with two builds, `build-vk` (use this) and `build-hip` (kept for comparison). The Vulkan build needs `LD_LIBRARY_PATH` pointing at the LunarG SDK's `lib` — see `spike/r3-whisper/FINDINGS.md`. **Note that Catenary no longer runs whisper itself**: R3's numbers are inherited by the estate ASR service, and the rig here is kept as evidence rather than as a dependency.
