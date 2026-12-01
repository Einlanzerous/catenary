<script setup lang="ts">
import { computed, nextTick, onMounted, ref, watch } from 'vue'
import { conversationTitle, lastMessageOf, rooms, select, state, unreadCount } from '@/store'
import { railStamp } from '@/lib/format'
import {
  canCreateGroup,
  createGroup,
  GROUP_NAME_MAX,
  pick,
  pickerState,
  resetPicker,
  retryPick,
  setPickerMode,
  toggleSelected,
} from '@/conversations'
import type { Conversation, RosterEntry } from '@/wire/generated'

/**
 * Canvas 09 · New conversation — picker (CANT-367; the flow is CANT-270 and
 * CANT-271). A pane, not a modal: it takes the thread pane and the rail stays
 * live. One list, two modes: DIRECT opens or starts a conversation with the
 * person under the cursor, ROOM ticks several people and names the room.
 * Rows reuse the rail's anatomy; the copper bar marks the keyboard cursor and
 * nothing else, and a ROOM selection is a text.primary check.
 *
 * Deliberate departure from NEW-02, until CANT-392: the room name is
 * required, because the server refuses a room with none.
 */

const emit = defineEmits<{ close: [] }>()

type Item =
  | { kind: 'room'; key: string; room: Conversation }
  | { kind: 'person'; key: string; entry: RosterEntry; dm: Conversation | undefined }

interface Section {
  label: string
  items: Item[]
  /** Printed under the label instead of rows, when the section is empty. */
  none?: string
}

const locked = computed(() => pickerState.busy || pickerState.opening !== '')
const isRoom = computed(() => pickerState.mode === 'room')
const query = computed(() => pickerState.query.trim().replace(/^@/, '').toLowerCase())

const dmFor = (e: RosterEntry): Conversation | undefined =>
  state.conversations.find((c) => c.kind === 'direct' && c.otherMemberId === e.id)
const lastAt = (c: Conversation | undefined): string => (c ? (lastMessageOf(c.id)?.at ?? '') : '')
const matches = (e: RosterEntry): boolean =>
  query.value === '' || e.name.toLowerCase().includes(query.value) || e.handle.toLowerCase().includes(query.value)

const person = (e: RosterEntry): Item => ({ kind: 'person', key: `p:${e.id}`, entry: e, dm: dmFor(e) })

/** The list as it is drawn: sections of rows, in the order the cursor walks. */
const sections = computed<Section[]>(() => {
  const roster = pickerState.roster ?? []
  const people = roster.filter(matches)
  const byName = (a: RosterEntry, b: RosterEntry) => a.name.localeCompare(b.name)
  if (isRoom.value) return [{ label: 'EVERYONE', items: [...people].sort(byName).map(person) }]
  if (query.value !== '') {
    // Rooms you are in rank first, so + NEW doubles as a quick switch (note 32).
    const hits = rooms.value.filter((c) => conversationTitle(c).toLowerCase().includes(query.value))
    const out: Section[] = []
    if (hits.length > 0) {
      out.push({ label: "ROOMS YOU'RE IN", items: hits.map((room) => ({ kind: 'room', key: `r:${room.id}`, room })) })
    }
    out.push({
      label: 'PEOPLE',
      items: [...people].sort(byName).map(person),
      none: `No one named “${pickerState.query.trim()}”.`,
    })
    return out
  }
  const recent = roster
    .filter((e) => lastAt(dmFor(e)) !== '')
    .sort((a, b) => lastAt(dmFor(b)).localeCompare(lastAt(dmFor(a))))
    .slice(0, 3)
  const rest = roster.filter((e) => !recent.includes(e)).sort(byName)
  const out: Section[] = []
  if (recent.length > 0) out.push({ label: 'RECENT', items: recent.map(person) })
  out.push({ label: 'EVERYONE', items: rest.map(person) })
  return out
})

const items = computed(() => sections.value.flatMap((s) => s.items))
/** Nothing at all matches: NEW-04 says so, in one sentence. */
const noMatch = computed(() => query.value !== '' && items.value.length === 0)
const current = computed<Item | undefined>(() => items.value[pickerState.cursor])

const isChosen = (id: string): boolean => pickerState.selected.some((s) => s.id === id)
const firstName = (e: RosterEntry): string => e.name.split(' ')[0]
const initialsOf = (e: RosterEntry): string => e.initials ?? e.name.slice(0, 2).toUpperCase()

/** The matched part of a room's title is underlined, so a hit is legible. */
const titleParts = (c: Conversation): [string, string, string] => {
  const t = conversationTitle(c)
  const at = t.toLowerCase().indexOf(query.value)
  return at < 0 || query.value === '' ? ['', '', t] : [t.slice(0, at), t.slice(at, at + query.value.length), t.slice(at + query.value.length)]
}

/** The label a row carries at rest. A cursor row swaps it for its key. */
function rest(item: Item): string {
  if (item.kind === 'room') return ''
  if (isRoom.value || !item.dm) return ''
  const at = lastAt(item.dm)
  return at === '' ? 'OPEN DM' : `OPEN DM · ${railStamp(at)}`
}
function key(item: Item): string {
  if (item.kind === 'room') return '⏎ JUMP'
  if (isRoom.value) return 'SPACE TOGGLE'
  return item.dm ? '⏎ OPEN' : '⏎ START'
}

const roomCount = computed(() => pickerState.selected.length + 1)

const hints = computed(() => {
  if (isRoom.value) return '↑↓ MOVE · SPACE TOGGLE · CTRL ⏎ CREATE'
  const c = current.value
  if (!c) return 'ESC CANCEL'
  const move = items.value.length > 1 ? '↑↓ MOVE · ' : ''
  return `${move}${key(c)} · ESC CANCEL`
})

const directAction = computed(() => {
  const c = current.value
  return c?.kind === 'person' ? (c.dm ? 'OPEN DM' : 'START DM') : ''
})

/** What a click on a row, or ⏎ on the cursor, does. */
function act(item: Item | undefined): void {
  if (!item || locked.value) return
  if (item.kind === 'room') return select(item.room.id)
  if (isRoom.value) return toggleSelected(item.entry)
  // A DM the journal already holds opens at once, never a second one (note 31).
  if (item.dm) return select(item.dm.id)
  void pick(item.entry)
}

function onKeydown(e: KeyboardEvent): void {
  if (e.isComposing) return
  const n = items.value.length
  if (e.key === 'Escape') {
    e.preventDefault()
    emit('close')
  } else if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
    e.preventDefault()
    if (n > 0) pickerState.cursor = (pickerState.cursor + (e.key === 'ArrowDown' ? 1 : -1) + n) % n
  } else if (e.key === 'Enter') {
    e.preventDefault()
    if (isRoom.value && (e.ctrlKey || e.metaKey)) void createGroup()
    else act(current.value)
  } else if (e.key === ' ' && isRoom.value && pickerState.query === '' && current.value?.kind === 'person') {
    // A space is a toggle only while nothing is typed; a name has spaces in it.
    e.preventDefault()
    act(current.value)
  } else if (e.key === 'Backspace' && isRoom.value && pickerState.query === '' && pickerState.selected.length > 0) {
    toggleSelected(pickerState.selected[pickerState.selected.length - 1])
  }
}

watch(() => [pickerState.query, pickerState.mode], () => (pickerState.cursor = 0))
watch(items, (list) => {
  if (pickerState.cursor >= list.length) pickerState.cursor = Math.max(0, list.length - 1)
})

const queryInput = ref<HTMLInputElement | null>(null)
watch(() => pickerState.mode, () => nextTick(() => queryInput.value?.focus()))

// Never during SSR (onMounted does not run under renderToString), so the
// smoke drives `resetPicker` itself, as it drives the account view's checks.
onMounted(() => {
  resetPicker()
  queryInput.value?.focus()
})
</script>

<template>
  <section class="new-conversation" aria-label="New conversation" @keydown="onKeydown">
    <header class="top">
      <button class="close" @click="emit('close')">
        <span class="lbl-d">ESC · CLOSE</span><span class="lbl-m">‹ CANCEL</span>
      </button>
      <h1 class="title">New conversation</h1>
      <div class="mode" role="group" aria-label="Conversation type">
        <button type="button" :aria-pressed="!isRoom" :disabled="locked" data-mode="direct" @click="setPickerMode('direct')">DIRECT</button>
        <button type="button" :aria-pressed="isRoom" :disabled="locked" data-mode="room" @click="setPickerMode('room')">ROOM</button>
      </div>
    </header>

    <div class="body">
      <div class="column">
        <!-- A refusal is a message with a way forward, not an empty list. -->
        <div v-if="pickerState.error" class="error" role="alert">
          <span class="error-text">{{ pickerState.error }}</span>
          <button v-if="pickerState.failedFor || (pickerState.failedGroup && canCreateGroup())" class="retry" :disabled="locked" @click="retryPick">RETRY</button>
          <button v-else-if="!pickerState.failedGroup" class="retry" :disabled="pickerState.loading" @click="resetPicker">RETRY</button>
        </div>

        <template v-if="isRoom">
          <label class="label-block">
            <span class="label">ROOM NAME · REQUIRED</span>
            <span class="field plain">
              <input
                v-model="pickerState.groupName"
                class="bare"
                type="text"
                :maxlength="GROUP_NAME_MAX"
                autocomplete="off"
                :disabled="locked"
                data-group-name
              />
            </span>
          </label>
          <div class="gap" />
        </template>

        <label class="label-block">
          <span class="label">{{ isRoom ? `MEMBERS · ${pickerState.selected.length} + YOU` : 'TO' }}</span>
          <span class="field">
            <span v-for="s in pickerState.selected" v-show="isRoom" :key="s.id" class="chip" data-chip>
              <span class="tile s18">{{ initialsOf(s) }}</span>
              <span class="chip-name">{{ firstName(s) }}</span>
              <button type="button" class="chip-x" :aria-label="`Remove ${firstName(s)}`" :disabled="locked" @click.prevent="toggleSelected(s)">×</button>
            </span>
            <input
              ref="queryInput"
              v-model="pickerState.query"
              class="bare grow"
              type="text"
              :placeholder="isRoom ? 'Add people' : 'Name or @handle'"
              autocomplete="off"
              autocapitalize="off"
              spellcheck="false"
              :disabled="locked"
              data-picker-query
            />
          </span>
        </label>
        <p v-if="isRoom" class="note">A room needs a name and at least two other people.</p>

        <p v-if="pickerState.busy" class="status">Starting the conversation…</p>
        <p v-else-if="pickerState.opening" class="status">Started. Waiting for the server to deliver it…</p>

        <p v-if="pickerState.roster === null && !pickerState.error" class="status">Loading people…</p>
        <p v-else-if="pickerState.roster !== null && pickerState.roster.length === 0" class="status empty">
          Nobody else has an account on this server yet.
        </p>

        <!-- NEW-04: one plain sentence, and the one action. -->
        <div v-else-if="noMatch" class="nomatch" data-no-match>
          <p class="nm-head">No one matches “{{ pickerState.query.trim() }}”.</p>
          <p class="nm-body">Only people with an account on this server appear here. New accounts come from an invite; this picker doesn't send them.</p>
          <button type="button" class="clear" @click="pickerState.query = ''">CLEAR</button>
        </div>

        <div v-else-if="pickerState.roster !== null" class="list" role="listbox" aria-label="People">
          <template v-for="sec in sections" :key="sec.label">
            <div class="sec"><span class="sec-label">{{ sec.label }}</span><span class="sec-count tnum">{{ sec.items.length }}</span></div>
            <p v-if="sec.items.length === 0 && sec.none" class="sec-none">{{ sec.none }}</p>
            <button
              v-for="item in sec.items"
              :key="item.key"
              type="button"
              class="row"
              :class="{ cursor: current?.key === item.key }"
              role="option"
              :aria-selected="item.kind === 'person' && isRoom ? isChosen(item.entry.id) : current?.key === item.key"
              :disabled="locked"
              :data-roster-handle="item.kind === 'person' ? item.entry.handle : undefined"
              :data-room-id="item.kind === 'room' ? item.room.id : undefined"
              @click="act(item)"
            >
              <span class="bar" />
              <span class="cell">
                <span v-if="item.kind === 'person' && isRoom" class="check" :class="{ on: isChosen(item.entry.id) }" aria-hidden="true">{{ isChosen(item.entry.id) ? '✓' : '' }}</span>
                <span v-if="item.kind === 'person'" class="tile">{{ initialsOf(item.entry) }}</span>
                <span v-else class="tile hash">#</span>
                <span class="who">
                  <template v-if="item.kind === 'person'">
                    <span class="name">{{ item.entry.name }}</span>
                    <span class="handle">@{{ item.entry.handle }}</span>
                  </template>
                  <template v-else>
                    <span class="name">{{ titleParts(item.room)[0] }}<mark v-if="titleParts(item.room)[1]">{{ titleParts(item.room)[1] }}</mark>{{ titleParts(item.room)[2] }}</span>
                    <span class="sub">{{ item.room.memberCount }} members · {{ unreadCount(item.room) }} unread</span>
                  </template>
                </span>
                <span class="tail">
                  <span v-if="current?.key === item.key" class="kb">{{ key(item) }}</span>
                  <span v-if="rest(item)" class="rest">{{ rest(item) }}</span>
                </span>
              </span>
            </button>
          </template>
        </div>
      </div>
    </div>

    <footer class="foot" :class="{ 'foot-direct': !isRoom }">
      <div class="foot-in">
        <span class="hints">{{ hints }}</span>
        <button
          v-if="isRoom"
          type="button"
          class="go"
          :disabled="locked || !canCreateGroup()"
          data-group-create
          @click="createGroup"
        >CREATE ROOM · {{ roomCount }}</button>
        <button v-else-if="directAction" type="button" class="go" :disabled="locked" @click="act(current)">{{ directAction }}</button>
      </div>
    </footer>
  </section>
</template>

<style scoped>
.new-conversation {
  display: grid;
  grid-template-rows: 52px minmax(0, 1fr) 56px;
  min-width: 0;
  min-height: 0;
  overflow: hidden;
  overscroll-behavior: none;
  background: var(--surface-base);
}

/* ── top bar: title, the DIRECT / ROOM toggle, ESC · CLOSE ─────────────── */
.top {
  display: flex;
  gap: var(--s6);
  align-items: center;
  padding: 0 var(--s6);
  background: var(--surface-rail);
  border-bottom: 1px solid var(--line-hair);
}
.title {
  font: 600 15px/20px var(--font-sans);
  color: var(--text-primary);
}
.mode {
  display: flex;
  gap: 20px;
}
.mode button {
  padding: 6px 0;
  font: var(--type-label);
  letter-spacing: var(--track-label);
  color: var(--text-secondary);
}
.mode button[aria-pressed='true'] {
  color: var(--text-primary);
  box-shadow: inset 0 -1px 0 var(--text-primary);
}
.mode button:disabled {
  cursor: not-allowed;
}
.close {
  order: 3;
  margin-left: auto;
  font: var(--type-label);
  letter-spacing: var(--track-label);
  color: var(--text-secondary);
}
.lbl-m {
  display: none;
}

/* ── body: one centered 640 column (note 28) ───────────────────────────── */
.body {
  display: flex;
  justify-content: center;
  min-height: 0;
  padding: var(--s8) var(--s6) 0;
  overflow: auto;
}
.column {
  width: min(640px, 100%);
  min-width: 0;
  padding-bottom: var(--s6);
}

.label-block {
  display: block;
}
.label {
  display: block;
  margin-bottom: 6px;
  font: var(--type-label);
  letter-spacing: var(--track-label);
  color: var(--text-secondary);
}
.field {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
  align-items: center;
  min-height: 40px;
  padding: 6px 10px;
  background: var(--surface-base);
  border: 1px solid var(--line-edge);
  border-radius: var(--radius-input);
}
.field:focus-within {
  border-color: var(--text-secondary);
}
.bare {
  min-width: 0;
  padding: 0;
  font: 400 14px/20px var(--font-sans);
  color: var(--text-primary);
  caret-color: var(--accent-wire);
  background: none;
  border: 0;
  outline: 0;
}
.bare::placeholder {
  color: var(--text-meta);
}
.bare.grow,
.field.plain .bare {
  flex: 1 1 120px;
}
.gap {
  height: 14px;
}
.note {
  margin-top: 8px;
  font: var(--type-secondary);
  font-size: 12px;
  color: var(--text-secondary);
}

.chip {
  display: inline-flex;
  gap: 6px;
  align-items: center;
  height: 24px;
  padding: 0 4px 0 2px;
  background: var(--surface-raised);
  border: 1px solid var(--line-edge);
}
.chip-name {
  font-size: 12.5px;
  color: var(--text-primary);
}
.chip-x {
  padding: 0 3px;
  font: var(--type-meta);
  color: var(--text-secondary);
}
.chip-x:disabled {
  cursor: not-allowed;
}

.tile {
  display: flex;
  flex: none;
  align-items: center;
  justify-content: center;
  width: 28px;
  height: 28px;
  font: 400 10.5px/1 var(--font-mono);
  color: var(--text-bright);
  background: var(--surface-avatar);
}
.tile.s18 {
  width: 18px;
  height: 18px;
  font-size: 9px;
}
.tile.hash {
  font-size: 11px;
  color: var(--text-secondary);
  background: none;
  border: 1px solid var(--wave-rest);
}

/* ── the list ──────────────────────────────────────────────────────────── */
.list {
  margin-top: 18px;
  background: var(--surface-rail);
  border: 1px solid var(--line-hair);
}
.sec {
  display: flex;
  justify-content: space-between;
  padding: 18px 16px 6px;
}
.row ~ .sec {
  padding-top: 22px;
}
.sec-label {
  font: var(--type-label);
  letter-spacing: 0.16em;
  color: var(--text-secondary);
}
.sec-count {
  font: var(--type-label);
  color: var(--text-meta);
}
.sec-none {
  padding: 0 16px 16px;
  font: var(--type-secondary);
  color: var(--text-secondary);
}

.row {
  display: grid;
  grid-template-columns: 3px minmax(0, 1fr);
  width: 100%;
  text-align: left;
}
.row:hover:not(:disabled):not(.cursor) {
  background: var(--surface-raised);
}
.row:disabled {
  cursor: not-allowed;
}
.row .bar {
  background: transparent;
}
/* The copper bar marks the keyboard cursor and only that (note 30). */
.row.cursor {
  background: var(--surface-raised);
}
.row.cursor .bar {
  background: var(--accent-wire);
}
.cell {
  display: flex;
  gap: 12px;
  align-items: center;
  min-width: 0;
  padding: 10px 16px 10px 13px;
}
.who {
  display: flex;
  flex-direction: column;
  min-width: 0;
}
.name {
  overflow: hidden;
  font: var(--type-sender);
  color: var(--text-primary);
  text-overflow: ellipsis;
  white-space: nowrap;
}
.name mark {
  color: inherit;
  background: none;
  box-shadow: inset 0 -1px 0 var(--text-secondary);
}
.handle {
  margin-top: 1px;
  font: var(--type-meta);
  color: var(--text-secondary);
}
.sub {
  margin-top: 1px;
  font-size: 12px;
  color: var(--text-secondary);
}
.tail {
  flex: none;
  margin-left: auto;
  font: var(--type-label);
  font-size: 9.5px;
  letter-spacing: 0.1em;
  color: var(--text-secondary);
  white-space: nowrap;
}
.row.cursor .kb {
  letter-spacing: 0.12em;
  color: var(--text-primary);
}
.row.cursor .rest {
  display: none;
}

/* ROOM: the check is text.primary, never the accent (note 30). */
.check {
  display: flex;
  flex: none;
  align-items: center;
  justify-content: center;
  width: 16px;
  height: 16px;
  font-size: 11px;
  line-height: 1;
  border: 1px solid var(--wave-rest);
}
.check.on {
  color: var(--surface-base);
  background: var(--text-primary);
  border-color: var(--text-primary);
}

/* ── states ────────────────────────────────────────────────────────────── */
.error {
  display: flex;
  gap: var(--s3);
  align-items: baseline;
  justify-content: space-between;
  padding: var(--s3) var(--s4);
  margin-bottom: var(--s4);
  border: 1px solid var(--line-edge);
}
.error-text {
  font: var(--type-secondary);
  color: var(--signal-fault);
}
.retry {
  flex: none;
  font: var(--type-label);
  letter-spacing: var(--track-label);
  color: var(--text-primary);
}
.retry:disabled {
  color: var(--text-disabled);
  cursor: not-allowed;
}
.status {
  margin-top: var(--s3);
  font: var(--type-secondary);
  color: var(--text-meta);
}

.nomatch {
  padding: 22px 18px;
  margin-top: 18px;
  background: var(--surface-rail);
  border: 1px solid var(--line-hair);
}
.nm-head {
  font-size: 14px;
  color: var(--text-primary);
}
.nm-body {
  max-width: 52ch;
  margin-top: 6px;
  font: var(--type-secondary);
  color: var(--text-secondary);
}
.clear {
  padding: 8px 12px;
  margin-top: 14px;
  font: var(--type-label);
  letter-spacing: var(--track-label);
  color: var(--text-primary);
  background: var(--surface-base);
  border: 1px solid var(--line-edge);
}

/* ── footer: hints left, the one action right ──────────────────────────── */
.foot {
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 0 var(--s6);
  background: var(--surface-rail);
  border-top: 1px solid var(--line-hair);
}
.foot-in {
  display: flex;
  gap: var(--s4);
  align-items: center;
  width: min(640px, 100%);
}
.hints {
  font: var(--type-label);
  letter-spacing: 0.1em;
  color: var(--text-secondary);
}
.go {
  margin-left: auto;
  padding: 7px 14px;
  font: var(--type-label);
  letter-spacing: var(--track-label);
  color: var(--on-accent);
  background: var(--accent-wire);
}
.go:disabled {
  color: var(--text-disabled);
  background: none;
  border: 1px solid var(--line-edge);
  padding: 6px 13px;
  cursor: not-allowed;
}
.new-conversation :focus-visible {
  outline: 2px solid var(--text-primary);
  outline-offset: 2px;
}
.bare:focus-visible {
  outline: 0;
}

/* ── narrow, or a touch screen: a full-screen sheet, no keyboard hints ─── */
@media (max-width: 900px), (hover: none) {
  .row.cursor {
    background: none;
  }
  .row.cursor .bar {
    background: transparent;
  }
  .row.cursor .rest {
    display: inline;
  }
  .kb,
  .hints {
    display: none;
  }
}
@media (max-width: 900px) {
  .new-conversation {
    grid-template-rows: auto minmax(0, 1fr) auto;
  }
  /* The sheet's own top row: ‹ CANCEL left, the title centered. */
  .top {
    display: grid;
    grid-template-columns: 88px 1fr 88px;
    grid-template-areas: 'cancel title .' 'mode mode mode';
    gap: 0;
    padding: 0;
    border-bottom: 0;
  }
  .close {
    grid-area: cancel;
    order: 0;
    display: flex;
    align-items: center;
    height: 44px;
    padding-left: 14px;
    margin: 0;
    color: var(--text-primary);
  }
  .lbl-d {
    display: none;
  }
  .lbl-m {
    display: inline;
  }
  .title {
    grid-area: title;
    font-size: 15px;
    text-align: center;
  }
  .mode {
    grid-area: mode;
    justify-content: center;
    padding: 6px 0 0;
    background: var(--surface-base);
  }
  .body {
    display: block;
    padding: 12px 0 0;
    border-top: 0;
  }
  .column {
    width: 100%;
    padding: 0;
  }
  .label-block,
  .note,
  .error,
  .status {
    margin-right: 14px;
    margin-left: 14px;
  }
  .field {
    min-height: 44px;
  }
  .bare {
    font-size: 15px;
  }
  .list {
    margin-top: 12px;
    border-right: 0;
    border-left: 0;
  }
  .sec {
    padding: 16px 12px 6px;
  }
  .row .cell {
    box-sizing: border-box;
    height: 56px;
    padding-top: 0;
    padding-bottom: 0;
  }
  .nomatch {
    border-right: 0;
    border-left: 0;
  }
  .foot-direct {
    display: none;
  }
  .foot {
    padding: 10px 16px 22px;
    border-top: 1px solid var(--line-hair);
  }
  .foot-in {
    width: 100%;
  }
  .go {
    width: 100%;
    height: 48px;
    padding: 0;
    font-size: 11px;
  }
  .go:disabled {
    padding: 0;
  }
}
</style>
