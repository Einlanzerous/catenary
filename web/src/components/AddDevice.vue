<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted } from 'vue'
import { countdown, createAddDevice, type AddDeviceFlow } from '@/add-device'

/**
 * CANT-430 — the "Add a device" box: ACC-06 (idle, making), ACC-08 (link made),
 * ACC-09 (run out), ACC-10 (too many), ACC-11 (failed), and M-ACC-03 to -10 at
 * narrow widths. The logic, and every rule about the credential, is in
 * `@/add-device`. No filled button and no accent anywhere here (note 43).
 */
const props = defineProps<{ flow?: AddDeviceFlow }>()
const flow = props.flow ?? createAddDevice()
const view = flow.view

const made = computed(() => (view.phase.kind === 'made' ? view.phase : null))
/** Line-break opportunities every four characters, and no added spaces. */
const groups = computed(() => made.value?.token.match(/.{1,4}/g) ?? [])

const onVisible = () => flow.tick()
onMounted(() => document.addEventListener('visibilitychange', onVisible))
onBeforeUnmount(() => {
  document.removeEventListener('visibilitychange', onVisible)
  flow.dispose()
})
</script>

<template>
  <div class="add-device">
    <template v-if="made">
      <div class="made-head">
        <p class="title">Add a device</p>
        <span class="left">{{ countdown(view.left) }} LEFT</span>
      </div>
      <p class="text">
        On the new device, open Catenary and paste this link where it asks you to sign in. Opening it in a browser does
        nothing.
      </p>

      <div class="secret">
        <span class="label link-only">LINK</span>
        <div class="row">
          <div class="box link-only"><span class="value">{{ made.link }}</span></div>
          <button class="button" type="button" @click="flow.copy('link')">
            <span class="swap"><span :class="{ off: view.copied === 'link' }">COPY LINK</span><span :class="{ off: view.copied !== 'link' }">COPIED</span></span>
          </button>
        </div>
      </div>

      <div class="secret">
        <span class="label">OR TYPE IT · SERVER {{ made.host }} · TOKEN</span>
        <div class="row">
          <div class="box"><span class="value token"><template v-for="(g, i) in groups" :key="i">{{ g }}<wbr /></template></span></div>
          <button class="button" type="button" @click="flow.copy('token')">
            <span class="swap"><span :class="{ off: view.copied === 'token' }">COPY TOKEN</span><span :class="{ off: view.copied !== 'token' }">COPIED</span></span>
          </button>
        </div>
      </div>

      <div class="warning">
        <p>
          Anyone who has this can sign in as you until it’s used or runs out, so don’t post it in a chat. If you sign this
          device out first, it stops working.
        </p>
        <button class="button" type="button" @click="flow.hide">HIDE</button>
      </div>
    </template>

    <div v-else class="offer" aria-live="polite">
      <div class="words">
        <template v-if="view.phase.kind === 'ran-out'">
          <p class="title">That link has run out.</p>
          <p class="text">If your new device is in the list above, it worked. If not, make another.</p>
        </template>
        <template v-else-if="view.phase.kind === 'limited'">
          <p class="title">That’s a lot of links.</p>
          <p class="text">
            You can make another in <span class="wait">{{ countdown(view.left) }}</span>. The last one you made still works
            until it runs out.
          </p>
        </template>
        <template v-else-if="view.phase.kind === 'failed'">
          <p class="title">Couldn’t make a link.</p>
          <p class="text">
            The server didn’t answer. If you made a link earlier, it may have stopped working.
            <span v-if="view.phase.code" class="code">{{ view.phase.code }}</span>
          </p>
        </template>
        <template v-else>
          <p class="title">Add a device</p>
          <p class="text">Makes a link that signs one new device in to your account. It works once, and only for a short time.</p>
        </template>
      </div>
      <button class="button" type="button" :disabled="view.phase.kind === 'making' || view.phase.kind === 'limited'" @click="flow.make">
        <template v-if="view.phase.kind === 'making'">MAKING…</template>
        <template v-else-if="view.phase.kind === 'ran-out'">MAKE ANOTHER</template>
        <template v-else-if="view.phase.kind === 'failed'">RETRY</template>
        <template v-else>MAKE A LINK</template>
      </button>
    </div>
  </div>
</template>

<style scoped>
.add-device {
  padding: var(--s4) 18px;
  margin-top: var(--s4);
  background: var(--surface-rail);
  border: 1px solid var(--line-hair);
}
p {
  margin: 0;
}

.offer,
.warning {
  display: flex;
  gap: 20px;
  align-items: center;
}
.words,
.warning p {
  flex: 1;
  min-width: 0;
}
.title {
  font-size: 14px;
  color: var(--text-primary);
}
.text,
.warning p {
  font-size: 12.5px;
  line-height: 19px;
}
.text {
  margin-top: 4px;
  color: var(--text-secondary);
}
.wait {
  color: var(--text-primary);
  font-variant-numeric: tabular-nums;
}
.code {
  font: var(--type-meta);
}

/* Not `.head`: App.vue indents that class below 900px. */
.made-head {
  display: flex;
  gap: var(--s3);
  align-items: baseline;
  justify-content: space-between;
}
.left {
  font: var(--type-meta);
  letter-spacing: 0.08em;
  color: var(--text-primary);
  font-variant-numeric: tabular-nums;
}

.secret {
  margin-top: 14px;
}
.label {
  display: block;
  margin-bottom: 6px;
  font: var(--type-label);
  font-size: 9.5px;
  letter-spacing: 0.14em;
  color: var(--text-secondary);
}
.row {
  display: flex;
  gap: var(--s2);
  align-items: stretch;
}
.box {
  display: flex;
  flex: 1;
  align-items: center;
  min-width: 0;
  min-height: 34px;
  padding: 0 10px;
  background: var(--surface-base);
  border: 1px solid var(--line-edge);
  border-radius: var(--radius-input);
}
.value {
  min-width: 0;
  overflow: hidden;
  font: var(--type-meta);
  font-size: 12px;
  color: var(--text-primary);
  text-overflow: ellipsis;
  white-space: nowrap;
  user-select: all;
}
/* The token is for typing from the screen: it wraps, and is never cut off. */
.value.token {
  white-space: normal;
}

.warning {
  padding-top: var(--s3);
  margin-top: 14px;
  color: var(--text-primary);
  border-top: 1px solid var(--line-hair);
}

.button {
  flex: none;
  padding: 6px 10px;
  font: var(--type-label);
  letter-spacing: var(--track-label);
  color: var(--text-primary);
  background: var(--surface-base);
  border: 1px solid var(--line-edge);
}
.button:disabled {
  color: var(--text-secondary);
  border-style: dashed;
  cursor: default;
}

/* COPY and COPIED share one cell, so the button keeps its width (note 44). */
.swap {
  display: inline-grid;
}
.swap > span {
  grid-area: 1 / 1;
}
.off {
  visibility: hidden;
}

/* Narrow (M-ACC): full-width 48px buttons, COPY LINK first and the link itself
 * not shown, and the token above its button. */
@media (max-width: 900px) {
  .add-device {
    padding: var(--s4);
  }
  .offer,
  .warning,
  .row {
    flex-direction: column;
    gap: var(--s3);
    align-items: stretch;
  }
  .row {
    gap: var(--s2);
  }
  .link-only {
    display: none;
  }
  .box {
    padding: 10px var(--s3);
  }
  .value {
    font-size: 12.5px;
    line-height: 19px;
  }
  .button {
    width: 100%;
    min-height: 48px;
  }
}
</style>
