<script setup lang="ts">
import { ref } from 'vue'
import { api, formatResetCountdown, formatTokens } from '../api'
import type { AgentHealth, ModelInfo, PoolStatus, WindowStatus } from '../types'

defineProps<{
  quotas: PoolStatus[]
  agents: AgentHealth[]
  models: ModelInfo[]
}>()

const emit = defineEmits<{
  refresh: []
  notify: [text: string, kind?: 'info' | 'error']
}>()

const probing = ref(false)
const calPool = ref('claude-sub')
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
  try {
    await api.calibrateQuota(calPool.value, calWindow.value, calResetsIn.value)
    emit('notify', `Calibrated ${calPool.value} (${calWindow.value}) reset in ${calResetsIn.value}`)
    emit('refresh')
  } catch (err) {
    emit('notify', (err as Error).message, 'error')
  }
}

function barColor(pct?: number): string {
  if (pct === undefined) return 'var(--primary)'
  if (pct >= 85) return 'var(--red)'
  if (pct >= 60) return 'var(--amber)'
  return 'var(--green)'
}

function parseMeta(raw?: string): Record<string, unknown> {
  if (!raw) return {}
  try {
    return JSON.parse(raw)
  } catch {
    return {}
  }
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
              :style="{ width: `${Math.min(100, w.utilization_pct)}%`, background: barColor(w.utilization_pct) }"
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
            <div>
              <strong class="mono">{{ a.agent_id }}</strong>
              <span class="muted mono" style="margin-left: 8px; font-size: 12px">{{ a.binary }}</span>
            </div>
            <div>
              <span class="badge" style="margin-right: 6px">{{ a.pool }}</span>
              <span class="badge" :class="a.installed ? 'green' : 'red'">
                {{ a.installed ? 'installed' : 'missing' }}
              </span>
            </div>
          </div>
        </div>
      </section>

      <section class="card">
        <strong>Delegatable Models &amp; Manual Calibration</strong>
        <div class="list-rows" style="margin-bottom: 14px">
          <div v-for="m in models" :key="m.alias" class="list-row">
            <div>
              <strong class="mono">{{ m.alias }}</strong>
              <span class="muted mono" style="margin-left: 8px; font-size: 12px">{{ m.base_url }}</span>
            </div>
            <span class="badge primary">{{ m.kind }}</span>
          </div>
        </div>

        <form class="cal-form" @submit.prevent="calibrate">
          <select v-model="calPool">
            <option v-for="ps in quotas" :key="ps.pool.id" :value="ps.pool.id">{{ ps.pool.id }}</option>
          </select>
          <select v-model="calWindow">
            <option value="5h">5h</option>
            <option value="7d">7d</option>
          </select>
          <input v-model="calResetsIn" placeholder="e.g. 3h15m" />
          <button type="submit">Calibrate Reset</button>
        </form>
      </section>
    </div>
  </div>
</template>

<style scoped>
.quota-page {
  display: flex;
  flex-direction: column;
  gap: 14px;
}
.toolbar {
  display: flex;
  justify-content: space-between;
  align-items: center;
}
.pool-grid {
  display: grid;
  grid-template-columns: repeat(auto-fill, minmax(280px, 1fr));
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
  grid-template-columns: 1fr 1fr;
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
  padding: 6px 8px;
  border-radius: 6px;
  background: var(--bg);
  border: 1px solid var(--border);
}
.cal-form {
  display: grid;
  grid-template-columns: 1fr 70px 100px auto;
  gap: 6px;
}
</style>
