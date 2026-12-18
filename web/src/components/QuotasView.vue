<script setup lang="ts">
import { computed, onMounted, ref, watch } from 'vue'
import { api, formatResetCountdown, formatTokens } from '../api'
import { offloadLine } from '../offload'
import { severityColour } from '../severity'
import type { AgentHealth, ModelInfo, OffloadWindows, PoolStatus, WindowStatus } from '../types'

const props = defineProps<{
  quotas: PoolStatus[]
  agents: AgentHealth[]
  models: ModelInfo[]
}>()

const offload = ref<OffloadWindows | undefined>()
const offloadText = computed(() => offloadLine(offload.value, props.quotas))

// Quotas can change again before a request returns; only the newest request
// may set the readout, so a slow early response cannot overwrite a later one.
let offloadRequest = 0
async function loadOffload() {
  const request = ++offloadRequest
  let next: OffloadWindows | undefined
  try {
    next = await api.quotaOffload()
  } catch {
    // The readout is supplementary: leave it hidden if it cannot be loaded.
    next = undefined
  }
  if (request === offloadRequest) offload.value = next
}
onMounted(loadOffload)
// The parent replaces quotas whenever usage changes, so refresh alongside it.
watch(() => props.quotas, loadOffload)

const emit = defineEmits<{
  refresh: []
  notify: [text: string, kind?: 'info' | 'error']
}>()

const probing = ref(false)
const calibrating = ref(false)
const calibratablePools = computed(() => props.quotas.filter((ps) => ps.pool.plan_type === 'sub_5h_7d'))
const calPool = ref('')
watch(
  calibratablePools,
  (list) => {
    if (!list.some((ps) => ps.pool.id === calPool.value)) {
      calPool.value = list[0]?.pool.id || ''
    }
  },
  { immediate: true },
)
const calWindow = ref('5h')
const calResetsIn = ref('3h15m')

async function runProbe() {
  probing.value = true
  try {
    await api.probeQuotas()
    emit('notify', 'Probed live CLI logs and local llama-server telemetry')
    emit('refresh')
  } catch (err) {
    emit('notify', (err as Error).message, 'error')
  } finally {
    probing.value = false
  }
}

async function calibrate() {
  const pool = calPool.value
  const resetsIn = calResetsIn.value.trim()
  if (!pool || !resetsIn || calibrating.value) return
  calibrating.value = true
  try {
    await api.calibrateQuota(pool, calWindow.value, resetsIn)
    emit('notify', `Calibrated ${pool} (${calWindow.value}) reset in ${resetsIn}`)
    emit('refresh')
  } catch (err) {
    emit('notify', (err as Error).message, 'error')
  } finally {
    calibrating.value = false
  }
}

function parseMeta(raw?: string): Record<string, unknown> {
  if (!raw) return {}
  try {
    const parsed = JSON.parse(raw)
    return parsed && typeof parsed === 'object' ? (parsed as Record<string, unknown>) : {}
  } catch {
    return {}
  }
}

function clampPct(pct: number): number {
  return Math.max(0, Math.min(100, pct))
}

function orderedWindows(ps: PoolStatus): WindowStatus[] {
  const order = ['5h', '7d', 'shared', 'local', '24h']
  return order.filter((k) => ps.windows[k]).map((k) => ps.windows[k])
}
</script>

<template>
  <div class="quota-page">
    <div class="toolbar">
      <strong>Subscription Quota Pools &amp; Local Telemetry</strong>
      <button class="primary" :disabled="probing" @click="runProbe">
        {{ probing ? 'Probing…' : 'Probe Live Quotas' }}
      </button>
    </div>

    <p v-if="offloadText" class="offload-line">
      <span class="badge green">Local offload</span>
      <span class="mono">{{ offloadText }}</span>
    </p>

    <div class="pool-grid">
      <section v-for="ps in quotas" :key="ps.pool.id" class="card pool-card">
        <div class="pool-head">
          <div>
            <strong>{{ ps.pool.display_name }}</strong>
            <div class="muted mono" style="font-size: 12px">{{ ps.pool.id }} · {{ ps.pool.provider }}</div>
          </div>
          <span class="badge">{{ ps.pool.plan_type }}</span>
        </div>

        <div v-for="w in orderedWindows(ps)" :key="w.window_kind" class="win-block">
          <div class="win-row">
            <span class="mono"><strong>{{ w.window_kind }}</strong></span>
            <span class="badge" :class="w.source === 'cli_live' || w.source === 'local_probe' ? 'green' : ''">
              {{ w.source }}
            </span>
          </div>

          <div class="win-stats mono">
            <span>{{ formatTokens(w.usage.total_tokens) }} tok</span>
            <span v-if="w.utilization_pct !== undefined">{{ w.utilization_pct.toFixed(1) }}%</span>
            <span v-if="ps.pool.plan_type !== 'sub_shared' && w.resets_in_sec">
              resets in {{ formatResetCountdown(w.resets_in_sec) }}
            </span>
          </div>

          <div v-if="w.utilization_pct !== undefined" class="progress-track">
            <div
              class="progress-fill"
              :style="{ width: `${clampPct(w.utilization_pct)}%`, background: severityColour(w.utilization_pct) }"
            />
          </div>

          <div v-if="ps.pool.plan_type === 'local' && parseMeta(w.raw_meta_json).n_ctx" class="muted mono" style="font-size: 11px">
            ctx: {{ parseMeta(w.raw_meta_json).n_ctx }} · slots: {{ parseMeta(w.raw_meta_json).active_slots }}/{{ parseMeta(w.raw_meta_json).total_slots }}
          </div>
        </div>
      </section>
    </div>

    <div class="bottom-grid">
      <section class="card">
        <strong>CLI Agent Health</strong>
        <div class="list-rows">
          <div v-for="a in agents" :key="a.agent_id" class="list-row">
            <div class="row-main">
              <strong class="mono">{{ a.agent_id }}</strong>
              <div class="muted mono row-sub" :title="a.binary">{{ a.binary }}</div>
            </div>
            <div class="row-badges">
              <span class="badge">{{ a.pool }}</span>
              <span class="badge" :class="a.installed && !a.error ? 'green' : 'red'" :title="a.error || undefined">
                {{ a.installed ? (a.error ? 'unhealthy' : 'installed') : 'missing' }}
              </span>
            </div>
          </div>
        </div>
      </section>

      <section class="card">
        <strong>Delegatable Models &amp; Manual Calibration</strong>
        <div class="list-rows" style="margin-bottom: 14px">
          <div v-for="m in models" :key="m.alias" class="list-row">
            <div class="row-main">
              <strong class="mono">{{ m.alias }}</strong>
              <div class="muted mono row-sub">{{ m.base_url }}</div>
            </div>
            <div class="row-badges">
              <span class="badge primary">{{ m.kind }}</span>
            </div>
          </div>
        </div>

        <form v-if="calibratablePools.length" class="cal-form" @submit.prevent="calibrate">
          <select v-model="calPool" aria-label="Quota pool">
            <option v-for="ps in calibratablePools" :key="ps.pool.id" :value="ps.pool.id">{{ ps.pool.id }}</option>
          </select>
          <select v-model="calWindow" aria-label="Window">
            <option value="5h">5h</option>
            <option value="7d">7d</option>
          </select>
          <input v-model="calResetsIn" aria-label="Resets in" placeholder="e.g. 3h15m" required style="width: 96px" />
          <button type="submit" :disabled="calibrating || !calPool || !calResetsIn.trim()" style="white-space: nowrap">
            {{ calibrating ? 'Saving…' : 'Calibrate Reset' }}
          </button>
        </form>
      </section>
    </div>
  </div>
</template>

<style scoped>
.offload-line {
  display: flex;
  align-items: center;
  gap: 10px;
  margin: 0;
  font-size: 13px;
}
.quota-page {
  display: flex;
  flex-direction: column;
  gap: 14px;
}
.toolbar {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
  justify-content: space-between;
  align-items: center;
}
.pool-grid {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 12px;
}
.pool-card {
  display: flex;
  flex-direction: column;
  gap: 10px;
}
.pool-head {
  display: flex;
  justify-content: space-between;
  align-items: flex-start;
}
.win-block {
  background: var(--bg);
  border: 1px solid var(--border);
  border-radius: 8px;
  padding: 8px 10px;
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.win-row, .win-stats {
  display: flex;
  justify-content: space-between;
  align-items: center;
  font-size: 12px;
}
.bottom-grid {
  display: grid;
  grid-template-columns: minmax(0, 1fr) minmax(0, 1fr);
  gap: 14px;
}
.list-rows {
  display: flex;
  flex-direction: column;
  gap: 8px;
  margin-top: 10px;
}
.list-row {
  display: flex;
  justify-content: space-between;
  align-items: center;
  gap: 12px;
  padding: 8px 10px;
  border-radius: 6px;
  background: var(--bg);
  border: 1px solid var(--border);
}
.row-main {
  min-width: 0;
  flex: 1;
}
.row-sub {
  font-size: 11px;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.row-badges {
  display: flex;
  align-items: center;
  gap: 6px;
  flex-shrink: 0;
  white-space: nowrap;
}
.cal-form {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 6px;
}
@media (max-width: 700px) {
  .pool-grid,
  .bottom-grid {
    grid-template-columns: minmax(0, 1fr);
  }
}
</style>
