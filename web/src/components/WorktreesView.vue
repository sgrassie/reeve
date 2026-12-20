<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { api } from '../api'
import { askConfirm } from '../composables/useConfirm'
import type { AgentHealth, Checkpoint, PendingMerge, Project, Session, SSEEnvelope, Workspace } from '../types'

const props = defineProps<{
  project: Project | null
  session: Session | null
  workspaces: Workspace[]
  merges: PendingMerge[]
  agents: AgentHealth[]
  liveEvents: SSEEnvelope[]
  forking?: boolean
}>()

const emit = defineEmits<{
  refresh: []
  notify: [text: string, kind?: 'info' | 'error']
  fork: [checkpointId: string]
}>()

const selectedID = ref('')
const selectedWS = computed(() => props.workspaces.find((ws) => ws.id === selectedID.value))
const checkpoints = ref<Checkpoint[]>([])
const savingCheckpoint = ref(false)
const loadingCheckpoints = ref(false)
const checkpointError = ref('')
const diffError = ref('')
const diffFrom = ref('base')
const diffTo = ref('live')
let historyRequest = 0
let diffRequest = 0

const currentHandoff = computed(() => props.liveEvents.slice().reverse().find((event) =>
  event.type === 'run.handoff' && event.payload?.workspace === selectedWS.value?.name,
))
const diffStat = ref('')
const diffPatch = ref('')
const loadingDiff = ref(false)

const installedAgents = computed(() => props.agents.filter((a) => a.installed))
const handoffAgent = ref('')
watch(
  installedAgents,
  (list) => {
    if (!list.some((a) => a.agent_id === handoffAgent.value)) {
      handoffAgent.value = list[0]?.agent_id || ''
    }
  },
  { immediate: true },
)
const handoffInstruction = ref('')
const handingOff = ref(false)
const pendingMergeIds = ref(new Set<string>())

// Rendering every line of a large patch as a DOM node is slow, so render the
// first DIFF_RENDER_LIMIT lines and let the user opt in to the rest.
const DIFF_RENDER_LIMIT = 2000
const showAllDiff = ref(false)
const diffFile = ref('all')
const diffFiles = computed(() => diffPatch.value.split(/(?=^diff --git )/m).filter(Boolean))

const diffLines = computed(() => {
  const patch = diffFile.value === 'all' ? diffPatch.value : diffFiles.value[Number(diffFile.value)]
  if (!patch) return []
  let inHunk = false
  return patch.replace(/\n$/, '').split('\n').map((line) => {
    if (line.startsWith('diff --git ')) inHunk = false
    if (line.startsWith('@@')) {
      inHunk = true
      return { line, style: 'diff-line-hunk' }
    }
    if (inHunk && line.startsWith('+')) return { line, style: 'diff-line-add' }
    if (inHunk && line.startsWith('-')) return { line, style: 'diff-line-del' }
    return { line, style: '' }
  })
})
const visibleDiffLines = computed(() =>
  showAllDiff.value ? diffLines.value : diffLines.value.slice(0, DIFF_RENDER_LIMIT),
)
const hiddenDiffLineCount = computed(() => diffLines.value.length - visibleDiffLines.value.length)

const rollingBack = ref(false)
// Checkpoint IDs returned by handoffs started from this view, keyed by workspace ID.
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
  for (const id of (localCheckpoints.value[ws.id] || []).slice().reverse()) add(id)
  for (const ev of props.liveEvents.slice().reverse()) {
    if (ev.type === 'run.handoff' && ev.payload?.workspace === ws.name) add(ev.payload.checkpoint_id)
  }
  return out
})

const checkpointDate = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' })

function formatCheckpointDate(value: string) {
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? value : checkpointDate.format(date)
}

function inspectWorkspace(ws: Workspace) {
  if (selectedID.value === ws.id) {
    void refreshInspection()
  } else {
    selectedID.value = ws.id
  }
}

async function loadCheckpoints() {
  const request = ++historyRequest
  const ws = selectedWS.value
  checkpointError.value = ''
  loadingCheckpoints.value = !!ws
  if (!ws) return
  try {
    const response = await api.listCheckpoints(ws.id)
    if (request !== historyRequest) return
    checkpoints.value = response.checkpoints || []
  } catch (err) {
    if (request === historyRequest) checkpointError.value = (err as Error).message
  } finally {
    if (request === historyRequest) loadingCheckpoints.value = false
  }
}

async function loadDiff() {
  const request = ++diffRequest
  const ws = selectedWS.value
  showAllDiff.value = false
  diffFile.value = 'all'
  diffStat.value = ''
  diffPatch.value = ''
  diffError.value = ''
  loadingDiff.value = !!ws
  if (!ws) return
  try {
    const res = diffFrom.value === 'base'
      ? await api.workspaceDiff(ws.id)
      : await api.compareCheckpoints(ws.id, diffFrom.value, diffTo.value === 'live' ? undefined : diffTo.value)
    if (request !== diffRequest) return
    diffStat.value = res.stat
    diffPatch.value = res.patch
  } catch (err) {
    if (request === diffRequest) diffError.value = (err as Error).message
  } finally {
    if (request === diffRequest) loadingDiff.value = false
  }
}

async function refreshInspection() {
  await Promise.all([loadCheckpoints(), loadDiff()])
}

function selectCheckpoint(id: string) {
  diffFrom.value = id
  diffTo.value = 'live'
}

async function saveCheckpoint() {
  const ws = selectedWS.value
  if (!ws || ws.lock_run_id || savingCheckpoint.value) return

  const { confirmed, value } = await askConfirm({
    title: `Save checkpoint for ${ws.name}?`,
    message: 'The checkpoint captures the current worktree, including untracked files that Git does not ignore.',
    confirmLabel: 'Save checkpoint',
    input: { label: 'Summary', required: true },
  })
  if (!confirmed || !value.trim() || selectedWS.value?.id !== ws.id || selectedWS.value.lock_run_id) return

  savingCheckpoint.value = true
  try {
    const checkpoint = await api.saveCheckpoint(ws.id, value.trim())
    if (selectedWS.value?.id === ws.id) {
      checkpoints.value = [checkpoint, ...checkpoints.value.filter((cp) => cp.id !== checkpoint.id)]
      selectCheckpoint(checkpoint.id)
      void loadCheckpoints()
    }
    emit('notify', `Saved checkpoint for ${ws.name}`)
  } catch (err) {
    emit('notify', `Could not save checkpoint. ${(err as Error).message}`, 'error')
  } finally {
    savingCheckpoint.value = false
  }
}

watch(() => props.project?.id, () => { selectedID.value = '' })
watch(() => selectedWS.value?.id, () => {
  checkpoints.value = []
  diffFrom.value = 'base'
  diffTo.value = 'live'
  void loadCheckpoints()
}, { flush: 'sync' })
watch([() => selectedWS.value?.id, diffFrom, diffTo], () => {
  if (diffTo.value !== 'live' && (diffFrom.value === 'base' || diffFrom.value === diffTo.value)) {
    diffTo.value = 'live'
    return
  }
  void loadDiff()
})
watch(currentHandoff, (event) => {
  if (event) void loadCheckpoints()
})

async function triggerHandoff() {
  if (!selectedWS.value || !props.session || !handoffAgent.value) return
  const ws = selectedWS.value
  const sessionId = props.session.id
  const toAgent = handoffAgent.value
  const instruction = handoffInstruction.value.trim() || 'Pick up the remaining work in this worktree.'
  const { confirmed } = await askConfirm({
    title: 'Hand off worktree?',
    message: `Checkpoint ${ws.name} and start ${toAgent} in it with this instruction:\n\n${instruction}`,
    confirmLabel: 'Hand Off',
  })
  if (!confirmed) return
  if (selectedWS.value?.id !== ws.id || selectedWS.value.lock_run_id || props.session?.id !== sessionId) return
  handingOff.value = true
  try {
    const res = await api.handoffWorkspace(ws.id, {
      session_id: sessionId,
      to_agent: toAgent,
      instruction,
      async: true,
    })
    handoffInstruction.value = ''
    if (typeof res.checkpoint_id === 'string' && res.checkpoint_id) {
      const list = localCheckpoints.value[ws.id] || []
      localCheckpoints.value = { ...localCheckpoints.value, [ws.id]: [...list, res.checkpoint_id] }
      if (selectedID.value === ws.id) void loadCheckpoints()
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
  if (pendingMergeIds.value.has(id)) return
  pendingMergeIds.value = new Set(pendingMergeIds.value).add(id)
  try {
    const res = await api.approveMerge(id)
    emit('notify', `Approved merge ${id} -> ${res.commit_sha.slice(0, 8)}`)
    emit('refresh')
  } catch (err) {
    emit('notify', (err as Error).message, 'error')
  } finally {
    const next = new Set(pendingMergeIds.value)
    next.delete(id)
    pendingMergeIds.value = next
  }
}

async function rejectMerge(m: PendingMerge) {
  const id = m.id
  if (pendingMergeIds.value.has(id)) return
  const { confirmed } = await askConfirm({
    title: 'Reject merge?',
    message: `Reject pending merge ${id} for workspace ${m.workspace_id}. The worktree is left unmerged.`,
    confirmLabel: 'Reject Merge',
    danger: true,
  })
  if (!confirmed || pendingMergeIds.value.has(id)) return
  pendingMergeIds.value = new Set(pendingMergeIds.value).add(id)
  try {
    await api.rejectMerge(id)
    emit('notify', `Rejected merge ${id}`)
    emit('refresh')
  } catch (err) {
    emit('notify', (err as Error).message, 'error')
  } finally {
    const next = new Set(pendingMergeIds.value)
    next.delete(id)
    pendingMergeIds.value = next
  }
}

async function rollbackWorkspace() {
  const ws = selectedWS.value
  if (!ws) return
  const preferred = diffFrom.value !== 'base' && diffTo.value === 'live' ? diffFrom.value : ''
  let listed = checkpoints.value.map((cp) => cp.id)
  try {
    listed = (await api.listCheckpoints(ws.id)).checkpoints.map((cp) => cp.id)
  } catch {
    // Fall back to checkpoints seen in this browser session.
  }
  if (selectedID.value !== ws.id) return
  const suggestions = [...new Set([preferred, ...listed, ...checkpointSuggestions.value].filter(Boolean))]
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
  if (!confirmed || !value || selectedWS.value?.id !== ws.id || selectedWS.value.lock_run_id) return
  rollingBack.value = true
  try {
    await api.rollbackWorkspace(ws.id, value)
    emit('notify', `Rolled back ${ws.name} to ${value}`)
    emit('refresh')
    if (selectedID.value === ws.id) await refreshInspection()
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
          <button class="success" :disabled="pendingMergeIds.has(m.id)" @click="approveMerge(m.id)">Approve &amp; Merge</button>
          <button class="danger" :disabled="pendingMergeIds.has(m.id)" @click="rejectMerge(m)">Reject</button>
        </div>
      </div>
    </section>

    <div class="wt-grid">
      <section class="card">
        <div class="section-head">
          <strong>Git Worktrees ({{ workspaces.length }})</strong>
          <button @click="emit('refresh'); refreshInspection()">Refresh</button>
        </div>
        <div v-if="workspaces.length === 0" class="muted">No worktrees registered yet.</div>
        <div class="ws-list">
          <button
            v-for="ws in workspaces"
            :key="ws.id"
            class="ws-card"
            :class="{ selected: selectedWS?.id === ws.id }"
            :aria-pressed="selectedWS?.id === ws.id"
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
          Select a worktree to view its checkpoints, inspect changes or hand it off.
        </div>

        <template v-else>
          <div v-if="!selectedWS.is_main" class="handoff-box">
            <div class="section-head">
              <strong>Cross-Agent Handoff (Same Worktree)</strong>
            </div>
            <div class="handoff-form">
              <select v-model="handoffAgent" aria-label="Agent to hand off to" :disabled="installedAgents.length === 0">
                <option v-for="a in installedAgents" :key="a.agent_id" :value="a.agent_id">
                  {{ a.agent_id }}
                </option>
              </select>
              <input
                v-model="handoffInstruction"
                aria-label="Instructions for the incoming agent"
                placeholder="Instructions for incoming agent (e.g. finish unit tests on Claude's changes)"
              />
              <button class="primary" :disabled="handingOff || !session || !handoffAgent || !!selectedWS.lock_run_id" @click="triggerHandoff">
                {{ handingOff ? 'Handing off…' : 'Hand Off' }}
              </button>
            </div>
          </div>

          <section class="checkpoint-history" aria-label="Checkpoint history" :aria-busy="loadingCheckpoints">
            <div class="section-head">
              <h3>Checkpoint history</h3>
              <button
                type="button"
                :disabled="savingCheckpoint || !!selectedWS.lock_run_id"
                :title="selectedWS.lock_run_id ? 'Worktree is locked by a running agent' : undefined"
                @click="saveCheckpoint"
              >
                {{ savingCheckpoint ? 'Saving…' : 'Save checkpoint' }}
              </button>
            </div>
            <p v-if="checkpointError" class="muted" role="alert">Could not load checkpoints. {{ checkpointError }}</p>
            <p v-else-if="loadingCheckpoints && !checkpoints.length" class="muted" role="status">Loading checkpoints…</p>
            <p v-else-if="!checkpoints.length" class="muted">No checkpoints recorded for this worktree.</p>
            <ol v-if="checkpoints.length" class="checkpoint-list">
              <li v-for="cp in checkpoints" :key="cp.id" class="checkpoint-row">
                <button type="button" :aria-pressed="diffFrom === cp.id" @click="selectCheckpoint(cp.id)">
                  <span class="checkpoint-summary">{{ cp.summary || cp.id }}</span>
                  <span class="checkpoint-meta muted">
                    <span v-if="cp.summary" class="mono">{{ cp.id }}</span>
                    <time :datetime="cp.created_at">{{ formatCheckpointDate(cp.created_at) }}</time>
                  </span>
                </button>
                <button
                  v-if="session" type="button" class="fork-button" :disabled="forking"
                  :title="`Start a new conversation in a new worktree holding this checkpoint's files`"
                  :aria-label="`Fork from checkpoint ${cp.summary || cp.id}`"
                  @click="emit('fork', cp.id)"
                >Fork</button>
              </li>
            </ol>
            <button v-if="checkpointError" type="button" @click="loadCheckpoints">Retry loading checkpoints</button>
          </section>

          <section aria-label="Compare changes">
            <h3>Compare changes</h3>
            <div class="compare-controls">
              <label>
                From
                <select v-model="diffFrom">
                  <option value="base">Base commit</option>
                  <option v-for="cp in checkpoints" :key="cp.id" :value="cp.id">
                    {{ cp.summary ? `${cp.summary} (${cp.id})` : cp.id }}
                  </option>
                </select>
              </label>
              <label>
                To
                <select v-model="diffTo" :disabled="diffFrom === 'base'">
                  <option value="live">Live worktree</option>
                  <option v-for="cp in checkpoints" :key="cp.id" :value="cp.id" :disabled="cp.id === diffFrom">
                    {{ cp.summary ? `${cp.summary} (${cp.id})` : cp.id }}
                  </option>
                </select>
              </label>
            </div>

            <div v-if="loadingDiff" class="muted" role="status">Loading comparison…</div>
            <div v-else-if="diffError" role="alert">
              <p>Could not load comparison. {{ diffError }}</p>
              <button type="button" @click="loadDiff">Retry comparison</button>
            </div>
            <template v-else>
              <pre v-if="diffStat" class="muted mono diff-stat" aria-label="Change statistics">{{ diffStat }}</pre>
              <p v-if="diffLines.length === 0" class="muted" role="status">No changes between the selected versions.</p>
              <template v-else>
                <label v-if="diffFiles.length > 1" class="file-filter">
                  Show file
                  <select v-model="diffFile" @change="showAllDiff = false">
                    <option value="all">All files ({{ diffFiles.length }})</option>
                    <option v-for="(file, index) in diffFiles" :key="index" :value="String(index)">
                      {{ file.split('\n', 1)[0]?.replace(/^diff --git /, '') }}
                    </option>
                  </select>
                </label>
                <div class="diff-view" tabindex="0" role="region" aria-label="Unified diff">
                  <div v-for="({ line, style }, i) in visibleDiffLines" :key="i" :class="style">{{ line || ' ' }}</div>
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
          </section>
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
.checkpoint-history {
  border-block: 1px solid var(--border);
  padding-block: 12px;
  margin-bottom: 14px;
}
h3 {
  margin: 0 0 8px;
  font-size: 14px;
}
.checkpoint-history .section-head h3 {
  margin: 0;
}
.checkpoint-list {
  list-style: none;
  margin: 0;
  padding: 0 0 0 10px;
  border-left: 2px solid var(--border-strong);
  max-height: 17rem;
  overflow: auto;
}
.checkpoint-list button {
  width: 100%;
  background: transparent;
  border-color: transparent;
  text-align: left;
  overflow-wrap: anywhere;
}
.checkpoint-list button[aria-pressed="true"] {
  background: var(--primary-bg);
  border-color: var(--primary);
}
.checkpoint-list button:hover {
  border-color: var(--primary);
}
.checkpoint-row {
  display: flex;
  gap: 6px;
  align-items: stretch;
}
.checkpoint-row > button:first-child {
  flex: 1;
  min-width: 0;
}
.fork-button {
  flex-shrink: 0;
  font-size: 12px;
}
.checkpoint-summary {
  display: block;
}
.checkpoint-meta {
  display: flex;
  flex-wrap: wrap;
  column-gap: 12px;
  font-size: 12px;
}
.compare-controls {
  display: grid;
  grid-template-columns: repeat(2, minmax(0, 1fr));
  gap: 8px;
  margin-bottom: 12px;
}
.compare-controls label,
.file-filter {
  display: grid;
  gap: 4px;
  min-width: 0;
}
.file-filter {
  margin-bottom: 8px;
}
.compare-controls select,
.file-filter select {
  width: 100%;
}
.diff-stat {
  overflow: auto;
  font-size: 12px;
}
.diff-view > div {
  min-width: max-content;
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
  gap: 8px;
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
