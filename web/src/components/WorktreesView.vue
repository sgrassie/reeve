<script setup lang="ts">
import { computed, ref } from 'vue'
import { api } from '../api'
import { askConfirm } from '../composables/useConfirm'
import type { AgentHealth, PendingMerge, Project, Session, SSEEnvelope, Workspace } from '../types'

const props = defineProps<{
  project: Project | null
  session: Session | null
  workspaces: Workspace[]
  merges: PendingMerge[]
  agents: AgentHealth[]
  liveEvents: SSEEnvelope[]
}>()

const emit = defineEmits<{
  refresh: []
  notify: [text: string, kind?: 'info' | 'error']
}>()

const selectedWS = ref<Workspace | null>(null)
const diffStat = ref('')
const diffPatch = ref('')
const loadingDiff = ref(false)

const handoffAgent = ref('codex')
const handoffInstruction = ref('')
const handingOff = ref(false)

// Rendering every line of a large patch as a DOM node is slow, so render the
// first DIFF_RENDER_LIMIT lines and let the user opt in to the rest.
const DIFF_RENDER_LIMIT = 2000
const showAllDiff = ref(false)

const diffLines = computed(() =>
  diffPatch.value ? diffPatch.value.split('\n') : [],
)
const visibleDiffLines = computed(() =>
  showAllDiff.value ? diffLines.value : diffLines.value.slice(0, DIFF_RENDER_LIMIT),
)
const hiddenDiffLineCount = computed(() => diffLines.value.length - visibleDiffLines.value.length)

const rollingBack = ref(false)
// Checkpoint IDs returned by handoffs started from this view, keyed by workspace name.
const localCheckpoints = ref<Record<string, string[]>>({})

// Checkpoint IDs seen in handoff responses and run.handoff events for the
// selected worktree (newest first); merged with the daemon's checkpoint list.
const checkpointSuggestions = computed(() => {
  const ws = selectedWS.value
  if (!ws) return []
  const seen = new Set<string>()
  const out: string[] = []
  const add = (id: unknown) => {
    if (typeof id === 'string' && id && !seen.has(id)) {
      seen.add(id)
      out.push(id)
    }
  }
  for (const id of (localCheckpoints.value[ws.name] || []).slice().reverse()) add(id)
  for (const ev of props.liveEvents.slice().reverse()) {
    if (ev.type === 'run.handoff' && ev.payload?.workspace === ws.name) add(ev.payload.checkpoint_id)
  }
  return out
})

function lineClass(line: string): string {
  if (line.startsWith('+') && !line.startsWith('+++')) return 'diff-line-add'
  if (line.startsWith('-') && !line.startsWith('---')) return 'diff-line-del'
  if (line.startsWith('@@')) return 'diff-line-hunk'
  return ''
}

async function inspectWorkspace(ws: Workspace) {
  selectedWS.value = ws
  showAllDiff.value = false
  loadingDiff.value = true
  try {
    const res = await api.workspaceDiff(ws.id, 'base')
    diffStat.value = res.stat
    diffPatch.value = res.patch
  } catch (err) {
    emit('notify', (err as Error).message, 'error')
  } finally {
    loadingDiff.value = false
  }
}

async function triggerHandoff() {
  if (!selectedWS.value || !props.session) return
  const ws = selectedWS.value
  const toAgent = handoffAgent.value
  const instruction = handoffInstruction.value.trim() || 'Pick up the remaining work in this worktree.'
  const { confirmed } = await askConfirm({
    title: 'Hand off worktree?',
    message: `Checkpoint ${ws.name} and start ${toAgent} in it with this instruction:\n\n${instruction}`,
    confirmLabel: 'Hand Off',
  })
  if (!confirmed) return
  handingOff.value = true
  try {
    const res = await api.handoffWorkspace(ws.id, {
      session_id: props.session.id,
      to_agent: toAgent,
      instruction,
      async: true,
    })
    handoffInstruction.value = ''
    if (typeof res.checkpoint_id === 'string' && res.checkpoint_id) {
      const list = localCheckpoints.value[ws.name] || []
      localCheckpoints.value = { ...localCheckpoints.value, [ws.name]: [...list, res.checkpoint_id] }
    }
    emit('notify', `Started handoff of ${ws.name} → ${toAgent} (run ${res.run_id})`)
    emit('refresh')
  } catch (err) {
    emit('notify', (err as Error).message, 'error')
  } finally {
    handingOff.value = false
  }
}

async function approveMerge(id: string) {
  try {
    const res = await api.approveMerge(id)
    emit('notify', `Approved merge ${id} -> ${res.commit_sha.slice(0, 8)}`)
    emit('refresh')
  } catch (err) {
    emit('notify', (err as Error).message, 'error')
  }
}

async function rejectMerge(m: PendingMerge) {
  const id = m.id
  const { confirmed } = await askConfirm({
    title: 'Reject merge?',
    message: `Reject pending merge ${id} for workspace ${m.workspace_id}. The worktree is left unmerged.`,
    confirmLabel: 'Reject Merge',
    danger: true,
  })
  if (!confirmed) return
  try {
    await api.rejectMerge(id)
    emit('notify', `Rejected merge ${id}`)
    emit('refresh')
  } catch (err) {
    emit('notify', (err as Error).message, 'error')
  }
}

async function rollbackWorkspace() {
  const ws = selectedWS.value
  if (!ws) return
  let listed: string[] = []
  try {
    listed = (await api.listCheckpoints(ws.id)).checkpoints.map((cp) => cp.id)
  } catch {
    // Fall back to checkpoints seen in this browser session.
  }
  const suggestions = [...new Set([...listed, ...checkpointSuggestions.value])]
  const { confirmed, value } = await askConfirm({
    title: `Roll back ${ws.name}?`,
    message:
      'Restore the worktree files to a checkpoint. Uncommitted changes and untracked files made since that checkpoint are discarded. This cannot be undone.',
    confirmLabel: 'Roll Back',
    danger: true,
    input: {
      label: 'Checkpoint ID',
      placeholder: 'chk_…',
      initial: suggestions[0] || '',
      required: true,
      suggestions,
    },
  })
  if (!confirmed || !value) return
  rollingBack.value = true
  try {
    await api.rollbackWorkspace(ws.id, value)
    emit('notify', `Rolled back ${ws.name} to ${value}`)
    emit('refresh')
    await inspectWorkspace(ws)
  } catch (err) {
    emit('notify', (err as Error).message, 'error')
  } finally {
    rollingBack.value = false
  }
}
</script>

<template>
  <div class="wt-container">
    <section v-if="merges.length > 0" class="card merge-banner">
      <div class="section-head">
        <strong>Pending Merge Approvals ({{ merges.length }})</strong>
      </div>
      <div v-for="m in merges" :key="m.id" class="merge-row">
        <div>
          <span class="mono"><strong>{{ m.id }}</strong></span>
          <span class="badge amber" style="margin-left: 8px">{{ m.strategy }}</span>
          <span class="muted" style="margin-left: 8px">workspace: {{ m.workspace_id }}</span>
        </div>
        <div class="btn-group">
          <button class="success" @click="approveMerge(m.id)">Approve &amp; Merge</button>
          <button class="danger" @click="rejectMerge(m)">Reject</button>
        </div>
      </div>
    </section>

    <div class="wt-grid">
      <section class="card">
        <div class="section-head">
          <strong>Git Worktrees ({{ workspaces.length }})</strong>
          <button @click="emit('refresh')">Refresh</button>
        </div>
        <div v-if="workspaces.length === 0" class="muted">No worktrees registered yet.</div>
        <div class="ws-list">
          <button
            v-for="ws in workspaces"
            :key="ws.id"
            class="ws-card"
            :class="{ selected: selectedWS?.id === ws.id }"
            @click="inspectWorkspace(ws)"
          >
            <div class="ws-row">
              <strong class="mono">{{ ws.name }}</strong>
              <span class="badge" :class="ws.lock_run_id ? 'amber' : 'green'">
                {{ ws.lock_run_id ? 'locked' : ws.status }}
              </span>
            </div>
            <div class="muted mono" style="font-size: 12px">branch: {{ ws.branch }}</div>
          </button>
        </div>
      </section>

      <section class="card">
        <div class="section-head">
          <strong>{{ selectedWS ? `Worktree: ${selectedWS.name}` : 'Select a Worktree' }}</strong>
          <button
            v-if="selectedWS && !selectedWS.is_main"
            type="button"
            class="danger"
            :disabled="rollingBack || !!selectedWS.lock_run_id"
            :title="selectedWS.lock_run_id ? 'Worktree is locked by a running agent' : 'Restore files to a checkpoint'"
            @click="rollbackWorkspace"
          >
            {{ rollingBack ? 'Rolling back…' : 'Roll Back…' }}
          </button>
        </div>

        <div v-if="!selectedWS" class="muted">
          Click any worktree on the left to inspect its diff or hand it off to another agent.
        </div>

        <template v-else>
          <div v-if="!selectedWS.is_main" class="handoff-box">
            <div class="section-head">
              <strong>Cross-Agent Handoff (Same Worktree)</strong>
            </div>
            <div class="handoff-form">
              <select v-model="handoffAgent" aria-label="Agent to hand off to">
                <option v-for="a in agents" :key="a.agent_id" :value="a.agent_id">
                  {{ a.agent_id }}
                </option>
              </select>
              <input
                v-model="handoffInstruction"
                aria-label="Instructions for the incoming agent"
                placeholder="Instructions for incoming agent (e.g. finish unit tests on Claude's changes)"
              />
              <button class="primary" :disabled="handingOff || !session || !!selectedWS.lock_run_id" @click="triggerHandoff">
                {{ handingOff ? 'Handing off…' : 'Hand Off' }}
              </button>
            </div>
          </div>

          <div v-if="loadingDiff" class="muted">Loading diff…</div>
          <template v-else>
            <pre v-if="diffStat" class="muted mono" style="font-size: 12px">{{ diffStat }}</pre>
            <div v-if="diffLines.length === 0" class="muted">No changes against base commit.</div>
            <template v-else>
              <div class="diff-view">
                <div v-for="(line, i) in visibleDiffLines" :key="i" :class="lineClass(line)">{{ line || ' ' }}</div>
              </div>
              <div v-if="hiddenDiffLineCount > 0 || showAllDiff" class="diff-more">
                <template v-if="hiddenDiffLineCount > 0">
                  <span class="muted">
                    Showing the first {{ DIFF_RENDER_LIMIT.toLocaleString() }} of {{ diffLines.length.toLocaleString() }} lines.
                  </span>
                  <button type="button" @click="showAllDiff = true">
                    Show all {{ diffLines.length.toLocaleString() }} lines
                  </button>
                </template>
                <button v-else-if="diffLines.length > DIFF_RENDER_LIMIT" type="button" @click="showAllDiff = false">
                  Show fewer lines
                </button>
              </div>
            </template>
          </template>
        </template>
      </section>
    </div>
  </div>
</template>

<style scoped>
.wt-container {
  display: flex;
  flex-direction: column;
  gap: 14px;
}
.merge-banner {
  border-color: rgba(251, 191, 36, 0.45);
  background: rgba(251, 191, 36, 0.06);
}
.merge-row {
  display: flex;
  flex-wrap: wrap;
  gap: 8px;
  align-items: center;
  justify-content: space-between;
  padding: 8px 0;
  border-top: 1px solid var(--border);
}
.btn-group {
  display: flex;
  gap: 8px;
}
.wt-grid {
  display: grid;
  grid-template-columns: 320px minmax(0, 1fr);
  gap: 14px;
}
.wt-grid > section {
  min-width: 0;
}
.diff-more {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 10px;
  margin-top: 8px;
  font-size: 12px;
}
.section-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  margin-bottom: 10px;
}
.ws-list {
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.ws-card {
  text-align: left;
  padding: 10px;
  display: flex;
  flex-direction: column;
  gap: 4px;
}
.ws-card.selected {
  border-color: var(--primary);
  background: var(--primary-bg);
}
.ws-row {
  display: flex;
  justify-content: space-between;
  align-items: center;
}
.handoff-box {
  background: var(--bg);
  border: 1px solid var(--border);
  border-radius: 8px;
  padding: 10px 12px;
  margin-bottom: 12px;
}
.handoff-form {
  display: grid;
  grid-template-columns: 130px 1fr auto;
  gap: 8px;
}
@media (max-width: 900px) {
  .wt-grid {
    grid-template-columns: minmax(0, 1fr);
  }
}
@media (max-width: 700px) {
  .handoff-form {
    grid-template-columns: minmax(0, 1fr);
  }
}
</style>
