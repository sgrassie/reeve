<script setup lang="ts">
import { computed, ref } from 'vue'
import { api, formatTokens } from '../api'
import { askConfirm } from '../composables/useConfirm'
import type { AgentHealth, Run, Session, SSEEnvelope } from '../types'

const props = defineProps<{
  session: Session | null
  runs: Run[]
  liveEvents: SSEEnvelope[]
  agents: AgentHealth[]
}>()

const emit = defineEmits<{
  refresh: []
  notify: [text: string, kind?: 'info' | 'error']
}>()

const promptText = ref('')
const sending = ref(false)
const clearedBeforeIdx = ref(0)

const orchestratorRuns = computed(() => props.runs.filter((r) => r.role === 'orchestrator'))
const workerRuns = computed(() => props.runs.filter((r) => r.role !== 'orchestrator').slice().reverse())

interface ActivityRow {
  time: string
  tag: string
  badgeClass: string
  summary: string
  detail?: string
}

function formatTime(iso?: string): string {
  if (!iso) return ''
  const d = new Date(iso)
  if (Number.isNaN(d.getTime())) return ''
  return d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit' })
}

function summarizeArgs(raw: unknown): string {
  if (!raw) return ''
  let obj: Record<string, unknown> | null = null
  if (typeof raw === 'string') {
    try {
      obj = JSON.parse(raw)
    } catch {
      return raw.slice(0, 100)
    }
  } else if (typeof raw === 'object') {
    obj = raw as Record<string, unknown>
  }
  if (!obj) return ''
  return Object.entries(obj)
    .slice(0, 4)
    .map(([k, v]) => {
      const s = typeof v === 'string' ? v : JSON.stringify(v)
      return `${k}=${s.length > 36 ? s.slice(0, 35) + '…' : s}`
    })
    .join(' · ')
}

function formatQuotaEvent(p: Record<string, unknown>): ActivityRow['summary'] {
  const results = Array.isArray(p.results) ? (p.results as Array<Record<string, unknown>>) : []
  if (results.length === 0) {
    if (p.pool_id) return `Updated pool ${p.pool_id}`
    return 'Quota pools refreshed'
  }
  const parts: string[] = []
  for (const r of results) {
    if (!r.updated) continue
    const pool = String(r.pool_id || r.provider || '')
    const meta = (r.meta && typeof r.meta === 'object' ? r.meta : {}) as Record<string, unknown>
    if (typeof meta.cli_tokens_5h === 'number') {
      parts.push(`${pool} (${formatTokens(meta.cli_tokens_5h)} / 5h)`)
    } else if (typeof meta['5h_used_pct'] === 'number') {
      parts.push(`${pool} (${(meta['5h_used_pct'] as number).toFixed(0)}% / 5h)`)
    } else if (typeof meta.secondary_used_pct === 'number') {
      parts.push(`${pool} (${meta.secondary_used_pct}% / 7d)`)
    } else if (typeof meta.total_slots === 'number') {
      parts.push(`${pool} (${meta.active_slots ?? 0}/${meta.total_slots} slots)`)
    } else {
      parts.push(pool)
    }
  }
  return parts.length > 0 ? parts.join(' · ') : 'No pool changes'
}

function formatEvent(ev: SSEEnvelope): ActivityRow | null {
  const p = ev.payload || {}
  const time = formatTime(ev.timestamp)

  switch (ev.type) {
    case 'quota.updated':
      return {
        time,
        tag: 'quota',
        badgeClass: 'green',
        summary: formatQuotaEvent(p),
      }
    case 'run.status': {
      const agent = p.agent ? String(p.agent) : 'agent'
      const role = p.role ? ` (${p.role})` : ''
      const ws = p.workspace ? ` in ${p.workspace}` : ''
      const status = String(p.status || 'updated')
      return {
        time,
        tag: status,
        badgeClass: status === 'completed' ? 'green' : status === 'running' ? 'amber' : '',
        summary: `${agent}${role} ${status}${ws}`,
      }
    }
    case 'run.text': {
      const txt = String(p.text || '').trim()
      if (!txt) return null
      return {
        time,
        tag: 'reply',
        badgeClass: 'primary',
        summary: txt.length > 140 ? txt.slice(0, 139) + '…' : txt,
      }
    }
    case 'run.thought': {
      const txt = String(p.text || '').trim()
      if (!txt) return null
      return {
        time,
        tag: 'thought',
        badgeClass: '',
        summary: txt.length > 120 ? txt.slice(0, 119) + '…' : txt,
      }
    }
    case 'run.tool_call':
      return {
        time,
        tag: 'tool',
        badgeClass: 'amber',
        summary: String(p.tool_name || 'tool'),
        detail: summarizeArgs(p.tool_args),
      }
    case 'run.handoff':
      return {
        time,
        tag: 'handoff',
        badgeClass: 'green',
        summary: `${p.workspace} → ${p.to_agent}`,
        detail: p.checkpoint_id ? `checkpoint ${p.checkpoint_id}` : undefined,
      }
    case 'run.error':
      return {
        time,
        tag: 'error',
        badgeClass: 'red',
        summary: String(p.error || 'Run failed'),
      }
    case 'merge.pending':
      return {
        time,
        tag: 'merge',
        badgeClass: 'amber',
        summary: `Approval requested (${p.strategy || 'squash'})`,
        detail: p.id ? String(p.id) : undefined,
      }
    case 'workspace.merged':
      return {
        time,
        tag: 'merged',
        badgeClass: 'green',
        summary: `Merged ${p.workspace || 'worktree'}`,
        detail: p.commit_sha ? String(p.commit_sha).slice(0, 8) : undefined,
      }
    case 'merge.rejected':
      return {
        time,
        tag: 'merge',
        badgeClass: 'red',
        summary: `Rejected merge ${p.merge_id || ''}`.trim(),
      }
    case 'session.orchestrator_switched':
      return {
        time,
        tag: 'orch',
        badgeClass: 'primary',
        summary: `Switched orchestrator → ${p.orchestrator_agent || ''}`,
      }
    default:
      return {
        time,
        tag: ev.type,
        badgeClass: '',
        summary: summarizeArgs(p) || ev.type,
      }
  }
}

const activityFeed = computed<ActivityRow[]>(() =>
  props.liveEvents
    .slice(clearedBeforeIdx.value)
    .slice(-40)
    .map(formatEvent)
    .filter((r): r is ActivityRow => r !== null)
    .reverse(),
)

function clearFeed() {
  clearedBeforeIdx.value = props.liveEvents.length
}

async function submitPrompt() {
  if (!props.session || !promptText.value.trim() || sending.value) return
  const text = promptText.value.trim()
  promptText.value = ''
  sending.value = true
  try {
    await api.sendPrompt(props.session.id, text)
    emit('refresh')
  } catch (err) {
    emit('notify', (err as Error).message, 'error')
  } finally {
    sending.value = false
  }
}

const cancelling = ref<Set<string>>(new Set())

function isActive(run: Run): boolean {
  return run.status === 'running' || run.status === 'queued'
}

async function cancelRun(run: Run) {
  const { confirmed } = await askConfirm({
    title: 'Cancel run?',
    message: `Stop the ${run.role} run on ${run.agent_id} (${run.id}). Work in progress is interrupted and the worktree lock is released.`,
    confirmLabel: 'Cancel Run',
    cancelLabel: 'Keep Running',
    danger: true,
  })
  if (!confirmed) return
  cancelling.value = new Set(cancelling.value).add(run.id)
  try {
    await api.cancelRun(run.id)
    emit('notify', `Cancelled run ${run.id}`)
    emit('refresh')
  } catch (err) {
    emit('notify', (err as Error).message, 'error')
  } finally {
    const next = new Set(cancelling.value)
    next.delete(run.id)
    cancelling.value = next
  }
}

function statusBadge(st: string): string {
  if (st === 'completed') return 'green'
  if (st === 'running' || st === 'queued') return 'amber'
  if (st === 'failed' || st === 'cancelled') return 'red'
  return ''
}
</script>

<template>
  <div class="console-grid">
    <section class="chat-panel card">
      <div class="panel-header">
        <div>
          <strong>Orchestrator Conversation</strong>
          <span v-if="session" class="muted" style="margin-left: 8px">
            {{ session.title }} · {{ session.orchestrator_agent }}
          </span>
        </div>
        <button @click="emit('refresh')">Refresh</button>
      </div>

      <div class="transcript">
        <div v-if="!session" class="muted">No active session. Create one from the sidebar.</div>
        <div v-else-if="orchestratorRuns.length === 0" class="muted">
          Send a prompt below to instruct <strong class="mono">{{ session.orchestrator_agent }}</strong>.
        </div>

        <div v-for="run in orchestratorRuns" :key="run.id" class="turn">
          <div class="bubble user">
            <div class="bubble-meta">You</div>
            <div class="bubble-body">{{ run.prompt }}</div>
          </div>
          <div class="bubble assistant">
            <div class="bubble-meta">
              <span class="mono">{{ run.agent_id }}</span>
              <span class="run-status">
                <button
                  v-if="isActive(run)"
                  type="button"
                  class="danger cancel-btn"
                  :disabled="cancelling.has(run.id)"
                  :aria-label="`Cancel run ${run.id}`"
                  @click="cancelRun(run)"
                >
                  {{ cancelling.has(run.id) ? 'Cancelling…' : 'Cancel' }}
                </button>
                <span class="badge" :class="statusBadge(run.status)">{{ run.status }}</span>
              </span>
            </div>
            <div v-if="run.error_text" class="err-text">{{ run.error_text }}</div>
            <pre v-else class="bubble-body">{{ run.final_output || (run.status === 'running' ? 'Working...' : '') }}</pre>
          </div>
        </div>
      </div>

      <form class="composer" @submit.prevent="submitPrompt">
        <textarea
          v-model="promptText"
          rows="2"
          placeholder="Instruct the orchestrator (Cmd/Ctrl+Enter to send)..."
          @keydown.meta.enter.prevent="submitPrompt"
          @keydown.ctrl.enter.prevent="submitPrompt"
        />
        <button type="submit" class="primary" :disabled="sending || !session">
          {{ sending ? 'Running...' : 'Send' }}
        </button>
      </form>
    </section>

    <aside class="side-stack">
      <section class="card">
        <div class="panel-header">
          <strong>Delegated Workers ({{ workerRuns.length }})</strong>
        </div>
        <div v-if="workerRuns.length === 0" class="muted">No delegated worker runs yet.</div>
        <div v-else class="worker-list">
          <div v-for="w in workerRuns" :key="w.id" class="worker-item">
            <div class="worker-head">
              <span class="mono"><strong>{{ w.agent_id }}</strong></span>
              <span class="run-status">
                <button
                  v-if="isActive(w)"
                  type="button"
                  class="danger cancel-btn"
                  :disabled="cancelling.has(w.id)"
                  :aria-label="`Cancel worker run ${w.id}`"
                  @click="cancelRun(w)"
                >
                  {{ cancelling.has(w.id) ? 'Cancelling…' : 'Cancel' }}
                </button>
                <span class="badge" :class="statusBadge(w.status)">{{ w.status }}</span>
              </span>
            </div>
            <div class="muted" style="font-size: 12px">{{ w.prompt }}</div>
            <div v-if="w.final_output" class="worker-out mono">{{ w.final_output.slice(0, 240) }}</div>
          </div>
        </div>
      </section>

      <section class="card">
        <div class="panel-header">
          <strong>Live Activity</strong>
          <button v-if="activityFeed.length > 0" class="clear-btn" @click="clearFeed">Clear</button>
        </div>
        <div v-if="activityFeed.length === 0" class="muted">Waiting for live events…</div>
        <div v-else class="event-feed">
          <div v-for="(row, idx) in activityFeed" :key="idx" class="event-row">
            <div class="event-row-head">
              <span class="badge" :class="row.badgeClass">{{ row.tag }}</span>
              <span class="muted mono event-time">{{ row.time }}</span>
            </div>
            <div class="event-summary">{{ row.summary }}</div>
            <div v-if="row.detail" class="muted mono event-detail">{{ row.detail }}</div>
          </div>
        </div>
      </section>
    </aside>
  </div>
</template>

<style scoped>
.console-grid {
  display: grid;
  grid-template-columns: minmax(0, 1.5fr) minmax(0, 1fr);
  gap: 14px;
  flex: 1;
  min-height: 0;
}
.chat-panel {
  display: flex;
  flex-direction: column;
  min-height: 520px;
}
.panel-header {
  display: flex;
  align-items: center;
  justify-content: space-between;
  margin-bottom: 10px;
}
.transcript {
  flex: 1;
  overflow-y: auto;
  display: flex;
  flex-direction: column;
  gap: 12px;
  padding-right: 4px;
}
.turn {
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.bubble {
  border-radius: 8px;
  padding: 10px 12px;
  border: 1px solid var(--border);
}
.bubble.user {
  background: rgba(56, 189, 248, 0.08);
  border-color: rgba(56, 189, 248, 0.25);
}
.bubble.assistant {
  background: var(--bg-panel);
}
.bubble-meta {
  display: flex;
  align-items: center;
  justify-content: space-between;
  font-size: 12px;
  color: var(--text-muted);
  margin-bottom: 4px;
}
.bubble-body {
  margin: 0;
  white-space: pre-wrap;
  font-family: inherit;
  word-break: break-word;
}
.err-text {
  color: var(--red);
}
.composer {
  display: flex;
  gap: 8px;
  margin-top: 12px;
  padding-top: 10px;
  border-top: 1px solid var(--border);
}
.composer textarea {
  flex: 1;
  resize: vertical;
}
.side-stack {
  display: flex;
  flex-direction: column;
  gap: 14px;
}
.worker-list {
  display: flex;
  flex-direction: column;
  gap: 8px;
  max-height: 280px;
  overflow-y: auto;
}
.worker-item {
  border: 1px solid var(--border);
  border-radius: 8px;
  padding: 8px 10px;
  background: var(--bg);
}
.worker-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  margin-bottom: 4px;
}
.worker-out {
  margin-top: 6px;
  font-size: 12px;
  color: var(--text-muted);
  white-space: pre-wrap;
}
.run-status {
  display: inline-flex;
  align-items: center;
  gap: 6px;
}
.cancel-btn {
  padding: 1px 8px;
  font-size: 11.5px;
}
.clear-btn {
  padding: 3px 8px;
  font-size: 12px;
}
.event-feed {
  max-height: 300px;
  overflow-y: auto;
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.event-row {
  background: var(--bg);
  border: 1px solid var(--border);
  border-radius: 8px;
  padding: 7px 10px;
  display: flex;
  flex-direction: column;
  gap: 3px;
}
.event-row-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
}
.event-time {
  font-size: 11px;
}
.event-summary {
  font-size: 12.5px;
  line-height: 1.4;
  word-break: break-word;
}
.event-detail {
  font-size: 11px;
  word-break: break-word;
}
@media (max-width: 900px) {
  .console-grid {
    grid-template-columns: minmax(0, 1fr);
  }
  .chat-panel {
    min-height: 420px;
  }
}
@media (max-width: 600px) {
  .composer {
    flex-direction: column;
  }
}
</style>
