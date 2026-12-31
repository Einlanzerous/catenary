// The generator's own tests — CANT-74.
//
// Three kinds of claim, none of which a conformance vector can make:
//
//   * CLASSIFICATION. Direction is computed from named roots, and the table in
//     the CANT-74 plan says what today's schema classifies to. `--classify`
//     prints it and this asserts it, so the walk is pinned rather than read.
//   * LINTS. Each rule that fails the build is proved to fail it, on a copy of
//     the real schema mutated in memory and written to a temp file. A lint
//     nobody has watched fire is a comment.
//   * THE SERVER IS CLOSED. Every enum block and every inline `oneOf` guard in
//     the generated Go is byte-identical to origin/main, except the delta this
//     ticket names. The Go emitter is not touched by CANT-74 and this is what
//     proves it, so "closed on the server" is checked by a test rather than by
//     a reader's attention.
//
// Run: node --test schema/codegen   (from the repository root; `npm run gen:test` in web/)

import { test } from 'node:test'
import assert from 'node:assert/strict'
import { execFileSync, spawnSync } from 'node:child_process'
import { readFileSync, writeFileSync, mkdtempSync, rmSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

const HERE = dirname(fileURLToPath(import.meta.url))
const ROOT = resolve(HERE, '..', '..')
const GEN = join(HERE, 'generate.mjs')
const SCHEMA = join(ROOT, 'schema', 'catenary.wire.v1.schema.json')

const loadSchema = () => JSON.parse(readFileSync(SCHEMA, 'utf8'))

/** Run the generator against a schema object written to a temp file; return {status, out}. */
function runOn(schema, ...flags) {
  const dir = mkdtempSync(join(tmpdir(), 'cant74-'))
  const path = join(dir, 'schema.json')
  writeFileSync(path, JSON.stringify(schema))
  try {
    const r = spawnSync(process.execPath, [GEN, `--schema=${path}`, ...flags], { encoding: 'utf8' })
    return { status: r.status, out: (r.stdout || '') + (r.stderr || '') }
  } finally {
    rmSync(dir, { recursive: true, force: true })
  }
}

const classify = () => JSON.parse(execFileSync(process.execPath, [GEN, '--classify'], { encoding: 'utf8' }))

/* ------------------------------------------------------------------ *
 * Classification — the table in section:approach, asserted.
 * ------------------------------------------------------------------ */

test('today\'s schema classifies exactly as the CANT-74 plan says', () => {
  const c = classify()
  assert.deepEqual(c.serverRoots,
    ['ServerFrame', 'SyncResponse', 'EnrollResponse', 'RefreshResponse', 'DeviceListResponse', 'DeviceRevokeOthersResponse', 'RosterResponse', 'LinkPreviewResponse', 'DeviceEnrollmentResponse'])
  assert.deepEqual(c.clientRoots,
    ['ClientFrame', 'EnrollRequest', 'RefreshRequest', 'MessageSendRequest', 'DirectConversationRequest', 'CreateGroupRequest', 'LinkPreviewRequest', 'DevicePatchRequest', 'PushTokenRequest', 'ConversationMuteRequest'])
  // Every unreferenced $defs entry is a root, and every root is unreferenced.
  assert.deepEqual([...c.unreferenced].sort(), [...c.serverRoots, ...c.clientRoots].sort())
  assert.deepEqual([...c.clientOpen].sort(),
    ['ConversationKind', 'DeliveryState', 'DeviceKind', 'ErrorCode', 'ReplyRefKind', 'ResyncReason', 'TranscriptState', 'UserKind'])
  assert.deepEqual(c.closedEverywhere, ['TypingState'])
  // Seven non-enum types are reachable from both sides today. That is normal,
  // stays legal, and neither rule touches them.
  assert.deepEqual([...c.bothSides].sort(), ['LogSeq', 'Ping', 'Pong', 'Seq', 'Timestamp', 'Token', 'Uuid'])
})

test('the real schema passes every lint and every emitter', () => {
  const r = runOn(loadSchema(), '--dry-run')
  assert.equal(r.status, 0, r.out)
})

/* ------------------------------------------------------------------ *
 * Lints — each one watched firing.
 * ------------------------------------------------------------------ */

test('an unreferenced $defs entry in neither root list fails, naming it', () => {
  const s = loadSchema()
  s.$defs.OrphanBody = { type: 'object', additionalProperties: false, properties: { id: { $ref: '#/$defs/Uuid' } } }
  const r = runOn(s, '--dry-run')
  assert.notEqual(r.status, 0)
  assert.match(r.out, /\$defs\.OrphanBody is referenced by nothing and is in neither root list/)
})

test('an enum reachable from both a server root and a client root fails, naming the enum and both paths', () => {
  const s = loadSchema()
  // TypingState is client-only today; hang it off a server frame too.
  s.$defs.ServerTyping.properties.state = { $ref: '#/$defs/TypingState' }
  const r = runOn(s, '--dry-run')
  assert.notEqual(r.status, 0)
  assert.match(r.out, /\$defs\.TypingState: an enum reachable from both sides/)
  assert.match(r.out, /from server root ServerFrame via ServerFrame > ServerTyping > TypingState/)
  assert.match(r.out, /from client root ClientFrame via ClientFrame > ClientTyping > TypingState/)
})

test('a NON-enum type reachable from both sides passes', () => {
  const s = loadSchema()
  // A fresh alias used by a client frame and a server frame alike.
  s.$defs.Nonce = { type: 'string', minLength: 1 }
  s.$defs.ClientRead.properties.nonce = { $ref: '#/$defs/Nonce' }
  s.$defs.ServerAck.properties.nonce = { $ref: '#/$defs/Nonce' }
  const r = runOn(s, '--dry-run')
  assert.equal(r.status, 0, r.out)
})

test('an enum that defines the reserved spelling "unknown" fails, naming the enum', () => {
  const s = loadSchema()
  s.$defs.TranscriptState.enum.push('unknown')
  const r = runOn(s, '--dry-run')
  assert.notEqual(r.status, 0)
  assert.match(r.out, /\$defs\.TranscriptState: "unknown" is a reserved spelling/)
})

test('an inline enum on a server-emitted type fails, naming the field, with no allow-list', () => {
  const s = loadSchema()
  s.$defs.ServerAck.properties.outcome = { type: 'string', enum: ['stored', 'deduplicated'] }
  const r = runOn(s, '--dry-run')
  assert.notEqual(r.status, 0)
  assert.match(r.out, /ServerAck\.outcome: an inline enum on a server-emitted type/)
  // The only inline enum left is on a client-authored type, and it is not
  // allow-listed — it passes because the rule does not reach it.
  assert.equal(s.$defs.OutboundAttachment.properties.kind.enum.length, 3)
  assert.doesNotMatch(readFileSync(GEN, 'utf8'), /allowList|allow-list|ALLOW_LIST/)
})

test('a stray keyword in the OpenAPI pass-through arm fails gen, naming the keyword and the schema path', () => {
  const s = loadSchema()
  // Not a keyword toOpenAPISchema rewrites, drops or allow-lists — the
  // CANT-105 fixture. Landed directly on a $defs entry so the path names
  // the def itself rather than a nested property.
  s.$defs.Uuid.prefixItems = []
  const r = runOn(s, '--dry-run')
  assert.notEqual(r.status, 0)
  assert.match(r.out, /openapi: \$defs\.Uuid\.prefixItems is a keyword toOpenAPISchema does not know/)
})

test('additionalProperties recurses into a subschema rather than passing it through unrewritten', () => {
  const s = loadSchema()
  // A subschema in additionalProperties (e.g. `{"$ref": …}`) is itself a
  // Schema Object and needs the same rewrites as everywhere else — the
  // review's finding on this PR. Proved by depth: a stray keyword nested
  // BESIDE the $ref inside additionalProperties is only reachable if
  // toOpenAPISchema actually walks into it, so the path this fails at
  // (…ServerAck.additionalProperties.prefixItems) is itself the proof of
  // recursion, not just of the $ref-sibling rule below.
  s.$defs.ServerAck.additionalProperties = { $ref: '#/$defs/Uuid', prefixItems: [] }
  const r = runOn(s, '--dry-run')
  assert.notEqual(r.status, 0)
  assert.match(r.out, /\$defs\.ServerAck\.additionalProperties\.prefixItems sits beside a \$ref/)
})

test('a stray keyword beside a $ref fails rather than leaving silently with "description"', () => {
  const s = loadSchema()
  // toOpenAPISchema returns as soon as it sees $ref, which is what makes
  // `description` disappear next to one (CANT-12 Ruling 2/4 territory) — but
  // that same early return let any OTHER sibling disappear the same way,
  // unchecked, whenever it happened to be enumerated after $ref. This lands
  // the stray key on an existing $ref'd property (ServerAck.conversation_id)
  // exactly as the review reproduced it.
  s.$defs.ServerAck.properties.conversation_id.prefixItems = []
  const r = runOn(s, '--dry-run')
  assert.notEqual(r.status, 0)
  assert.match(r.out, /\$defs\.ServerAck\.conversation_id\.prefixItems sits beside a \$ref/)
})

/* ------------------------------------------------------------------ *
 * The emitted OpenAPI carries the classification and nothing else does.
 * ------------------------------------------------------------------ */

test('x-catenary-client-open marks every client-open enum and no closed one', () => {
  const yaml = readFileSync(join(ROOT, 'schema', 'openapi.yaml'), 'utf8')
  const c = classify()
  // Each component is `    Name:` at four spaces; the marker sits inside it.
  const marked = []
  let current = null
  for (const line of yaml.split('\n')) {
    const m = /^    ([A-Za-z]+):$/.exec(line)
    if (m) current = m[1]
    if (/^      x-catenary-client-open: true$/.test(line)) marked.push(current)
  }
  assert.deepEqual(marked.sort(), [...c.clientOpen].sort())
})

/* ------------------------------------------------------------------ *
 * The server is closed: Go enum blocks and inline guards vs origin/main.
 * ------------------------------------------------------------------ */

const GO = 'internal/wire/generated.go'

/** Enum blocks keyed by type name: `type X string` through the end of `checkX`. */
function goEnumBlocks(src) {
  const out = new Map()
  const re = /^type (\w+) string\n\nconst \([\s\S]*?\nfunc check\1\([^)]*\) error \{[\s\S]*?\n\}\n/gm
  for (const m of src.matchAll(re)) out.set(m[1], m[0])
  return out
}

/** Inline enum guards: an `if !oneOf(` through its closing brace, keyed by their text. */
function goInlineGuards(src) {
  const out = new Set()
  for (const m of src.matchAll(/^\tif !oneOf\([\s\S]*?\n\t\}\n/gm)) out.add(m[0])
  return out
}

/** origin/main's generated.go, or null when no remote can be reached — a
 *  shallow checkout is fetched, a clone with no origin or no network is not. */
function mainGo() {
  const show = () => execFileSync('git', ['show', `origin/main:${GO}`], { cwd: ROOT, encoding: 'utf8', stdio: ['ignore', 'pipe', 'ignore'] })
  try { return show() } catch { /* shallow checkout — fetch just main */ }
  try {
    execFileSync('git', ['fetch', '--depth=1', 'origin', 'main'], { cwd: ROOT, stdio: 'ignore' })
    return show()
  } catch {
    return null
  }
}

test('Go enum blocks and inline oneOf guards are byte-identical to origin/main, except the CANT-74 delta', (t) => {
  const head = readFileSync(join(ROOT, GO), 'utf8')
  const base = mainGo()
  if (base === null) {
    // A skip is not a pass. verify.sh treats an absent world the same way
    // (no Dart SDK, no database): say so loudly rather than go red on a
    // clone with no origin, and let CI — which always has one — make the claim.
    t.skip('SKIPPED, NOT PROVED: origin/main is unreachable, so "the Go enum blocks are unchanged" was not checked here')
    return
  }
  const hb = goEnumBlocks(head)
  const bb = goEnumBlocks(base)
  assert.ok(hb.size >= 6, `found only ${hb.size} enum blocks at HEAD`)

  // The delta CANT-74 names, and nothing else. Once this branch is on main the
  // sets below are simply empty differences, and any LATER change to what the
  // Go emitter produces for an enum fails here until a person names it.
  // CANT-393: `DeviceKind` is a new client-open enum on the server-emitted
  // `Device`; once this is on main it is on both sides and falls through.
  // CANT-76: `UserKind` is a new client-open enum on the server-emitted `User`.
  const ALLOWED_ADDED = new Set(['ResyncReason', 'DeviceKind', 'UserKind'])
  // CANT-255: `ConversationKind` gains `self`. Its block is compared with main's
  // block plus exactly the three insertions that value makes; every other block
  // is byte-identical. Once this is on main the block matches main's and the
  // exemption falls through to plain equality.
  const ALLOWED_CHANGED = new Set(['ConversationKind'])
  const ALLOWED_REMOVED_GUARDS = ['"cursor_too_old", "membership_changed", "retention_purge"']
  // CANT-320: `OutboundAttachment.kind` gains `link`, so its one inline guard is
  // rewritten with three values. The old two-value guard leaves, the new one
  // arrives, and once this is on main both fall through to plain equality.
  const ALLOWED_CHANGED_GUARDS = ['"voice", "image"']

  for (const [name, block] of bb) {
    assert.ok(hb.has(name), `enum block ${name} is on main and missing at HEAD`)
    if (ALLOWED_CHANGED.has(name) && !block.includes('ConversationKindSelf')) {
      // Main's block with exactly the three insertions `self` makes spliced in:
      // the constant, its case in Valid(), and its spelling in the check's message.
      const spliced = block
        .replace(/(\tConversationKindGroup +ConversationKind = "group"\n)/, '$1\tConversationKindSelf   ConversationKind = "self"\n')
        .replace('case ConversationKindDirect, ConversationKindGroup:', 'case ConversationKindDirect, ConversationKindGroup, ConversationKindSelf:')
        .replace('"direct|group"', '"direct|group|self"')
      assert.notEqual(spliced, block, 'the splice found nothing to insert into')
      assert.equal(hb.get(name), spliced, `enum block ${name} differs from main by more than the self value`)
      continue
    }
    assert.equal(hb.get(name), block, `enum block ${name} differs from main`)
  }
  for (const name of hb.keys()) {
    if (!bb.has(name)) assert.ok(ALLOWED_ADDED.has(name), `enum block ${name} was added and is not in the CANT-74 delta`)
  }

  const hg = goInlineGuards(head)
  const bg = goInlineGuards(base)
  for (const g of bg) {
    if (hg.has(g)) continue
    assert.ok([...ALLOWED_REMOVED_GUARDS, ...ALLOWED_CHANGED_GUARDS].some((k) => g.includes(k)), `an inline guard left main and is not in the CANT-74 delta:\n${g}`)
  }
  for (const g of hg) assert.ok(bg.has(g) || g.includes('"voice", "image", "link"'), `an inline guard appeared at HEAD that main does not have:\n${g}`)
  // What is left: exactly one inline guard, on the client-authored OutboundAttachment.kind.
  assert.equal(hg.size, 1)
  assert.match([...hg][0], /"voice", "image", "link"/)
})

/* ------------------------------------------------------------------ *
 * CANT-177: the Go client side, ruling 1 → B.
 * ------------------------------------------------------------------ */

test('each client-open enum has IsUnknown() after its checkX, no closed one does, and no …Unknown constant exists', () => {
  const go = readFileSync(join(ROOT, GO), 'utf8')
  const c = classify()
  for (const name of c.clientOpen) {
    const check = go.indexOf(`\nfunc check${name}(`)
    const is = go.indexOf(`\nfunc (v ${name}) IsUnknown() bool {`)
    assert.ok(check > 0, `no check${name}`)
    assert.ok(is > check, `${name}.IsUnknown is missing or is emitted before check${name}, inside the pinned enum block`)
    assert.doesNotMatch(go, new RegExp(`\\b${name}Unknown\\b`), `${name}Unknown is exported; ruling 1 → B says no constant`)
  }
  for (const name of c.closedEverywhere) {
    assert.doesNotMatch(go, new RegExp(`func \\(v ${name}\\) IsUnknown\\(`), `${name} is closed everywhere and has IsUnknown`)
  }
  // The entrypoints the client side is reached through, and only those.
  assert.deepEqual([...go.matchAll(/^func (\w+AsClient)\(/gm)].map((m) => m[1]).sort(),
    ['DecodeNamedAsClient', 'DecodeServerFrameAsClient'])
})

test('a client-open enum inside a list fails the build, naming the field', () => {
  const s = loadSchema()
  s.$defs.ServerAck.properties.states = { type: 'array', items: { $ref: '#/$defs/DeliveryState' } }
  const r = runOn(s, '--dry-run')
  assert.notEqual(r.status, 0)
  assert.match(r.out, /ServerAck\.states\[\]: a client-open enum \(DeliveryState\) inside a list/)
})

/* ------------------------------------------------------------------ *
 * Array bounds — CANT-265.
 *
 * `minItems` is exercised by a conformance vector in all three languages;
 * `maxItems` is not, because the vector count is fixed by the plan. So the
 * emitted checks are asserted directly: member_handles is 1..49 and peaks is
 * at most 512, and each language must carry the bound in the right position.
 * ------------------------------------------------------------------ */

test('array bounds are emitted into all three decoders, in the right positions', () => {
  const go = readFileSync(join(ROOT, GO), 'utf8')
  assert.match(go, /if len\(out\.MemberHandles\) < 1 \{\n\t\treturn badf\(p\+"\.member_handles", "must have at least 1 items/)
  assert.match(go, /if len\(out\.MemberHandles\) > 49 \{\n\t\treturn badf\(p\+"\.member_handles", "must have at most 49 items/)
  assert.match(go, /if len\(out\.Peaks\) > 512 \{/)
  assert.doesNotMatch(go, /len\(out\.Peaks\) </, 'peaks has no minItems')

  const ts = readFileSync(join(ROOT, 'web', 'src', 'wire', 'generated.ts'), 'utf8')
  assert.match(ts, /asArray\(o\["member_handles"\], `\$\{p\}\.member_handles`, 1, 49\)/)
  assert.match(ts, /asArray\(o\["peaks"\], `\$\{p\}\.peaks`, undefined, 512\)/)

  const dart = readFileSync(join(ROOT, 'dart', 'lib', 'src', 'generated.dart'), 'utf8')
  assert.match(dart, /_arr\(o\["member_handles"\], '\$\{p\}\.member_handles', 1, 49\)/)
  assert.match(dart, /_arr\(o\["peaks"\], '\$\{p\}\.peaks', null, 512\)/)
})

/* ------------------------------------------------------------------ *
 * The `self` conversation's contract text — CANT-254 / CANT-255.
 *
 * The sentences a client reads to learn what `self` promises are asserted
 * literally against the EMITTED openapi.yaml, so a reworded description is a
 * failing test rather than a drift nobody notices. Descriptions are emitted as
 * double-quoted YAML scalars, so backticks survive as written.
 * ------------------------------------------------------------------ */

test('the self conversation\'s contract text is in the emitted openapi.yaml, word for word', () => {
  const yaml = readFileSync(join(ROOT, 'schema', 'openapi.yaml'), 'utf8')
  const block = (name) => {
    const at = yaml.indexOf(`\n    ${name}:\n`)
    assert.notEqual(at, -1, `${name} is in openapi.yaml`)
    const rest = yaml.slice(at + 1)
    const next = rest.slice(1).search(/\n    [A-Za-z]+:\n/)
    return next === -1 ? rest : rest.slice(0, next + 1)
  }
  const kind = block('ConversationKind')
  assert.match(kind, /- "self"/)
  assert.ok(kind.includes('`self` is exactly one: the person it belongs to'))
  assert.ok(kind.includes('A `self` conversation never gains a member and is never promoted'))
  assert.ok(kind.includes('THIS ENUM STAYS CLIENT-OPEN'))
  assert.ok(kind.includes('x-catenary-client-open: true'))

  const conv = block('Conversation')
  const field = (name) => {
    const at = conv.indexOf(`\n        ${name}:\n`)
    assert.notEqual(at, -1, `Conversation.${name} is in openapi.yaml`)
    const rest = conv.slice(at + 1)
    const next = rest.slice(1).search(/\n        [a-z_]+:\n/)
    return next === -1 ? rest : rest.slice(0, next + 1)
  }
  assert.ok(field('name').trimEnd().replace(/"$/, '').endsWith(
    'For kind: self, the stored name `Notes`, served as stored and the same for every reader because a self conversation has exactly one.'))
  // `other_member_id` is a `$ref` with a sibling description, and the OpenAPI
  // emitter drops siblings of a `$ref`; its sentence is asserted on the source.
  assert.ok(loadSchema().$defs.Conversation.properties.other_member_id.description.includes(
    'absent for kind: group and for kind: self, which has no other member'))
  assert.ok(field('member_count').trimEnd().replace(/"$/, '').endsWith(
    'For kind: self it is 1: the owner, counted by the same active-member predicate as every other room. A client does not render it for a self conversation.'))
})
