<script setup lang="ts">
import { computed, ref } from 'vue'
import { api } from '../api'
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

const orchestratorRuns = computed(() => props.runs.filter((r) => r.role === 'orchestrator'))
const workerRuns = computed(() => props.runs.filter((r) => r.role !== 'orchestrator').slice().reverse())

const liveStreamLines = computed(() =>
  props.liveEvents.slice(-30).map((ev) => {
    const p = ev.payload || {}
    if (ev.type === 'run.text') return { kind: 'text', text: String(p.text || '') }
    if (ev.type === 'run.tool_call') return { kind: 'tool', text: `[tool] ${p.tool_name}(${p.tool_args || ''})` }
    if (ev.type === 'run.handoff')
      return { kind: 'handoff', text: `Handed off ${p.workspace} -> ${p.to_agent} (${p.checkpoint_id || ''})` }
    if (ev.type === 'run.error') return { kind: 'error', text: String(p.error || 'run error') }
    return { kind: 'status', text: `${ev.type}: ${JSON.stringify(p)}` }
  }),
)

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

function statusBadge(st: string): string {
  if (st === 'completed') return 'green'
  if (st === 'running' || st === 'queued') return 'amber'
  if (st === 'failed' || st === 'cancelled') return 'red'
  return ''
}
</script>

<template>
  <div class="cockpit-grid">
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
              <span class="badge" :class="statusBadge(run.status)">{{ run.status }}</span>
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
              <span class="badge" :class="statusBadge(w.status)">{{ w.status }}</span>
            </div>
            <div class="muted" style="font-size: 12px">{{ w.prompt }}</div>
            <div v-if="w.final_output" class="worker-out mono">{{ w.final_output.slice(0, 240) }}</div>
          </div>
        </div>
      </section>

      <section class="card">
        <div class="panel-header">
          <strong>Live SSE Event Feed</strong>
        </div>
        <div v-if="liveStreamLines.length === 0" class="muted">Waiting for live events…</div>
        <div v-else class="event-feed mono">
          <div v-for="(line, idx) in liveStreamLines" :key="idx" class="event-line" :class="line.kind">
            {{ line.text }}
          </div>
        </div>
      </section>
    </aside>
  </div>
</template>

<style scoped>
.cockpit-grid {
  display: grid;
  grid-template-columns: 1.5fr 1fr;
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
.event-feed {
  max-height: 260px;
  overflow-y: auto;
  font-size: 12px;
  display: flex;
  flex-direction: column;
  gap: 4px;
}
.event-line.tool { color: var(--amber); }
.event-line.handoff { color: var(--green); }
.event-line.error { color: var(--red); }
.event-line.status { color: var(--text-muted); }
</style>
