<script setup lang="ts">
import { computed } from 'vue'
import { loadDevices } from '@/account'
import { acknowledgeDevices, deviceNotice, noticeText } from '@/device-notice'
import { openAccount, state } from '@/store'

/** CANT-430 — ACC-13 and M-ACC-11. Not an alarm: raised surface, no colour, and
 *  it stays until dismissed or the devices are opened (note 47). */
const emit = defineEmits<{ reveal: [] }>()
const text = computed(() => noticeText(deviceNotice.pending, deviceNotice.devices))

function seeDevices() {
  // The view reads the list as it mounts; one already open has to be told to.
  const open = state.view === 'account'
  openAccount()
  if (open) void loadDevices()
  emit('reveal')
}

function dismiss() {
  acknowledgeDevices(state.me, deviceNotice.pending.map((d) => d.id))
}
</script>

<template>
  <div v-if="deviceNotice.pending.length" class="device-notice" role="status">
    <span class="text">{{ text }}</span>
    <span class="actions">
      <button class="see" type="button" @click="seeDevices">SEE DEVICES</button>
      <button class="dismiss" type="button" @click="dismiss">DISMISS</button>
    </span>
  </div>
</template>

<style scoped>
.device-notice {
  display: flex;
  gap: var(--s4);
  align-items: center;
  min-width: 0;
  min-height: 44px;
  padding: var(--s2) var(--s6);
  background: var(--surface-raised);
  border-bottom: 1px solid var(--line-edge);
}
.text {
  min-width: 0;
  font-size: 13px;
  line-height: 19px;
  color: var(--text-primary);
  overflow-wrap: anywhere;
}
.actions {
  display: flex;
  flex: none;
  gap: 18px;
  margin-left: auto;
}
button {
  padding: 4px 0;
  font: var(--type-label);
  letter-spacing: var(--track-label);
}
.see {
  color: var(--text-primary);
}
.dismiss {
  color: var(--text-secondary);
}

@media (max-width: 900px) {
  .device-notice {
    display: block;
    padding: var(--s3) var(--s4) var(--s1);
  }
  .actions {
    gap: var(--s6);
  }
  button {
    min-height: 44px;
  }
}
</style>
