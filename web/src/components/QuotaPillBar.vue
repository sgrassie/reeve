<script setup lang="ts">
import { onBeforeUnmount, onMounted, ref } from 'vue'
import { api, formatResetCountdown, formatTokens } from '../api'
import { severityColour, worstSeverity } from '../severity'
import type { PoolStatus, WindowStatus } from '../types'

defineProps<{
  quotas: PoolStatus[]
}>()

const emit = defineEmits<{
  refresh: []
  openQuotas: []
  notify: [text: string, kind?: 'info' | 'error']
}>()

const openPoolId = ref<string | null>(null)
const probing = ref(false)
const rootEl = ref<HTMLElement | null>(null)

const pillLabels: Record<string, string> = {
  'agy-sub': 'Antigravity',
  'claude-sub': 'Claude',
  'codex-sub': 'Codex',
  'opencode-sub': 'OpenCode',
  'local-llama': 'local-llama',
}

function pillLabel(ps: PoolStatus): string {
  return pillLabels[ps.pool.id] || ps.pool.display_name || ps.pool.id
}

function formatTinyTokens(n: number): string {
  if (!n) return '0'
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(1)}M`
  if (n >= 1_000) return `${Math.round(n / 1_000)}k`
  return String(n)
}

function pillClass(ps: PoolStatus): string {
  if (ps.pool.plan_type === 'local' && ps.windows['local']?.source !== 'local_probe') return ''
  return worstSeverity(
    ps.windows['5h']?.utilization_pct,
    ps.windows['7d']?.utilization_pct,
    ps.windows['local']?.utilization_pct,
  )
}

function pillSummary(ps: PoolStatus): string {
  const label = pillLabel(ps)
  if (ps.pool.plan_type === 'sub_shared') {
    const w = ps.windows['shared']
    return `${label} ${formatTinyTokens(w?.usage.total_tokens ?? 0)}`
  }
  if (ps.pool.plan_type === 'local') {
    const w = ps.windows['local']
    const meta = parseMeta(w?.raw_meta_json)
    if (typeof meta.total_slots === 'number') {
      return `${label} ${meta.active_slots ?? 0}/${meta.total_slots}`
    }
    const pct = w?.utilization_pct !== undefined ? `${w.utilization_pct.toFixed(0)}%` : 'Unprobed'
    return `${label} ${pct}`
  }
  if (ps.windows['24h']) {
    return `${label} ${formatTinyTokens(ps.windows['24h'].usage.total_tokens)} tok / 24h`
  }
  if (ps.pool.plan_type !== 'sub_5h_7d') {
    const windows = orderedWindows(ps)
    const usage = windows[0]?.usage.total_tokens ?? 0
    return `${label} ${formatTinyTokens(usage)}`
  }
  const w5 = ps.windows['5h']
  const w7 = ps.windows['7d']
  if (w5?.utilization_pct !== undefined && w7?.utilization_pct !== undefined) {
    return `${label} ${w5.utilization_pct.toFixed(0)}/${w7.utilization_pct.toFixed(0)}%`
  }
  const fmtWin = (w?: WindowStatus) => {
    if (!w) return '0'
    if (w.utilization_pct !== undefined) return `${w.utilization_pct.toFixed(0)}%`
    return formatTinyTokens(w.usage.total_tokens ?? 0)
  }
  return `${label} ${fmtWin(w5)}/${fmtWin(w7)}`
}

function pillTooltip(ps: PoolStatus): string {
  const label = pillLabel(ps)
  if (ps.pool.plan_type === 'local') {
    return `${label} server details`
  }
  if (ps.windows['24h']) return `${label} estimated Reeve usage over the last 24 hours`
  if (ps.pool.plan_type !== 'sub_5h_7d') return `${label} quota details`
  const w5 = ps.windows['5h']
  const reset = w5?.resets_in_sec ? ` · 5h resets in ${formatResetCountdown(w5.resets_in_sec)}` : ''
  return `${label} (5h / 7d)${reset} — click for details`
}

function orderedWindows(ps: PoolStatus): WindowStatus[] {
  const order = ['5h', '7d', 'shared', 'local', '24h']
  return order.filter((k) => ps.windows[k]).map((k) => ps.windows[k])
}

function windowTitle(kind: string): string {
  switch (kind) {
    case '5h':
      return '5-Hour Window'
    case '7d':
      return '7-Day Window'
    case 'local':
      return 'Local Inference Server'
    case 'shared':
      return 'Shared Workspace Pool'
    default:
      return `${kind} Window`
  }
}

function formatResetClock(iso?: string): string {
  if (!iso) return ''
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return ''
  const now = new Date()
  const sameDay = d.toDateString() === now.toDateString()
  if (sameDay) {
    return d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
  }
  return d.toLocaleString([], { weekday: 'short', hour: '2-digit', minute: '2-digit' })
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

function basename(path: unknown): string {
  if (typeof path !== 'string' || !path) return ''
  const parts = path.split('/')
  return parts[parts.length - 1] || path
}

function togglePool(poolId: string) {
  openPoolId.value = openPoolId.value === poolId ? null : poolId
}

async function probeNow() {
  probing.value = true
  try {
    await api.probeQuotas()
    emit('refresh')
    emit('notify', 'Probed live quotas')
  } catch (err) {
    emit('notify', (err as Error).message, 'error')
  } finally {
    probing.value = false
  }
}

function openQuotasTab() {
  openPoolId.value = null
  emit('openQuotas')
}

function onDocClick(ev: MouseEvent) {
  if (!openPoolId.value) return
  if (rootEl.value && !rootEl.value.contains(ev.target as Node)) {
    openPoolId.value = null
  }
}

function onDocKey(ev: KeyboardEvent) {
  if (ev.key === 'Escape' && openPoolId.value) {
    const prevId = openPoolId.value
    openPoolId.value = null
    rootEl.value?.querySelector<HTMLButtonElement>(`[data-pool-trigger="${CSS.escape(prevId)}"]`)?.focus()
  }
}

onMounted(() => {
  document.addEventListener('click', onDocClick)
  document.addEventListener('keydown', onDocKey)
})

onBeforeUnmount(() => {
  document.removeEventListener('click', onDocClick)
  document.removeEventListener('keydown', onDocKey)
})
</script>

<template>
  <div ref="rootEl" class="quota-strip">
    <div v-for="ps in quotas" :key="ps.pool.id" class="pill-wrap">
      <button
        type="button"
        class="quota-pill mono"
        :data-pool-trigger="ps.pool.id"
        :class="[pillClass(ps), { active: openPoolId === ps.pool.id }]"
        :aria-expanded="openPoolId === ps.pool.id"
        :title="pillTooltip(ps)"
        @click.stop="togglePool(ps.pool.id)"
      >
        <span>{{ pillSummary(ps) }}</span>
      </button>

      <div v-if="openPoolId === ps.pool.id" class="popover" @click.stop>
        <div class="pop-header">
          <div>
            <div class="pop-title">{{ pillLabel(ps) }}</div>
            <div class="muted mono pop-sub">{{ ps.pool.display_name }} · {{ ps.pool.provider }}</div>
          </div>
          <span class="badge">{{ ps.pool.plan_type }}</span>
        </div>

        <div class="pop-windows">
          <div v-for="w in orderedWindows(ps)" :key="w.window_kind" class="pop-win">
            <div class="pop-win-head">
              <strong>{{ windowTitle(w.window_kind) }}</strong>
              <span class="badge" :class="w.source === 'cli_live' || w.source === 'local_probe' ? 'green' : ''">
                {{ w.source }}
              </span>
            </div>

            <div v-if="w.utilization_pct !== undefined" class="progress-track">
              <div
                class="progress-fill"
                :style="{ width: `${clampPct(w.utilization_pct)}%`, background: severityColour(w.utilization_pct) }"
              />
            </div>

            <div class="pop-metrics mono">
              <span v-if="w.utilization_pct !== undefined">
                <strong>{{ w.utilization_pct.toFixed(1) }}%</strong> used
              </span>
              <span>{{ formatTokens(w.usage.total_tokens) }} tok</span>
            </div>

            <div
              v-if="ps.pool.plan_type === 'sub_5h_7d'"
              class="pop-reset"
            >
              <template v-if="w.resets_in_sec">
                <span class="muted">Resets in</span>
                <strong class="mono">{{ formatResetCountdown(w.resets_in_sec) }}</strong>
                <span v-if="w.resets_at" class="muted mono">({{ formatResetClock(w.resets_at) }})</span>
              </template>
              <span v-else class="muted">Reset time not reported yet</span>
            </div>

            <div
              v-if="ps.pool.plan_type === 'local' && parseMeta(w.raw_meta_json).n_ctx"
              class="pop-extra muted mono"
            >
              <div>Model: {{ basename(parseMeta(w.raw_meta_json).model_path) || 'loaded' }}</div>
              <div>
                Slots: {{ parseMeta(w.raw_meta_json).active_slots ?? 0 }}/{{ parseMeta(w.raw_meta_json).total_slots }}
                · Context: {{ parseMeta(w.raw_meta_json).n_ctx }}
              </div>
            </div>

            <div
              v-if="parseMeta(w.raw_meta_json)[`cli_messages_${w.window_kind}`]"
              class="pop-extra muted mono"
            >
              {{ parseMeta(w.raw_meta_json)[`cli_messages_${w.window_kind}`] }} msgs
              <template v-if="parseMeta(w.raw_meta_json)[`cli_cache_read_${w.window_kind}`]">
                · {{ formatTokens(Number(parseMeta(w.raw_meta_json)[`cli_cache_read_${w.window_kind}`])) }} cache read
              </template>
            </div>
          </div>
        </div>

        <div class="pop-footer">
          <button type="button" class="pop-btn" :disabled="probing" @click="probeNow">
            {{ probing ? 'Probing…' : 'Probe Now' }}
          </button>
          <button type="button" class="pop-btn link" @click="openQuotasTab">
            Quotas &amp; Fleet →
          </button>
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.quota-strip {
  display: flex;
  flex-wrap: wrap;
  gap: 5px;
}
.pill-wrap {
  position: relative;
}
.quota-pill {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 2px 8px;
  border-radius: 999px;
  font-size: 11.5px;
  font-weight: 500;
  border: 1px solid var(--border);
  background: var(--bg-panel);
  white-space: nowrap;
}
.quota-pill.green {
  color: var(--green);
  border-color: rgba(74, 222, 128, 0.4);
  background: var(--green-bg);
}
.quota-pill.amber {
  color: var(--amber);
  border-color: rgba(251, 191, 36, 0.45);
  background: var(--amber-bg);
}
.quota-pill.red {
  color: var(--red);
  border-color: rgba(248, 113, 113, 0.45);
  background: var(--red-bg);
}
.quota-pill.active {
  box-shadow: 0 0 0 2px rgba(167, 139, 250, 0.45);
}
.caret {
  font-size: 10px;
  opacity: 0.75;
}
.popover {
  position: absolute;
  top: calc(100% + 8px);
  right: 0;
  width: 310px;
  max-width: calc(100vw - 24px);
  z-index: 60;
  background: var(--bg-elev);
  border: 1px solid var(--border-strong);
  border-radius: 10px;
  padding: 12px 14px;
  box-shadow: 0 14px 36px rgba(0, 0, 0, 0.55);
  display: flex;
  flex-direction: column;
  gap: 10px;
}
.pop-header {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: 8px;
}
.pop-title {
  font-weight: 700;
  font-size: 14px;
}
.pop-sub {
  font-size: 11px;
}
.pop-windows {
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.pop-win {
  background: var(--bg);
  border: 1px solid var(--border);
  border-radius: 8px;
  padding: 9px 10px;
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.pop-win-head {
  display: flex;
  justify-content: space-between;
  align-items: center;
  font-size: 12px;
}
.pop-metrics {
  display: flex;
  justify-content: space-between;
  align-items: center;
  font-size: 12px;
}
.pop-reset {
  display: flex;
  align-items: center;
  gap: 5px;
  font-size: 12px;
}
.pop-extra {
  font-size: 11px;
  line-height: 1.4;
  word-break: break-word;
}
.pop-footer {
  display: flex;
  justify-content: space-between;
  align-items: center;
  padding-top: 6px;
  border-top: 1px solid var(--border);
}
.pop-btn {
  padding: 4px 10px;
  font-size: 12px;
}
@media (max-width: 700px) {
  .popover {
    position: fixed;
    top: 56px;
    left: 12px;
    right: 12px;
    width: auto;
    max-width: none;
    max-height: calc(100vh - 72px);
    overflow-y: auto;
  }
}
.pop-btn.link {
  color: var(--primary);
  border-color: rgba(167, 139, 250, 0.35);
  background: var(--primary-bg);
}
</style>
