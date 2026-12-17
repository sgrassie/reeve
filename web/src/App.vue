<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { api, subscribeEvents } from './api'
import { connection } from './connection'
import { confirmState } from './composables/useConfirm'
import ConfirmDialog from './components/ConfirmDialog.vue'
import ConsoleView from './components/ConsoleView.vue'
import MemoryView from './components/MemoryView.vue'
import ProjectBrowserModal from './components/ProjectBrowserModal.vue'
import QuotaPillBar from './components/QuotaPillBar.vue'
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

type Tab = 'console' | 'worktrees' | 'memory' | 'quotas'

const activeTab = ref<Tab>('console')
const showProjectBrowser = ref(false)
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
const POLL_MS = 20_000

// bootstrapped is false until the first full load succeeds; until then Retry
// re-runs bootstrap() rather than a plain refresh.
const bootstrapped = ref(false)
const bootstrapError = ref('')
const retrying = ref(false)

function notify(text: string, kind: 'info' | 'error' = 'info') {
  toast.value = { kind, text }
  window.setTimeout(() => {
    if (toast.value?.text === text) toast.value = null
  }, 4500)
}

const pendingMergeCount = computed(() => merges.value.length)

const selectedAgentHealth = computed(() =>
  activeSession.value ? agents.value.find((a) => a.agent_id === activeSession.value!.orchestrator_agent) : undefined,
)

const orchestratorHealth = computed<{ level: 'green' | 'amber' | 'red'; text: string }>(() => {
  const agentId = activeSession.value?.orchestrator_agent || ''
  const a = selectedAgentHealth.value
  if (!a) {
    return agents.value.length === 0
      ? { level: 'amber', text: 'Agent health not loaded yet' }
      : { level: 'amber', text: `${agentId} is not in the configured fleet` }
  }
  if (!a.installed) return { level: 'red', text: `${a.agent_id} CLI is missing (${a.binary || 'binary not found'})` }
  if (a.error) return { level: 'red', text: `${a.agent_id} is unhealthy: ${a.error}` }
  return { level: 'green', text: `${a.agent_id} is installed (${a.binary})` }
})

const connectionBanner = computed<{ kind: 'auth' | 'offline'; text: string } | null>(() => {
  if (connection.unauthorised) return { kind: 'auth', text: '' }
  if (connection.apiDown) {
    return { kind: 'offline', text: 'Cannot reach the mousagetes daemon. Check that it is running.' }
  }
  if (!bootstrapped.value && bootstrapError.value) {
    return { kind: 'offline', text: `Could not load the dashboard: ${bootstrapError.value}` }
  }
  if (connection.streamDown) {
    return { kind: 'offline', text: 'Live event stream disconnected. Reconnecting…' }
  }
  return null
})

async function refreshFleet() {
  const h = await api.health()
  agents.value = h.fleet.agents || []
  models.value = h.fleet.models || []
  quotas.value = h.fleet.quotas || []
}

// Fetches project data needed by the current view. Sessions, pending merges and
// memory feed sidebar badges, so they always refresh; workspaces and session
// runs only refresh when their tab is shown (switching tab triggers a refresh).
async function refreshProjectData() {
  if (!activeProject.value) return
  const pid = activeProject.value.id
  const tab = activeTab.value
  const [wsList, mrgList, memList, sessList] = await Promise.all([
    tab === 'worktrees' ? api.listWorkspaces(pid) : Promise.resolve(null),
    api.listMerges(pid, 'pending'),
    api.listMemory(pid),
    api.listSessions(pid),
  ])
  if (activeProject.value?.id !== pid) return
  if (wsList) workspaces.value = wsList
  merges.value = mrgList
  memory.value = memList
  sessions.value = sessList
  if (activeSession.value && tab === 'console') {
    const detail = await api.getSession(activeSession.value.id)
    if (activeSession.value?.id === detail.session.id) {
      activeSession.value = detail.session
      runs.value = detail.runs || []
    }
  }
}

function reportError(err: unknown) {
  // Connection-level failures already show the persistent banner.
  if (connection.unauthorised || connection.apiDown) return
  notify((err as Error).message, 'error')
}

function safeRefreshProjectData() {
  return refreshProjectData().catch(reportError)
}

function safeRefreshFleet() {
  return refreshFleet().catch(reportError)
}

async function refreshAll() {
  await Promise.all([refreshFleet(), refreshProjectData()])
}

function attachSSE(sessionId: string) {
  if (stopSSE) stopSSE()
  let wasDown = false
  stopSSE = subscribeEvents(sessionId, {
    onEvent: (env) => {
      liveEvents.value = [...liveEvents.value.slice(-199), env]
      if (env.type === 'quota.updated') {
        void refreshFleet().catch(() => {})
      } else if (
        env.type === 'merge.pending' ||
        env.type === 'workspace.merged' ||
        env.type === 'merge.rejected' ||
        env.type === 'run.status' ||
        env.type === 'run.handoff' ||
        env.type === 'session.orchestrator_switched'
      ) {
        void refreshProjectData().catch(() => {})
      }
    },
    onOpen: () => {
      // Events may have been missed while disconnected: catch up once.
      if (wasDown) {
        wasDown = false
        void refreshAll().catch(() => {})
      }
    },
    onError: () => {
      wasDown = true
    },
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

async function selectProject(project: Project) {
  activeProject.value = project
  activeSession.value = null
  runs.value = []
  liveEvents.value = []
  workspaces.value = []
  await refreshProjectData()
  if (sessions.value.length > 0) {
    await selectSession(sessions.value[0])
  } else {
    await createSession({
      projectDir: project.root_path,
      orchestrator: project.default_orchestrator || defaultOrchestrator.value,
    })
  }
}

async function onProjectAdded(project: Project) {
  showProjectBrowser.value = false
  projects.value = await api.listProjects()
  await selectProject(project)
  notify(`Opened project "${project.name}"`)
}

function onProjectSelect(ev: Event) {
  const id = (ev.target as HTMLSelectElement).value
  const p = projects.value.find((x) => x.id === id)
  if (p) void selectProject(p)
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
  bootstrapError.value = ''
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
    bootstrapped.value = true
  } catch (err) {
    bootstrapError.value = (err as Error).message
  }
}

async function retryConnection() {
  if (retrying.value) return
  retrying.value = true
  try {
    if (!bootstrapped.value) {
      await bootstrap()
    } else {
      await refreshAll()
      // Reopen the event stream straight away rather than waiting for its backoff.
      if (connection.streamDown && activeSession.value) attachSSE(activeSession.value.id)
    }
  } catch {
    // The banner reflects the failure via the shared connection state.
  } finally {
    retrying.value = false
  }
}

// Poll only while the page is visible; refresh once on becoming visible again.
function startPolling() {
  if (pollTimer !== null) return
  pollTimer = window.setInterval(() => {
    if (document.hidden || !bootstrapped.value) return
    void refreshAll().catch(() => {})
  }, POLL_MS)
}

function stopPolling() {
  if (pollTimer !== null) window.clearInterval(pollTimer)
  pollTimer = null
}

function onVisibilityChange() {
  if (document.hidden) {
    stopPolling()
    return
  }
  if (bootstrapped.value) void refreshAll().catch(() => {})
  startPolling()
}

// Data for the newly shown tab may be stale because polling skips hidden tabs.
watch(activeTab, () => {
  void refreshProjectData().catch((err) => notify((err as Error).message, 'error'))
})

onMounted(() => {
  void bootstrap()
  document.addEventListener('visibilitychange', onVisibilityChange)
  if (!document.hidden) startPolling()
})

onBeforeUnmount(() => {
  if (stopSSE) stopSSE()
  stopPolling()
  document.removeEventListener('visibilitychange', onVisibilityChange)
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
      <QuotaPillBar
        :quotas="quotas"
        @refresh="safeRefreshFleet"
        @open-quotas="activeTab = 'quotas'"
        @notify="notify"
      />
    </header>

    <div
      v-if="connectionBanner"
      class="conn-banner"
      :class="connectionBanner.kind"
      role="alert"
    >
      <div v-if="connectionBanner.kind === 'auth'" class="conn-text">
        <strong>Not authorised.</strong>
        Open the Web UI with <code>mousagetes web</code>, or append
        <code>?token=&lt;token&gt;</code> from <code>&lt;state dir&gt;/daemon.token</code> to the URL.
      </div>
      <div v-else class="conn-text">
        <strong>Disconnected.</strong> {{ connectionBanner.text }}
      </div>
      <button type="button" class="conn-retry" :disabled="retrying" @click="retryConnection">
        {{ retrying ? 'Retrying…' : 'Retry' }}
      </button>
    </div>

    <div class="layout">
      <aside class="sidebar">
        <div class="sidebar-section">
          <div class="section-row">
            <span class="section-label">Project</span>
            <button type="button" class="mini-btn" @click="showProjectBrowser = true">+ Add</button>
          </div>
          <select
            :value="activeProject?.id || ''"
            @change="onProjectSelect"
          >
            <option v-for="p in projects" :key="p.id" :value="p.id">
              {{ p.name }}
            </option>
          </select>
        </div>

        <nav class="nav">
          <button :class="{ active: activeTab === 'console' }" @click="activeTab = 'console'">
            Console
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
          <div class="section-row">
            <label class="section-label" for="orch-select">Primary Orchestrator</label>
            <span
              class="health-dot"
              :class="orchestratorHealth.level"
              role="img"
              :aria-label="orchestratorHealth.text"
              :title="orchestratorHealth.text"
            />
          </div>
          <select
            id="orch-select"
            :value="activeSession.orchestrator_agent"
            :aria-describedby="orchestratorHealth.level !== 'green' ? 'orch-health' : undefined"
            @change="switchOrchestrator(($event.target as HTMLSelectElement).value)"
          >
            <option v-for="a in agents" :key="a.agent_id" :value="a.agent_id">
              {{ a.agent_id }}{{ a.installed ? (a.error ? ' (unhealthy)' : '') : ' (missing)' }}
            </option>
          </select>
          <div v-if="orchestratorHealth.level !== 'green'" id="orch-health" class="health-warn" :class="orchestratorHealth.level">
            {{ orchestratorHealth.text }}
            <button type="button" class="link-btn" @click="activeTab = 'quotas'">Fleet health</button>
          </div>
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
        <div class="toast-region" role="status" aria-live="polite" aria-atomic="true">
          <div v-if="toast" class="toast" :class="toast.kind">
            {{ toast.text }}
          </div>
        </div>

        <ConsoleView
          v-if="activeTab === 'console'"
          :session="activeSession"
          :runs="runs"
          :live-events="liveEvents"
          :agents="agents"
          @refresh="safeRefreshProjectData"
          @notify="notify"
        />

        <WorktreesView
          v-else-if="activeTab === 'worktrees'"
          :project="activeProject"
          :session="activeSession"
          :workspaces="workspaces"
          :merges="merges"
          :agents="agents"
          :live-events="liveEvents"
          @refresh="safeRefreshProjectData"
          @notify="notify"
        />

        <MemoryView
          v-else-if="activeTab === 'memory'"
          :project="activeProject"
          :entries="memory"
          @refresh="safeRefreshProjectData"
          @notify="notify"
        />

        <QuotasView
          v-else
          :quotas="quotas"
          :agents="agents"
          :models="models"
          @refresh="safeRefreshFleet"
          @notify="notify"
        />
      </main>
    </div>

    <ProjectBrowserModal
      v-if="showProjectBrowser"
      :default-orchestrator="activeSession?.orchestrator_agent || defaultOrchestrator"
      :existing-paths="projects.map((p) => p.root_path)"
      @close="showProjectBrowser = false"
      @added="onProjectAdded"
      @notify="notify"
    />

    <ConfirmDialog v-if="confirmState.open && confirmState.options" />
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
  grid-template-columns: 230px minmax(0, 1fr);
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
.section-row {
  display: flex;
  align-items: center;
  justify-content: space-between;
}
.mini-btn {
  padding: 2px 7px;
  font-size: 11px;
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
.conn-banner {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: 12px;
  padding: 8px 16px;
  border-bottom: 1px solid rgba(248, 113, 113, 0.45);
  background: #231116;
  color: var(--red);
  font-size: 13px;
}
.conn-banner.offline {
  border-bottom-color: rgba(251, 191, 36, 0.45);
  background: #221c0e;
  color: var(--amber);
}
.conn-text {
  min-width: 0;
  word-break: break-word;
}
.conn-text code {
  font-family: var(--font-mono);
  background: rgba(0, 0, 0, 0.3);
  padding: 0 4px;
  border-radius: 4px;
}
.conn-retry {
  flex-shrink: 0;
  padding: 3px 10px;
  font-size: 12px;
}
.health-dot {
  width: 9px;
  height: 9px;
  border-radius: 50%;
  flex-shrink: 0;
  background: var(--green);
  box-shadow: 0 0 0 2px var(--green-bg);
}
.health-dot.amber {
  background: var(--amber);
  box-shadow: 0 0 0 2px var(--amber-bg);
}
.health-dot.red {
  background: var(--red);
  box-shadow: 0 0 0 2px var(--red-bg);
}
.health-warn {
  font-size: 12px;
  line-height: 1.4;
  word-break: break-word;
}
.health-warn.amber {
  color: var(--amber);
}
.health-warn.red {
  color: var(--red);
}
.link-btn {
  border: none;
  background: transparent;
  padding: 0 0 0 4px;
  color: var(--accent);
  text-decoration: underline;
  font-size: 12px;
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

@media (max-width: 900px) {
  .shell {
    height: auto;
    min-height: 100vh;
  }
  .layout {
    grid-template-columns: minmax(0, 1fr);
  }
  .sidebar {
    border-right: none;
    border-bottom: 1px solid var(--border);
    overflow-y: visible;
  }
  .nav {
    flex-direction: row;
    flex-wrap: wrap;
  }
  .nav button {
    flex: 1 1 140px;
  }
  .session-list {
    max-height: 160px;
  }
  .content {
    overflow-y: visible;
    padding: 12px;
  }
  .toast {
    left: 12px;
    right: 12px;
    bottom: 12px;
  }
}
</style>
