<script setup lang="ts">
import { computed, ref } from 'vue'
import { api } from '../api'
import type { AgentHealth, PendingMerge, Project, Session, Workspace } from '../types'

const props = defineProps<{
  project: Project | null
  session: Session | null
  workspaces: Workspace[]
  merges: PendingMerge[]
  agents: AgentHealth[]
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

const diffLines = computed(() =>
  diffPatch.value ? diffPatch.value.split('\n') : [],
)

function lineClass(line: string): string {
  if (line.startsWith('+') && !line.startsWith('+++')) return 'diff-line-add'
  if (line.startsWith('-') && !line.startsWith('---')) return 'diff-line-del'
  if (line.startsWith('@@')) return 'diff-line-hunk'
  return ''
}

async function inspectWorkspace(ws: Workspace) {
  selectedWS.value = ws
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
  handingOff.value = true
  try {
    const res = await api.handoffWorkspace(selectedWS.value.id, {
      session_id: props.session.id,
      to_agent: handoffAgent.value,
      instruction: handoffInstruction.value.trim() || 'Pick up the remaining work in this worktree.',
      async: true,
    })
    handoffInstruction.value = ''
    emit('notify', `Started handoff of ${selectedWS.value.name} -> ${handoffAgent.value} (run ${res.run_id})`)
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

async function rejectMerge(id: string) {
  try {
    await api.rejectMerge(id)
    emit('notify', `Rejected merge ${id}`)
    emit('refresh')
  } catch (err) {
    emit('notify', (err as Error).message, 'error')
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
          <button class="danger" @click="rejectMerge(m.id)">Reject</button>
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
              <select v-model="handoffAgent">
                <option v-for="a in agents" :key="a.agent_id" :value="a.agent_id">
                  {{ a.agent_id }}
                </option>
              </select>
              <input
                v-model="handoffInstruction"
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
            <div v-else class="diff-view">
              <div v-for="(line, i) in diffLines" :key="i" :class="lineClass(line)">{{ line || ' ' }}</div>
            </div>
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
  grid-template-columns: 320px 1fr;
  gap: 14px;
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
</style>
