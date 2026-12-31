#!/usr/bin/env bash
# Run everything that can be checked without hardware or a network peer.
#
# One command, because a spike's evidence is worthless if reproducing it needs
# a tour. What this does NOT cover at all is the things that need the world:
# R1's tunnel run (spike/r1-websocket), and R2/R5, which need an Android device
# and a willing friend. There are no steps for those.
#
# SIX STEPS HERE SKIP rather than fail when what they need is absent, and a
# skip is not a pass:
#
#   Dart            both the analyze and the conformance runner, the Dart
#                   client's analyze and tests, and the Dart cohort's lanes
#                   (CANT-42) — and the dependency step below, on the same
#                   condition — when `dart` is not on PATH or at $DART.
#   the database    the store's schema tests, when CATENARY_TEST_DATABASE_URL is
#                   unset. `go test` still runs; those tests call t.Skip.
#   the served page CANT-26's client-rule check, on the same condition — its
#                   input is a page captured from a real Postgres or it is a
#                   fixture, and a fixture would prove nothing.
#   the web render  CANT-39's smoke render, on the same condition — it runs
#                   against a live, seeded server. Its conformance and outbox
#                   halves still run.
#   the Flutter app its analyze and widget tests (CANT-40), when `flutter` is
#                   not on PATH or at $FLUTTER. .github/workflows/app.yml runs
#                   them in CI, with the Android build.
#   R6              when the Purser checkout the spike's `replace` points at is
#                   absent, which is every machine but one.
#
# They skip rather than fail because CI runs this file whole, and a step that
# can never pass there is a red light everyone learns to ignore. CI forces the
# first two present — `setup-dart` and the Postgres service — so only R6 and
# the Flutter app actually skip there, and the app has its own workflow.
#
# THE FIRST STEP RESOLVES DEPENDENCIES, and only when they are missing. Without
# it this script was green on its SECOND run in a fresh worktree and red on its
# first, for reasons having nothing to do with the change under test — which is
# the same "red light everyone learns to ignore" the paragraph above is about,
# arriving from the other direction. See CANT-94.
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DART="${DART:-$HOME/tools/dart-sdk/bin}"
[ -d "$DART" ] && export PATH="$DART:$PATH"
# APPENDED, not prepended: the Flutter SDK ships its own `dart`, an older one,
# and the Dart steps must keep running the SDK named above.
FLUTTER="${FLUTTER:-$HOME/dev-tools/flutter/bin}"
[ -d "$FLUTTER" ] && export PATH="$PATH:$FLUTTER"

# ONE DIRECTORY PER RUN. These logs are read AFTER the step that wrote them, so
# two runs must not be able to read or truncate each other's.
#
# CANT-87. The paths used to be fixed — ten names, and one of them shared by six
# steps — while two gates assert on log EMPTINESS rather than on an exit status:
#
#     (cd "$ROOT/server" && gofmt -l .) >LOG
#     [ ! -s LOG ]; result $? "gofmt -l server/ is empty"
#
# `>` truncates on open, so run B's redirect landing between run A's gofmt and
# run A's `-s` test made A read an empty file and print PASS on a gate that had
# just failed — with an empty parenthetical, so the output did not even hint at
# it. CLAUDE.md prescribes one worktree per epic, which makes two runs at once
# the normal case and not an exotic one; the CANT-12 proof further down
# reasoned the same way about concurrent runs sharing a backup name (it now plants
# in a scratch copy, CANT-482), and this is that argument applied to the logs.
# CHECKED IN THE FUNCTION, not at the call site, and this file runs without
# `set -e` so it has to be checked somewhere. An unwritable TMPDIR or a full
# /tmp leaves the caller with an empty string, every redirect below fails, and
# the two emptiness gates then test a file that was never created — the
# identical false PASS this whole change exists to remove, reintroduced by its
# own fix. CANT-87 checked one call site; CANT-88 is the second one it missed,
# inside the guard step, where an empty directory made BOTH assertions pass.
#
# SETS A VARIABLE rather than printing, and that is the whole trick. The
# obvious version — `mktemp -d … || { …; exit 1; }` in the body, callers
# writing `x="$(new_logdir)"` — does not work: a command substitution runs the
# function in a SUBSHELL, so the exit kills the subshell, the caller is handed
# "" and the run carries on. Verified rather than assumed. Assigning to
# LOGDIR_OUT and calling `new_logdir` as a plain statement keeps the exit in
# this shell, and closes every call site including ones added later.
new_logdir() {
  LOGDIR_OUT="$(mktemp -d "${TMPDIR:-/tmp}/catenary-verify.XXXXXX")" && [ -n "$LOGDIR_OUT" ] || {
    printf 'verify.sh: cannot create a log directory under %s\n' "${TMPDIR:-/tmp}" >&2
    exit 1
  }
}
new_logdir; LOGDIR="$LOGDIR_OUT"

fails=0
step() {
  printf '\n\033[1m== %s\033[0m\n' "$1"
  ls "$LOGDIR" >"$LOGDIR/.stepmark" 2>/dev/null
}
result() {
  if [ "$1" -eq 0 ]; then
    printf '   \033[32mPASS\033[0m %s\n' "$2"
  else
    printf '   \033[31mFAIL\033[0m %s\n' "$2"
    fails=$((fails + 1))
    # CANT-347: a failed step used to say only that it failed, and the reason
    # sat in a /tmp file the CI runner discards. The step's log was written
    # just before this call, so it is the newest log since the step began:
    # print its FAIL lines and its tail where the job log can show them.
    # Only a log first created since this step began counts (step() snapshots
    # the directory): a check with no log of its own, such as a file-exists
    # gate, must not print the previous step's.
    _last="$(ls -t "$LOGDIR" 2>/dev/null | grep -vxFf "$LOGDIR/.stepmark" | head -1)"
    if [ -n "$_last" ] && [ -f "$LOGDIR/$_last" ]; then
      printf '   --- %s (FAIL lines, then the last 40 lines)\n' "$_last"
      grep -E '^(FAIL|not ok)|✖' "$LOGDIR/$_last" | head -20 | sed 's/^/   | /'
      tail -n 40 "$LOGDIR/$_last" | sed 's/^/   | /'
    fi
  fi
}

# DEPENDENCIES FIRST, BECAUSE ONE COMMAND HAS TO MEAN ONE COMMAND.
#
# CANT-94. This file's own header promises a spike's evidence is reproducible
# without a tour, and it was not: `ci.yml` runs `npm ci` and `dart pub get`
# BEFORE calling this script, so CI and a local run were never making the same
# claim. A cold worktree failed SIX steps — vue-tsc, the TypeScript conformance
# runner, dart analyze, the web smoke test, the captured-response validator and
# the read-state check — none of them about the change under test. The dart one
# was the only one usually seen, because anyone who had run this before had
# already typed `npm ci` out of habit.
#
# GUARDED ON FRESHNESS, NOT ON PRESENCE, and the difference is the whole point.
#
# `[ -d node_modules ]` answers "has an install ever happened here", which is not
# the question this step's name asks. A PR that bumps web/package-lock.json in a
# warm worktree would skip the install, run vue-tsc and the conformance runner
# against the PREVIOUS dependency tree, and go green — while CI's unconditional
# `npm ci` installs the new one and can go red. That is the same local-vs-CI
# divergence this step exists to close, arriving from the other side.
#
# It also covers the interrupted install. `npm ci` DELETES node_modules and then
# repopulates it, so a ^C leaves a partial tree; npm writes
# node_modules/.package-lock.json on a completed install, so its absence marks
# the partial one and its mtime answers the freshness question. `dart pub get`
# writes .dart_tool/package_config.json, which marks a completed resolve there.
#
# DART NEEDS A STAMP OF OUR OWN and npm does not, which is worth one sentence
# because the asymmetry looks arbitrary. `npm ci` rewrites
# node_modules/.package-lock.json on every completed install, so its mtime
# answers "is this tree current" by itself. `dart pub get` is a NO-OP when the
# lock is already satisfied — it does not touch package_config.json — so
# comparing against that file alone never clears: pubspec.yaml stays newer
# forever and every warm run pays a resolve. Measured, not assumed. So we stamp
# a file we own, inside the gitignored .dart_tool, after a resolve succeeds.
#
# Still guarded rather than unconditional: a warm, current tree pays nothing,
# which is what keeps the habit of running this before every handover cheap.
#
# It does not abort on failure. This file deliberately runs without `set -e` and
# reports every step; a failed install shows up here AND as the steps that
# depend on it, which is more informative than stopping at the first one.
#
# "ALREADY CURRENT" IS REPORTED AS A PASS, NOT A SKIP. The header above teaches
# that a skip is not a pass, and here the prerequisite IS satisfied — reusing
# SKIP for the good case would give one word two opposite meanings in one run's
# output. SKIP stays for the genuine absence: no Dart SDK.
web_deps_stale() {
  [ -d "$ROOT/web/node_modules" ] || return 0
  [ -f "$ROOT/web/node_modules/.package-lock.json" ] || return 0
  [ "$ROOT/web/package-lock.json" -nt "$ROOT/web/node_modules/.package-lock.json" ] && return 0
  return 1
}
# One stamp per package: `dart/` (catenary_wire) and `dart-client/`
# (catenary_client, CANT-42), which depends on the first by path.
dart_stamp() {
  printf '%s/%s/.dart_tool/.verify-resolved' "$ROOT" "$1"
}
dart_deps_stale() {
  local stamp
  stamp="$(dart_stamp "$1")"
  [ -f "$ROOT/$1/.dart_tool/package_config.json" ] || return 0
  [ -f "$stamp" ] || return 0
  [ "$ROOT/$1/pubspec.yaml" -nt "$stamp" ] && return 0
  [ "$ROOT/$1/pubspec.lock" -nt "$stamp" ] && return 0
  return 1
}

step "dependencies — resolved here so CI and a local run make the same claim"
if web_deps_stale; then
  (cd "$ROOT/web" && npm ci) >"$LOGDIR/v-npm-ci.log" 2>&1
  result $? "npm ci — web dependencies were absent or behind package-lock.json"
else
  result 0 "web dependencies are current"
fi
# Inside the same `command -v dart` guard the Dart step uses, so a machine with
# no SDK skips here for the same reason and on the same condition it skips
# there — one absence lane, named twice, not a fifth one.
if command -v dart >/dev/null; then
  for pkg in dart dart-client; do
    if dart_deps_stale "$pkg"; then
      (cd "$ROOT/$pkg" && dart pub get) >"$LOGDIR/v-$pkg-pub-get.log" 2>&1
      rc=$?
      [ $rc -eq 0 ] && touch "$(dart_stamp "$pkg")"
      result $rc "dart pub get — $pkg dependencies were absent or behind pubspec"
    else
      result 0 "$pkg dependencies are current"
    fi
  done
else
  printf '   \033[33mSKIP\033[0m dart not on PATH — nothing to resolve\n'
fi

step "R4 · codegen is current (the generated files match the schema)"
(cd "$ROOT/web" && npm run --silent gen:check) >"$LOGDIR/v-gen-check.log" 2>&1
result $? "gen:check"

# CANT-74: the generator's own tests. Direction is computed from named roots
# and four lints fail the build; each is watched firing on a mutated copy of
# the real schema, and the Go enum blocks are diffed against origin/main so
# "closed on the server" is a test rather than a promise.
step "CANT-74 · the generator classifies, lints, and leaves the Go enums alone"
(cd "$ROOT/web" && npm run --silent gen:test) >"$LOGDIR/v-gen-test.log" 2>&1
result $? "gen:test ($(grep -oE '^ℹ (pass|skipped) [0-9]+' "$LOGDIR/v-gen-test.log" | grep -v 'skipped 0' | tr '\n' ',' | sed 's/ℹ //g; s/,$//; s/,/, /g'))"

step "R4 · TypeScript"
(cd "$ROOT/web" && npx --no-install vue-tsc --noEmit) >"$LOGDIR/v-tsc.log" 2>&1
result $? "vue-tsc --noEmit"
(cd "$ROOT/web" && npm run --silent conformance) >"$LOGDIR/v-ts.log" 2>&1
result $? "$(grep -oE 'all green — [0-9]+ vectors|[0-9]+ of [0-9]+ FAILED' "$LOGDIR/v-ts.log" | tail -1)"

# CANT-156: CANT-31's decisions, against the same file the Go reference is held
# to by TestTheDecisionVectors (which the root `go test ./...` below runs, so it
# needs no step of its own). ITS OWN RESULT PATTERN: the conformance line above
# says "vectors" and this one "decision vectors", and a shared grep would print
# an empty PASS on the one it does not match.
step "CANT-156 · decision vectors (TypeScript)"
(cd "$ROOT/web" && npm run --silent decisions) >"$LOGDIR/v-ts-decisions.log" 2>&1
result $? "$(grep -oE 'all green — [0-9]+ decision vectors|[0-9]+ of [0-9]+ FAILED' "$LOGDIR/v-ts-decisions.log" | tail -1)"

step "R4 · Dart"
if command -v dart >/dev/null; then
  (cd "$ROOT/dart" && dart analyze) >"$LOGDIR/v-dart-analyze.log" 2>&1
  result $? "dart analyze"
  (cd "$ROOT/dart" && dart run bin/conformance.dart) >"$LOGDIR/v-dart.log" 2>&1
  result $? "$(grep -oE 'all green — [0-9]+ vectors|[0-9]+ of [0-9]+ FAILED' "$LOGDIR/v-dart.log" | tail -1)"
else
  printf '   \033[33mSKIP\033[0m dart not on PATH (set DART=/path/to/dart-sdk/bin)\n'
fi

# CANT-42: the Dart client's protocol half, `catenary_client`. Its tests open
# real SQLite files through package:sqlite3, whose library a build hook
# provides, so this step is also what proves the binding on the machine it
# runs on. The count is printed because "All tests passed!" says nothing about
# how many there were.
step "CANT-42 · the Dart client (dart-client/)"
if command -v dart >/dev/null; then
  (cd "$ROOT/dart-client" && dart analyze) >"$LOGDIR/v-dart-client-analyze.log" 2>&1
  result $? "dart analyze"
  (cd "$ROOT/dart-client" && dart test --reporter=expanded --no-color) >"$LOGDIR/v-dart-client-test.log" 2>&1
  result $? "dart test ($(grep -oE '\+[0-9]+( ~[0-9]+)?( -[0-9]+)?: (All tests passed!|Some tests failed\.)' "$LOGDIR/v-dart-client-test.log" | tail -1))"
  # The third runner of CANT-156's decision vectors, beside `npm run decisions`
  # above and Go's TestTheDecisionVectors below. Its line says how many cases
  # it ran AND which kinds it deferred, by name: a kind this package has no
  # code for yet is reported, never silently absent.
  (cd "$ROOT/dart-client" && dart run bin/decisions.dart) >"$LOGDIR/v-dart-decisions.log" 2>&1
  result $? "$(grep -oE 'all green — [0-9]+ decision vectors.*|[0-9]+ of [0-9]+ FAILED' "$LOGDIR/v-dart-decisions.log" | tail -1)"
  # The Dart outbox's criteria, beside `npm run outbox` (which the web smoke
  # step runs): CANT-36's numbered criteria, each once clean and once under
  # every fault that must make it fail. `dart test` above already ran this
  # file among the rest; it is run again by name so its own count is on a line
  # of its own, where a criterion that went missing would show.
  (cd "$ROOT/dart-client" && dart test test/outbox_criteria_test.dart --name '^(criterion|fault) ' --reporter=expanded --no-color) >"$LOGDIR/v-dart-outbox.log" 2>&1
  result $? "outbox criteria ($(grep -cE ': criterion [0-9]+ holds$' "$LOGDIR/v-dart-outbox.log") hold clean, $(grep -cE ': fault [A-Za-z0-9]+ makes criterion [0-9]+ fail$' "$LOGDIR/v-dart-outbox.log") faults each fail theirs; $(grep -oE '\+[0-9]+( ~[0-9]+)?( -[0-9]+)?: (All tests passed!|Some tests failed\.)' "$LOGDIR/v-dart-outbox.log" | tail -1))"
else
  printf '   \033[33mSKIP\033[0m dart not on PATH (set DART=/path/to/dart-sdk/bin)\n'
fi

# CANT-40: the Flutter app. Analyze and the widget tests need no device, and
# one of those tests is a contract with the web client — test/tokens_test.dart
# reads web/src/styles/tokens.css and fails when either token table moves
# alone — so it belongs in the one command a web change has to pass. The
# Android build is NOT here: it needs a JDK and an Android SDK, and it runs in
# .github/workflows/app.yml. SKIP is for the genuine absence, no Flutter SDK,
# which is the case in ci.yml's own verify job; app.yml is what runs it there.
step "CANT-40 · the Flutter app (app/) — analyze, the token contract, both themes"
if command -v flutter >/dev/null; then
  (cd "$ROOT/app" && flutter pub get && flutter analyze) >"$LOGDIR/v-app-analyze.log" 2>&1
  result $? "flutter analyze"
  (cd "$ROOT/app" && flutter test --reporter=expanded --no-color) >"$LOGDIR/v-app-test.log" 2>&1
  result $? "flutter test ($(grep -oE '\+[0-9]+( ~[0-9]+)?( -[0-9]+)?: (All tests passed!|Some tests failed\.)' "$LOGDIR/v-app-test.log" | tail -1))"
else
  printf '   \033[33mSKIP\033[0m flutter not on PATH (set FLUTTER=/path/to/flutter/bin) — .github/workflows/app.yml runs it in CI\n'
fi

step "R4 · Go"
# CANT-15: gofmt-clean AND byte-identical to a fresh generator run AND green,
# all three at once. Any two of them were always easy; the third is why the
# formatting had to move into the generator rather than onto the file.
#
# CANT-82 moved the generated file OUT of this module, so this line no longer
# makes the gofmt half of that claim — `gofmt -l ./internal` in the service
# step below does, and `gen:check` above makes the byte-identical half. What is
# left here is the three importers and the spike binaries, which is still worth
# checking and is no longer the sentence above it.
(cd "$ROOT/server" && gofmt -l .) >"$LOGDIR/v-fmt-server.log" 2>&1
[ ! -s "$LOGDIR/v-fmt-server.log" ]; result $? "gofmt -l server/ is empty$( [ -s "$LOGDIR/v-fmt-server.log" ] && printf ' (%s)' "$(tr '\n' ' ' <"$LOGDIR/v-fmt-server.log")" )"
(cd "$ROOT/server" && go vet ./...) >"$LOGDIR/v-vet-server.log" 2>&1
result $? "go vet"
# CANT-401: `go vet` and `go test` compile a package together with its _test.go
# files, so a non-test file calling a test-only helper passes both and still
# fails `go build`. soakrig sat unbuildable that way from CANT-188 until a drill
# needed the binary. Building server/ as binaries is the only check that sees it.
(cd "$ROOT/server" && go build -o /dev/null ./...) >"$LOGDIR/v-build-server.log" 2>&1
result $? "go build server/ (the binaries, without their tests)"
# CANT-11: verify.sh used to run `go test ./...` for spike/r6-purser only, while
# CLAUDE.md's Testing section names it for the whole tree. If CI ran it and this
# did not, the two would diverge on the first Go test anyone wrote here — and
# "./verify.sh green before anything is handed over" would stop being the same
# claim as green CI.
(cd "$ROOT/server" && go test ./...) >"$LOGDIR/v-go-test.log" 2>&1
result $? "go test ./... ($(grep -c 'no test files\|^ok' "$LOGDIR/v-go-test.log") packages)"
(cd "$ROOT/server" && go run ./cmd/conformance) >"$LOGDIR/v-go.log" 2>&1
result $? "$(grep -oE 'all green — .*vectors|[0-9]+ of [0-9]+ FAILED' "$LOGDIR/v-go.log" | tail -1)"

# CANT-27: a short, bounded, DETERMINISTIC run of the soak/chaos harness
# itself — a real subprocess, a real Postgres, a real reconnect storm and a
# real kill -9, just five clients and second-scale phases rather than the
# ticket's own N>=20 floor, so this stays fast enough for verify.sh. Behind
# the `soaksmoke` build tag so it runs exactly ONCE per invocation, named by
# its own step, rather than a second time folded into "R4 · Go" above (which
# already exercises this package's counter-proof tests against the same
# database). The full soak is on-demand only — `soakrig soak -h` — never here:
# a real N>=20 run holds the database and takes tens of seconds, which is
# exactly what this file's own header says a step must not do.
step "CANT-27 · soak harness smoke (N clients, a reconnect storm, a kill -9)"
if [ -n "${CATENARY_TEST_DATABASE_URL:-}" ]; then
  (cd "$ROOT/server" && go test -tags soaksmoke -run '^TestSmokeSoak$' -v -count=1 ./cmd/soakrig/...) >"$LOGDIR/v-soak-smoke.log" 2>&1
  result $? "$(grep -oE 'N=[0-9]+ duration=[a-z0-9.]+ verdict=[a-z_]+' "$LOGDIR/v-soak-smoke.log" | tail -1)"
else
  printf '   \033[33mSKIP\033[0m CATENARY_TEST_DATABASE_URL unset — the smoke run needs a real Postgres.\n'
fi

# CANT-165: soakrig restoreprobe's truncated-restore and broken-counter
# scenarios, against a real subprocess and a real Postgres. NOT behind its
# own build tag because a subprocess is otherwise absent from "R4 · Go"'s
# unconditional `go test ./...` sweep — that sweep already starts one, in
# restoreprobe_cli_test.go's TestRestoreProbeCmdAgainstALocalServer, and runs
# a full passing probe against a fresh database every time
# (checkScratchDatabase's own safety tests need no database at all and run
# unconditionally too). What this step pays for once is the SCENARIO: seeding
# thirty messages, truncating the log, and deliberately breaking the counter,
# which the ordinary sweep's fresh-database probe does not exercise.
step "CANT-165 · soakrig restoreprobe smoke (a truncateLog restore, the discard, the ordinals, a broken counter)"
if [ -n "${CATENARY_TEST_DATABASE_URL:-}" ]; then
  (cd "$ROOT/server" && go test -tags restoreprobesmoke -run TestSmokeRestoreProbe -v -count=1 ./cmd/soakrig/...) >"$LOGDIR/v-restoreprobe-smoke.log" 2>&1
  result $? "$(grep -oE -- '--- (PASS|FAIL): TestSmokeRestoreProbe \([0-9.]+s\)' "$LOGDIR/v-restoreprobe-smoke.log" | tail -1)"
else
  printf '   \033[33mSKIP\033[0m CATENARY_TEST_DATABASE_URL unset — the smoke run needs a real Postgres.\n'
fi

# CANT-153 (CANT-35 criterion 28): the TypeScript transport as the client, out
# of process, through its Node driver — the soak's smoke configuration with
# every client TypeScript, the same lane with `dedupeByLogSeq` watched failing
# and both cohorts in one room, and cmd/catenary's kill-test and restore-test
# rigs with the driver as the client under test, clean and with each control —
# the kill test in both modes, the client's death over the durable journal a
# relaunched driver reopens from its file (CANT-169).
#
# THE BUNDLE IS BUILT HERE AND NAMED BY CATENARY_TS_DRIVER, and every test in
# the step FAILS on a named bundle that is not there rather than skipping. The
# ordinary sweeps above and below run without the variable, so they skip these
# tests by design; this step is the one that runs them, and it asserts that
# none of them skipped — a `-run` pattern that matched nothing, or a lane that
# skipped itself, would otherwise be a green line that ran nothing.
step "CANT-153 · the TypeScript cohort — soak smoke, the soak's control, kill-test and restore-test lanes"
if [ -n "${CATENARY_TEST_DATABASE_URL:-}" ]; then
  TS_DRIVER="$ROOT/web/dist-transport-driver/driver.js"
  rm -f "$TS_DRIVER"
  (cd "$ROOT/web" && npm run --silent build:driver) >"$LOGDIR/v-driver-build.log" 2>&1
  result $? "npm run build:driver"
  ts_lane() { # ts_lane LOG WANT_PASSES DIR PKG RUN [TAGS]
    local log="$1" want="$2" dir="$3" pkg="$4" run="$5" tags="${6:-}"
    (cd "$dir" && CATENARY_TS_DRIVER="$TS_DRIVER" go test ${tags:+-tags "$tags"} -run "$run" -v -count=1 "$pkg") >"$log" 2>&1
    local rc=$?
    local passed skipped
    passed=$(grep -cE '^--- PASS: ' "$log")
    skipped=$(grep -cE -- '--- SKIP: ' "$log")
    [ $rc -eq 0 ] && [ "$passed" -eq "$want" ] && [ "$skipped" -eq 0 ]
  }
  ts_lane "$LOGDIR/v-ts-soak-smoke.log" 1 "$ROOT/server" ./cmd/soakrig/ '^TestSmokeSoakTS$' soaksmoke
  result $? "TypeScript soak smoke — $(grep -oE 'N=[0-9]+ duration=[a-z0-9.]+ verdict=[a-z_]+ cohort=[a-z]+' "$LOGDIR/v-ts-soak-smoke.log" | tail -1)"
  ts_lane "$LOGDIR/v-ts-soak-control.log" 3 "$ROOT/server" ./cmd/soakrig/ '^(TestTSSoakBaselinePasses|TestMixedSoakBaselinePasses|TestBrokenTSRunCountsAsServerFailure)$'
  result $? "the soak: ts and mixed pass clean, and dedupeByLogSeq is caught ($(grep -oE 'verdict=[a-z_]+ cohort=[a-z]+' "$LOGDIR/v-ts-soak-control.log" | tr '\n' ' ' | sed 's/ $//'))"
  # CANT-185 (CANT-46 row 0): the ninth command. Run here because this is the
  # step that names the bundle — in the ordinary sweep the TypeScript half of
  # this test skips, and a skip is not the driver answering `read`.
  ts_lane "$LOGDIR/v-ts-read.log" 1 "$ROOT/server" ./cmd/soakrig/ '^TestReadMovesTheServedMarkerAndIsRefusedWithoutAReadySession$'
  result $? "read, through the Go client and the TypeScript driver: the served first_unread_seq moves, and a read with no ready session is refused"
  ts_lane "$LOGDIR/v-ts-lanes.log" 5 "$ROOT" ./cmd/catenary/ '^(TestTheTSClientResumesThroughTheKillTest|TestTheTSClientSurvivesItsOwnDeathOverADurableJournal|TestTheKillTestCatchesABrokenTSClient|TestTheTSClientDiscardsALogTruncatedBelowItsCursor|TestTheTSClientSeversAHalfDeadSocketOnTheHeartbeat)$'
  result $? "kill-test and restore-test lanes: clean with the server stopped and with the client killed and relaunched over its durable journal (CANT-169), and cursorOnLiveFrames and endCatchUpEarly (in both modes) and skipWipe each caught; the heartbeat severs a black hole"
else
  printf '   \033[33mSKIP\033[0m CATENARY_TEST_DATABASE_URL unset — the TypeScript cohort runs against a real Postgres.\n'
fi

# CANT-42 row d: the Dart client as the client, out of process, through its own
# driver (dart-client/bin/driver.dart) and the SAME Go adapter the TypeScript
# driver is run by — its outbox commands included (row f) — the soak clean, mixed with the Go client and with
# `dedupeByLogSeq` watched failing; every command of the driver against a real
# server; and cmd/catenary's kill-test and restore-test lanes, which are the
# TypeScript lanes' own bodies run with the Dart driver named.
#
# THE DRIVER IS BUILT HERE, by `dart build cli`, which bundles it with the
# SQLite library its build hook provides, AND NAMED BY CATENARY_DART_DRIVER.
# Every test in the step fails on a named driver that is missing or will not
# execute, and the step asserts that none skipped. It sits inside the
# `command -v dart` guard and skips only there.
step "CANT-42 · the Dart cohort — every driver command, the soak and its control, kill-test and restore-test lanes"
if ! command -v dart >/dev/null; then
  printf '   \033[33mSKIP\033[0m dart not on PATH (set DART=/path/to/dart-sdk/bin)\n'
elif [ -z "${CATENARY_TEST_DATABASE_URL:-}" ]; then
  printf '   \033[33mSKIP\033[0m CATENARY_TEST_DATABASE_URL unset — the Dart cohort runs against a real Postgres.\n'
else
  DART_DRIVER="$ROOT/dart-client/build/driver/bundle/bin/driver"
  rm -rf "$ROOT/dart-client/build/driver"
  (cd "$ROOT/dart-client" && dart build cli -t bin/driver.dart -o build/driver) >"$LOGDIR/v-dart-driver-build.log" 2>&1
  result $? "dart build cli — the Dart driver"
  dart_lane() { # dart_lane LOG WANT_PASSES DIR PKG RUN
    local log="$1" want="$2" dir="$3" pkg="$4" run="$5"
    (cd "$dir" && CATENARY_DART_DRIVER="$DART_DRIVER" go test -run "$run" -v -count=1 "$pkg") >"$log" 2>&1
    local rc=$?
    local passed skipped
    passed=$(grep -cE '^--- PASS: ' "$log")
    skipped=$(grep -cE -- '--- SKIP: ' "$log")
    [ $rc -eq 0 ] && [ "$passed" -eq "$want" ] && [ "$skipped" -eq 0 ]
  }
  dart_lane "$LOGDIR/v-dart-driver.log" 3 "$ROOT/server" ./cmd/soakrig/ '^(TestTheDartDriverAnswersEveryCommand|TestADartComposedTextSurvivesTheDriversDeath|TestTheDartDriverRunsTheDeviceCalls)$'
  result $? "the Dart driver answers all eleven commands through the TypeScript driver's own adapter; a text composed with no session is persisted beside the journal, survives the driver's death, and is sent once under the same clientId; the device calls (list, report, rename, revoke, revoke-others) round-trip against the real server and a failed call changes nothing in the held list (CANT-397)"
  dart_lane "$LOGDIR/v-dart-soak.log" 3 "$ROOT/server" ./cmd/soakrig/ '^(TestDartSoakBaselinePasses|TestMixedDartSoakBaselinePasses|TestBrokenDartRunCountsAsServerFailure)$'
  result $? "the soak: dart and mixed-dart pass clean, and dedupeByLogSeq is caught ($(grep -oE 'verdict=[a-z_]+ cohort=[a-z-]+' "$LOGDIR/v-dart-soak.log" | tr '\n' ' ' | sed 's/ $//'))"
  dart_lane "$LOGDIR/v-dart-lanes.log" 8 "$ROOT" ./cmd/catenary/ '^(TestTheDartClientResumesThroughTheKillTest|TestTheDartClientSurvivesItsOwnDeathOverADurableJournal|TestTheKillTestCatchesABrokenDartClient|TestTheDartClientDiscardsALogTruncatedBelowItsCursor|TestTheDartClientSeversAHalfDeadSocketOnTheHeartbeat|TestTheDartClientUploadsAnImageAndASecondAccountReceivesIt|TestWithoutThePassThroughTheDartClientCannotSendAnImage|TestTheDartClientsVoiceUploadMintsAHandleAndStoresTheBytesAsRecorded)$'
  result $? "kill-test and restore-test lanes: clean with the server stopped and with the client killed and relaunched over its SQLite journal, and cursorOnLiveFrames and endCatchUpEarly (in both modes) and skipWipe each caught; the heartbeat severs a black hole"
fi

# CANT-46: one person, two devices running two different clients, each held
# off the network in turn behind the rig's own partitionProxy, and then judged
# against each other (client.SameState) as well as against the server. The
# first pair is the TypeScript transport against the Go reference (ruling 3 →
# option 0), every schedule in both role assignments; the pair the ticket
# names, TypeScript against Dart, is the lane at the end of this step.
#
# IT REUSES THE BUNDLE THE CANT-153 STEP BUILT, and its `ts_lane`: the expected
# number of passes is asserted and a skip is a failure, so a `-run` pattern
# that matched nothing cannot be a green line, and a lane handed a driver that
# is not there fails rather than skips. The controls run in the same lane —
# the fault, the partition that held nothing, the skipped comparison and the
# opening that left a device without the room — each watched failing.
step "CANT-46 · cross-client convergence — TypeScript against the Go reference, S1–S4 in both role assignments, the controls, and S5 (the outbox)"
if [ -n "${CATENARY_TEST_DATABASE_URL:-}" ]; then
  ts_lane "$LOGDIR/v-converge.log" 2 "$ROOT/server" ./cmd/soakrig/ '^(TestConvergenceTSAgainstGo|TestThePartitionProxyHoldsAndHeals)$'
  result $? "S1–S4 converge, both ways round: $(grep -oE 'schedule=S[0-9] verdict=[a-z_]+' "$LOGDIR/v-converge.log" | sort | uniq -c | awk '{printf "%s%s×%s", sep, $2" "$3, $1; sep=", "}'); the partition proxy holds and heals for both clients"
  ts_lane "$LOGDIR/v-converge-controls.log" 5 "$ROOT/server" ./cmd/soakrig/ '^(TestConvergenceCatchesAHeldConversation|TestAPartitionThatHeldNothingIsAHarnessFailure|TestASkippedPairwiseComparisonIsAHarnessFailure|TestAnOpeningThatLeavesADeviceWithoutTheRoomIsAHarnessFailure|TestALiveDeviceReachesTheHighWaterMarkOnlyAfterACatchUp)$'
  result $? "the controls: keepHeldConversation is caught as FirstUnreadSeq, and a hold that held nothing, a skipped comparison and an unequal opening are each a harness failure ($(grep -oE 'verdict=[a-z_]+' "$LOGDIR/v-converge-controls.log" | sort | uniq -c | awk '{printf "%s%s×%s", sep, $2, $1; sep=", "}'))"
  # CANT-187 (ruling 1 → option 0): the outbox inside the test. S5 composes on
  # both devices while both are held, through the driver's `compose`, and owes
  # a sixth comparison. Two TypeScript devices here — the Go reference client
  # has no outbox, and the lane says so; the Dart lane below is S5's real pair.
  ts_lane "$LOGDIR/v-converge-outbox.log" 3 "$ROOT/server" ./cmd/soakrig/ '^(TestConvergenceOfTheOutboxAcrossAPartition|TestS5RefusesADeviceWithNoOutbox|TestAComposedTextSurvivesTheDriversDeath)$'
  result $? "S5: texts composed while held are committed exactly once and both outboxes empty ($(grep -oE 'pair=[a-z+]+ roles=[A-Za-z:,]+ schedule=S5 verdict=[a-z_]+' "$LOGDIR/v-converge-outbox.log" | tr '\n' ';' | sed 's/;$//; s/;/; /g')); a composed text survives the driver's death"
  # CANT-188: the Dart lane — the same rig with a Dart device behind one of the
  # two proxies and the TypeScript transport behind the other, which is the
  # pair CANT-46's own Done-when names. Both drivers are named, the ones the
  # two cohort steps above built, and both gates are asserted: a skip is a
  # failure. Inside the `command -v dart` guard, and it skips only there.
  if command -v dart >/dev/null; then
    both_lane() { # both_lane LOG WANT_PASSES RUN
      local log="$1" want="$2" run="$3"
      (cd "$ROOT/server" && CATENARY_TS_DRIVER="$TS_DRIVER" CATENARY_DART_DRIVER="$DART_DRIVER" go test -run "$run" -v -count=1 ./cmd/soakrig/) >"$log" 2>&1
      local rc=$?
      local passed skipped
      passed=$(grep -cE '^--- PASS: ' "$log")
      skipped=$(grep -cE -- '--- SKIP: ' "$log")
      [ $rc -eq 0 ] && [ "$passed" -eq "$want" ] && [ "$skipped" -eq 0 ]
    }
    both_lane "$LOGDIR/v-converge-dart.log" 4 '^(TestConvergenceTSAgainstDart|TestConvergenceOfTheOutboxTSAgainstDart|TestConvergenceCatchesAHeldConversationOnTheDartDevice|TestThePartitionProxyHoldsAndHealsADartClient)$'
    result $? "TypeScript against Dart, S1–S5 both ways round and the fault on the Dart device: $(grep -oE 'schedule=S[0-9] verdict=[a-z_]+' "$LOGDIR/v-converge-dart.log" | sort | uniq -c | awk '{printf "%s%s×%s", sep, $2" "$3, $1; sep=", "}'); the partition reaches a Dart driver"
  else
    printf '   \033[33mSKIP\033[0m dart not on PATH — the Dart convergence lane needs the Dart driver.\n'
  fi
else
  printf '   \033[33mSKIP\033[0m CATENARY_TEST_DATABASE_URL unset — the convergence rig runs against a real Postgres.\n'
fi

step "R4 · the staleness guard actually fails the build — once per generated file"
# CANT-12 criterion 3: proved PER PIPELINE, not once overall. The check has
# always walked every target; the PROOF used to touch one file, so three of the
# four were covered by assumption. openapi.yaml joining the set is exactly the
# case that would have gone unnoticed.
# CANT-482: EVERY PLANTED CHANGE IS MADE TO A SCRATCH COPY, never to the tree.
#
# These proofs used to edit the source file in place and restore it after, with a
# trap for ^C. That held for an interrupt and not for a commit: one made in the
# worktree while a run was between the edit and the restore carried the planted
# line (CANT-481, web/src/readmark.ts). A trap also cannot run on SIGKILL. So
# the tree is never written: `_scratch` copies what these checks read (tracked
# and untracked-but-not-ignored files of the five directories below, as they are
# now, uncommitted edits included) into a mktemp directory, links the installed
# dependencies in, and the change is planted there. The trap only removes a
# directory under $TMPDIR, so a killed run leaves a stray /tmp directory and no
# changed file. One scratch per check, so one check's edit never reaches the next.
_scratch_dir=""
_scratch_clean() { [ -n "$_scratch_dir" ] && rm -rf "$_scratch_dir"; _scratch_dir=""; }
trap _scratch_clean EXIT INT TERM
_scratch() { # sets _scratch_dir to a fresh copy of the tree the planted checks need
  _scratch_dir="$(mktemp -d "${TMPDIR:-/tmp}/catenary-plant.XXXXXX")" || return 1
  (cd "$ROOT" && git ls-files -co --exclude-standard -- schema web dart dart-client internal/wire |
    while IFS= read -r f; do [ -e "$f" ] && printf '%s\n' "$f"; done |
    tar -cf - -T -) | tar -C "$_scratch_dir" -xf - || return 1
  ln -s "$ROOT/web/node_modules" "$_scratch_dir/web/node_modules"
  for d in dart dart-client; do
    [ -d "$ROOT/$d/.dart_tool" ] && cp -a "$ROOT/$d/.dart_tool" "$_scratch_dir/$d/.dart_tool"
  done
  return 0
}
for gen in web/src/wire/generated.ts dart/lib/src/generated.dart internal/wire/generated.go schema/openapi.yaml; do
  _scratch; _srv=$?
  if [ $_srv -eq 0 ]; then
    # The control: the copy must pass unedited, or "red" below only means "the copy is broken".
    (cd "$_scratch_dir/web" && npm run --silent gen:check) >/dev/null 2>&1 || _srv=1
    printf '\n# hand edit\n' >> "$_scratch_dir/$gen"
    (cd "$_scratch_dir/web" && npm run --silent gen:check) >/dev/null 2>&1
    rc=$?
  else
    rc=0 # the scratch copy failed: report it as a failure below, not as a catch
  fi
  _scratch_clean
  [ $_srv -eq 0 ] && [ $rc -ne 0 ]; result $? "a hand edit to $(basename "$gen") makes gen:check exit non-zero"
done

# CANT-329: the link-detection table (schema/vectors/link-detection.json) is the
# only definition of which URL a draft previews; web, the Dart client and the
# app all assert it. A table that cannot fail proves nothing, so each client's
# rule is edited in turn (the trailing-punctuation set loses its `)`) and its
# own test must go red. Planted in a scratch copy, as above.
step "CANT-329 · a deliberate edit to either client's detection rule fails its test"
_mut_check() { # file, sed expression, label, test dir, test command (run in the scratch copy)
  if ! _scratch; then _scratch_clean; result 1 "$3: could not make the scratch copy"; return; fi
  # The control: the test on the unplanted copy must pass, or "red" below only
  # means "the copy is broken" and the proof proves nothing.
  if ! (cd "$_scratch_dir/$4" && eval "$5") >/dev/null 2>&1; then
    _scratch_clean
    result 1 "$3: the control (the unplanted copy) did not pass, so a red here proves nothing"
    return
  fi
  cp "$_scratch_dir/$1" "$_scratch_dir/.before"
  sed -i "$2" "$_scratch_dir/$1"
  if cmp -s "$_scratch_dir/$1" "$_scratch_dir/.before"; then
    _scratch_clean
    result 1 "$3: the mutation did not apply (the rule moved; update this step)"
    return
  fi
  (cd "$_scratch_dir/$4" && eval "$5") >/dev/null 2>&1
  rc=$?
  _scratch_clean
  [ $rc -ne 0 ]; result $? "$3"
}
_mut_check web/src/linkpreview.ts 's/\[\.,;:!?)\]+\$/[.,;:!?]+$/' "a mutated web rule fails npm run test:linkpreview" web 'npm run --silent test:linkpreview'
if command -v dart >/dev/null; then
  _mut_check dart-client/lib/src/link_preview.dart "s/_trailing = '\.,;:!?)'/_trailing = '.,;:!?'/" "a mutated Dart rule fails dart test link_preview_test.dart" dart-client 'dart test test/link_preview_test.dart --no-color'
else
  printf '   \033[33mSKIP\033[0m dart not on PATH — the Dart half of the rule-mutation proof.\n'
fi

# CANT-455: the read-mark table (schema/vectors/read-mark.json) the same way.
# The mark's cut back to the unbroken run of held messages is removed, so a
# hole is marked past, and the Dart client's test must go red.
step "CANT-455 · a deliberate edit to the Dart read-mark rule fails its test"
if command -v dart >/dev/null; then
  _mut_check dart-client/lib/src/read_rule.dart 's/final mark = end < highestSeen ? end : highestSeen;/final mark = highestSeen;/' "a mutated Dart read-mark rule fails dart test read_mark_test.dart" dart-client 'dart test test/read_mark_test.dart --no-color'
else
  printf '   \033[33mSKIP\033[0m dart not on PATH — the Dart read-mark mutation proof.\n'
fi

# CANT-454: the read-mark table (schema/vectors/read-mark.json) is the only
# definition of what a client marks read. Two edits to the web's rule, the dwell
# and the cut-back over a hole, must each turn its own test red.
step "CANT-454 · a deliberate edit to the web's read-mark rule fails its test"
_mut_check web/src/readmark.ts 's/DWELL_MS = 1000/DWELL_MS = 0/' "a mutated web dwell fails npm run test:readmark" web 'npm run --silent test:readmark'
_mut_check web/src/readmark.ts 's/return Math\.min(seen, end)/return seen/' "a mark over a hole fails npm run test:readmark" web 'npm run --silent test:readmark'
trap - EXIT INT TERM

# `smoke` chains CANT-161's `npm run outbox` (node:test): the criteria as
# written, then every named fault required to fail its criterion.
#
# CANT-39: THE RENDER HALF RUNS AGAINST A LIVE SERVER, so it lives in the
# database lane. `npm run smoke` builds the bundle and runs
# cmd/catenary/websmoke_test.go, which seeds the canvas's corpus through the
# store, serves it through setup(), and runs the bundle against it — and it
# asserts the Go test PASSED rather than skipped, because a skipped render is
# a green line that rendered nothing. Without a database the other two halves
# still run, and the render is announced as skipped rather than absent.
if [ -n "${CATENARY_TEST_DATABASE_URL:-}" ]; then
  step "R4 · web smoke test (render against a live server + conformance + outbox)"
  (cd "$ROOT/web" && npm run --silent smoke) >"$LOGDIR/v-smoke.log" 2>&1
  rc=$?
  grep -qE -- '^--- PASS: TestTheWebSmokeRendersTheCanvasFromALiveServer ' "$LOGDIR/v-smoke.log" || rc=1
  result $rc "$(grep -cE '^ok    ' "$LOGDIR/v-smoke.log") render assertions passed against a live server; outbox $(grep -oE 'pass [0-9]+' "$LOGDIR/v-smoke.log" | tail -1) tests"
else
  step "R4 · web smoke test (conformance + outbox; the render needs a live server)"
  (cd "$ROOT/web" && npm run --silent gen:check && npm run --silent conformance && npm run --silent outbox) >"$LOGDIR/v-smoke.log" 2>&1
  result $? "conformance and outbox $(grep -oE 'pass [0-9]+' "$LOGDIR/v-smoke.log" | tail -1) tests"
  printf '   \033[33mSKIP\033[0m CATENARY_TEST_DATABASE_URL unset — the render runs against a live server, and a live server needs a database.\n'
fi

# CANT-35 · the TypeScript transport's own unit tests: node:test over a
# vite-ssr bundle (ruling 9 → A), against a fake clock, socket and server. No
# database and no network, so it always runs — here and in CI, which runs this
# file whole. `npm run build` and `npm run smoke` are the typecheck and the
# render half, already stepped above; neither is listed twice.
step "CANT-35 · the web transport — session, heartbeat, close table, backoff, catch-up, journal"
(cd "$ROOT/web" && npm run --silent test:transport) >"$LOGDIR/v-transport.log" 2>&1
result $? "npm run test:transport ($(grep -oE '^ℹ (pass|fail) [0-9]+' "$LOGDIR/v-transport.log" | sed 's/ℹ //' | tr '\n' ',' | sed 's/,$//; s/,/, /g'))"

step "R4 · a REAL server response validates against the generated decoder"
(cd "$ROOT/web" && npm run --silent validate SyncResponse "$ROOT/spike/r1-websocket/captured-sync-response.json") >"$LOGDIR/v-validate.log" 2>&1
result $? "captured /sync from the Go rig decodes as SyncResponse"

# CANT-241: the production client, built into the package that embeds it, so
# the root sweep below tests the binary with the client it ships with. This is
# also the first caller the app's own `vite build` has ever had outside a
# developer's shell. `vite build` alone: gen:check and vue-tsc are stepped above.
#
# THEN ASSERTIONS ON GIT, because ruling 0's placeholder only works while they
# hold: the one tracked file under internal/webui/static is the placeholder, it
# is on disk, and the build neither deleted, modified nor added anything git
# sees under internal/webui — its output is ignored and its emptyOutDir stops at
# static/dist. Compared BEFORE AND AFTER rather than against empty, so an
# uncommitted edit to internal/webui's Go source is not reported as the build's;
# on a clean tree (CI's) that is exactly "empty after". The snapshot is the
# status AND a checksum of every tracked file there, so a file that was already
# dirty and that the build changed again still shows as a difference.
webui_snapshot() {
  (cd "$ROOT" && git status --porcelain -- internal/webui &&
    git ls-files -z internal/webui | xargs -0 sha256sum 2>&1)
}
step "CANT-241 · the web client builds into internal/webui and git does not see it"
before="$(webui_snapshot)"
(cd "$ROOT/web" && npx --no-install vite build) >"$LOGDIR/v-vite-build.log" 2>&1
result $? "vite build ($(find "$ROOT/internal/webui/static/dist" -type f 2>/dev/null | wc -l | tr -d ' ') files in internal/webui/static/dist)"
tracked="$(cd "$ROOT" && git ls-files internal/webui/static)"
[ "$tracked" = "internal/webui/static/PLACEHOLDER" ] && [ -f "$ROOT/internal/webui/static/PLACEHOLDER" ]
result $? "the only tracked file under internal/webui/static is the placeholder, and it is on disk$( [ "$tracked" = "internal/webui/static/PLACEHOLDER" ] || printf ' (%s)' "$(echo $tracked)")"
after="$(webui_snapshot)"
[ "$before" = "$after" ]
result $? "the build changed nothing git sees under internal/webui$( [ "$before" = "$after" ] || printf ' (now: %s)' "$(cd "$ROOT" && git status --porcelain -- internal/webui | tr '\n' ' ')")"

step "CANT-17/13 · the service binary — vet, gofmt, test"
(cd "$ROOT" && gofmt -l ./cmd ./internal ./migrations) >"$LOGDIR/v-fmt.log" 2>&1
[ ! -s "$LOGDIR/v-fmt.log" ]; result $? "gofmt -l is empty$( [ -s "$LOGDIR/v-fmt.log" ] && printf ' (%s)' "$(tr '\n' ' ' <"$LOGDIR/v-fmt.log")" )"
(cd "$ROOT" && go vet ./...) >"$LOGDIR/v-vet.log" 2>&1
result $? "go vet"

# The store's tests need a real Postgres 16 and there is deliberately no DSN
# baked in: a test that silently points at a developer's own database is a test
# that eventually drops it. Everything else in the root module still runs.
if [ -n "${CATENARY_TEST_DATABASE_URL:-}" ]; then
  # `-p 1` IS LOAD BEARING, and only in this branch. There is ONE test
  # database, and every package that touches it starts by rolling every
  # migration back and reapplying — which is the right way to get a known
  # state and the wrong thing to do to another package's rows. Go runs
  # different packages' tests in PARALLEL by default, so the moment a second
  # package grew a database test (cmd/catenary, CANT-26) the two started
  # resetting the schema out from under each other: `relation "log_counter"
  # does not exist` on one side and a duplicate log_seq on the other, both
  # intermittent, neither about the code.
  #
  # The no-database branch below does not need it: those tests share nothing.
  #
  # CATENARY_WEB_REQUIRED=1 on both branches (CANT-241): the client was built
  # by the step above, so a binary without one here FAILS the real-bundle and
  # second-port tests instead of skipping their client halves.
  (cd "$ROOT" && CATENARY_WEB_REQUIRED=1 go test -p 1 ./...) >"$LOGDIR/v-go-svc.log" 2>&1
  result $? "go test ./... (with a database — includes CANT-19's log_seq commit-ordering property)"
else
  (cd "$ROOT" && CATENARY_WEB_REQUIRED=1 go test ./...) >"$LOGDIR/v-go-svc.log" 2>&1
  result $? "go test ./... ($(grep -c 'no test files\|^ok' "$LOGDIR/v-go-svc.log") packages)"
  printf '   \033[33mNOTE\033[0m CATENARY_TEST_DATABASE_URL unset — the schema and log_seq ordering tests skipped.\n'
  printf '        docker run -d --name cant-pg -e POSTGRES_HOST_AUTH_METHOD=trust -e POSTGRES_DB=catenary_test -p 55440:5432 postgres:16-alpine\n'
  printf '        export CATENARY_TEST_DATABASE_URL=postgres://postgres@127.0.0.1:55440/catenary_test?sslmode=disable\n'
fi

# CANT-136 · the race detector, over the packages that start goroutines and
# share state across them: the client (refusedToken and the Stats counters), the
# hub's fan-out, the api's sockets, link-preview fetching, push delivery and
# the wire package's own concurrency test.
# MEASURED on this box (16 cores, loaded): the lane adds about 64 s wall, nearly
# all of it internal/api's own 63 s of timer-bound tests; the race overhead on
# top of a package's ordinary time is 0-10 s. None of these packages touch the
# database, so they run in parallel and need no `-p 1`.
# LEFT OUT, and why: internal/store and cmd/catenary are database-bound, 85-95 s
# each under -race (the same single database as the sweep, so `-p 1`), about
# +190 s together for a lane that mostly waits on Postgres. A race run over them
# was clean once, by hand (CANT-136); add them here if their goroutine state
# grows. internal/wire is in because it has a test written to run under -race
# (about 1 s). config, media, provision, wireview and webui start no goroutines.
# The canary is the proof the lane bites: a test behind the racecanary tag races
# on purpose, and `-race` must FAIL it with a DATA RACE report, or the lane has
# stopped detecting and the step goes red.
step "CANT-136 · go test -race over the packages that share state across goroutines"
RACE_PKGS="./internal/api ./internal/client ./internal/hub ./internal/linkpreview ./internal/push/... ./internal/wire"
# shellcheck disable=SC2086
(cd "$ROOT" && CATENARY_WEB_REQUIRED=1 go test -race -count=1 $RACE_PKGS) >"$LOGDIR/v-go-race.log" 2>&1
result $? "go test -race ($(grep -c '^ok' "$LOGDIR/v-go-race.log") packages: $RACE_PKGS)"
(cd "$ROOT" && go test -race -tags racecanary -count=1 ./internal/racecanary/) >"$LOGDIR/v-go-race-canary.log" 2>&1
rc=$?
[ $rc -ne 0 ] && grep -q 'WARNING: DATA RACE' "$LOGDIR/v-go-race-canary.log"
result $? "the lane catches a deliberate race (the racecanary test fails under -race with a DATA RACE report)"

# CANT-326 (CANT-308 row 6) · link previews end to end: a real server, a fake
# origin on a non-public address, the real guarded fetcher. The fake origin needs
# the test-only dialer allowance (internal/linkpreview/testnet.go), which exists
# only under the linkpreviewtest build tag; this is the one place the tag is set.
# The untagged guard test (TestTheTestAllowanceIsUnreachableFromANonTestBuild)
# also runs in the ordinary sweeps above. This step needs the database, and
# asserts that none of the tests skipped: a -run that matched nothing is a green
# line that ran nothing.
step "CANT-326 · link previews end to end — fake origin, redirects, rebinding, oversize, slow, token URLs (CANT-387), and the allowance's build-tag guard"
(cd "$ROOT" && go vet -tags linkpreviewtest ./internal/linkpreview/ ./cmd/catenary/) >"$LOGDIR/v-lp-vet.log" 2>&1
result $? "go vet -tags linkpreviewtest"
if [ -n "${CATENARY_TEST_DATABASE_URL:-}" ]; then
  (cd "$ROOT" && go test -tags linkpreviewtest -p 1 -v -count=1 -run '^(TestAComposedLinkCardReachesASecondDeviceUnchanged|TestARedirectWithinTheSiteCarriesNoFinalHost|TestRefusalsThroughTheRealStackAreOneUniform204AndStoreNothing|TestARebindingHostnameLosesItsImageAtConnectTime|TestATokenURLOpensNoSocketAndStoresNothing|TestTheTestAllowanceIsUnreachableFromANonTestBuild)$' ./cmd/catenary/ ./internal/linkpreview/) >"$LOGDIR/v-lp-e2e.log" 2>&1
  rc=$?
  passed=$(grep -cE '^--- PASS: ' "$LOGDIR/v-lp-e2e.log")
  skipped=$(grep -cE -- '--- SKIP: ' "$LOGDIR/v-lp-e2e.log")
  [ $rc -eq 0 ] && [ "$passed" -eq 6 ] && [ "$skipped" -eq 0 ]
  result $? "link previews end to end: $passed passed, $skipped skipped (want 6 and 0)"
else
  printf '   \033[33mSKIP\033[0m CATENARY_TEST_DATABASE_URL unset — the end-to-end proof runs against a real Postgres.\n'
fi

# CANT-26 · the web client's OWN unread rules, over a page this server built.
#
# Two steps rather than one because they are two different claims. The Go test
# writes a real /sync response — seven members, a mark at seq 1, a run of five
# above it, three from other people — straight out of Postgres through the real
# serveSync, nothing tidied. The node step then decodes it with the GENERATED
# decoder and calls newCount and unreadCount from web/src/store.ts, so the
# numbers are checked by the client's own code and not by a second copy of the
# rule that would agree with the first by construction.
#
# Only with a database, because the input is real data or it is a fixture.
if [ -n "${CATENARY_TEST_DATABASE_URL:-}" ]; then
  step "CANT-26 · the client's unread rules over a real served page"
  (cd "$ROOT" && CATENARY_SYNC_CAPTURE="$LOGDIR/served-sync.json" \
    go test ./cmd/catenary/ -run TestTheServedPageCarriesTheCanvasNumbers -count=1) \
    >"$LOGDIR/v-capture.log" 2>&1
  result $? "a real /sync page is served from Postgres"
  (cd "$ROOT/web" && npm run --silent readstate -- "$LOGDIR/served-sync.json") >"$LOGDIR/v-readstate.log" 2>&1
  result $? "$(grep -cE '^ok  ' "$LOGDIR/v-readstate.log") of the client's own assertions pass against it"
else
  # Announced rather than absent. Every other skipping lane says so, and a step
  # that simply does not appear is a run that proved less than it looks —
  # which is the thing this file's own header exists to prevent.
  step "CANT-26 · the client's unread rules over a real served page"
  printf '   \033[33mSKIP\033[0m CATENARY_TEST_DATABASE_URL unset — the input is a real page or it is a fixture.\n'
fi

step "CANT-13 · log_seq is never described as per-account"
# The wire schema records "account-global" as a CORRECTED earlier draft: it
# reads as a per-account counter, which would be dense, and that collapses the
# whole division of labour between the two ordinals. It had reached seven
# places before it was caught, so this greps rather than trusts.
#
# Matched over a rolling 3-line WINDOW, not per line: in the generated wire
# files the correcting sentence wraps, so the phrase and the words that correct
# it land on different lines and a per-line grep reports the correction as the
# crime. (The first attempt at this used `git grep -B2` piped into an awk
# paragraph split, which silently matched nothing at all — the separator git
# emits is `--`, not a blank line. It is checked against a planted line below.)
#
# Two exemptions, both deliberate:
#   spike/    dated evidence and read-only history. Rewriting a report to say
#             something it did not say at the time is its own dishonesty;
#             SPIKE-RESULTS.md carries the correction note instead.
#   verify.sh this guard, which has to name the phrase in order to forbid it.
scan_account_global() { # optional $1: scan this plain directory (the probe's scratch copy) instead of the repo
  local d="${1:-$ROOT}" mode=--untracked
  [ -n "${1:-}" ] && mode=--no-index
  git -C "$d" grep -Il $mode "account-global" -- . ':!spike' ':!verify.sh' 2>/dev/null | while read -r f; do
    awk -v F="$f" '
      { c=b; b=a; a=$0
        if (a ~ /account-global/) {
          w = c " " b " " a
          if (w !~ /earlier draft|known-wrong|corrected|NOT ONE PER ACCOUNT|superseded/)
            printf "%s:%d\n", F, NR
        }
      }' "$d/$f" 2>/dev/null
  done
}
bad=$(scan_account_global)
[ -z "$bad" ]; result $? "no uncorrected use$( [ -n "$bad" ] && printf ' — %s' "$(echo "$bad" | tr '\n' ' ')" )"

# And the guard is proved to bite, because the version before it did not.
# CANT-482: planted in a scratch directory, never the tree.
probe_dir="$(mktemp -d "${TMPDIR:-/tmp}/catenary-probe.XXXXXX")" && printf 'log_seq is account-global.\n' > "$probe_dir/guardprobe.md"
probe=$(scan_account_global "$probe_dir")
rm -rf "$probe_dir"
[ -n "$probe" ]; result $? "a planted line makes it fail"

step "CANT-87 · this run's logs cannot be read or truncated by another run"
# The bug this replaced was a check that went GREEN because a concurrent run
# damaged its input — which is worse than no check
# at all. So the fix gets the same treatment as the guard above it: proved here,
# not asserted in a commit message.
#
# TWO properties, because either one alone was already true while the bug was
# live. The allocator has to hand out a fresh directory per run, AND every step
# has to actually use it: a unique directory that nothing writes to fixes
# nothing.
# CANT-88, and it is proved two ways because one alone would have missed it.
#
# DYNAMICALLY: a broken allocator must STOP the run, not hand back an empty
# string. In a subshell, so this file survives proving it.
( TMPDIR=/nonexistent-catenary-probe-dir; new_logdir; printf 'RETURNED\n' ) >/dev/null 2>&1
[ $? -ne 0 ]; result $? "a broken allocator stops the run rather than returning an empty directory"

# STATICALLY: the dynamic proof above only holds while nobody wraps the call in
# a command substitution, which would run it in a subshell and turn its exit
# back into an empty string at the caller. That is the exact trap the function's
# comment describes, and it is one keystroke away at every future call site.
# BOTH substitution forms. Matching only `$(` left backticks through, which is
# the same one-keystroke gap as the `v`-anchored pattern this file already
# widened once below — and the same shape as the bug this guard exists to catch.
# `$( new_logdir )` with spaces was the third.
#
# A plain `( … )` subshell is deliberately NOT matched: the dynamic probe above
# uses one on purpose, and it is safe because it does not capture the output.
# What swallows the exit AND hands back "" is the substitution, not the subshell.
scan_logdir_substitution() { grep -nE '^[^#]*(\$\(|`)[[:space:]]*new_logdir' "$1"; }
bad_sub=$(scan_logdir_substitution "$ROOT/verify.sh")
[ -z "$bad_sub" ]; result $? "new_logdir is never called in a command substitution$( [ -n "$bad_sub" ] && printf ' — %s' "$(echo "$bad_sub" | tr '\n' ' ')" )"
{
  printf 'x="%snew_logdir)"\n' '$('
  printf 'y=%snew_logdir%s\n' '`' '`'
  printf 'z="%s new_logdir )"\n' '$('
} > "$LOGDIR/probe-sub.sh"
probe_sub=$(scan_logdir_substitution "$LOGDIR/probe-sub.sh")
rm -f "$LOGDIR/probe-sub.sh"
[ "$(printf '%s\n' "$probe_sub" | grep -c .)" -eq 3 ]; result $? "planted substitutions all make it fail — \$( ), backticks, and spaced"

new_logdir; other="$LOGDIR_OUT"
[ "$other" != "$LOGDIR" ]; result $? "a second run gets its own log directory"
printf 'planted\n' > "$LOGDIR/collide.log"
: > "$other/collide.log"
[ -s "$LOGDIR/collide.log" ]; result $? "the other run's redirect cannot truncate this run's log"
rm -rf "$other" "$LOGDIR/collide.log"

# And grep rather than trust, in the idiom of the guard above: a step added
# later with a hardcoded path reintroduces the bug, and the two assertions
# above would both still pass. Comment prose is exempt by construction —
# `[^#]*` cannot cross a `#`, so only a real code occurrence matches.
# ANY fixed log path, not just the ten names that happened to exist. The
# assertion below claims "no step writes to a fixed path", and a step added
# later as `>/tmp/gen.log` would have sailed past a `v`-anchored pattern under a
# green guard. No /tmp literal in this file is a false positive, and there are
# two reasons rather than one: most are `${TMPDIR:-/tmp}`-prefixed, which is
# `/tmp}` and not `/tmp/` — and the probe below passes bare `/tmp` as printf
# ARGUMENTS, which is why its own source line does not match the scan it feeds.
#
# Both halves have to be stated. A previous version claimed every literal was
# TMPDIR-prefixed, which is not true of the probe, and a reader auditing the
# file against that sentence would "fix" the probe to `${TMPDIR:-/tmp}` — at
# which point it plants `>/home/…/gen.log`, the scan matches nothing, and the
# assertion that the scan bites goes red. Said without a count on purpose: the
# count was wrong within one commit of being written.
scan_fixed_logs() { grep -nE '^[^#]*(>|<|[[:space:]])/tmp/[a-z0-9._-]*\.log' "$1"; }
bad_logs=$(scan_fixed_logs "$ROOT/verify.sh")
[ -z "$bad_logs" ]; result $? "no step writes to a fixed path$( [ -n "$bad_logs" ] && printf ' — %s' "$(echo "$bad_logs" | tr '\n' ' ')" )"

# Assembled rather than written out, so this line does not match the scan it is
# proving — the account-global guard above solves the same self-reference by
# exempting verify.sh from its own tree scan. (It caught this line on its first
# run, which is as good a demonstration that the grep bites as the probe is.)
printf 'foo >%s/v-planted.log 2>&1\nbar >%s/gen.log 2>&1\nbaz >%s/build-output.log 2>&1\n' /tmp /tmp /tmp > "$LOGDIR/probe.sh"
probe_logs=$(scan_fixed_logs "$LOGDIR/probe.sh")
rm -f "$LOGDIR/probe.sh"
[ "$(printf '%s\n' "$probe_logs" | grep -c .)" -eq 3 ]; result $? "three planted fixed paths all make it fail — not just the old v-*.log shape"

step "R6 · Purser connector stub"
# R6 needs a PEER REPOSITORY, which the header's "needs the world" list did not
# name. Purser's connector contract lives in its `internal/connector`, so Go
# only lets a package whose import path is inside `github.com/Einlanzerous/purser/...`
# implement it — which is why the spike's go.mod takes that module path and
# `replace`s it at a local checkout. That replace is an absolute path to this
# machine, so the step is machine-local by construction and cannot run anywhere
# the Purser source is absent.
#
# Skipped rather than failed in that case. The alternative is a CI lane that can
# never go green, and a red step everyone learns to ignore is worse than an
# honest skip. R6 is cleared evidence in `spike/`, not a gate on Catenary's own
# code; nothing in this repository can break it.
r6_replace=$(sed -n 's/^replace .* => \(.*\)$/\1/p' "$ROOT/spike/r6-purser/go.mod" | tr -d ' ')
if [ -n "$r6_replace" ] && [ ! -d "$r6_replace" ]; then
  printf '   \033[33mSKIP\033[0m Purser checkout not at %s — R6 needs the peer repo to compile.\n' "$r6_replace"
else
  (cd "$ROOT/spike/r6-purser" && go test ./...) >"$LOGDIR/v-r6.log" 2>&1
  result $? "go test (7 tests against the real connector.Connector)"
fi

step "R3 · whisper.cpp results are on record"
[ -s "$ROOT/spike/r3-whisper/results/bench.csv" ]
result $? "spike/r3-whisper/results/bench.csv"

printf '\n'
if [ "$fails" -eq 0 ]; then
  printf '\033[32mall green\033[0m\n'
  # Removed only on success. A failing run's logs are the whole point of the
  # line below, and a green run leaving one directory behind per invocation
  # would fill /tmp for the same reason the fixed names never did.
  rm -rf "$LOGDIR"
else
  printf '\033[31m%d step(s) failed\033[0m — logs in %s\n' "$fails" "$LOGDIR"
fi
exit $((fails > 0))
