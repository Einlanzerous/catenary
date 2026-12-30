<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import {
  accountState,
  beginReenroll,
  checkExistingCredential,
  loadDevices,
  login,
  renameDevice,
  revokeDevice,
  revokeOtherDevices,
} from '@/account'
import { acknowledgeDevices } from '@/device-notice'
import { addedFromLine, isUnused, metaLine } from '@/devices'
import { isPlainEnter } from '@/lib/ime'
import { closeAccount, state, user } from '@/store'
import type { Device } from '@/wire/generated'
import AddDevice from './AddDevice.vue'

/**
 * CANT-38 — log in (enroll) and name the device; CANT-396 — the devices view,
 * to the canvas's section 11 (ACC-01 to ACC-05). The logic lives in
 * `@/account` and the row text in `@/devices`; this is the rendering and the
 * fields a person types into.
 */

const token = ref('')
const deviceName = ref('')
const canSubmit = computed(() => token.value.trim() !== '' && deviceName.value.trim() !== '' && !accountState.busy)

async function submit() {
  if (!canSubmit.value) return
  const ok = await login(token.value.trim(), deviceName.value.trim())
  if (ok) {
    token.value = ''
    deviceName.value = ''
  }
}

/** Oldest first, as `GET /devices` already serves them (CANT-117) — nothing
 *  reorders here. Live devices are the list; a revoked one stays below it as
 *  history, because the schema keeps it (`revoked_at` is never deleted). */
const live = computed<Device[]>(() => accountState.devices.filter((d) => d.revokedAt === undefined))
const revoked = computed<Device[]>(() => accountState.devices.filter((d) => d.revokedAt !== undefined))
const isThis = (d: Device) => d.id === accountState.deviceId

/** Derived from the list, never stored: what "sign out everywhere else" hits. */
const others = computed(() => live.value.filter((d) => !isThis(d)).length)
const onlyThis = computed(() => live.value.length > 0 && others.value === 0)

// Opening the devices is being told (CANT-430): every list read while this view
// is on screen settles the new-device notice for what it shows.
watch(
  () => accountState.devices,
  (devices) => {
    if (accountState.mode !== 'sessions' || document.visibilityState !== 'visible') return
    acknowledgeDevices(state.me, devices.map((d) => d.id))
  },
)

/** One clock for the render: a stale flag and a last-seen word must agree. */
const now = ref(new Date())

const me = computed(() => user(state.me))

// ── inline rename (ACC-02) and in-row confirm (ACC-03) ───────────────────────
const renamingId = ref<string | null>(null)
const renameText = ref('')
const confirmingId = ref<string | null>(null)

const vFocus = {
  mounted(el: HTMLInputElement) {
    // The caret lands after the name, as ACC-02 draws it; the name is not selected.
    el.focus()
    el.setSelectionRange(el.value.length, el.value.length)
  },
}

function startRename(d: Device) {
  confirmingId.value = null
  renamingId.value = d.id
  renameText.value = d.name
}

function cancelRename() {
  renamingId.value = null
}

async function saveRename() {
  const id = renamingId.value
  const name = renameText.value.trim()
  if (id === null || name === '' || accountState.busy) return
  const current = accountState.devices.find((d) => d.id === id)?.name
  renamingId.value = null
  if (name === current) return
  await renameDevice(id, name)
}

/** Enter saves, but not the Enter that commits an IME composition: that one
 *  would save half-composed text (every Enter-submit goes through `isPlainEnter`). */
function onRenameEnter(e: KeyboardEvent) {
  if (!isPlainEnter(e)) return
  e.preventDefault()
  void saveRename()
}

function askRevoke(d: Device) {
  renamingId.value = null
  confirmingId.value = d.id
}

async function confirmRevoke(d: Device) {
  confirmingId.value = null
  await revokeDevice(d.id)
}

async function signOutOthers() {
  confirmingId.value = null
  renamingId.value = null
  await revokeOtherDevices()
}

/** Esc closes the view, unless it has something of its own to cancel first. */
function onKey(e: KeyboardEvent) {
  if (e.key !== 'Escape' || accountState.mode !== 'sessions') return
  if (renamingId.value !== null) return cancelRename()
  if (confirmingId.value !== null) {
    confirmingId.value = null
    return
  }
  closeAccount()
}

// Never runs during smoke.ts's SSR render (onMounted does not fire under
// renderToString), so the app's first paint is always the honest default —
// the login form — and the real check happens once this mounts for real.
onMounted(() => {
  window.addEventListener('keydown', onKey)
  void checkExistingCredential()
})
onBeforeUnmount(() => window.removeEventListener('keydown', onKey))

</script>

<template>
  <section class="account" :class="{ wide: accountState.mode === 'sessions' }">
    <template v-if="accountState.mode === 'login'">
      <header class="head">
        <h1 class="title">SIGN IN</h1>
        <p class="lede">
          Enter the enrollment token you were given, and name this device — a revocation list only helps if
          the rows say which phone they are.
        </p>
      </header>

      <form class="form" @submit.prevent="submit">
        <label class="field">
          <span class="label">ENROLLMENT TOKEN</span>
          <input
            v-model="token"
            class="input"
            type="text"
            autocomplete="one-time-code"
            spellcheck="false"
            placeholder="paste the token you were sent"
          />
        </label>

        <label class="field">
          <span class="label">DEVICE NAME</span>
          <input
            v-model="deviceName"
            class="input"
            type="text"
            autocomplete="off"
            placeholder="e.g. Rosa's Pixel"
          />
        </label>

        <p v-if="accountState.error" class="error" role="alert">{{ accountState.error }}</p>

        <button class="primary" type="submit" :disabled="!canSubmit">
          {{ accountState.busy ? 'ENROLLING…' : 'ENROLL DEVICE' }}
        </button>
      </form>
    </template>

    <template v-else>
      <header class="topbar">
        <h1 class="topbar-title">Account</h1>
        <span class="topbar-label">DEVICES</span>
        <button class="text-button close" type="button" @click="closeAccount">ESC · CLOSE</button>
      </header>

      <div class="body">
        <div v-if="me" class="who">
          <span class="tile">{{ me.initials }}</span>
          <h2 class="who-name">{{ me.name }}</h2>
        </div>

        <div v-if="accountState.terminal.kind === 'credential'" class="terminal-banner">
          <span class="text">This device's credential is no longer valid — nothing here will refresh until you re-enroll.</span>
          <button class="ghost" @click="beginReenroll">RE-ENROLL</button>
        </div>

        <p v-if="accountState.sessionError" class="error" role="alert">{{ accountState.sessionError }}</p>
        <p v-if="accountState.actionError" class="error" role="alert">{{ accountState.actionError }}</p>

        <div class="section-head">
          <h2 class="section-label">SIGNED-IN DEVICES</h2>
          <span v-if="!accountState.error && accountState.devices.length" class="section-count">{{ live.length }}</span>
        </div>

        <!-- ACC-05: load failed. Says what happened and that nothing changed. -->
        <div v-if="accountState.error" class="panel failed" role="alert">
          <p class="failed-title">Couldn’t load your devices.</p>
          <p class="failed-text">
            {{ accountState.error }}
            <span v-if="accountState.errorCode" class="code">{{ accountState.errorCode }}</span>
          </p>
          <button class="outline" type="button" :disabled="accountState.busy" @click="loadDevices">RETRY</button>
        </div>

        <!-- ACC-05: loading. Skeleton rows, not a spinner. -->
        <div v-else-if="accountState.busy && !accountState.devices.length" class="panel" aria-busy="true">
          <div class="skeleton-row"><i class="shimmer" style="width: 140px; height: 12px" /><i class="shimmer" style="width: 230px; height: 9px" /></div>
          <div class="skeleton-row"><i class="shimmer" style="width: 90px; height: 12px" /><i class="shimmer" style="width: 180px; height: 9px" /></div>
        </div>

        <div v-else class="panel">
          <p v-if="!accountState.devices.length" class="empty">No devices on this account yet.</p>

          <ul v-else class="devices">
            <li
              v-for="d in [...live, ...revoked]"
              :key="d.id"
              class="device"
              :class="{ current: isThis(d) && !d.revokedAt, asking: confirmingId === d.id, ended: d.revokedAt }"
              :data-device-id="d.id"
            >
              <span class="bar" aria-hidden="true" />

              <div class="main">
                <div class="top">
                  <!-- ACC-02: the name becomes the field in place. -->
                  <input
                    v-if="renamingId === d.id"
                    v-model="renameText"
                    v-focus
                    class="rename"
                    type="text"
                    autocomplete="off"
                    spellcheck="false"
                    aria-label="Device name"
                    maxlength="128"
                    @keydown.enter="onRenameEnter"
                    @keydown.esc.stop.prevent="cancelRename"
                  />
                  <span v-else class="name">{{ d.name }}</span>
                  <span v-if="isThis(d) && !d.revokedAt" class="this-device">THIS DEVICE</span>
                </div>
                <div class="meta">
                  {{ metaLine(d, { now, isThis: isThis(d) }) }}
                  <template v-if="!d.revokedAt && !isThis(d) && isUnused(d, now)">
                    · <span class="unused">UNUSED 30+ DAYS</span>
                  </template>
                </div>
                <div v-if="addedFromLine(d, accountState.devices)" class="meta added">
                  {{ addedFromLine(d, accountState.devices) }}
                </div>
              </div>

              <div v-if="renamingId === d.id" class="actions">
                <span class="hint">⏎ SAVE · ESC CANCEL</span>
              </div>
              <div v-else-if="!d.revokedAt && confirmingId !== d.id" class="actions">
                <button class="text-button" type="button" :disabled="accountState.busy" @click="startRename(d)">RENAME</button>
                <button class="text-button" type="button" :disabled="accountState.busy" @click="askRevoke(d)">
                  {{ isThis(d) ? 'SIGN OUT' : 'REVOKE' }}
                </button>
              </div>

              <!-- ACC-03: no dialog. The row lifts and asks. -->
              <div v-if="confirmingId === d.id" class="confirm">
                <span class="confirm-text">
                  <template v-if="isThis(d)">Sign out this browser? It has to be enrolled again to come back.</template>
                  <template v-else>Revoke “{{ d.name }}”? It’s signed out at once and has to be enrolled again to come back.</template>
                </span>
                <span class="confirm-actions">
                  <button class="outline" type="button" @click="confirmingId = null">CANCEL</button>
                  <button class="filled" type="button" :disabled="accountState.busy" @click="confirmRevoke(d)">
                    {{ isThis(d) ? 'SIGN OUT' : 'REVOKE' }}
                  </button>
                </span>
              </div>
            </li>
          </ul>

          <!-- ACC-04: empty state is one sentence, inside the list. -->
          <p v-if="onlyThis" class="empty inside">No other devices. Anything you sign in on shows up here.</p>
        </div>

        <!-- Add a device (CANT-430): the control when the server offers it, ACC-07's
             sentence when it does not, and neither until a read has said which. -->
        <AddDevice v-if="accountState.canAddDevice" />
        <p v-else-if="accountState.devices.length" class="add-hint">
          Ask whoever runs this server for a new enrollment token, and paste it on the new device.
        </p>

        <div v-if="others > 0" class="bulk">
          <button class="outline" type="button" :disabled="accountState.busy" @click="signOutOthers">SIGN OUT EVERYWHERE ELSE</button>
          <span class="bulk-text">Revokes the {{ others }} other {{ others === 1 ? 'device' : 'devices' }}. This one stays signed in.</span>
        </div>
      </div>
    </template>
  </section>
</template>

<style scoped>
.account {
  display: block;
  max-width: 480px;
  min-width: 0;
  padding: var(--s8) var(--s6);
  overflow: auto;
  overscroll-behavior: none;
  background: var(--surface-base);
}

/* ONE MEASURE PER PAGE: the signed-in view is 760px wide, set here once on the
 * body, and every panel, heading and sentence inside it takes that width. The
 * top bar is the pane's own chrome and runs the full pane, as the canvas draws. */
.account.wide {
  display: grid;
  grid-template-rows: 52px 1fr;
  max-width: none;
  padding: 0;
}

.head {
  margin-bottom: var(--s6);
}

.title {
  font: var(--type-title);
  color: var(--text-primary);
}

.lede {
  margin-top: var(--s2);
  font: var(--type-secondary);
  color: var(--text-secondary);
}

.form {
  display: grid;
  gap: var(--s4);
}

.field {
  display: grid;
  gap: var(--s1);
}

.field .label {
  font: var(--type-label);
  letter-spacing: var(--track-label);
  color: var(--text-meta);
}

.input {
  height: 38px;
  padding: 0 12px;
  font: var(--type-body);
  color: var(--text-primary);
  background: var(--surface-rail);
  border: 1px solid var(--line-edge);
  border-radius: var(--radius-input);
  outline: none;
}
.input:focus {
  border-color: var(--accent-wire);
}
.input:focus-visible {
  outline: 2px solid var(--text-primary);
  outline-offset: 2px;
}

.error {
  margin-bottom: var(--s3);
  font: var(--type-secondary);
  color: var(--signal-fault);
}

.primary {
  justify-self: start;
  padding: 8px 16px;
  font: var(--type-label);
  letter-spacing: var(--track-label);
  color: var(--on-accent);
  background: var(--accent-wire);
  border-radius: var(--radius-input);
}
.primary:disabled {
  color: var(--text-disabled);
  background: var(--surface-raised);
  cursor: not-allowed;
}

/* ── the top bar ───────────────────────────────────────────── */
.topbar {
  display: flex;
  gap: 14px;
  align-items: center;
  padding: 0 var(--s6);
  background: var(--surface-rail);
  border-bottom: 1px solid var(--line-hair);
}
.topbar-title {
  font-size: 15px;
  font-weight: 600;
  color: var(--text-primary);
}
.topbar-label {
  font: var(--type-meta);
  font-size: 10.5px;
  letter-spacing: 0.08em;
  color: var(--text-meta);
}
.close {
  margin-left: auto;
}

.body {
  width: min(100%, 760px);
  min-width: 0;
  padding: 36px var(--s6) var(--s8);
  margin: 0 auto;
  overflow: auto;
  overscroll-behavior: none;
}

/* ── the person ────────────────────────────────────────────── */
.who {
  display: flex;
  gap: var(--s4);
  align-items: center;
  padding-bottom: var(--s6);
  border-bottom: 1px solid var(--line-hair);
}
.tile {
  display: flex;
  flex: none;
  align-items: center;
  justify-content: center;
  width: 48px;
  height: 48px;
  font: var(--type-meta);
  font-size: 10.5px;
  color: var(--text-bright);
  background: var(--surface-avatar);
}
.who-name {
  font-size: 18px;
  font-weight: 500;
  color: var(--text-primary);
}

.terminal-banner {
  display: flex;
  gap: var(--s3);
  align-items: center;
  padding: var(--s3) var(--s4);
  margin-top: var(--s6);
  background: var(--accent-wash);
  border: 1px solid var(--accent-rule);
}
.terminal-banner .text {
  font: var(--type-secondary);
  color: var(--text-primary);
}
.terminal-banner .ghost {
  flex: none;
  margin-left: auto;
  font: var(--type-label);
  letter-spacing: var(--track-label);
  color: var(--accent-wire);
}

/* ── the list ──────────────────────────────────────────────── */
.section-head {
  display: flex;
  align-items: baseline;
  justify-content: space-between;
  margin: 28px 0 10px;
}
.section-label {
  font: var(--type-label);
  letter-spacing: 0.16em;
  color: var(--text-secondary);
}
.section-count {
  font: var(--type-label);
  color: var(--text-meta);
}

.panel {
  background: var(--surface-rail);
  border: 1px solid var(--line-hair);
}

.empty {
  padding: var(--s4) 20px;
  font: var(--type-secondary);
  color: var(--text-secondary);
}
.empty.inside {
  border-top: 1px solid var(--line-faint);
}

.devices {
  padding: 0;
  margin: 0;
  list-style: none;
}

.body :where(h1, h2, p) {
  margin: 0;
}

.device {
  display: grid;
  grid-template-columns: 3px minmax(0, 1fr) auto;
  border-top: 1px solid var(--line-faint);
}
.device:first-child {
  border-top: 0;
}
.device.asking {
  background: var(--surface-raised);
}
.device .bar {
  background: transparent;
}
/* THIS DEVICE gets the bar: the same 3px copper as the active conversation. */
.device.current .bar {
  background: var(--accent-wire);
}

.device .main {
  min-width: 0;
  padding: 14px 0 14px 17px;
}
.device .top {
  display: flex;
  flex-wrap: wrap;
  gap: 10px;
  align-items: center;
}
.device .name {
  min-width: 0;
  overflow: hidden;
  font-size: 14px;
  font-weight: 600;
  color: var(--text-primary);
  text-overflow: ellipsis;
  white-space: nowrap;
}
.device .meta.added {
  margin-top: 3px;
}
.device.ended .name {
  font-weight: 400;
  color: var(--text-secondary);
}
.device .meta {
  margin-top: 4px;
  font: var(--type-meta);
  font-size: 10.5px;
  letter-spacing: 0.06em;
  color: var(--text-secondary);
  overflow-wrap: anywhere;
}
/* Stale is flagged, not hidden: text.primary, no colour alarm. */
.unused {
  color: var(--text-primary);
}

.this-device {
  padding: 1px 5px;
  font: var(--type-label);
  font-size: 9.5px;
  letter-spacing: 0.12em;
  color: var(--accent-wire);
  border: 1px solid var(--accent-wire);
}

.rename {
  min-width: min(220px, 100%);
  height: 30px;
  padding: 0 8px;
  font-size: 14px;
  color: var(--text-primary);
  background: var(--surface-base);
  border: 1px solid var(--text-secondary);
  border-radius: var(--radius-input);
  outline: none;
  caret-color: var(--accent-wire);
}
.rename:focus-visible {
  outline: 1px solid var(--text-primary);
  outline-offset: 1px;
}

.actions {
  display: flex;
  gap: 18px;
  align-items: center;
  padding: 0 18px;
}
.hint {
  font: var(--type-label);
  letter-spacing: 0.1em;
  color: var(--text-secondary);
}

.text-button {
  padding: 4px 0;
  font: var(--type-label);
  letter-spacing: var(--track-label);
  color: var(--text-secondary);
}
.text-button:hover:not(:disabled) {
  color: var(--text-primary);
}
.text-button:disabled {
  color: var(--text-disabled);
  cursor: not-allowed;
}

.confirm {
  display: flex;
  grid-column: 2 / -1;
  gap: 14px;
  align-items: center;
  padding: 12px 18px 14px 17px;
  border-top: 1px solid var(--line-hair);
}
.confirm-text {
  font-size: 13.5px;
  line-height: 20px;
  color: var(--text-primary);
}
.confirm-actions {
  display: flex;
  flex: none;
  gap: var(--s2);
  margin-left: auto;
}

/* The two button forms. Destructive is the one filled text.primary button on
 * screen, and it is not red: signal.fault is reserved for a failed send. */
.outline,
.filled {
  padding: 6px 10px;
  font: var(--type-label);
  letter-spacing: var(--track-label);
}
.outline {
  color: var(--text-primary);
  background: var(--surface-base);
  border: 1px solid var(--line-edge);
}
.filled {
  color: var(--surface-base);
  background: var(--text-primary);
}
.outline:disabled,
.filled:disabled {
  color: var(--text-disabled);
  cursor: not-allowed;
}
.filled:disabled {
  background: var(--surface-raised);
}

/* ── load failed and loading (ACC-05) ──────────────────────── */
.failed {
  padding: 18px 20px;
}
.failed-title {
  font-size: 14px;
  color: var(--text-primary);
}
.failed-text {
  margin: 4px 0 var(--s3);
  font: var(--type-secondary);
  line-height: 19px;
  color: var(--text-secondary);
}
.code {
  font: var(--type-meta);
}

.skeleton-row {
  display: grid;
  gap: 9px;
  padding: 16px 20px;
  border-top: 1px solid var(--line-faint);
}
.skeleton-row:first-child {
  border-top: 0;
}
.shimmer {
  display: block;
  background: var(--line-edge);
  animation: shimmer 1.6s ease-in-out infinite;
}
@keyframes shimmer {
  0% {
    opacity: 0.35;
  }
  50% {
    opacity: 0.85;
  }
  100% {
    opacity: 0.35;
  }
}
@media (prefers-reduced-motion: reduce) {
  .shimmer {
    animation: none;
    opacity: 0.6;
  }
}

/* ── add a device, and the one bulk action ─────────────────── */
.body .add-hint {
  margin-top: var(--s4);
  font-size: 12.5px;
  line-height: 19px;
  color: var(--text-secondary);
}

.bulk {
  display: flex;
  flex-wrap: wrap;
  gap: var(--s3);
  align-items: center;
  padding-top: 18px;
  margin-top: 28px;
  border-top: 1px solid var(--line-hair);
}
.bulk-text {
  font: var(--type-secondary);
  color: var(--text-secondary);
}

@media (max-width: 900px) {
  .account {
    max-width: none;
    padding: var(--s6) var(--s4);
  }
  .account.wide {
    padding: 0;
  }
  .body {
    padding: var(--s6) var(--s4);
  }
  .topbar {
    padding-left: 64px; /* clear the fixed back-to-rail button */
  }
}

/* Two text buttons do not fit beside a name at phone width: they drop under it. */
@media (max-width: 640px) {
  .device {
    grid-template-columns: 3px minmax(0, 1fr);
  }
  .actions {
    grid-column: 2;
    padding: 0 0 12px 17px;
  }
  .confirm {
    flex-wrap: wrap;
  }
}
</style>
