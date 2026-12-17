<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { api, formatResetCountdown, formatTokens, subscribeEvents } from './api'
import CockpitView from './components/CockpitView.vue'
import MemoryView from './components/MemoryView.vue'
import QuotasView from './components/QuotasView.vue'
import WorktreesView from './components/WorktreesView.vue'
import type {
  AgentHealth,
  MemoryEntry,
  ModelInfo,
  PendingMerge,
  PoolStatus,
  Project,
  Run,
  Session,
  SSEEnvelope,
  Workspace,
} from './types'

type Tab = 'cockpit' | 'worktrees' | 'memory' | 'quotas'

const activeTab = ref<Tab>('cockpit')
const defaultProjectDir = ref('')
const defaultOrchestrator = ref('claude')
const projects = ref<Project[]>([])
const activeProject = ref<Project | null>(null)
const sessions = ref<Session[]>([])
const activeSession = ref<Session | null>(null)
const runs = ref<Run[]>([])
const liveEvents = ref<SSEEnvelope[]>([])

const agents = ref<AgentHealth[]>([])
const models = ref<ModelInfo[]>([])
const quotas = ref<PoolStatus[]>([])
const workspaces = ref<Workspace[]>([])
const merges = ref<PendingMerge[]>([])
const memory = ref<MemoryEntry[]>([])

const toast = ref<{ kind: 'info' | 'error'; text: string } | null>(null)
let stopSSE: (() => void) | null = null
let pollTimer: number | null = null

function notify(text: string, kind: 'info' | 'error' = 'info') {
  toast.value = { kind, text }
  window.setTimeout(() => {
    if (toast.value?.text === text) toast.value = null
  }, 4500)
}

const pendingMergeCount = computed(() => merges.value.length)

async function refreshFleet() {
  const h = await api.health()
  agents.value = h.fleet.agents || []
  models.value = h.fleet.models || []
  quotas.value = h.fleet.quotas || []
}

async function refreshProjectData() {
  if (!activeProject.value) return
  const pid = activeProject.value.id
  const [wsList, mrgList, memList, sessList] = await Promise.all([
    api.listWorkspaces(pid),
    api.listMerges(pid, 'pending'),
    api.listMemory(pid),
    api.listSessions(pid),
  ])
  workspaces.value = wsList
  merges.value = mrgList
  memory.value = memList
  sessions.value = sessList
  if (activeSession.value) {
    const detail = await api.getSession(activeSession.value.id)
    activeSession.value = detail.session
    runs.value = detail.runs || []
  }
}

function attachSSE(sessionId: string) {
  if (stopSSE) stopSSE()
  stopSSE = subscribeEvents(sessionId, (env) => {
    liveEvents.value = [...liveEvents.value.slice(-199), env]
    if (env.type === 'quota.updated') {
      void refreshFleet()
    } else if (
      env.type === 'merge.pending' ||
      env.type === 'workspace.merged' ||
      env.type === 'merge.rejected' ||
      env.type === 'run.status' ||
      env.type === 'run.handoff' ||
      env.type === 'session.orchestrator_switched'
    ) {
      void refreshProjectData()
    }
  })
}

async function selectSession(sess: Session) {
  activeSession.value = sess
  liveEvents.value = []
  const detail = await api.getSession(sess.id)
  activeSession.value = detail.session
  runs.value = detail.runs || []
  attachSSE(sess.id)
}

async function createSession(opts: { projectDir: string; orchestrator: string; title?: string }) {
  try {
    const { project, session } = await api.createSession({
      project_dir: opts.projectDir || defaultProjectDir.value,
      orchestrator: opts.orchestrator || defaultOrchestrator.value,
      title: opts.title,
    })
    activeProject.value = project
    projects.value = await api.listProjects()
    await selectSession(session)
    await refreshProjectData()
    notify(`Created session "${session.title}" (${session.orchestrator_agent})`)
  } catch (err) {
    notify((err as Error).message, 'error')
  }
}

async function switchOrchestrator(agent: string) {
  if (!activeSession.value) return
  try {
    activeSession.value = await api.switchOrchestrator(activeSession.value.id, agent)
    notify(`Switched orchestrator to ${agent}`)
    await refreshProjectData()
  } catch (err) {
    notify((err as Error).message, 'error')
  }
}

async function bootstrap() {
  try {
    const [bs, projs] = await Promise.all([api.bootstrap(), api.listProjects(), refreshFleet()])
    defaultProjectDir.value = bs.default_project_dir
    defaultOrchestrator.value = bs.default_orchestrator
    projects.value = projs

    if (projs.length > 0) {
      activeProject.value = projs[0]
      await refreshProjectData()
      if (sessions.value.length > 0) {
        await selectSession(sessions.value[0])
      } else if (defaultProjectDir.value) {
        await createSession({ projectDir: defaultProjectDir.value, orchestrator: defaultOrchestrator.value })
      }
    } else if (defaultProjectDir.value) {
      await createSession({ projectDir: defaultProjectDir.value, orchestrator: defaultOrchestrator.value })
    }
  } catch (err) {
    notify((err as Error).message, 'error')
  }
}

function pillClass(ps: PoolStatus): string {
  const w = ps.windows['5h'] || ps.windows['local'] || ps.windows['shared']
  if (!w || w.utilization_pct === undefined) return 'green'
  if (w.utilization_pct >= 85) return 'red'
  if (w.utilization_pct >= 60) return 'amber'
  return 'green'
}

function pillSummary(ps: PoolStatus): string {
  if (ps.pool.plan_type === 'sub_shared') {
    const w = ps.windows['shared']
    return `${ps.pool.id} ${formatTokens(w?.usage.total_tokens ?? 0)} (shared)`
  }
  if (ps.pool.plan_type === 'local') {
    const w = ps.windows['local']
    const slots = w?.utilization_pct !== undefined ? `${w.utilization_pct.toFixed(0)}% slots` : 'local'
    return `${ps.pool.id} ${formatTokens(w?.usage.total_tokens ?? 0)} · ${slots}`
  }
  const w5 = ps.windows['5h']
  const pct = w5?.utilization_pct !== undefined ? ` ${w5.utilization_pct.toFixed(0)}%` : ''
  const reset = w5?.resets_in_sec ? ` ↻${formatResetCountdown(w5.resets_in_sec)}` : ''
  return `${ps.pool.id} ${formatTokens(w5?.usage.total_tokens ?? 0)}${pct}${reset}`
}

onMounted(() => {
  void bootstrap()
  pollTimer = window.setInterval(() => {
    void refreshFleet()
    void refreshProjectData()
  }, 20_000)
})

onBeforeUnmount(() => {
  if (stopSSE) stopSSE()
  if (pollTimer) window.clearInterval(pollTimer)
})
</script>

<template>
  <div class="shell">
    <header class="topbar">
      <div class="brand">
        <span class="brand-pill">MOUSAGETES</span>
        <span v-if="activeProject" class="project-name">{{ activeProject.name }}</span>
        <span v-if="activeSession" class="badge primary">
          orch: {{ activeSession.orchestrator_agent }}
        </span>
      </div>
      <div class="quota-strip">
        <span v-for="ps in quotas" :key="ps.pool.id" class="badge mono" :class="pillClass(ps)">
          {{ pillSummary(ps) }}
        </span>
      </div>
    </header>

    <div class="layout">
      <aside class="sidebar">
        <nav class="nav">
          <button :class="{ active: activeTab === 'cockpit' }" @click="activeTab = 'cockpit'">
            Cockpit
          </button>
          <button :class="{ active: activeTab === 'worktrees' }" @click="activeTab = 'worktrees'">
            Worktrees &amp; Diffs
            <span v-if="pendingMergeCount > 0" class="badge amber">{{ pendingMergeCount }}</span>
          </button>
          <button :class="{ active: activeTab === 'memory' }" @click="activeTab = 'memory'">
            Shared Memory
            <span class="badge">{{ memory.length }}</span>
          </button>
          <button :class="{ active: activeTab === 'quotas' }" @click="activeTab = 'quotas'">
            Quotas &amp; Fleet
          </button>
        </nav>

        <div class="sidebar-section" v-if="activeSession">
          <div class="section-label">Primary Orchestrator</div>
          <select
            :value="activeSession.orchestrator_agent"
            @change="switchOrchestrator(($event.target as HTMLSelectElement).value)"
          >
            <option v-for="a in agents" :key="a.agent_id" :value="a.agent_id">
              {{ a.agent_id }}{{ a.installed ? '' : ' (missing)' }}
            </option>
          </select>
        </div>

        <div class="sidebar-section">
          <div class="section-label">Sessions</div>
          <div class="session-list">
            <button
              v-for="s in sessions"
              :key="s.id"
              class="session-btn"
              :class="{ active: activeSession?.id === s.id }"
              @click="selectSession(s)"
            >
              <span class="session-title">{{ s.title }}</span>
              <span class="muted mono" style="font-size: 11px">{{ s.orchestrator_agent }}</span>
            </button>
          </div>
          <button
            class="primary"
            style="width: 100%; margin-top: 8px"
            @click="createSession({ projectDir: activeProject?.root_path || defaultProjectDir, orchestrator: activeSession?.orchestrator_agent || defaultOrchestrator })"
          >
            + New Session
          </button>
        </div>
      </aside>

      <main class="content">
        <div v-if="toast" class="toast" :class="toast.kind">
          {{ toast.text }}
        </div>

        <CockpitView
          v-if="activeTab === 'cockpit'"
          :session="activeSession"
          :runs="runs"
          :live-events="liveEvents"
          :agents="agents"
          @refresh="refreshProjectData"
          @notify="notify"
        />

        <WorktreesView
          v-else-if="activeTab === 'worktrees'"
          :project="activeProject"
          :session="activeSession"
          :workspaces="workspaces"
          :merges="merges"
          :agents="agents"
          @refresh="refreshProjectData"
          @notify="notify"
        />

        <MemoryView
          v-else-if="activeTab === 'memory'"
          :project="activeProject"
          :entries="memory"
          @refresh="refreshProjectData"
          @notify="notify"
        />

        <QuotasView
          v-else
          :quotas="quotas"
          :agents="agents"
          :models="models"
          @refresh="refreshFleet"
          @notify="notify"
        />
      </main>
    </div>
  </div>
</template>

<style scoped>
.shell {
  display: flex;
  flex-direction: column;
  height: 100vh;
}
.topbar {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 16px;
  padding: 10px 16px;
  background: var(--bg-elev);
  border-bottom: 1px solid var(--border);
  flex-wrap: wrap;
}
.brand {
  display: flex;
  align-items: center;
  gap: 10px;
}
.brand-pill {
  background: var(--primary);
  color: #0b0f17;
  font-weight: 800;
  letter-spacing: 0.06em;
  font-size: 12px;
  padding: 3px 9px;
  border-radius: 6px;
}
.project-name {
  font-weight: 600;
}
.quota-strip {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}
.layout {
  display: grid;
  grid-template-columns: 230px 1fr;
  flex: 1;
  min-height: 0;
}
.sidebar {
  background: var(--bg-elev);
  border-right: 1px solid var(--border);
  padding: 12px;
  display: flex;
  flex-direction: column;
  gap: 16px;
  overflow-y: auto;
}
.nav {
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.nav button {
  display: flex;
  align-items: center;
  justify-content: space-between;
  text-align: left;
  padding: 8px 10px;
}
.nav button.active {
  background: var(--primary-bg);
  border-color: rgba(167, 139, 250, 0.45);
  color: var(--primary);
  font-weight: 600;
}
.sidebar-section {
  display: flex;
  flex-direction: column;
  gap: 6px;
}
.section-label {
  font-size: 11px;
  text-transform: uppercase;
  letter-spacing: 0.08em;
  color: var(--text-muted);
}
.session-list {
  display: flex;
  flex-direction: column;
  gap: 4px;
  max-height: 220px;
  overflow-y: auto;
}
.session-btn {
  display: flex;
  flex-direction: column;
  align-items: flex-start;
  padding: 6px 8px;
}
.session-btn.active {
  border-color: var(--primary);
  background: var(--primary-bg);
}
.session-title {
  font-size: 13px;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  max-width: 100%;
}
.content {
  padding: 16px;
  overflow-y: auto;
  position: relative;
  display: flex;
  flex-direction: column;
  min-height: 0;
}
.toast {
  position: fixed;
  bottom: 20px;
  right: 20px;
  z-index: 50;
  padding: 10px 14px;
  border-radius: 8px;
  border: 1px solid var(--border-strong);
  background: var(--bg-panel);
  box-shadow: 0 8px 24px rgba(0, 0, 0, 0.45);
}
.toast.error {
  border-color: var(--red);
  color: var(--red);
  background: #231116;
}
</style>
