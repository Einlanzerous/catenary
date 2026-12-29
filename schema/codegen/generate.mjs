#!/usr/bin/env node
/* Catenary wire codegen — IDEA-27 (R4).
 *
 * Reads catenary.wire.v1.schema.json and emits congruent types plus JSON
 * codecs for TypeScript (Vue client), Dart (Flutter client) and Go (server).
 *
 * WHY THIS EXISTS RATHER THAN AN OFF-THE-SHELF GENERATOR
 *
 * Measured, not assumed — see FINDINGS.md for the runs:
 *
 *   * quicktype (the only tool that targets both Dart and TS from JSON Schema)
 *     unifies `oneOf` branches instead of emitting a tagged union. Our fifteen
 *     frame types came out as ONE class with 30 fields, 28 of them nullable,
 *     in both languages. The envelope union is the entire protocol; a generator
 *     that erases it is worse than useless, because the erasure is silent.
 *   * json-schema-to-typescript is genuinely good — real discriminated unions,
 *     every type name preserved — but it is TypeScript-only and types-only.
 *
 * Pairing a good TS generator with a bad Dart one produces two type systems of
 * different SHAPE from one schema, which is the drift R4 exists to prevent,
 * arrived at more expensively. One generator walking the schema once is the
 * only way the two clients are structurally guaranteed to agree.
 *
 * The tradeoff is honest: this file is ours to maintain. It stays cheap because
 * it supports exactly the JSON Schema subset the protocol uses and rejects
 * anything else loudly, rather than growing toward being a general tool.
 */

import { readFileSync, writeFileSync, mkdirSync } from 'node:fs'
import { execFileSync } from 'node:child_process'
import { dirname, resolve, join } from 'node:path'
import { fileURLToPath } from 'node:url'

const HERE = dirname(fileURLToPath(import.meta.url))
const ROOT = resolve(HERE, '..', '..')
/* `--schema=<path>` points the whole walk at another schema. It exists for the
 * generator's own tests, which mutate the real schema in memory, write it to a
 * temp file and assert that a lint fires — never for producing the tree. */
const argSchema = process.argv.find((a) => a.startsWith('--schema='))
const SCHEMA = argSchema
  ? resolve(argSchema.slice('--schema='.length))
  : resolve(HERE, '..', 'catenary.wire.v1.schema.json')

const schema = JSON.parse(readFileSync(SCHEMA, 'utf8'))
const defs = schema.$defs
const WIRE_VERSION = schema['x-wire-version']

/* ------------------------------------------------------------------ *
 * IR
 * ------------------------------------------------------------------ */

const fail = (msg) => {
  console.error(`codegen: ${msg}`)
  process.exit(1)
}

const refName = (r) => {
  const m = /^#\/\$defs\/(.+)$/.exec(r)
  if (!m) fail(`unsupported $ref ${r} — only #/$defs/Name is understood`)
  return m[1]
}

/** Classify one $defs entry. The four shapes are all the protocol uses. */
function classify(name, node) {
  if (node.oneOf) return { kind: 'union', name, node }
  if (node.enum) return { kind: 'enum', name, node }
  if (node.type === 'object') return { kind: 'object', name, node }
  if (node.type === 'string' || node.type === 'integer' || node.type === 'number' || node.type === 'boolean') {
    return { kind: 'alias', name, node }
  }
  fail(`$defs.${name}: unsupported shape (no oneOf, enum, object or scalar type)`)
}

const model = Object.entries(defs).map(([name, node]) => classify(name, node))
const byName = new Map(model.map((d) => [d.name, d]))

/* ------------------------------------------------------------------ *
 * Direction — CANT-74.
 *
 * Every enum is either CLIENT-OPEN or CLOSED EVERYWHERE, and which is decided
 * by where it can be reached from, not by a hand-kept list. An enum reachable
 * from a server root is something a client can RECEIVE, so a value this schema
 * version does not know must not cost the client the frame: TypeScript and
 * Dart decode it to the sentinel `unknown`. An enum reachable only from client
 * roots is something a client AUTHORS and never has to decode ahead of itself,
 * so it stays closed on every side — which is also what stops a client from
 * typing `unknown` into an outbound frame and having it typecheck. Go is
 * closed on everything the server decodes: the server is the trust boundary.
 * Its client side (CANT-177) is open exactly as TypeScript and Dart are.
 *
 * Two rules keep the root lists honest. A `$defs` entry referenced by nothing
 * must be in exactly one of them, so a new REST body is classified by the
 * person adding it. An enum reachable from BOTH sides fails the build, so the
 * first one is split by a person rather than decided by whichever walk ran
 * last. Non-enum types shared by both sides — Uuid, Timestamp, the ordinals,
 * Token, Ping, Pong — are normal and neither rule touches them.
 * ------------------------------------------------------------------ */
const SERVER_ROOTS = ['ServerFrame', 'SyncResponse', 'EnrollResponse', 'RefreshResponse', 'DeviceListResponse', 'DeviceRevokeOthersResponse', 'RosterResponse', 'LinkPreviewResponse', 'DeviceEnrollmentResponse']
const CLIENT_ROOTS = ['ClientFrame', 'EnrollRequest', 'RefreshRequest', 'MessageSendRequest', 'DirectConversationRequest', 'CreateGroupRequest', 'LinkPreviewRequest', 'DevicePatchRequest', 'PushTokenRequest', 'ConversationMuteRequest']

/** Every $defs name a node references, at any depth. */
function refsIn(node, out = new Set()) {
  if (Array.isArray(node)) { for (const x of node) refsIn(x, out); return out }
  if (node && typeof node === 'object') {
    for (const [k, v] of Object.entries(node)) {
      if (k === '$ref' && typeof v === 'string') out.add(refName(v))
      else refsIn(v, out)
    }
  }
  return out
}

/** Reachability from a root list: name -> the path that reached it, root first. */
function reach(roots) {
  const paths = new Map()
  const queue = []
  for (const r of roots) {
    if (!defs[r]) fail(`root ${r} is not a $defs entry`)
    paths.set(r, [r])
    queue.push(r)
  }
  while (queue.length) {
    const n = queue.shift()
    for (const m of refsIn(defs[n])) {
      if (paths.has(m)) continue
      paths.set(m, [...paths.get(n), m])
      queue.push(m)
    }
  }
  return paths
}

const referenced = new Set()
for (const node of Object.values(defs)) for (const r of refsIn(node)) referenced.add(r)
for (const name of Object.keys(defs)) {
  const s = SERVER_ROOTS.includes(name)
  const c = CLIENT_ROOTS.includes(name)
  if (s && c) fail(`$defs.${name} is listed as both a server root and a client root`)
  if (!referenced.has(name) && !s && !c) {
    fail(`$defs.${name} is referenced by nothing and is in neither root list — say which side it is on: ` +
      'SERVER_ROOTS if the server emits it, CLIENT_ROOTS if a client authors it (CANT-74)')
  }
}
const serverReach = reach(SERVER_ROOTS)
const clientReach = reach(CLIENT_ROOTS)

/** Names of the enums a client can receive. Everything else is closed everywhere. */
const clientOpen = new Set()
for (const d of model) {
  if (d.kind !== 'enum') continue
  if (d.node.enum.includes('unknown')) {
    fail(`$defs.${d.name}: "unknown" is a reserved spelling — it is the sentinel a client decodes an ` +
      'unrecognised value to, so no enum may define it as a real value (CANT-74)')
  }
  const s = serverReach.get(d.name)
  const c = clientReach.get(d.name)
  if (s && c) {
    fail(`$defs.${d.name}: an enum reachable from both sides — from server root ${s[0]} via ` +
      `${s.join(' > ')}, and from client root ${c[0]} via ${c.join(' > ')}. One enum cannot be open on ` +
      'decode and closed on encode; split it into a receive-side type and an author-side type (CANT-74)')
  }
  if (s) clientOpen.add(d.name)
}
/* An inline enum has no name to hang a sentinel on: it would be a literal
 * union in TypeScript and a bare String in Dart, and the two clients would
 * give different answers on the same vector. So on anything a client can
 * receive, an enum is a named $defs entry or it is a build failure. */
for (const [name, node] of Object.entries(defs)) {
  if (!serverReach.has(name)) continue
  for (const [wire, prop] of Object.entries(node.properties || {})) {
    const inline = (prop.enum && prop.const === undefined) || (prop.items && prop.items.enum)
    if (inline) {
      fail(`${name}.${wire}: an inline enum on a server-emitted type (reachable via ` +
        `${serverReach.get(name).join(' > ')}). Name it in $defs so all three languages carry the same ` +
        'open type (CANT-74)')
    }
  }
}

/** The classification, as a comment for the generated file that carries it. */
function openness(name) {
  if (clientOpen.has(name)) {
    const s = serverReach.get(name)
    return `CLIENT-OPEN (CANT-74): reachable from server root ${s[0]} via ${s.join(' > ')}. A value this ` +
      'schema version does not know decodes to the sentinel `unknown` and is reported once; the server ' +
      'refuses it. Every switch over this type needs an arm for `unknown`.'
  }
  const c = clientReach.get(name)
  return `CLOSED EVERYWHERE (CANT-74): reachable only from client root ${c ? c[0] : '(none)'}` +
    `${c ? ' via ' + c.join(' > ') : ''}. A client authors it and never decodes a value newer than ` +
    'itself, so an unrecognised value is refused on every side.'
}

if (process.argv.includes('--classify')) {
  const enums = model.filter((d) => d.kind === 'enum').map((d) => d.name)
  const both = Object.keys(defs).filter((n) => serverReach.has(n) && clientReach.has(n))
  console.log(JSON.stringify({
    serverRoots: SERVER_ROOTS,
    clientRoots: CLIENT_ROOTS,
    unreferenced: Object.keys(defs).filter((n) => !referenced.has(n)),
    clientOpen: enums.filter((n) => clientOpen.has(n)),
    closedEverywhere: enums.filter((n) => !clientOpen.has(n)),
    bothSides: both,
  }, null, 2))
  process.exit(0)
}

/** Resolve a property schema to a type reference.
 *
 * CANT-106. A bound written directly on a property — `minimum`, `maximum`,
 * `minLength`, `maxLength`, `pattern` — used to be dropped right here: the
 * `prim` case returned only the JSON type, so `heartbeat_interval_sec:
 * minimum 5, maximum 90` reached the schema, `openapi.yaml` and the doc
 * comment and then was checked by nobody in any of the three languages. The
 * scalar $defs aliases (`Seq`, `Token`, …) carried their own constraints
 * because they read `n.minimum` etc. straight off `d.node`; a property had no
 * equivalent node to read from once `typeRef` collapsed it to `{ kind:
 * 'prim' }`. Carrying the constraint fields through here is what lets
 * `tsDecode`/`dartDecode`/`goCheck` enforce a property exactly as the alias
 * branches already enforce a named alias — same `hasScalarConstraints` test,
 * same `scalarChecks` line-builder, reused rather than duplicated. */
function typeRef(prop, ctx) {
  if (prop.$ref) return { kind: 'named', name: refName(prop.$ref) }
  if (prop.const !== undefined) return { kind: 'const', value: prop.const }
  if (prop.type === 'array') {
    /* CANT-265. `minItems`/`maxItems` on an array property used to reach the
     * schema and openapi.yaml and be checked by nobody (`peaks` has carried a
     * `maxItems` since CANT-13). They are carried through here so all three
     * decoders enforce them, which `reject_create_group_request_no_members`
     * needs: an empty member list must fail to decode, not reach a handler. */
    const ref = { kind: 'list', item: typeRef(prop.items, ctx) }
    if (prop.minItems !== undefined) ref.minItems = prop.minItems
    if (prop.maxItems !== undefined) ref.maxItems = prop.maxItems
    return ref
  }
  if (prop.enum) return { kind: 'inlineEnum', values: prop.enum }
  if (prop.type) {
    const ref = { kind: 'prim', prim: prop.type }
    if (prop.pattern !== undefined) ref.pattern = prop.pattern
    if (prop.minimum !== undefined) ref.minimum = prop.minimum
    if (prop.maximum !== undefined) ref.maximum = prop.maximum
    if (prop.minLength !== undefined) ref.minLength = prop.minLength
    if (prop.maxLength !== undefined) ref.maxLength = prop.maxLength
    return ref
  }
  fail(`${ctx}: cannot resolve type`)
}

/* Shared between the alias branches (which read constraints off a $defs node)
 * and a constrained object property (which reads them off a `prim` type
 * reference built by `typeRef` above) — both shapes carry the same five
 * possible keys, so one test and one line-builder serve both. */
function hasScalarConstraints(n) {
  return n.pattern !== undefined || n.minimum !== undefined || n.maximum !== undefined ||
    n.minLength !== undefined || n.maxLength !== undefined
}

/* The wire property name a generated check message should name, recovered
 * from the JSON path already being built for the field: `${p}.peaks[${i0}]`
 * or `ServerReady.heartbeat_interval_sec[]` both reduce to the identifier
 * right before any trailing `[...]` — which is the array-item case, an alias
 * name (`Message.log_seq`), or a plain field (`heartbeat_interval_sec`). A
 * label is cosmetic — the JSON path carried alongside it in every `bad`/`badf`
 * call is what a caller actually keys off — but naming the field in the
 * message is what the alias branches already do, and this keeps property
 * checks reading the same way. */
function labelFromPath(path) {
  const stripped = path.replace(/(?:\[[^\]]*\])+$/, '')
  const m = /([A-Za-z0-9_]+)$/.exec(stripped)
  return m ? m[1] : stripped
}

/** Fields of an object def, in schema declaration order. */
function fieldsOf(def) {
  const req = new Set(def.node.required || [])
  return Object.entries(def.node.properties || {}).map(([wire, prop]) => ({
    wire,
    ref: typeRef(prop, `${def.name}.${wire}`),
    required: req.has(wire),
    doc: prop.description || '',
  }))
}

/** The const-valued property that tags a union member, if any. */
function discriminantOf(def) {
  for (const [wire, prop] of Object.entries(def.node.properties || {})) {
    if (prop.const !== undefined) return { wire, value: prop.const }
  }
  return null
}

/** True when a type reference points at a discriminated union. */
const isUnionRef = (ref) => ref.kind === 'named' && byName.get(ref.name)?.kind === 'union'

/** True when any field anywhere is a floating-point number. */
const usesFloat = () => JSON.stringify(defs).includes('"type": "number"') ||
  JSON.stringify(defs).includes('"type":"number"')

/* True when any alias or property anywhere carries minLength/maxLength — Go's
 * check needs `unicode/utf8` only then, and an unconditional import would be
 * unused (a Go compile error, not a lint) the day this schema has neither. */
const usesStringLength = () => JSON.stringify(defs).includes('"minLength"') ||
  JSON.stringify(defs).includes('"maxLength"')

const camel = (s) => s.replace(/_([a-z0-9])/g, (_, c) => c.toUpperCase())
const pascal = (s) => {
  const c = camel(s)
  return c.charAt(0).toUpperCase() + c.slice(1)
}
/* Go initialisms, so the output passes a linter rather than fighting one. */
const GO_INIT = { Id: 'ID', Url: 'URL', Uuid: 'UUID', Eta: 'ETA' }
const goName = (s) =>
  pascal(s).replace(/(Id|Url|Uuid|Eta)(?=[A-Z]|$)/g, (m) => GO_INIT[m] || m)

const enumConst = (v) => pascal(v.replace(/[^a-zA-Z0-9]+/g, '_'))

/* All three targets happen to use // for line comments, so the banner needs no
 * per-language handling. The first line is the form `gofmt`, most linters and
 * most code-review tools recognise as "generated". */
const BANNER = [
  '// Code generated from schema/catenary.wire.v1.schema.json. DO NOT EDIT.',
  '//',
  `// Regenerate with \`npm run gen\` from web/. Wire version ${WIRE_VERSION}.`,
  '// Editing this file by hand makes it a hand-written file with extra steps,',
  '// and `npm run gen:check` will fail in CI the moment you do.',
  '// See IDEA-27 (R4).',
].join('\n')

/** Wrap a doc comment to a width, with a per-language prefix. */
function doc(text, prefix, indent = '') {
  if (!text) return []
  const out = []
  for (const para of String(text).split('\n')) {
    if (!para.trim()) {
      out.push(`${indent}${prefix}`)
      continue
    }
    let line = ''
    for (const w of para.split(/\s+/)) {
      if (line && (line + ' ' + w).length > 84) {
        out.push(`${indent}${prefix} ${line}`)
        line = w
      } else line = line ? line + ' ' + w : w
    }
    if (line) out.push(`${indent}${prefix} ${line}`)
  }
  return out
}

/* ================================================================== *
 * TypeScript
 * ================================================================== */

function tsType(ref) {
  switch (ref.kind) {
    case 'named': return ref.name
    case 'list': return `${tsType(ref.item)}[]`
    case 'const': return JSON.stringify(ref.value)
    case 'inlineEnum': return ref.values.map((v) => JSON.stringify(v)).join(' | ')
    case 'prim':
      return ref.prim === 'integer' || ref.prim === 'number' ? 'number'
        : ref.prim === 'boolean' ? 'boolean' : 'string'
  }
}

/* Error paths are emitted as INTERPOLATING string literals in both languages —
 * a backtick template in TS, a single-quoted string in Dart, both carrying the
 * runtime `p` prefix and the live array index. A static path would name the
 * type but not the frame, which is the half you need to find the bad producer. */
const tsPath = (p) => '`' + p + '`'
const dartPath = (p) => "'" + p + "'"

/* CANT-106. The `if (x < n) bad(...)` lines a constrained scalar needs, shared
 * between a named alias's `as${Name}` function (label = the alias name, e.g.
 * `DurationMs`) and a constrained object property (label = the field's own
 * wire name, recovered by `labelFromPath`) so the two enforce identically
 * rather than by two separately maintained copies of the same five `if`s.
 * `patternExpr` is whatever the caller already has in scope to test against —
 * a precompiled top-level const for an alias, an inline literal for a
 * property, since no property in the schema carries a `pattern` today and a
 * one-off inline regex costs nothing next to a compiled one used exactly once
 * per call site. */
function tsScalarChecks(n, label, xVar, patternExpr) {
  const body = []
  if (n.pattern) body.push(`if (!${patternExpr}.test(${xVar})) bad(p, \`${label} must match ${n.pattern.replace(/`/g, '\\`')}, got \${JSON.stringify(${xVar})}\`)`)
  if (n.minimum !== undefined) body.push(`if (${xVar} < ${n.minimum}) bad(p, \`${label} must be >= ${n.minimum}, got \${${xVar}}\`)`)
  if (n.maximum !== undefined) body.push(`if (${xVar} > ${n.maximum}) bad(p, \`${label} must be <= ${n.maximum}, got \${${xVar}}\`)`)
  /* JSON Schema counts minLength/maxLength in UNICODE CODE POINTS, not UTF-16
   * code units — `.length` on a JS string is the latter, and the two agree
   * only inside the Basic Multilingual Plane. `[...s]` iterates a string by
   * code point (a surrogate pair included), so `[...s].length` is the count
   * the schema means; `initials()` in internal/wireview/sync.go derives a
   * two-CODE-POINT `User.initials` from a display name, and "陳大".length is
   * 2 same as its code-point count, but a name that derives astral characters
   * would not be — a mismatch that ASCII-only vectors cannot see. */
  if (n.minLength !== undefined) body.push(`if ([...${xVar}].length < ${n.minLength}) bad(p, \`${label} must be at least ${n.minLength} characters, got \${[...${xVar}].length}\`)`)
  if (n.maxLength !== undefined) body.push(`if ([...${xVar}].length > ${n.maxLength}) bad(p, \`${label} must be at most ${n.maxLength} characters, got \${[...${xVar}].length}\`)`)
  return body
}

/** Expression decoding wire value `src` into the TS shape for `ref`. */
function tsDecode(ref, src, path, depth = 0) {
  switch (ref.kind) {
    case 'named': {
      const d = byName.get(ref.name)
      if (d.kind === 'alias') return `as${d.name}(${src}, ${tsPath(path)})`
      if (d.kind === 'enum') return `as${d.name}(${src}, ${tsPath(path)})`
      return `decode${d.name}(${src}, ${tsPath(path)})`
    }
    case 'list': {
      const iv = `i${depth || ''}`
      const itemPath = path + '[${' + iv + '}]'
      const bounds = [ref.minItems, ref.maxItems].map((b) => (b === undefined ? 'undefined' : b))
      const boundArgs = ref.minItems === undefined && ref.maxItems === undefined ? '' : `, ${bounds.join(', ')}`
      const mapped = `asArray(${src}, ${tsPath(path)}${boundArgs}).map((x, ${iv}) => ${tsDecode(ref.item, 'x', itemPath, depth + 1)})`
      /* A union decodes to null on an unrecognised tag — "ignore this element",
       * not "fail the message". Dropping the nulls here is what makes that
       * promise true for a list, and it is the reason the item type stays
       * non-nullable for every consumer downstream. */
      if (isUnionRef(ref.item)) {
        const t = tsType(ref.item)
        return `${mapped}.filter((x): x is ${t} => x !== null)`
      }
      return mapped
    }
    case 'const': return JSON.stringify(ref.value)
    case 'inlineEnum': return `asOneOf(${src}, ${JSON.stringify(ref.values)}, ${tsPath(path)})`
    case 'prim': {
      const decodeFn = ref.prim === 'integer' ? 'asInt' : ref.prim === 'number' ? 'asNum'
        : ref.prim === 'boolean' ? 'asBool' : 'asStr'
      if (!hasScalarConstraints(ref)) return `${decodeFn}(${src}, ${tsPath(path)})`
      /* CANT-106. A property-level bound reaches here — the alias branches
       * never do, since a `named` alias reference is handled above and never
       * falls into `prim` — so this is the ONLY place a property's own
       * `minimum`/`maximum`/`minLength`/`maxLength`/`pattern` gets enforced.
       * An IIFE with the exact `(v, p)` signature `as${Name}` uses is what
       * lets `tsScalarChecks` stay one function for both: this is an
       * anonymous, inline `as${Name}`, checking a value that has no named
       * type to hang a top-level function off. */
      const label = labelFromPath(path)
      const patternExpr = ref.pattern ? `/${ref.pattern}/` : undefined
      const t = tsType(ref)
      const body = [`const x = ${decodeFn}(v, p)`, ...tsScalarChecks(ref, label, 'x', patternExpr), 'return x']
      return `((v: unknown, p: string): ${t} => { ${body.join('; ')} })(${src}, ${tsPath(path)})`
    }
  }
}

function tsEncode(ref, src) {
  switch (ref.kind) {
    case 'named': {
      const d = byName.get(ref.name)
      if (d.kind === 'alias' || d.kind === 'enum') return src
      return `encode${d.name}(${src})`
    }
    case 'list': return `${src}.map((x) => ${tsEncode(ref.item, 'x')})`
    default: return src
  }
}

function emitTS() {
  const L = []
  L.push(BANNER, '')
  L.push('/* eslint-disable */', '')
  L.push(`export const WIRE_VERSION = ${WIRE_VERSION}`, '')
  L.push(...doc(
    'Thrown when a frame does not match the schema. Carries the JSON path so a ' +
    'malformed field is identifiable from a log line rather than requiring a repro.',
    '//'
  ))
  L.push(
    'export class WireFormatError extends Error {',
    '  constructor(public readonly path: string, message: string) {',
    '    super(`${path}: ${message}`)',
    "    this.name = 'WireFormatError'",
    '  }',
    '}',
    ''
  )
  L.push(
    'const bad = (p: string, m: string): never => { throw new WireFormatError(p, m) }',
    "const asStr = (v: unknown, p: string): string => typeof v === 'string' ? v : bad(p, `expected string, got ${typeof v}`)",
    "const asBool = (v: unknown, p: string): boolean => typeof v === 'boolean' ? v : bad(p, `expected boolean, got ${typeof v}`)",
    "const asNum = (v: unknown, p: string): number => typeof v === 'number' && Number.isFinite(v) ? v : bad(p, `expected number, got ${typeof v}`)",
    'const asInt = (v: unknown, p: string): number => {',
    '  const n = asNum(v, p)',
    '  if (!Number.isInteger(n)) bad(p, `expected integer, got ${n}`)',
    '  // The schema caps every ordinal at 2^53-1 precisely so this cannot bite.',
    '  if (!Number.isSafeInteger(n)) bad(p, `integer ${n} exceeds the safe range and has already lost precision`)',
    '  return n',
    '}',
    "const asArray = (v: unknown, p: string, min?: number, max?: number): unknown[] => {",
    "  if (!Array.isArray(v)) return bad(p, `expected array, got ${typeof v}`)",
    "  if (min !== undefined && v.length < min) bad(p, `must have at least ${min} items, got ${v.length}`)",
    "  if (max !== undefined && v.length > max) bad(p, `must have at most ${max} items, got ${v.length}`)",
    "  return v",
    "}",
    "const asObj = (v: unknown, p: string): Record<string, unknown> => (typeof v === 'object' && v !== null && !Array.isArray(v)) ? v as Record<string, unknown> : bad(p, `expected object, got ${v === null ? 'null' : typeof v}`)",
    'const asOneOf = <T extends string>(v: unknown, allowed: readonly T[], p: string): T => {',
    '  const s = asStr(v, p)',
    '  return (allowed as readonly string[]).includes(s) ? s as T : bad(p, `expected one of ${allowed.join(\'|\')}, got ${JSON.stringify(s)}`)',
    '}',
    '',
    '/* CANT-74: an enum a client can RECEIVE is open on the clients. A value this schema',
    ' * version does not know decodes to the sentinel "unknown" and is reported ONCE per',
    ' * (enum, raw) per process — a busy thread would otherwise print it hundreds of times. */',
    'let serverWireVersion: number | undefined',
    '/** Call on `ready` so the report can say how far apart the two ends are. */',
    'export function setServerWireVersion(v: number | undefined): void { serverWireVersion = v }',
    'let onUnknownWireValue: (message: string) => void = (m) => console.warn(m)',
    '/** Where the report goes. Defaults to console.warn; an app or a test may replace it. */',
    'export function setOnUnknownWireValue(fn: (message: string) => void): void { onUnknownWireValue = fn }',
    'const warned = new Set<string>()',
    'function warnUnknown(enumName: string, raw: string): void {',
    '  const key = `${enumName}\\u0000${raw}`',
    '  if (warned.has(key)) return',
    '  warned.add(key)',
    "  const server = serverWireVersion === undefined ? '' : `, server wire_version ${serverWireVersion}`",
    '  onUnknownWireValue(`wire: ${enumName}: unknown value ${JSON.stringify(raw)} decoded as unknown (client wire_version ${WIRE_VERSION}${server})`)',
    '}',
    '/** Exhaustiveness. `default: assertNever(v)` makes the compiler demand an arm for every',
    ' *  member of a client-open enum, the sentinel included. */',
    'export function assertNever(v: never): never { throw new Error(`unreachable: ${JSON.stringify(v)}`) }',
    '',
    '/** Drops undefined so an absent optional is omitted rather than emitted as null. */',
    'const compact = <T extends Record<string, unknown>>(o: T): T => {',
    '  for (const k of Object.keys(o)) if (o[k] === undefined) delete o[k]',
    '  return o',
    '}',
    ''
  )

  for (const d of model) {
    if (d.kind === 'alias') {
      L.push(...doc(d.node.description, '//'))
      const t = d.node.type === 'integer' || d.node.type === 'number' ? 'number'
        : d.node.type === 'boolean' ? 'boolean' : 'string'
      L.push(`export type ${d.name} = ${t}`)
      /* The constraints are the point. A schema that documents `Timestamp` as
       * millisecond-precision UTC and then accepts anything string-shaped has
       * not pinned the format, it has described it — and the two clients will
       * discover the difference by sorting a conversation differently. */
      const n = d.node
      const body = [`  const x = ${d.node.type === 'integer' ? 'asInt' : d.node.type === 'number' ? 'asNum' : 'asStr'}(v, p)`,
        ...tsScalarChecks(n, d.name, 'x', `${d.name}Pattern`).map((l) => '  ' + l),
        '  return x']
      if (n.pattern) L.push(`const ${d.name}Pattern = /${n.pattern}/`)
      L.push(`const as${d.name} = (v: unknown, p: string): ${d.name} => {`, ...body, '}', '')
    } else if (d.kind === 'enum') {
      L.push(...doc(d.node.description, '//'))
      L.push(...doc(openness(d.name), '//'))
      const vals = d.node.enum.map((v) => JSON.stringify(v))
      if (clientOpen.has(d.name)) {
        L.push(`export type ${d.name} = ${[...vals, '"unknown"'].join(' | ')}`)
        L.push('/** The wire set — the values this schema version defines. Never the sentinel. */')
        L.push(`export const ${d.name}Values = [${vals.join(', ')}] as const`)
        L.push(`const as${d.name} = (v: unknown, p: string): ${d.name} => {`)
        L.push('  const s = asStr(v, p)')
        L.push(`  if ((${d.name}Values as readonly string[]).includes(s)) return s as ${d.name}`)
        L.push(`  warnUnknown(${JSON.stringify(d.name)}, s)`)
        L.push('  return "unknown"')
        L.push('}', '')
      } else {
        L.push(`export type ${d.name} = ${vals.join(' | ')}`)
        L.push(`export const ${d.name}Values = [${vals.join(', ')}] as const`)
        L.push(`const as${d.name} = (v: unknown, p: string): ${d.name} => asOneOf(v, ${d.name}Values, p)`, '')
      }
    }
  }

  for (const d of model) {
    if (d.kind !== 'object') continue
    const fs = fieldsOf(d)
    L.push(...doc(d.node.description, '//'))
    L.push(`export interface ${d.name} {`)
    for (const f of fs) {
      if (f.ref.kind === 'const') {
        L.push(...doc(f.doc, '  //'))
        L.push(`  readonly ${camel(f.wire)}: ${tsType(f.ref)}`)
        continue
      }
      L.push(...doc(f.doc, '  //'))
      L.push(`  ${camel(f.wire)}${f.required ? '' : '?'}: ${tsType(f.ref)}`)
    }
    L.push('}', '')

    L.push(`export function decode${d.name}(v: unknown, p = ${JSON.stringify(d.name)}): ${d.name} {`)
    L.push('  const o = asObj(v, p)')
    L.push(`  return {`)
    for (const f of fs) {
      const key = JSON.stringify(f.wire)
      const acc = `o[${key}]`
      const sub = `\${p}.${f.wire}`
      if (f.ref.kind === 'const') {
        L.push(`    ${camel(f.wire)}: ${JSON.stringify(f.ref.value)},`)
      } else if (f.required) {
        L.push(`    ${camel(f.wire)}: ${acc} === undefined || ${acc} === null ? bad(\`${sub}\`, 'required field is missing') : ${tsDecode(f.ref, acc, '${p}.' + f.wire)},`)
      } else {
        L.push(`    ${camel(f.wire)}: ${acc} === undefined || ${acc} === null ? undefined : ${tsDecode(f.ref, acc, '${p}.' + f.wire)},`)
      }
    }
    L.push('  }')
    L.push('}', '')

    L.push(`export function encode${d.name}(v: ${d.name}): Record<string, unknown> {`)
    L.push('  return compact({')
    for (const f of fs) {
      const key = JSON.stringify(f.wire)
      if (f.ref.kind === 'const') {
        L.push(`    ${key}: ${JSON.stringify(f.ref.value)},`)
      } else if (f.required) {
        L.push(`    ${key}: ${tsEncode(f.ref, `v.${camel(f.wire)}`)},`)
      } else {
        L.push(`    ${key}: v.${camel(f.wire)} === undefined ? undefined : ${tsEncode(f.ref, `v.${camel(f.wire)}`)},`)
      }
    }
    L.push('  })')
    L.push('}', '')
  }

  for (const d of model) {
    if (d.kind !== 'union') continue
    const members = d.node.oneOf.map((m) => byName.get(refName(m.$ref)))
    const disc = d.node.discriminator.propertyName
    L.push(...doc(d.node.description, '//'))
    L.push(`export type ${d.name} = ${members.map((m) => m.name).join(' | ')}`, '')
    L.push(...doc(
      `Decode a ${d.name}. Returns null for an unrecognised ${JSON.stringify(disc)}, which callers ` +
      'MUST treat as "ignore this frame and carry on" rather than as an error — that is what lets ' +
      'the server ship a new frame type before every client understands it.',
      '//'
    ))
    L.push(`export function decode${d.name}(v: unknown, p = ${JSON.stringify(d.name)}): ${d.name} | null {`)
    L.push(`  const o = asObj(v, p)`)
    L.push(`  switch (o[${JSON.stringify(disc)}]) {`)
    for (const m of members) {
      const md = discriminantOf(m)
      if (!md) fail(`${d.name}: member ${m.name} has no const ${disc}`)
      L.push(`    case ${JSON.stringify(md.value)}: return decode${m.name}(o, p)`)
    }
    L.push('    default: return null')
    L.push('  }')
    L.push('}', '')
    L.push(`export function encode${d.name}(v: ${d.name}): Record<string, unknown> {`)
    L.push(`  switch (v.${camel(disc)}) {`)
    for (const m of members) {
      const md = discriminantOf(m)
      L.push(`    case ${JSON.stringify(md.value)}: return encode${m.name}(v as ${m.name})`)
    }
    L.push('  }')
    L.push('}', '')
  }

  /* Registry, so the conformance runner is generic: it names a type in the
   * vector file and does not need updating when the schema grows a type. A
   * runner that had to be edited alongside the schema would be one more place
   * for the two clients to test different things. */
  L.push('export interface WireCodec {')
  L.push('  decode(v: unknown): unknown')
  L.push('  encode(v: unknown): unknown')
  L.push('}', '')
  L.push('export const codecs: Record<string, WireCodec> = {')
  for (const d of model) {
    if (d.kind === 'object') {
      L.push(`  ${d.name}: { decode: (v) => decode${d.name}(v), encode: (v) => encode${d.name}(v as ${d.name}) },`)
    } else if (d.kind === 'union') {
      L.push(`  ${d.name}: { decode: (v) => decode${d.name}(v), encode: (v) => encode${d.name}(v as ${d.name}) },`)
    }
  }
  L.push('}', '')

  return L.join('\n') + '\n'
}

/* ================================================================== *
 * Dart
 * ================================================================== */

function dartType(ref, nullable) {
  const q = nullable ? '?' : ''
  switch (ref.kind) {
    case 'named': return ref.name + q
    case 'list': return `List<${dartType(ref.item, false)}>${q}`
    case 'const': return `String${q}`
    case 'inlineEnum': return `String${q}`
    case 'prim':
      return (ref.prim === 'integer' ? 'int' : ref.prim === 'number' ? 'double'
        : ref.prim === 'boolean' ? 'bool' : 'String') + q
  }
}

/* Dart mirror of tsScalarChecks — CANT-106. Escaping matches the alias
 * branch's pattern handling: backslashes first, then the interpolation
 * sigil, then the quote, because an anchored pattern ends in `$` and Dart
 * would otherwise read that as the start of an interpolation. */
function dartScalarChecks(n, label, xVar, patternExpr) {
  const body = []
  if (n.pattern) {
    const lit = n.pattern.replace(/\\/g, '\\\\').replace(/\$/g, '\\$').replace(/'/g, "\\'")
    body.push(`if (!${patternExpr}.hasMatch(${xVar})) _bad(p, '${label} must match ${lit}, got "\$${xVar}"');`)
  }
  if (n.minimum !== undefined) body.push(`if (${xVar} < ${n.minimum}) _bad(p, '${label} must be >= ${n.minimum}, got \$${xVar}');`)
  if (n.maximum !== undefined) body.push(`if (${xVar} > ${n.maximum}) _bad(p, '${label} must be <= ${n.maximum}, got \$${xVar}');`)
  /* See tsScalarChecks: JSON Schema's minLength/maxLength count UNICODE CODE
   * POINTS. A Dart String is UTF-16 internally and `.length` counts CODE
   * UNITS, so the two disagree the moment a code point needs a surrogate
   * pair — `.runes` iterates by code point and is what the schema means. */
  if (n.minLength !== undefined) body.push(`if (${xVar}.runes.length < ${n.minLength}) _bad(p, '${label} must be at least ${n.minLength} characters, got \${${xVar}.runes.length}');`)
  if (n.maxLength !== undefined) body.push(`if (${xVar}.runes.length > ${n.maxLength}) _bad(p, '${label} must be at most ${n.maxLength} characters, got \${${xVar}.runes.length}');`)
  return body
}

function dartDecode(ref, src, path, depth = 0) {
  switch (ref.kind) {
    case 'named': {
      const d = byName.get(ref.name)
      if (d.kind === 'alias') return `_as${d.name}(${src}, ${dartPath(path)})`
      if (d.kind === 'enum') return `${d.name}.fromWire(${src}, ${dartPath(path)})`
      return `${d.name}.fromJson(${src}, ${dartPath(path)})`
    }
    case 'list': {
      const iv = `i${depth || ''}`
      const xv = `x${depth || ''}`
      const itemPath = path + '[${' + iv + '}]'
      const dartBounds = ref.minItems === undefined && ref.maxItems === undefined ? ''
        : `, ${ref.minItems ?? 'null'}, ${ref.maxItems ?? 'null'}`
      const mapped = `[for (final (${iv}, ${xv}) in _arr(${src}, ${dartPath(path)}${dartBounds}).indexed) ${dartDecode(ref.item, xv, itemPath, depth + 1)}]`
      /* See the TypeScript half: an unrecognised union tag is an element to
       * skip, so the list type stays non-nullable for every consumer. */
      if (isUnionRef(ref.item)) return `${mapped}.whereType<${dartType(ref.item, false)}>().toList()`
      return mapped
    }
    case 'const': return `_str(${src}, ${dartPath(path)})`
    case 'inlineEnum':
      return `_oneOf(${src}, const [${ref.values.map((v) => JSON.stringify(v)).join(', ')}], ${dartPath(path)})`
    case 'prim': {
      const decodeFn = ref.prim === 'integer' ? '_int' : ref.prim === 'number' ? '_num'
        : ref.prim === 'boolean' ? '_bool' : '_str'
      if (!hasScalarConstraints(ref)) return `${decodeFn}(${src}, ${dartPath(path)})`
      /* CANT-106, mirroring the TS half exactly: an inline, anonymous
       * `_as${Name}` for a value with no named type to hang one on. The
       * pattern source goes into a Dart RAW string unescaped, matching the
       * alias branch's own `RegExp(r'${n.pattern}')` above — a raw string has
       * no escape mechanism at all, so a `\'`-style attempt at handling a
       * literal quote does not survive one, it just moves where parsing
       * breaks. No pattern in this schema contains a quote; a future one that
       * did would need a non-raw string here, same as the alias branch would. */
      const label = labelFromPath(path)
      const patternExpr = ref.pattern ? `RegExp(r'${ref.pattern}')` : undefined
      const body = [`final x = ${decodeFn}(v, p);`, ...dartScalarChecks(ref, label, 'x', patternExpr), 'return x;']
      return `((Object? v, String p) { ${body.join(' ')} })(${src}, ${dartPath(path)})`
    }
  }
}

function dartEncode(ref, src) {
  switch (ref.kind) {
    case 'named': {
      const d = byName.get(ref.name)
      if (d.kind === 'alias') return src
      if (d.kind === 'enum') return `${src}.wire`
      return `${src}.toJson()`
    }
    case 'list': {
      const inner = dartEncode(ref.item, 'x')
      return inner === 'x' ? src : `[for (final x in ${src}) ${inner}]`
    }
    default: return src
  }
}

function emitDart() {
  const L = []
  L.push(BANNER, '')
  L.push('// ignore_for_file: unnecessary_this, prefer_const_constructors, lines_longer_than_80_chars', '')
  L.push("import 'dart:developer' as developer;", '')
  L.push(`const int wireVersion = ${WIRE_VERSION};`, '')
  L.push(
    '/// Thrown when a frame does not match the schema. Carries the JSON path so a',
    '/// malformed field is identifiable from a log line rather than needing a repro.',
    'class WireFormatException implements Exception {',
    '  const WireFormatException(this.path, this.message);',
    '  final String path;',
    '  final String message;',
    '  @override',
    "  String toString() => 'WireFormatException: \$path: \$message';",
    '}',
    '',
    'Never _bad(String p, String m) => throw WireFormatException(p, m);',
    '',
    'Map<String, dynamic> _obj(Object? v, String p) => v is Map<String, dynamic>',
    '    ? v',
    "    : _bad(p, 'expected object, got \${v.runtimeType}');",
    "String _str(Object? v, String p) => v is String ? v : _bad(p, 'expected String, got \${v.runtimeType}');",
    "bool _bool(Object? v, String p) => v is bool ? v : _bad(p, 'expected bool, got \${v.runtimeType}');",
    'int _int(Object? v, String p) {',
    "  if (v is! int) _bad(p, 'expected int, got \${v.runtimeType}');",
    '  // Mirrors the TypeScript guard. The schema caps ordinals at 2^53-1 so that a',
    '  // value legal in Dart cannot be a value JavaScript has already rounded; a Dart',
    '  // client that accepted more would be the half of the pair that disagrees.',
    "  if (v > 9007199254740991 || v < -9007199254740991) _bad(p, 'integer \$v exceeds the range JavaScript can represent exactly');",
    '  return v;',
    '}',
    /* Emitted only when the schema actually uses a floating-point field, which
     * today it deliberately does not — see DurationMs. Dart flags an unused
     * private helper, so a generator that always emitted it would leave the
     * output failing analysis for a type nothing references. */
    ...(usesFloat() ? [
      'double _num(Object? v, String p) {',
      '  if (v is num) return v.toDouble();',
      "  return _bad(p, 'expected num, got \${v.runtimeType}');",
      '}',
    ] : []),
    "List<Object?> _arr(Object? v, String p, [int? min, int? max]) {",
    "  if (v is! List) return _bad(p, 'expected List, got \${v.runtimeType}');",
    "  if (min != null && v.length < min) _bad(p, 'must have at least \$min items, got \${v.length}');",
    "  if (max != null && v.length > max) _bad(p, 'must have at most \$max items, got \${v.length}');",
    "  return v;",
    "}",
    'String _oneOf(Object? v, List<String> allowed, String p) {',
    '  final s = _str(v, p);',
    "  return allowed.contains(s) ? s : _bad(p, 'expected one of \${allowed.join('|')}, got \"\$s\"');",
    '}',
    '',
    '/// CANT-74: an enum a client can RECEIVE is open on the clients. A value this schema',
    '/// version does not know decodes to the sentinel `unknown` and is reported ONCE per',
    '/// (enum, raw) per process — a busy thread would otherwise print it hundreds of times.',
    '/// Set on `ready` so the report can say how far apart the two ends are.',
    'int? serverWireVersion;',
    "/// Where the report goes. Defaults to dart:developer's log; an app or a test may replace it.",
    "void Function(String message) onUnknownWireValue = (m) => developer.log(m, name: 'wire');",
    'final Set<String> _warned = <String>{};',
    'void _warnUnknown(String enumName, String raw) {',
    "  if (!_warned.add('$enumName\\u0000$raw')) return;",
    "  final server = serverWireVersion == null ? '' : ', server wire_version $serverWireVersion';",
    "  onUnknownWireValue('wire: $enumName: unknown value \"$raw\" decoded as unknown (client wire_version $wireVersion$server)');",
    '}',
    '',
    '/// Drops null entries so an absent optional is omitted rather than encoded as null.',
    'Map<String, dynamic> _compact(Map<String, dynamic> m) {',
    '  m.removeWhere((_, v) => v == null);',
    '  return m;',
    '}',
    ''
  )

  for (const d of model) {
    if (d.kind === 'alias') {
      L.push(...doc(d.node.description, '///'))
      const t = d.node.type === 'integer' ? 'int' : d.node.type === 'number' ? 'double'
        : d.node.type === 'boolean' ? 'bool' : 'String'
      L.push(`typedef ${d.name} = ${t};`)
      const n = d.node
      if (n.pattern) {
        L.push(`final RegExp _${camel(d.name)}Pattern = RegExp(r'${n.pattern}');`)
      }
      L.push(`${t} _as${d.name}(Object? v, String p) {`)
      L.push(`  final x = ${d.node.type === 'integer' ? '_int' : d.node.type === 'number' ? '_num' : '_str'}(v, p);`)
      L.push(...dartScalarChecks(n, d.name, 'x', `_${camel(d.name)}Pattern`).map((l) => '  ' + l))
      L.push('  return x;', '}', '')
    } else if (d.kind === 'enum') {
      L.push(...doc(d.node.description, '///'))
      L.push(...doc(openness(d.name), '///'))
      const open = clientOpen.has(d.name)
      L.push(`enum ${d.name} {`)
      for (const v of d.node.enum) {
        L.push(`  ${camel(v)}(${JSON.stringify(v)}),`)
      }
      if (open) {
        L.push('  /// The sentinel: a value this schema version does not define. Never authored by a client.')
        L.push('  unknown("unknown"),')
      }
      L.push('  ;', '')
      L.push(`  const ${d.name}(this.wire);`)
      L.push('  /// The exact string this value has on the wire. Never derive it from the')
      L.push('  /// Dart identifier — the two differ wherever the wire uses snake_case.')
      L.push('  final String wire;', '')
      L.push(`  static ${d.name} fromWire(Object? v, String p) {`)
      if (open) {
        L.push('    final s = _str(v, p);')
        L.push(`    for (final e in ${d.name}.values) { if (e != ${d.name}.unknown && e.wire == s) return e; }`)
        L.push(`    _warnUnknown(${JSON.stringify(d.name)}, s);`)
        L.push(`    return ${d.name}.unknown;`)
      } else {
        L.push(`    for (final e in ${d.name}.values) { if (e.wire == v) return e; }`)
        L.push(`    return _bad(p, 'not a valid ${d.name}: "\$v"');`)
      }
      L.push('  }')
      L.push('}', '')
    }
  }

  /* Union membership, so a frame in two unions implements both interfaces. */
  const unions = model.filter((d) => d.kind === 'union')
  const memberOf = new Map()
  for (const u of unions) {
    for (const m of u.node.oneOf) {
      const n = refName(m.$ref)
      if (!memberOf.has(n)) memberOf.set(n, [])
      memberOf.get(n).push(u.name)
    }
  }

  for (const u of unions) {
    L.push(...doc(u.node.description, '///'))
    L.push(`sealed class ${u.name} {`)
    L.push('  /// The wire tag for this frame.')
    L.push(`  String get ${camel(u.node.discriminator.propertyName)};`)
    L.push('  Map<String, dynamic> toJson();', '')
    const members = u.node.oneOf.map((m) => byName.get(refName(m.$ref)))
    L.push(...doc(
      `Decode a ${u.name}. Returns null for an unrecognised ` +
      `${JSON.stringify(u.node.discriminator.propertyName)}, which callers MUST treat as ` +
      '"ignore this frame and carry on" rather than as an error — that is what lets the ' +
      'server ship a new frame type before every client understands it.',
      '///', '  '
    ))
    L.push(`  static ${u.name}? fromJson(Object? v, [String p = ${JSON.stringify(u.name)}]) {`)
    L.push('    final o = _obj(v, p);')
    L.push(`    switch (o[${JSON.stringify(u.node.discriminator.propertyName)}]) {`)
    for (const m of members) {
      const md = discriminantOf(m)
      L.push(`      case ${JSON.stringify(md.value)}: return ${m.name}.fromJson(o, p);`)
      }
    L.push('      default: return null;')
    L.push('    }')
    L.push('  }')
    L.push('}', '')
  }

  for (const d of model) {
    if (d.kind !== 'object') continue
    const fs = fieldsOf(d)
    const ifaces = memberOf.get(d.name) || []
    L.push(...doc(d.node.description, '///'))
    L.push(`final class ${d.name}${ifaces.length ? ' implements ' + ifaces.join(', ') : ''} {`)
    /* Constructor */
    const ctorParams = fs.filter((f) => f.ref.kind !== 'const')
    L.push(`  const ${d.name}({`)
    for (const f of ctorParams) {
      L.push(`    ${f.required ? 'required ' : ''}this.${camel(f.wire)},`)
    }
    L.push('  });', '')
    for (const f of fs) {
      L.push(...doc(f.doc, '  ///'))
      if (f.ref.kind === 'const') {
        L.push('  @override')
        L.push(`  String get ${camel(f.wire)} => ${JSON.stringify(f.ref.value)};`, '')
      } else {
        L.push(`  final ${dartType(f.ref, !f.required)} ${camel(f.wire)};`, '')
      }
    }
    L.push(`  factory ${d.name}.fromJson(Object? v, [String p = ${JSON.stringify(d.name)}]) {`)
    L.push('    final o = _obj(v, p);')
    L.push(`    return ${d.name}(`)
    for (const f of ctorParams) {
      const acc = `o[${JSON.stringify(f.wire)}]`
      const path = '${p}.' + f.wire
      if (f.required) {
        L.push(`      ${camel(f.wire)}: ${acc} == null ? _bad(${dartPath(path)}, 'required field is missing') : ${dartDecode(f.ref, acc, path)},`)
      } else {
        L.push(`      ${camel(f.wire)}: ${acc} == null ? null : ${dartDecode(f.ref, acc, path)},`)
      }
    }
    L.push('    );')
    L.push('  }', '')
    if (ifaces.length) L.push('  @override')
    L.push('  Map<String, dynamic> toJson() => _compact({')
    for (const f of fs) {
      const key = JSON.stringify(f.wire)
      if (f.ref.kind === 'const') {
        L.push(`    ${key}: ${JSON.stringify(f.ref.value)},`)
      } else if (f.required) {
        L.push(`    ${key}: ${dartEncode(f.ref, camel(f.wire))},`)
      } else {
        const inner = dartEncode(f.ref, camel(f.wire) + '!')
        L.push(`    ${key}: ${camel(f.wire)} == null ? null : ${inner},`)
      }
    }
    L.push('  });')
    L.push('}', '')
  }

  /* See the TypeScript registry: keeps the conformance runner generic so both
   * clients are held to the same vectors without either runner being edited. */
  L.push('/// A decode/encode pair for one named wire type.')
  L.push('class WireCodec {')
  L.push('  const WireCodec(this.decode, this.encode);')
  L.push('  final Object? Function(Object?) decode;')
  L.push('  final Map<String, dynamic> Function(Object) encode;')
  L.push('}', '')
  L.push('const Map<String, WireCodec> codecs = {')
  for (const d of model) {
    if (d.kind === 'object') {
      L.push(`  ${JSON.stringify(d.name)}: WireCodec(${d.name}.fromJson, _enc${d.name}),`)
    } else if (d.kind === 'union') {
      L.push(`  ${JSON.stringify(d.name)}: WireCodec(${d.name}.fromJson, _enc${d.name}),`)
    }
  }
  L.push('};', '')
  for (const d of model) {
    if (d.kind === 'object') {
      L.push(`Map<String, dynamic> _enc${d.name}(Object v) => (v as ${d.name}).toJson();`)
    } else if (d.kind === 'union') {
      L.push(`Map<String, dynamic> _enc${d.name}(Object v) => (v as ${d.name}).toJson();`)
    }
  }
  L.push('')

  return L.join('\n') + '\n'
}

/* ================================================================== *
 * Go — the server generates from the same walk, so it cannot drift either.
 * ================================================================== */

/* A Go string literal for a regex. Backquoted so the pattern's backslashes stay
 * literal — `\\.` in a JSON Schema pattern is one backslash and a dot, and a
 * double-quoted Go literal would eat it. Falls back to a quoted literal if the
 * pattern itself contains a backquote, which no pattern here does. */
function goRawString(v) {
  return v.includes('`') ? JSON.stringify(v) : '`' + v + '`'
}

/* Go mirror of tsScalarChecks/dartScalarChecks — CANT-106. Lines carry the
 * `\t` a Go decoder needs at one level of nesting, which is what both call
 * sites turn out to want: the alias `check${Name}` function's own body, and a
 * bare statement inside an object's `decode()` emitted by `goCheck` below.
 * `pathLit` is Go source for `badf`'s path argument as the CALLER already has
 * it — the alias function's own `p` parameter, or (from `goCheck`) a quoted
 * literal its caller substitutes the runtime path into afterwards, same as
 * the `named` and `inlineEnum` cases below already rely on. */
function goScalarChecks(n, expr, pathLit, label, patternExpr) {
  const out = []
  if (n.pattern) {
    out.push(`\tif !${patternExpr}.MatchString(${expr}) {`)
    out.push(`\t\treturn badf(${pathLit}, "${label} must match %s, got %q", ${goRawString(n.pattern)}, ${expr})`)
    out.push('\t}')
  }
  if (n.minimum !== undefined) {
    out.push(`\tif ${expr} < ${n.minimum} {`)
    out.push(`\t\treturn badf(${pathLit}, "${label} must be >= ${n.minimum}, got %v", ${expr})`)
    out.push('\t}')
  }
  if (n.maximum !== undefined) {
    out.push(`\tif ${expr} > ${n.maximum} {`)
    out.push(`\t\treturn badf(${pathLit}, "${label} must be <= ${n.maximum}, got %v", ${expr})`)
    out.push('\t}')
  }
  /* See tsScalarChecks: JSON Schema's minLength/maxLength count UNICODE CODE
   * POINTS, and `len()` on a Go string counts BYTES — the two agree only for
   * ASCII. utf8.RuneCountInString counts code points, which is what a
   * property-level bound on a Go string has to use to agree with TypeScript's
   * `[...s].length` and Dart's `.runes.length` on the same input. Measured:
   * `len("陳大")` is 6 (three UTF-8 bytes per character) where the schema
   * means 2, which `internal/wireview/sync.go`'s `initials()` — itself
   * deriving a two-CODE-POINT `User.initials` — would have hit on its own
   * documented CJK test case. */
  if (n.minLength !== undefined) {
    out.push(`\tif utf8.RuneCountInString(${expr}) < ${n.minLength} {`)
    out.push(`\t\treturn badf(${pathLit}, "${label} must be at least ${n.minLength} characters, got %d", utf8.RuneCountInString(${expr}))`)
    out.push('\t}')
  }
  if (n.maxLength !== undefined) {
    out.push(`\tif utf8.RuneCountInString(${expr}) > ${n.maxLength} {`)
    out.push(`\t\treturn badf(${pathLit}, "${label} must be at most ${n.maxLength} characters, got %d", utf8.RuneCountInString(${expr}))`)
    out.push('\t}')
  }
  return out
}

/* The check a Go decoder runs on one value, mirroring tsDecode's dispatch.
 *
 * Returns lines, because Go has no expression form for "validate or return an
 * error". `expr` is the already-decoded value and `path` is the JSON path the
 * error names, so a Go failure reads like the TS and Dart ones: the vectors
 * hold all three to the same rules, and a message naming the field is what
 * makes a reject case debuggable rather than merely red.
 */
function goCheck(ref, expr, path, depth = 0) {
  switch (ref.kind) {
    case 'named': {
      const d = byName.get(ref.name)
      if (d.kind === 'alias' && !hasConstraints(d.node)) return []
      if (d.kind === 'object' || d.kind === 'union') return [] // its own UnmarshalJSON ran
      /* CANT-177. A client-open enum is checked per decode side, and the object
       * emitter writes that branch itself because the client side REPLACES the
       * value rather than only checking it. Inside a list the loop variable is
       * a copy, so a replacement would be lost in silence: no schema has one
       * there today, and the first one fails here rather than decoding wrong. */
      if (d.kind === 'enum' && clientOpen.has(d.name)) {
        fail(`${path}: a client-open enum (${d.name}) inside a list. The Go client-side decode replaces an ` +
          'unknown value in place, and a list element needs an indexed assignment the emitter does not ' +
          'write yet; add it to the generator before adding such a field (CANT-177)')
      }
      return [`\tif err := check${d.name}(${expr}, ${JSON.stringify(path)}); err != nil {`,
        '\t\treturn err', '\t}']
    }
    case 'list': {
      const inner = goCheck(ref.item, `v${depth}`, `${path}[]`, depth + 1)
      const lenChecks = []
      if (ref.minItems !== undefined) {
        lenChecks.push(`\tif len(${expr}) < ${ref.minItems} {`,
          `\t\treturn badf(${JSON.stringify(path)}, "must have at least ${ref.minItems} items, got %d", len(${expr}))`,
          '\t}')
      }
      if (ref.maxItems !== undefined) {
        lenChecks.push(`\tif len(${expr}) > ${ref.maxItems} {`,
          `\t\treturn badf(${JSON.stringify(path)}, "must have at most ${ref.maxItems} items, got %d", len(${expr}))`,
          '\t}')
      }
      if (!inner.length) return lenChecks
      /* PATH_EXPR is a placeholder the object emitter substitutes, so a nested
       * list's path is built from the PARENT's runtime path rather than from
       * the type name baked in here. The first version embedded the type name
       * in a fmt.Sprintf and left the emitter's .replace() looking for a quoted
       * literal the line no longer contained — the substitution no-opped in
       * silence, and one frame reported ServerTyping.user_ids[0] while every
       * sibling field on it reported ServerFrame[typing].… */
      return [...lenChecks, `\tfor i${depth}, v${depth} := range ${expr} {`,
        `\t\t_ = i${depth}`,
        ...inner.map((l) => '\t' + l.replace(JSON.stringify(`${path}[]`),
          `fmt.Sprintf("%s[%d]", PATH_EXPR, i${depth})`)),
        '\t}']
    }
    case 'inlineEnum':
      return [`\tif !oneOf(${expr}, []string{${ref.values.map((v) => JSON.stringify(v)).join(', ')}}) {`,
        `\t\treturn badf(${JSON.stringify(path)}, "expected one of %s, got %q", ${JSON.stringify(ref.values.join('|'))}, ${expr})`,
        '\t}']
    /* CANT-106. A property-level bound reaches here — the alias branches never
     * do, since a `named` alias reference is handled above. `path` here is
     * still plain text (`Foo.bar` or, one list level down, `Foo.bar[]`), the
     * same shape `named` and `inlineEnum` already hand to `JSON.stringify`, so
     * the object emitter's PATH_EXPR/literal-path substitution — and the list
     * case just above, for a constrained array item like `VoiceAttachment.peaks` —
     * apply to these lines exactly as they do to those. */
    case 'prim': {
      if (!hasScalarConstraints(ref)) return []
      const label = labelFromPath(path)
      const patternExpr = ref.pattern ? `regexp.MustCompile(${goRawString(ref.pattern)})` : undefined
      return goScalarChecks(ref, expr, JSON.stringify(path), label, patternExpr)
    }
    default:
      return []
  }
}

/* Whether an alias carries anything worth checking. An unconstrained one is a
 * name for a Go builtin and needs no function. */
function hasConstraints(n) {
  return hasScalarConstraints(n)
}

function goType(ref, optional, ctx = '') {
  const ptr = optional ? '*' : ''
  switch (ref.kind) {
    case 'named': {
      const d = byName.get(ref.name)
      if (d.kind === 'union') {
        /* A bare interface-typed field cannot be unmarshalled by encoding/json:
         * it has no concrete type to allocate. Arrays of a union get a named
         * slice type below, which is where the dispatch lives. A scalar union
         * field would need the same treatment; the schema has none today, so
         * fail loudly rather than emit code that compiles and then panics. */
        fail(`${ctx}: union ${ref.name} used as a scalar field. Go needs a named wrapper type for that; add one to the generator before adding such a field.`)
      }
      return ptr + ref.name
    }
    case 'list':
      if (isUnionRef(ref.item)) return `${ref.item.name}List`
      return `[]${goType(ref.item, false, ctx)}`
    case 'const': return 'string'
    case 'inlineEnum': return ptr + 'string'
    case 'prim':
      return ptr + (ref.prim === 'integer' ? 'int64' : ref.prim === 'number' ? 'float64'
        : ref.prim === 'boolean' ? 'bool' : 'string')
  }
}


/* Run the emitted Go through `gofmt`.
 *
 * CANT-15. The emitter does not column-align const blocks and struct fields,
 * which gofmt does, so the committed file needed 307 lines of gofmt diff. That
 * put two checks in DIRECT CONFLICT and only one of them was satisfiable by
 * hand: `gen:check` byte-compares the committed file against a fresh generator
 * run, so `gofmt -w` on the file makes the staleness guard fail, and leaving it
 * makes a `gofmt -l` lane fail. No arrangement of the committed file satisfies
 * both — which is why the fix belongs in the generator and not in the file.
 *
 * Formatting the bytes on the way out keeps the byte-comparison honest, because
 * the guard then compares gofmt'd output against gofmt'd output.
 *
 * A missing gofmt is a hard failure rather than a warning. Emitting
 * unformatted Go "just this once" is how the 307 lines happened, and it would
 * come back as a red CI lane on somebody else's branch. */
function gofmt(src) {
  try {
    return execFileSync('gofmt', [], { input: src, encoding: 'utf8', maxBuffer: 32 * 1024 * 1024 })
  } catch (err) {
    if (err.code === 'ENOENT') fail('gofmt is not on PATH — it is needed to emit gofmt-clean Go (CANT-15)')
    fail(`gofmt rejected the generated Go, which means the emitter produced something that does not parse:\n${err.stderr || err.message}`)
  }
}

function emitGo() {
  const L = []
  L.push(BANNER, '')
  L.push('package wire', '')
  L.push('import (', '\t"bytes"', '\t"encoding/json"', '\t"errors"', '\t"fmt"', '\t"log/slog"', '\t"regexp"',
    '\t"strings"', '\t"sync"', ...(usesStringLength() ? ['\t"unicode/utf8"'] : []), ')', '')
  L.push(`// WireVersion is the schema version this package was generated from.`)
  L.push(`const WireVersion = ${WIRE_VERSION}`, '')

  /* CANT-177. Go has two sides. The server decodes strictly and refuses any
   * enum value this schema version does not define — that is CANT-74 ruling 2
   * and it is unchanged: every exported strict entrypoint and every
   * UnmarshalJSON passes sideServer. Go code acting as a CLIENT (the reference
   * client in internal/client) decodes what the server emits, and must answer
   * the `tolerate` vectors exactly as TypeScript and Dart do, or a value a later
   * server adds costs it the frame — or, on /sync, the whole page, for ever.
   *
   * So one side argument is threaded through every decode, and it changes
   * exactly one thing: how a CLIENT-OPEN enum is checked. Every other
   * constraint is enforced identically on both sides. The sentinel is the
   * value "unknown" with no exported constant (ruling 1 → B): server code has
   * nothing to reach for, and `IsUnknown()` is how a client asks. */
  L.push('// decodeSide is which side of the wire a decode runs on (CANT-177). It changes')
  L.push('// only how a client-open enum is checked: the server refuses a value this')
  L.push('// schema version does not define, and a client decodes it to the sentinel')
  L.push('// "unknown" and reports it once. Every other constraint is the same on both.')
  L.push('type decodeSide uint8', '')
  L.push('const (')
  L.push('\t// sideServer is the strict decode: every exported entrypoint without')
  L.push('\t// AsClient in its name, and every UnmarshalJSON.')
  L.push('\tsideServer decodeSide = iota')
  L.push('\t// sideClient is the decode behind DecodeServerFrameAsClient and')
  L.push('\t// DecodeNamedAsClient.')
  L.push('\tsideClient')
  L.push(')', '')
  L.push('// The client-side report, once per (enum, raw) per process, as TypeScript and')
  L.push('// Dart do it — a busy thread would otherwise print the same line hundreds of')
  L.push('// times. The hook is read and written under the same mutex as the seen-set,')
  L.push('// because the server links this package too and tests swap the hook.')
  L.push('var (')
  L.push('\tunknownMu   sync.Mutex')
  L.push('\tunknownSeen = map[[2]string]bool{}')
  L.push('\tonUnknown   = defaultOnUnknown')
  L.push(')', '')
  L.push('func defaultOnUnknown(message string) { slog.Default().Warn(message) }', '')
  L.push('// SetOnUnknownWireValue sets where a client-side decode reports a value this')
  L.push('// schema version does not define. The default is slog.Default().Warn; nil')
  L.push('// restores it. Each (enum, value) pair is reported once per process.')
  L.push('func SetOnUnknownWireValue(fn func(message string)) {')
  L.push('\tif fn == nil {')
  L.push('\t\tfn = defaultOnUnknown')
  L.push('\t}')
  L.push('\tunknownMu.Lock()')
  L.push('\tonUnknown = fn')
  L.push('\tunknownMu.Unlock()')
  L.push('}', '')
  L.push('// reportUnknown reports one undefined value, the first time it is seen. The')
  L.push('// hook is read under the mutex and called outside it, so a hook that decodes')
  L.push('// cannot deadlock. The text is TypeScript\'s, with no server-version suffix:')
  L.push('// this package has no SetServerWireVersion.')
  L.push('func reportUnknown(enumName, raw string) {')
  L.push('\tunknownMu.Lock()')
  L.push('\tkey := [2]string{enumName, raw}')
  L.push('\tif unknownSeen[key] {')
  L.push('\t\tunknownMu.Unlock()')
  L.push('\t\treturn')
  L.push('\t}')
  L.push('\tunknownSeen[key] = true')
  L.push('\tfn := onUnknown')
  L.push('\tunknownMu.Unlock()')
  L.push('\tfn(fmt.Sprintf("wire: %s: unknown value %s decoded as unknown (client wire_version %d)", enumName, jsonQuote(raw), WireVersion))')
  L.push('}', '')
  L.push('// jsonQuote is JSON.stringify on a string, so the report reads as TypeScript\'s')
  L.push('// does: no HTML escaping, which encoding/json does by default.')
  L.push('func jsonQuote(s string) string {')
  L.push('\tvar b bytes.Buffer')
  L.push('\tenc := json.NewEncoder(&b)')
  L.push('\tenc.SetEscapeHTML(false)')
  L.push('\t_ = enc.Encode(s)')
  L.push('\treturn strings.TrimSuffix(b.String(), "\\n")')
  L.push('}', '')

  /* CANT-25. The server is the trust boundary and was the only one of the three
   * implementations that would not refuse bad input: TypeScript and Dart
   * validated, Go merely decoded. The gap was structural rather than an
   * oversight — encoding/json cannot distinguish an absent required scalar from
   * an explicit zero one, so `{"seq": 0}` and `{}` produced the same struct.
   *
   * Every object below now carries an UnmarshalJSON that decodes into a shadow
   * whose fields are ALL pointers, which is what makes presence observable, and
   * then runs the schema's constraints with the same rules and the same JSON
   * paths the TS and Dart decoders use. The reject vectors are the oracle. */
  L.push('// DecodeError is a frame that does not match the schema. It carries the JSON')
  L.push('// path, so a failure names the field rather than the frame.')
  L.push('type DecodeError struct {')
  L.push('\tPath string')
  L.push('\tMsg  string')
  L.push('}', '')
  L.push('func (e *DecodeError) Error() string { return "wire: " + e.Path + ": " + e.Msg }', '')
  L.push('func badf(path, format string, args ...any) error {')
  L.push('\treturn &DecodeError{Path: path, Msg: fmt.Sprintf(format, args...)}')
  L.push('}', '')
  L.push('// decodeErr renders an encoding/json failure as a DecodeError with a path.')
  L.push('//')
  L.push('// A raw UnmarshalTypeError names the SHADOW struct, which is an anonymous type')
  L.push('// with every field and tag spelled out — fourteen of them on Message. The field')
  L.push('// and the expected type are the useful part, and they are what TS and Dart')
  L.push('// report. A DecodeError coming back from a nested decode already carries its')
  L.push('// own path and is passed through untouched.')
  L.push('func decodeErr(p string, err error) error {')
  L.push('\tvar de *DecodeError')
  L.push('\tif errors.As(err, &de) {')
  L.push('\t\treturn de')
  L.push('\t}')
  L.push('\tvar te *json.UnmarshalTypeError')
  L.push('\tif errors.As(err, &te) {')
  L.push('\t\tif te.Field != "" {')
  L.push('\t\t\treturn badf(p+"."+te.Field, "expected %s, got %s", te.Type, te.Value)')
  L.push('\t\t}')
  L.push('\t\treturn badf(p, "expected %s, got %s", te.Type, te.Value)')
  L.push('\t}')
  L.push('\treturn badf(p, "%s", err)')
  L.push('}', '')
  L.push('// oneOf reports whether s is in allowed. Used by inline enums, which have no')
  L.push('// named type to hang a Valid method on.')
  L.push('func oneOf(s string, allowed []string) bool {')
  L.push('\tfor _, a := range allowed {')
  L.push('\t\tif s == a {')
  L.push('\t\t\treturn true')
  L.push('\t\t}')
  L.push('\t}')
  L.push('\treturn false')
  L.push('}', '')

  for (const d of model) {
    if (d.kind === 'alias') {
      L.push(...doc(d.node.description, '//'))
      const t = d.node.type === 'integer' ? 'int64' : d.node.type === 'number' ? 'float64'
        : d.node.type === 'boolean' ? 'bool' : 'string'
      L.push(`type ${d.name} = ${t}`, '')
      /* The constraints are the point, and this is the half Go was missing. A
       * schema that documents Timestamp as millisecond-precision UTC and then
       * accepts anything string-shaped has described the format rather than
       * pinned it — and the two clients discover the difference by sorting a
       * conversation differently. */
      if (hasConstraints(d.node)) {
        const n = d.node
        if (n.pattern) {
          L.push(`var ${camel(d.name)}Pattern = regexp.MustCompile(${goRawString(n.pattern)})`, '')
        }
        L.push(`// check${d.name} enforces the schema's constraints on a ${d.name}.`)
        L.push(`func check${d.name}(v ${t}, p string) error {`)
        L.push(...goScalarChecks(n, 'v', 'p', d.name, `${camel(d.name)}Pattern`))
        L.push('\treturn nil')
        L.push('}', '')
      }
    } else if (d.kind === 'enum') {
      L.push(...doc(d.node.description, '//'))
      L.push(`type ${d.name} string`, '')
      L.push('const (')
      for (const v of d.node.enum) {
        L.push(`\t${d.name}${enumConst(v)} ${d.name} = ${JSON.stringify(v)}`)
      }
      L.push(')', '')
      L.push(`// Valid reports whether v is a value this schema version defines.`)
      L.push(`func (v ${d.name}) Valid() bool {`)
      L.push('\tswitch v {')
      L.push(`\tcase ${d.node.enum.map((x) => d.name + enumConst(x)).join(', ')}:`)
      L.push('\t\treturn true')
      L.push('\t}')
      L.push('\treturn false')
      L.push('}', '')
      L.push(`// check${d.name} rejects a value this schema version does not define.`)
      L.push(`func check${d.name}(v ${d.name}, p string) error {`)
      L.push('\tif !v.Valid() {')
      L.push(`\t\treturn badf(p, "expected one of %s, got %q", ${JSON.stringify(d.node.enum.join('|'))}, string(v))`)
      L.push('\t}')
      L.push('\treturn nil')
      L.push('}', '')
      /* CANT-177, ruling 1 → B. Emitted AFTER checkX, so the enum block the
       * generator test pins — `type X string` through checkX's closing brace —
       * is byte-identical to what the server has always had. */
      if (clientOpen.has(d.name)) {
        L.push(`// IsUnknown reports whether v is the sentinel a client-side decode writes for`)
        L.push(`// a value this schema version does not define (CANT-177). Valid is false for it.`)
        L.push(`func (v ${d.name}) IsUnknown() bool { return v == "unknown" }`, '')
        L.push(`// client${d.name} is check${d.name} on the client side: a value this schema`)
        L.push('// version does not define is reported once and becomes the sentinel.')
        L.push(`func client${d.name}(v ${d.name}) ${d.name} {`)
        L.push('\tif v.Valid() {')
        L.push('\t\treturn v')
        L.push('\t}')
        L.push(`\treportUnknown(${JSON.stringify(d.name)}, string(v))`)
        L.push('\treturn "unknown"')
        L.push('}', '')
      }
    }
  }

  const unions = model.filter((d) => d.kind === 'union')
  const memberOf = new Map()
  for (const u of unions) {
    for (const m of u.node.oneOf) {
      const n = refName(m.$ref)
      if (!memberOf.has(n)) memberOf.set(n, [])
      memberOf.get(n).push(u.name)
    }
  }

  for (const u of unions) {
    L.push(...doc(u.node.description, '//'))
    L.push(`type ${u.name} interface {`)
    L.push(`\tis${u.name}()`)
    L.push(`\t// WireTag returns the discriminator value this member carries.`)
    L.push('\tWireTag() string')
    L.push('}', '')

    /* Named slice type carrying the dispatch, because encoding/json cannot
     * unmarshal into []Interface. This is also where the "unknown member is
     * skipped, not fatal" rule is implemented for Go — the same rule the TS
     * and Dart decoders apply, and the vectors hold all three to it. */
    L.push(`// ${u.name}List is a JSON array of ${u.name}. It exists because encoding/json`)
    L.push(`// cannot unmarshal into a slice of interfaces: there is no concrete type to`)
    L.push('// allocate. Unmarshalling SKIPS an element whose tag is unrecognised rather')
    L.push('// than failing, so a client or server built against an older schema loses the')
    L.push('// element and not the whole message.')
    L.push(`type ${u.name}List []${u.name}`, '')
    L.push(`func (l *${u.name}List) UnmarshalJSON(b []byte) error {`)
    L.push(`\treturn l.decode(b, ${JSON.stringify(u.name + 'List')}, sideServer)`)
    L.push('}', '')
    L.push(`// decode is UnmarshalJSON with the caller's JSON path and decode side.`)
    L.push(`func (l *${u.name}List) decode(b []byte, p string, side decodeSide) error {`)
    L.push('\tvar raw []json.RawMessage')
    L.push('\tif err := json.Unmarshal(b, &raw); err != nil {')
    L.push('\t\treturn decodeErr(p, err)')
    L.push('\t}')
    L.push(`\tout := make(${u.name}List, 0, len(raw))`)
    L.push('\tfor i, r := range raw {')
    L.push(`\t\tv, err := decode${u.name}(r, fmt.Sprintf("%s[%d]", p, i), side)`)
    L.push('\t\tif err != nil {')
    L.push('\t\t\treturn err // already carries its element path')
    L.push('\t\t}')
    L.push('\t\tif v == nil {')
    L.push('\t\t\tcontinue')
    L.push('\t\t}')
    L.push('\t\tout = append(out, v)')
    L.push('\t}')
    L.push('\t*l = out')
    L.push('\treturn nil')
    L.push('}', '')
  }

  for (const d of model) {
    if (d.kind !== 'object') continue
    const fs = fieldsOf(d)
    L.push(...doc(d.node.description, '//'))
    L.push(`type ${d.name} struct {`)
    for (const f of fs) {
      if (f.ref.kind === 'const') continue
      L.push(...doc(f.doc, '\t//'))
      const omit = f.required ? '' : ',omitempty'
      L.push(`\t${goName(f.wire)} ${goType(f.ref, !f.required, `${d.name}.${f.wire}`)} \`json:"${f.wire}${omit}"\``)
    }
    L.push('}', '')

    /* CANT-25's mechanism. A shadow whose fields are ALL pointers is what makes
     * "absent" distinguishable from "present and zero" — the exact thing
     * encoding/json cannot do on its own, and the reason the Go decoders used
     * to accept a Message with no seq. Everything else follows from that:
     * required fields are the nil ones, and the constraints run on what is
     * left.
     *
     * Unknown fields are IGNORED, deliberately and in parity with TS and Dart.
     * The ignore_unknown_* vectors require it: a client built against a newer
     * schema must not break an older peer. */
    const checkable = fs.filter((f) => f.ref.kind !== 'const')
    L.push(`// UnmarshalJSON decodes and VALIDATES a ${d.name}: required fields must be`)
    L.push('// present, and every constrained value is checked against the schema.')
    L.push(`func (v *${d.name}) UnmarshalJSON(b []byte) error {`)
    L.push(`\treturn v.decode(b, ${JSON.stringify(d.name)}, sideServer)`)
    L.push('}', '')
    L.push('// decode carries the JSON path, so a nested failure names the field it came')
    L.push('// from rather than the outermost type, and the decode side (CANT-177).')
    L.push(`func (v *${d.name}) decode(b []byte, p string, side decodeSide) error {`)
    /* A field whose value has its own decode() is taken as RawMessage and
     * decoded EXPLICITLY, so it is handed this frame's path. Letting
     * json.Unmarshal reach it instead calls its UnmarshalJSON with the child's
     * own default path, and a nested failure then reads "ReplyRef.preview"
     * where TS and Dart say "Message.reply_to.preview" — the union dispatch had
     * the same bug and this is the other half of it. */
    const nested = (ref) => {
      if (ref.kind === 'named') {
        const t = byName.get(ref.name)
        return t.kind === 'object' ? 'object' : null
      }
      if (ref.kind === 'list') {
        if (isUnionRef(ref.item)) return 'unionList'
        if (ref.item.kind === 'named' && byName.get(ref.item.name).kind === 'object') return 'objectList'
      }
      return null
    }
    L.push('\tvar s struct {')
    for (const f of checkable) {
      const n = nested(f.ref)
      const t = n === 'objectList' ? '[]json.RawMessage' : n ? 'json.RawMessage' : goType(f.ref, false, `${d.name}.${f.wire}`)
      L.push(`\t\t${goName(f.wire)} *${t} \`json:"${f.wire}"\``)
    }
    L.push('\t}')
    L.push('\tif err := json.Unmarshal(b, &s); err != nil {')
    L.push('\t\treturn decodeErr(p, err)')
    L.push('\t}')
    L.push(`\tvar out ${d.name}`)
    for (const f of checkable) {
      const name = goName(f.wire)
      const path = `${d.name === 'X' ? '' : ''}`
      const fieldPath = `\${p}.${f.wire}`
      const realOptionalPtr = goType(f.ref, true, '').startsWith('*')
      const n = nested(f.ref)
      const fp = `p+${JSON.stringify('.' + f.wire)}`
      if (f.required) {
        L.push(`\tif s.${name} == nil {`)
        L.push(`\t\treturn badf(${fp}, "required field is missing")`)
        L.push('\t}')
      } else {
        L.push(`\tif s.${name} != nil {`)
      }
      const ind = f.required ? '\t' : '\t\t'
      if (n === 'object') {
        if (!f.required) L.push(`${ind}out.${name} = new(${goType(f.ref, false, '')})`)
        L.push(`${ind}if err := out.${name}.decode(*s.${name}, ${fp}, side); err != nil {`)
        L.push(`${ind}\treturn err`)
        L.push(`${ind}}`)
      } else if (n === 'unionList') {
        L.push(`${ind}if err := out.${name}.decode(*s.${name}, ${fp}, side); err != nil {`)
        L.push(`${ind}\treturn err`)
        L.push(`${ind}}`)
      } else if (n === 'objectList') {
        const et = goType(f.ref.item, false, '')
        L.push(`${ind}out.${name} = make([]${et}, len(*s.${name}))`)
        L.push(`${ind}for i, raw := range *s.${name} {`)
        L.push(`${ind}\tif err := out.${name}[i].decode(raw, fmt.Sprintf("%s[%d]", ${fp}, i), side); err != nil {`)
        L.push(`${ind}\t\treturn err`)
        L.push(`${ind}\t}`)
        L.push(`${ind}}`)
      } else if (!f.required && realOptionalPtr) {
        L.push(`${ind}out.${name} = s.${name}`)
      } else {
        L.push(`${ind}out.${name} = *s.${name}`)
      }
      if (!f.required) L.push('\t}')
    }
    for (const f of checkable) {
      const name = goName(f.wire)
      const realOptionalPtr = goType(f.ref, true, '').startsWith('*')
      const expr = !f.required && realOptionalPtr ? `*out.${name}` : `out.${name}`
      if (nested(f.ref)) continue
      const pathExpr = `p+${JSON.stringify('.' + f.wire)}`
      /* CANT-177. A client-open enum: the server side runs today's check
       * unchanged, and the client side replaces an undefined value with the
       * sentinel. Written here rather than in goCheck because it assigns. */
      if (f.ref.kind === 'named' && clientOpen.has(f.ref.name)) {
        const ind = f.required ? '' : '\t'
        if (!f.required) L.push(`\tif out.${name} != nil {`)
        L.push(`${ind}\tif side == sideClient {`)
        L.push(`${ind}\t\t${expr} = client${f.ref.name}(${expr})`)
        L.push(`${ind}\t} else if err := check${f.ref.name}(${expr}, ${pathExpr}); err != nil {`)
        L.push(`${ind}\t\treturn err`)
        L.push(`${ind}\t}`)
        if (!f.required) L.push('\t}')
        continue
      }
      const lines = goCheck(f.ref, expr, `${d.name}.${f.wire}`)
      if (!lines.length) continue
      const body = lines.map((l) => l
        .replace(JSON.stringify(`${d.name}.${f.wire}`), pathExpr)
        .replaceAll('PATH_EXPR', pathExpr))
      if (!f.required) {
        L.push(`\tif out.${name} != nil {`)
        L.push(...body.map((l) => '\t' + l))
        L.push('\t}')
      } else {
        L.push(...body)
      }
    }
    L.push('\t*v = out')
    L.push('\treturn nil')
    L.push('}', '')

    const disc = discriminantOf(d)
    const ifaces = memberOf.get(d.name) || []
    if (disc) {
      L.push(`// WireTag returns the discriminator value ${JSON.stringify(disc.value)}.`)
      L.push(`func (${d.name}) WireTag() string { return ${JSON.stringify(disc.value)} }`, '')
      L.push(`// MarshalJSON injects the constant ${JSON.stringify(disc.wire)} tag, so the tag cannot be`)
      L.push('// forgotten at a call site or set to something the schema does not allow.')
      L.push(`func (v ${d.name}) MarshalJSON() ([]byte, error) {`)
      L.push(`\ttype alias ${d.name}`)
      L.push('\treturn json.Marshal(struct {')
      L.push(`\t\tT string \`json:"${disc.wire}"\``)
      L.push('\t\talias')
      L.push(`\t}{T: ${JSON.stringify(disc.value)}, alias: alias(v)})`)
      L.push('}', '')
      for (const i of ifaces) {
        L.push(`func (${d.name}) is${i}() {}`, '')
      }
    }
  }

  for (const u of unions) {
    const members = u.node.oneOf.map((m) => byName.get(refName(m.$ref)))
    const disc = u.node.discriminator.propertyName
    L.push(`// Decode${u.name} dispatches on ${JSON.stringify(disc)}. A nil result with a nil error`)
    L.push('// means an unrecognised tag, which callers MUST treat as "ignore and carry on".')
    L.push(`func Decode${u.name}(b []byte) (${u.name}, error) {`)
    L.push(`\treturn decode${u.name}(b, ${JSON.stringify(u.name)}, sideServer)`)
    L.push('}', '')
    /* CANT-177. Only a union the server EMITS gets a client entrypoint: a
     * client never decodes a ClientFrame, and offering it one would be an
     * entrypoint no side has a use for. */
    if (SERVER_ROOTS.includes(u.name)) {
      L.push(`// Decode${u.name}AsClient is Decode${u.name} for Go code acting as a CLIENT`)
      L.push('// (CANT-177): a client-open enum value this schema version does not define')
      L.push('// decodes to the sentinel "unknown" and is reported once, exactly as in')
      L.push('// TypeScript and Dart. Every other constraint is enforced as on the server.')
      L.push('// Server code must not call it; a guard in internal/wire holds that.')
      L.push(`func Decode${u.name}AsClient(b []byte) (${u.name}, error) {`)
      L.push(`\treturn decode${u.name}(b, ${JSON.stringify(u.name)}, sideClient)`)
      L.push('}', '')
    }
    L.push(`// decode${u.name} is Decode${u.name} with the caller's JSON path, so a failure`)
    L.push('// names the field the frame arrived in rather than the union type, and with')
    L.push('// the decode side (CANT-177).')
    L.push(`func decode${u.name}(b []byte, p string, side decodeSide) (${u.name}, error) {`)
    L.push('\tvar probe struct {')
    L.push(`\t\tT string \`json:"${disc}"\``)
    L.push('\t}')
    L.push('\tif err := json.Unmarshal(b, &probe); err != nil {')
    L.push('\t\treturn nil, decodeErr(p, err)')
    L.push('\t}')
    L.push('\tswitch probe.T {')
    for (const m of members) {
      const md = discriminantOf(m)
      L.push(`\tcase ${JSON.stringify(md.value)}:`)
      L.push(`\t\tvar v ${m.name}`)
      /* decode rather than json.Unmarshal, so the member's failures carry a
       * path that names the union and the tag it dispatched on. Wrapping the
       * error instead produced "wire: ready: wire: ServerReady.server_time: …",
       * which says "wire" twice and buries the field. */
      L.push(`\t\tif err := v.decode(b, p+${JSON.stringify('[' + md.value + ']')}, side); err != nil {`)
      L.push('\t\t\treturn nil, err')
      L.push('\t\t}')
      L.push('\t\treturn v, nil')
    }
    L.push('\t}')
    L.push('\treturn nil, nil')
    L.push('}', '')
  }

  /* Registry for the conformance runner, matching the TS and Dart ones.
   *
   * THE GAP THIS COMMENT USED TO DESCRIBE IS CLOSED (CANT-25). These decoders
   * enforce the schema's constraints like the TS and Dart ones: every object
   * carries an UnmarshalJSON that decodes into an all-pointer shadow — which is
   * what makes an absent required scalar distinguishable from an explicit zero
   * one — and then runs the same checks with the same JSON paths. The Go runner
   * executes every vector and skips none. */
  L.push('// DecodeNamed decodes a named wire type. Unions return a nil value with a nil')
  L.push('// error for an unrecognised tag.')
  L.push('func DecodeNamed(name string, b []byte) (any, error) {')
  L.push('\treturn decodeNamed(name, b, sideServer)')
  L.push('}', '')
  L.push('// DecodeNamedAsClient is DecodeNamed for Go code acting as a CLIENT (CANT-177):')
  L.push('// a client-open enum value this schema version does not define decodes to the')
  L.push('// sentinel "unknown" and is reported once, exactly as in TypeScript and Dart.')
  L.push('// Every other constraint is enforced as on the server. Server code must not')
  L.push('// call it; a guard in internal/wire holds that.')
  L.push('func DecodeNamedAsClient(name string, b []byte) (any, error) {')
  L.push('\treturn decodeNamed(name, b, sideClient)')
  L.push('}', '')
  L.push('func decodeNamed(name string, b []byte, side decodeSide) (any, error) {')
  L.push('\tswitch name {')
  for (const d of model) {
    if (d.kind === 'object') {
      L.push(`\tcase ${JSON.stringify(d.name)}:`)
      L.push(`\t\tvar v ${d.name}`)
      L.push(`\t\tif err := v.decode(b, ${JSON.stringify(d.name)}, side); err != nil {`)
      L.push('\t\t\treturn nil, err')
      L.push('\t\t}')
      L.push('\t\treturn v, nil')
    } else if (d.kind === 'union') {
      L.push(`\tcase ${JSON.stringify(d.name)}:`)
      L.push(`\t\tv, err := decode${d.name}(b, ${JSON.stringify(d.name)}, side)`)
      L.push('\t\tif err != nil {')
      L.push('\t\t\treturn nil, err')
      L.push('\t\t}')
      L.push('\t\tif v == nil {')
      L.push('\t\t\treturn nil, nil')
      L.push('\t\t}')
      L.push('\t\treturn v, nil')
    }
  }
  L.push('\t}')
  L.push('\treturn nil, fmt.Errorf("wire: unknown type %q", name)')
  L.push('}', '')

  return L.join('\n') + '\n'
}


/* ------------------------------------------------------------------ *
 * OpenAPI 3.0.3
 *
 * CANT-12 Ruling 0 came back the wrong way for the arrangement rev 2 wanted:
 * the house pipeline pins OpenAPI 3.0.3 and 3.1 is not reachable, because
 * oapi-codegen parses through kin-openapi and kin-openapi does not do 3.1.
 * Under 3.0 the frame schema cannot `$ref` the spec and the spec cannot `$ref`
 * the frame schema, so NEITHER ownership direction is expressible — and "both
 * define it, a script keeps them in step" is the drift R4 exists to prevent
 * wearing a different hat.
 *
 * So the wire schema emits the spec. `openapi.yaml` becomes a generated
 * artefact like `generated.ts`, under the same regenerate-and-diff guard, and
 * the question of which pipeline OWNS a shared type dissolves: neither does,
 * the schema owns all of them and both pipelines are downstream.
 *
 * Three transforms, all mechanical, and a census over the whole schema found
 * nothing else that needs one:
 *
 *   1. `const: "message"` -> `enum: ["message"]`. Semantically identical in
 *      3.0, which has no `const`.
 *   2. Explicit `discriminator.mapping` on all three unions. REQUIRED, not
 *      optional: 3.0's implicit mapping keys on the SCHEMA NAME, and our names
 *      do not match our values -- ServerMessageFrame carries "message",
 *      ClientHello carries "hello". Left implicit, the discriminator resolves
 *      nothing, silently.
 *   3. `#/$defs/X` -> `#/components/schemas/X`.
 *
 * The YAML is emitted by hand for the same reason the rest of this file is:
 * the generator supports exactly the subset the protocol uses and takes no
 * dependency it does not need.
 * ------------------------------------------------------------------ */

/** True when a string can be a literal block scalar without a round-trip
 *  surprise. Trailing whitespace does not survive one, a trailing newline
 *  changes what the chomping indicator has to be, and a CR is not ours to
 *  guess at. Anything rejected here falls back to a double-quoted scalar,
 *  which is JSON — and YAML 1.2 is a superset of JSON, so that path is always
 *  correct even when it is ugly.
 *
 *  Leading spaces are NOT a reason to reject: the emitter writes an explicit
 *  indentation indicator, which is exactly what it is for. Most of the wire
 *  schema's long descriptions have an indented bullet list in them, and
 *  without the indicator every one of them came out as a single JSON line. */
function yamlBlockSafe(s) {
  if (!s.includes('\n')) return false
  if (s.endsWith('\n')) return false
  return s.split('\n').every((line) => !/[ \t]$/.test(line) && !line.includes('\r'))
}

/* The block scalar's content is written two columns in from its own key, so
 * the explicit indentation indicator is always 2. Stated once, because getting
 * it wrong is a parse error at the far end rather than here. */
const YAML_BLOCK_INDENT = 2

function yamlScalar(v, indent) {
  if (v === null) return 'null'
  if (typeof v === 'boolean' || typeof v === 'number') return String(v)
  if (typeof v !== 'string') fail(`openapi: cannot emit ${typeof v} as a scalar`)
  if (yamlBlockSafe(v)) {
    const pad = ' '.repeat(indent + YAML_BLOCK_INDENT)
    return `|${YAML_BLOCK_INDENT}-\n` + v.split('\n').map((l) => (l === '' ? '' : pad + l)).join('\n')
  }
  return JSON.stringify(v)
}

function yamlEmit(node, indent = 0) {
  const pad = ' '.repeat(indent)
  if (Array.isArray(node)) {
    if (node.length === 0) return '[]'
    return '\n' + node.map((item) => {
      if (item !== null && typeof item === 'object') {
        const inner = yamlEmit(item, indent + 2)
        return pad + '- ' + inner.replace(/^\n/, '').replace(new RegExp('^' + ' '.repeat(indent + 2)), '')
      }
      return pad + '- ' + yamlScalar(item, indent)
    }).join('\n')
  }
  if (node !== null && typeof node === 'object') {
    const keys = Object.keys(node)
    if (keys.length === 0) return '{}'
    return '\n' + keys.map((k) => {
      const v = node[k]
      const key = /^[A-Za-z_][A-Za-z0-9_.-]*$/.test(k) ? k : JSON.stringify(k)
      if (v !== null && typeof v === 'object') {
        const inner = yamlEmit(v, indent + 2)
        return pad + key + ':' + (inner.startsWith('\n') ? inner : ' ' + inner)
      }
      return pad + key + ': ' + yamlScalar(v, indent)
    }).join('\n')
  }
  return yamlScalar(node, indent)
}

/* The keyword census over today's schema (CANT-105) — every key the walk
 * below finds on a Schema Object that ISN'T one of the seven rewritten in
 * toOpenAPISchema ($ref, const, oneOf, discriminator, properties, items,
 * additionalProperties) or the three dropped ($schema, $id, $defs), and that
 * OpenAPI 3.0 gives the same meaning JSON Schema does, so copying it through
 * unrewritten is correct rather than merely unnoticed. Allow-listed by name,
 * not padded with anything the schema does not use today: the failure mode
 * this guards is precisely a keyword nobody looked at, and a speculative
 * entry here is that same failure filed in advance. A keyword the schema
 * grows that belongs here gets added by the person adding it; one that needs
 * a JSON-Schema-to-3.0 rewrite (like the seven above) gets its own `case`,
 * not an entry in this set. */
const OPENAPI_PASSTHROUGH_KEYWORDS = new Set([
  'type', 'description', 'format', 'pattern',
  'minimum', 'maximum', 'minLength', 'maxLength', 'minItems', 'maxItems',
  'enum', 'required',
])

/** One JSON Schema node, rewritten as an OpenAPI 3.0 Schema Object. */
function toOpenAPISchema(node, ctx) {
  const out = {}
  for (const [k, v] of Object.entries(node)) {
    switch (k) {
      case '$ref': {
        // A Reference Object in 3.0 is `$ref` AND NOTHING ELSE. `description`
        // is the one sibling this schema uses today — 30 properties carry one
        // next to their `$ref` — ignored by the spec and discarded by
        // kin-openapi on unmarshal, so emitting it would put text in the
        // artefact that no consumer reads and a reader would reasonably
        // believe was live.
        //
        // Dropping it is the honest emission, not the fix. Those field docs
        // still reach TypeScript, Dart and Go through the bespoke generator, so
        // once both pipelines are live this is doc parity failing quietly along
        // the seam the split creates. The 3.0 idiom that preserves it is
        // `allOf: [{$ref: …}]` plus `description` — which changes the node
        // shape, and what the four generators do with THAT is exactly what
        // Rulings 2 and 4 are measuring. Deliberately deferred to that ruling
        // rather than fixed by reflex here.
        //
        // This return skips the rest of `node`'s keys, so a stray sibling
        // would otherwise leave with `description` rather than fail `gen` —
        // the loop below never reaches it (CANT-105 review). Checked here,
        // against every key regardless of iteration order, rather than left
        // to the loop.
        for (const sib of Object.keys(node)) {
          if (sib === '$ref' || sib === 'description') continue
          fail(`openapi: ${ctx}.${sib} sits beside a $ref, and a Reference Object in OpenAPI 3.0 is ` +
            '$ref and nothing else. This emitter already drops "description" there by name; add ' +
            `"${sib}" to that short list if dropping it is deliberate too, or fix the schema (CANT-105)`)
        }
        return { $ref: '#/components/schemas/' + refName(v) }
      }
      case 'const':
        // Transform 1. 3.0 has no `const`; a single-value enum is the same
        // statement and every 3.0 generator understands it.
        out.enum = [v]
        // `type` is not implied by an enum in 3.0, so state it.
        if (out.type === undefined && node.type === undefined) out.type = typeof v
        break
      case 'oneOf':
        out.oneOf = v.map((m) => toOpenAPISchema(m, ctx))
        break
      case 'discriminator': {
        // Transform 2. The mapping is built from each member's own const, so
        // it cannot drift from the values the codecs actually emit.
        const mapping = {}
        for (const member of node.oneOf || []) {
          const name = refName(member.$ref)
          const def = byName.get(name)
          if (!def) fail(`openapi: ${ctx} discriminator member ${name} is not a $def`)
          const disc = discriminantOf(def)
          if (!disc) fail(`openapi: ${ctx} union member ${name} has no const-valued discriminant`)
          if (disc.wire !== v.propertyName) {
            fail(`openapi: ${ctx} discriminates on ${v.propertyName} but ${name} tags itself with ${disc.wire}`)
          }
          mapping[disc.value] = '#/components/schemas/' + name
        }
        out.discriminator = { propertyName: v.propertyName, mapping }
        break
      }
      case 'properties': {
        const props = {}
        for (const [pn, pv] of Object.entries(v)) props[pn] = toOpenAPISchema(pv, `${ctx}.${pn}`)
        out.properties = props
        break
      }
      case 'items':
        out.items = toOpenAPISchema(v, `${ctx}[]`)
        break
      case 'additionalProperties':
        // `additionalProperties: false` means the same thing in both
        // languages, and is the only value this schema uses today (27
        // objects), so a boolean passes straight through. A subschema value
        // (`{"$ref": …}` or similar) is itself a Schema Object and needs the
        // same $ref/const/… rewrites everything else here gets — passing it
        // through unrewritten by name is exactly the gap this ticket's own
        // description named (a stray `#/$defs/` surviving into
        // openapi.yaml), so it recurses instead of riding
        // OPENAPI_PASSTHROUGH_KEYWORDS (CANT-105 review).
        out.additionalProperties = (v && typeof v === 'object') ? toOpenAPISchema(v, `${ctx}.additionalProperties`) : v
        break
      case '$schema': case '$id': case '$defs':
        break
      default:
        // Anything reaching here is neither rewritten above nor known to mean
        // the same thing in OpenAPI 3.0 as it does in JSON Schema — a stray
        // keyword the schema grew that this arm was never taught. Copying it
        // through unrewritten is how CANT-12's PR #3 finding happened: the
        // staleness guard proves the spec matches the schema, not that it is
        // valid OpenAPI 3.0, and kin-openapi's parse test (CANT-74) cannot
        // reach every such keyword either (a value it does not object to at
        // load or validate). Naming both the keyword and the schema path here
        // is strictly more than the parser can say — it does not know which
        // component a keyword arrived through, only which one it landed on.
        if (!OPENAPI_PASSTHROUGH_KEYWORDS.has(k)) {
          fail(`openapi: ${ctx}.${k} is a keyword toOpenAPISchema does not know: not one of the ` +
            'rewritten keywords ($ref, const, oneOf, discriminator, properties, items, ' +
            'additionalProperties), not dropped ($schema, $id, $defs), and not in ' +
            'OPENAPI_PASSTHROUGH_KEYWORDS. Add an explicit rewrite if OpenAPI 3.0 gives it a ' +
            `different shape, or add it to OPENAPI_PASSTHROUGH_KEYWORDS by name if the two agree on "${k}" (CANT-105)`)
        }
        out[k] = v
    }
  }
  return out
}

function emitOpenAPI() {
  const schemas = {}
  for (const [name, node] of Object.entries(defs)) {
    schemas[name] = toOpenAPISchema(node, `$defs.${name}`)
    /* CANT-74. OpenAPI 3.0 has no open-enum keyword, so the policy rides as a
     * specification extension: any house generator wired over this spec must
     * pass the `tolerate` vectors for every enum carrying it, or be wrapped. */
    if (clientOpen.has(name)) schemas[name]['x-catenary-client-open'] = true
  }

  const doc = {
    openapi: '3.0.3',
    info: {
      title: schema.title,
      version: `${WIRE_VERSION}.0.0`,
      description: [
        'GENERATED from schema/catenary.wire.v1.schema.json. DO NOT EDIT.',
        '',
        'Regenerate with `npm run gen` from web/; `npm run gen:check` fails in CI on a hand edit.',
        '',
        'This document is the wire schema expressed as OpenAPI 3.0.3, so the house pipeline',
        '(oapi-codegen, openapi-typescript, openapi-generator) can consume the same single source',
        'of truth the bespoke generator does. It is not a second schema and nothing here is',
        'authored: `const` is emitted as a single-value `enum`, every discriminator carries an',
        'explicit mapping, and `#/$defs/` is rewritten to `#/components/schemas/`.',
        '',
        'CANT-12. `paths` is empty on purpose — the REST surface arrives with E2 (CANT-20 /sync,',
        'CANT-28 auth, CANT-48 media). The schemas are the contract that exists now.',
        '',
        schema.description || '',
      ].join('\n').trimEnd(),
    },
    paths: {},
    components: { schemas },
  }

  return yamlEmit(doc).replace(/^\n/, '') + '\n'
}

/* ------------------------------------------------------------------ */

const targets = [
  [join(ROOT, 'web', 'src', 'wire', 'generated.ts'), emitTS()],
  [join(ROOT, 'dart', 'lib', 'src', 'generated.dart'), emitDart()],
  [join(ROOT, 'internal', 'wire', 'generated.go'), gofmt(emitGo())],
  [join(ROOT, 'schema', 'openapi.yaml'), emitOpenAPI()],
]

/* `--dry-run` runs every lint and every emitter and writes nothing; it is how
 * the generator's tests ask "does this schema pass" without touching the tree. */
if (process.argv.includes('--dry-run')) {
  console.log(`ok — schema lints and all ${targets.length} emitters pass`)
  process.exit(0)
}

const check = process.argv.includes('--check')
let stale = 0
for (const [path, content] of targets) {
  if (check) {
    let existing = null
    try { existing = readFileSync(path, 'utf8') } catch { /* absent */ }
    if (existing !== content) {
      console.error(`STALE: ${path.replace(ROOT + '/', '')}`)
      stale++
    }
  } else {
    mkdirSync(dirname(path), { recursive: true })
    writeFileSync(path, content)
    console.log(`wrote ${path.replace(ROOT + '/', '')} (${content.split('\n').length} lines)`)
  }
}
if (check) {
  if (stale) {
    console.error(`\n${stale} generated file(s) do not match the schema. Run \`npm run gen\` and commit the result.`)
    process.exit(1)
  }
  console.log('generated files are current')
}
