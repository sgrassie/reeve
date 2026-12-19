<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, shallowRef, watch } from 'vue'
import { api, subscribeEvents } from './api'
import { agentName, isRunning, readPreference, savePreference } from './chat'
import {
  attentionBadge, attentionSummary, newlyFlagged, nextAttentionTarget, notificationsEnabled, setNotificationsEnabled, shouldNotify,
  type AttentionSnapshot,
} from './attention'
import { connection } from './connection'
import { confirmState } from './composables/useConfirm'
import ConfirmDialog from './components/ConfirmDialog.vue'
import AppIcon from './components/AppIcon.vue'
import ConsoleView from './components/ConsoleView.vue'
import MemoryView from './components/MemoryView.vue'
import ProjectBrowserModal from './components/ProjectBrowserModal.vue'
import QuotaPillBar from './components/QuotaPillBar.vue'
import QuotasView from './components/QuotasView.vue'
import WorktreesView from './components/WorktreesView.vue'
import type {
  AgentHealth, MemoryEntry, ModelInfo, PendingMerge, PoolStatus, Project, Run, Session, SSEEnvelope, Workspace,
} from './types'

type Tab = 'console' | 'worktrees' | 'memory' | 'quotas'
const tabs: { id: Tab; name: string; icon: string }[] = [
  { id: 'console', name: 'Conversation', icon: 'chat' },
  { id: 'worktrees', name: 'Worktrees & diffs', icon: 'branch' },
  { id: 'memory', name: 'Shared memory', icon: 'memory' },
  { id: 'quotas', name: 'Quotas & fleet', icon: 'gauge' },
]

const activeTab = ref<Tab>('console')
const navOpen = ref(readPreference('navigation-open', window.innerWidth > 760))
watch(navOpen, value => savePreference('navigation-open', value))
const showProjectBrowser = ref(false)
const defaultProjectDir = ref('')
const defaultOrchestrator = ref('claude')
const projects = ref<Project[]>([])
const activeProject = ref<Project | null>(null)
const sessions = ref<Session[]>([])
const activeSession = ref<Session | null>(null)
const runs = ref<Run[]>([])
const liveEvents = ref<SSEEnvelope[]>([])
const runEvents = shallowRef<Record<string, Map<number, SSEEnvelope>>>({})
const eventSeqSeen = new Map<string, Set<number>>()
const NON_RENDERED_EVENTS = new Set(['run.thought', 'run.usage', 'run.rate_limit'])
let eventFlushRAF: number | undefined
const connected = ref(false)
const loading = ref(true)
const loadError = ref('')
const switching = ref(false)
const creating = ref(false)

const agents = ref<AgentHealth[]>([])
const models = ref<ModelInfo[]>([])
const quotas = ref<PoolStatus[]>([])
const workspaces = ref<Workspace[]>([])
const merges = ref<PendingMerge[]>([])
const memory = ref<MemoryEntry[]>([])

const attention = ref<AttentionSnapshot>()
const notifyOn = ref(notificationsEnabled())
const notifySupported = typeof Notification !== 'undefined'
const badge = computed(() => attentionBadge(attention.value))

const toast = ref<{ kind: 'info' | 'error'; text: string } | null>(null)
let stopSSE: (() => void) | null = null
let pollTimer: number | undefined
const POLL_MS = 20_000

// bootstrapped is false until the first full load succeeds; until then Retry
// re-runs bootstrap() rather than a plain refresh.
const bootstrapped = ref(false)
const bootstrapError = ref('')
const retrying = ref(false)

const connectionBanner = computed<{ kind: 'auth' | 'offline'; text: string } | null>(() => {
  if (connection.unauthorised) return { kind: 'auth', text: '' }
  if (connection.apiDown) return { kind: 'offline', text: 'Cannot reach the Reeve daemon. Check that it is running.' }
  if (!bootstrapped.value && bootstrapError.value) {
    return { kind: 'offline', text: `Could not load the dashboard: ${bootstrapError.value}` }
  }
  if (connection.streamDown) return { kind: 'offline', text: 'Live event stream disconnected. Reconnecting…' }
  return null
})
let sessionTimer: number | undefined
let projectTimer: number | undefined
let contextVersion = 0
let detailRequest = 0
let projectRequest = 0
let appliedDetail = 0
let appliedProject = 0
let replayNeeded = false
let repairIds = new Set<string>()
const hydrated = new Set<string>()
const hydrating = new Set<string>()
const pendingRepairs = new Set<string>()
let toastTimer: number | undefined
let creatingVersion = -1

function notify(text: string, kind: 'info' | 'error' = 'info') {
  const message = { kind, text }
  toast.value = message
  window.clearTimeout(toastTimer)
  toastTimer = window.setTimeout(() => {
    if (toast.value === message) toast.value = null
  }, 4500)
}

function report(err: unknown) {
  // Connection-level failures already show the persistent banner.
  if (connection.unauthorised || connection.apiDown) return
  notify((err as Error).message, 'error')
}

async function refreshFleet() {
  try {
    const h = await api.health()
    agents.value = h.fleet.agents || []
    models.value = h.fleet.models || []
    quotas.value = h.fleet.quotas || []
  } catch (err) {
    report(err)
  }
}

function scheduleEventFlush() {
  if (eventFlushRAF !== undefined) return
  eventFlushRAF = window.requestAnimationFrame(() => {
    eventFlushRAF = undefined
    // ConsoleView receives the record as a prop and the Maps are not reactive,
    // so hand it a new record: triggerRef on the same object would not reach it.
    runEvents.value = { ...runEvents.value }
  })
}

function addRunEvent(env: SSEEnvelope) {
  if (!env.run_id || env.seq === undefined) return
  let seen = eventSeqSeen.get(env.run_id)
  if (!seen) {
    seen = new Set()
    eventSeqSeen.set(env.run_id, seen)
  }
  if (seen.has(env.seq)) return
  seen.add(env.seq)
  if (NON_RENDERED_EVENTS.has(env.type)) return
  const map = runEvents.value[env.run_id] ||= new Map()
  // Every rendered event is kept: the thread is rebuilt from the full sequence,
  // so dropping early ones would cut the start off a long run.
  map.set(env.seq, env)
  scheduleEventFlush()
}

async function hydrateEvents(candidates: Run[], version: number, repairs = new Set<string>()) {
  for (let offset = 0; offset < candidates.length && version === contextVersion; offset += 8) {
    await Promise.all(candidates.slice(offset, offset + 8).map(async run => {
      if (hydrating.has(run.id)) {
        if (repairs.has(run.id)) pendingRepairs.add(run.id)
        return
      }
      hydrating.add(run.id)
      try {
        const events = await api.runEvents(run.id)
        if (version !== contextVersion) return
        for (const event of events) {
          try {
            addRunEvent({
              type: 'run.' + event.kind,
              session_id: run.session_id,
              run_id: event.run_id,
              seq: event.seq,
              timestamp: event.created_at,
              payload: JSON.parse(event.payload_json) || {},
            })
          } catch {
            // A bad stored event should not hide the rest of the run.
          }
        }
        hydrated.add(run.id)
      } catch {
        // Session details still provide prompts, output and status. Retry on refresh.
        hydrated.delete(run.id)
      } finally {
        if (version === contextVersion) {
          hydrating.delete(run.id)
          if (pendingRepairs.delete(run.id)) {
            void hydrateEvents([run], version)
          }
        }
      }
    }))
  }
}

async function refreshSession(replay = false, repairs = new Set<string>()) {
  const id = activeSession.value?.id
  if (!id) return
  const version = contextVersion
  const request = ++detailRequest
  try {
    const detail = await api.getSession(id)
    if (version !== contextVersion || request < appliedDetail) return
    appliedDetail = request
    activeSession.value = detail.session
    const previous = new Map(runs.value.map(run => [run.id, run.status]))
    runs.value = detail.runs || []
    loadError.value = ''
    loading.value = false
    const candidates = [...runs.value].reverse().filter(run =>
      !hydrated.has(run.id) || repairs.has(run.id) || previous.get(run.id) !== run.status || (replay && isRunning(run.status)),
    )
    void hydrateEvents(candidates, version, repairs)
  } catch (err) {
    if (version !== contextVersion || request < appliedDetail) return
    if (loading.value) loadError.value = (err as Error).message
    else report(err)
    loading.value = false
  }
}

async function refreshProjectData() {
  const pid = activeProject.value?.id
  if (!pid) return
  const request = ++projectRequest
  try {
    const [wsList, mrgList, memList, sessList] = await Promise.all([
      api.listWorkspaces(pid), api.listMerges(pid, 'pending'), api.listMemory(pid), api.listSessions(pid),
    ])
    if (activeProject.value?.id !== pid || request < appliedProject) return
    appliedProject = request
    workspaces.value = wsList
    merges.value = mrgList
    memory.value = memList
    sessions.value = sessList
  } catch (err) {
    if (activeProject.value?.id === pid && request >= appliedProject) report(err)
  }
}

function scheduleRefresh(replay = false, repairId?: string) {
  replayNeeded ||= replay
  if (repairId) repairIds.add(repairId)
  if (sessionTimer !== undefined) return
  sessionTimer = window.setTimeout(() => {
    sessionTimer = undefined
    const replay = replayNeeded
    const repairs = repairIds
    replayNeeded = false
    repairIds = new Set()
    void refreshSession(replay, repairs)
  }, 55)
}

function scheduleProjectRefresh() {
  if (projectTimer !== undefined) return
  projectTimer = window.setTimeout(() => {
    projectTimer = undefined
    void refreshProjectData()
  }, 150)
}

function attachSSE(sessionId: string) {
  const version = contextVersion
  stopSSE = subscribeEvents(sessionId, { onEvent: env => {
    if (version !== contextVersion) return
    if (env.run_id) {
      const seen = eventSeqSeen.get(env.run_id)
      const gap = env.seq && env.seq > 1 && !seen?.has(env.seq - 1)
      addRunEvent(env)
      if (env.type === 'run.handoff') {
        liveEvents.value = [...liveEvents.value.slice(-29), env]
      }
      if (env.type === 'run.error' || env.type === 'run.status' || gap) {
        scheduleRefresh(false, gap ? env.run_id : undefined)
      }
      if (env.type === 'run.status') notifyTurnFinished(env)
      return
    }
    if (env.type === 'attention.changed') {
      applyAttention(env.payload as unknown as AttentionSnapshot)
      return
    }
    liveEvents.value = [...liveEvents.value.slice(-29), env]
    if (env.type === 'quota.updated') {
      void refreshFleet()
    } else if (env.type === 'session.orchestrator_switched') {
      scheduleRefresh()
      scheduleProjectRefresh()
    } else {
      scheduleProjectRefresh()
    }
  },
    onOpen: () => {
      if (version !== contextVersion) return
      connected.value = true
      // Events may have been missed while disconnected: replay once.
      scheduleRefresh(true)
    },
    onError: () => {
      if (version !== contextVersion) return
      connected.value = false
    },
  })
}

function resetSession() {
  contextVersion++
  stopSSE?.()
  stopSSE = null
  window.clearTimeout(sessionTimer)
  sessionTimer = undefined
  replayNeeded = false
  repairIds = new Set()
  connected.value = false
  activeSession.value = null
  runs.value = []
  if (eventFlushRAF !== undefined) {
    window.cancelAnimationFrame(eventFlushRAF)
    eventFlushRAF = undefined
  }
  runEvents.value = {}
  eventSeqSeen.clear()
  liveEvents.value = []
  hydrated.clear()
  hydrating.clear()
  pendingRepairs.clear()
  loadError.value = ''
  loading.value = false
  switching.value = false
}

async function selectSession(sess: Session) {
  if (activeSession.value?.id === sess.id) return
  resetSession()
  activeSession.value = sess
  activeTab.value = 'console'
  if (window.innerWidth <= 760) navOpen.value = false
  loading.value = true
  attachSSE(sess.id)
  await refreshSession()
}

async function selectProject(project: Project, persist = true) {
  resetSession()
  const version = contextVersion
  activeProject.value = project
  sessions.value = []
  workspaces.value = []
  merges.value = []
  memory.value = []
  loading.value = true
  if (persist) {
    try {
      await api.setActiveProject(project.id)
    } catch (err) {
      report(err)
    }
    if (version !== contextVersion) return
  }
  await refreshProjectData()
  if (version !== contextVersion) return
  if (sessions.value.length) await selectSession(sessions.value[0])
  else {
    await createSession({ projectDir: project.root_path, orchestrator: project.default_orchestrator })
    if (version === contextVersion) loading.value = false
  }
}

async function onProjectAdded(project: Project) {
  showProjectBrowser.value = false
  if (!projects.value.some(p => p.id === project.id)) projects.value.push(project)
  await selectProject(project, false)
  notify(`Opened project "${project.name}"`)
}

function onProjectSelect(ev: Event) {
  const p = projects.value.find(x => x.id === (ev.target as HTMLSelectElement).value)
  if (p) void selectProject(p)
}

async function createSession(opts: { projectDir: string; orchestrator?: string; model?: string }) {
  const version = contextVersion
  if (creating.value && creatingVersion === version) return
  creating.value = true
  creatingVersion = version
  try {
    const { project, session } = await api.createSession({
      project_dir: opts.projectDir || defaultProjectDir.value,
      orchestrator: opts.orchestrator || defaultOrchestrator.value,
      model: opts.model,
    })
    if (version !== contextVersion) return
    activeProject.value = project
    if (!projects.value.some(p => p.id === project.id)) projects.value.push(project)
    sessions.value = [session, ...sessions.value.filter(s => s.id !== session.id)]
    await selectSession(session)
    await refreshProjectData()
  } catch (err) {
    if (version === contextVersion) report(err)
  } finally {
    if (creatingVersion === version) creating.value = false
  }
}

function newConversation() {
  const session = activeSession.value
  void createSession({
    projectDir: activeProject.value?.root_path || defaultProjectDir.value,
    orchestrator: session?.orchestrator_agent || activeProject.value?.default_orchestrator,
    model: session?.orchestrator_model,
  })
}

async function switchOrchestrator(agent: string, model: string) {
  const session = activeSession.value
  if (!session || switching.value) return
  if (session.orchestrator_agent === agent && (session.orchestrator_model || '') === model) return
  const version = contextVersion
  switching.value = true
  try {
    const updated = await api.switchOrchestrator(session.id, agent, model)
    if (version !== contextVersion) return
    // Requests launched before the mutation must not restore the old selection.
    appliedDetail = ++detailRequest
    activeSession.value = updated
    sessions.value = sessions.value.map(s => s.id === updated.id ? updated : s)
    await refreshProjectData()
  } catch (err) {
    if (version === contextVersion) report(err)
  } finally {
    if (version === contextVersion) switching.value = false
  }
}

function acceptRun(run: Run) {
  if (run.session_id !== activeSession.value?.id) return
  appliedDetail = ++detailRequest
  const index = runs.value.findIndex(existing => existing.id === run.id)
  if (index < 0) runs.value.push(run)
  else runs.value[index] = run
}

function refreshConversation() {
  void refreshSession(true)
  void refreshProjectData()
}

function selectTab(tab: Tab) {
  activeTab.value = tab
  if (window.innerWidth <= 760) navOpen.value = false
}

async function bootstrap() {
  try {
    const [bs, projs] = await Promise.all([api.bootstrap(), api.listProjects(), refreshFleet(), refreshAttention()])
    defaultProjectDir.value = bs.default_project_dir
    defaultOrchestrator.value = bs.default_orchestrator
    projects.value = projs
    if (projs.length) {
      const restored = bs.last_active_project_id
        ? projs.find((p) => p.id === bs.last_active_project_id)
        : undefined
      await selectProject(restored || projs[0], !restored)
    } else if (defaultProjectDir.value) await createSession({ projectDir: defaultProjectDir.value })
    bootstrapped.value = true
    bootstrapError.value = ''
  } catch (err) {
    bootstrapError.value = (err as Error).message
    report(err)
  } finally {
    if (!activeSession.value) loading.value = false
  }
}

function pollOnce() {
  void refreshAttention()
  void refreshFleet()
  void refreshProjectData()
  void refreshSession(!connected.value || runs.value.some(run => isRunning(run.status)))
}

async function retryConnection() {
  if (retrying.value) return
  retrying.value = true
  try {
    if (!bootstrapped.value) {
      await bootstrap()
    } else {
      pollOnce()
      // Reopen the event stream straight away rather than waiting for its backoff.
      if (connection.streamDown && activeSession.value) {
        stopSSE?.()
        attachSSE(activeSession.value.id)
      }
    }
  } finally {
    retrying.value = false
  }
}

// Poll only while the page is visible; refresh once on becoming visible again.
function startPolling() {
  if (pollTimer !== undefined) return
  pollTimer = window.setInterval(() => {
    if (!document.hidden && bootstrapped.value) pollOnce()
  }, POLL_MS)
}

function stopPolling() {
  window.clearInterval(pollTimer)
  pollTimer = undefined
}

function onVisibilityChange() {
  if (document.hidden) {
    stopPolling()
    return
  }
  if (bootstrapped.value) pollOnce()
  startPolling()
}

// --- Needs attention ---

async function refreshAttention() {
  try {
    applyAttention(await api.attention())
  } catch {
    // The connection banner reports an unreachable daemon.
  }
}

function applyAttention(next: AttentionSnapshot) {
  const before = attention.value
  attention.value = next
  for (const id of newlyFlagged(before, next)) {
    const title = sessions.value.find(s => s.id === id)?.title || 'A session'
    showNotification(id, `${title} needs attention`, attentionSummary(next.sessions[id]))
  }
}

function notifyTurnFinished(env: SSEEnvelope) {
  const p = env.payload as Record<string, unknown>
  if (p.role !== 'orchestrator' || p.status !== 'completed' || !env.session_id) return
  const title = sessions.value.find(s => s.id === env.session_id)?.title || 'A session'
  showNotification(env.session_id, `${title} finished its turn`, 'The orchestrator is waiting for you.')
}

function showNotification(sessionId: string, title: string, body: string) {
  if (!shouldNotify({
    enabled: notifyOn.value,
    permission: notifySupported ? Notification.permission : 'unsupported',
    visible: !document.hidden,
    focused: document.hasFocus(),
    activeSessionId: activeSession.value?.id,
    sessionId,
  })) return
  const n = new Notification(title, { body, tag: `reeve-${sessionId}` })
  n.onclick = () => {
    window.focus()
    void openSession(sessionId)
    n.close()
  }
}

// openSession opens a session on the console tab, switching project first
// when it belongs to one that is not open.
async function openSession(sessionId: string) {
  let target = sessions.value.find(s => s.id === sessionId)
  if (!target) {
    try {
      const { session } = await api.getSession(sessionId)
      const project = projects.value.find(p => p.id === session.project_id)
      if (!project) return
      await selectProject(project)
      target = sessions.value.find(s => s.id === sessionId)
    } catch (err) {
      report(err)
      return
    }
  }
  if (target) await selectSession(target)
  activeTab.value = 'console'
}

async function toggleNotifications() {
  if (!notifySupported) return
  if (notifyOn.value) {
    notifyOn.value = false
    setNotificationsEnabled(false)
    return
  }
  const permission = Notification.permission === 'default' ? await Notification.requestPermission() : Notification.permission
  if (permission !== 'granted') {
    notify('Notifications are blocked for this site in your browser settings.', 'error')
    return
  }
  notifyOn.value = true
  setNotificationsEnabled(true)
  notify('Notifications on: Reeve will tell you when a session needs you.')
}

async function jumpToAttention() {
  const target = nextAttentionTarget(attention.value, projects.value, sessions.value, activeProject.value?.id, activeSession.value?.id)
  if (!target) {
    notify('Nothing else needs your attention.')
    return
  }
  if (target.kind === 'session') {
    await openSession(target.id)
    return
  }
  const project = projects.value.find(p => p.id === target.id)
  if (!project) return
  await selectProject(project)
  const flagged = sessions.value.find(s => attention.value?.sessions[s.id]?.needs_attention)
  if (flagged) await selectSession(flagged)
  activeTab.value = 'console'
}

function onKeydown(ev: KeyboardEvent) {
  // Alt+A (Option+A) jumps to the next session that needs attention.
  if (ev.altKey && !ev.ctrlKey && !ev.metaKey && !ev.shiftKey && ev.code === 'KeyA') {
    ev.preventDefault()
    void jumpToAttention()
  }
}

onMounted(() => {
  void bootstrap()
  document.addEventListener('visibilitychange', onVisibilityChange)
  window.addEventListener('keydown', onKeydown)
  if (!document.hidden) startPolling()
})

onBeforeUnmount(() => {
  resetSession()
  stopPolling()
  window.clearTimeout(projectTimer)
  window.clearTimeout(toastTimer)
  document.removeEventListener('visibilitychange', onVisibilityChange)
  window.removeEventListener('keydown', onKeydown)
})
</script>

<template>
  <div class="shell">
    <header class="topbar">
      <div class="brand">
        <button
          class="icon-button" type="button" :title="navOpen ? 'Hide navigation' : 'Open navigation'"
          :aria-label="navOpen ? 'Hide navigation' : 'Open navigation'" :aria-expanded="navOpen"
          aria-controls="workspace-nav" @click="navOpen = !navOpen"
        ><AppIcon name="sidebar" :size="18" /></button>
        <span class="brand-name"><AppIcon name="logo" :size="19" /> Reeve</span>
        <template v-if="activeProject">
          <span class="brand-separator" />
          <span class="project-name" :title="activeProject.root_path">{{ activeProject.name }}</span>
        </template>
      </div>
      <div class="topbar-actions">
        <button
          type="button" class="attention-button" :class="{ flagged: badge.flagged }"
          :title="badge.flagged ? `${badge.label}. Jump to the next (Alt+A)` : badge.label"
          :aria-label="badge.flagged ? `${badge.label}. Jump to the next (Alt+A)` : badge.label"
          @click="jumpToAttention"
        ><AppIcon name="flag" :size="16" /><span v-if="badge.flagged">{{ badge.sessions || badge.projects }}</span></button>
        <button
          v-if="notifySupported" type="button" class="icon-button notify-toggle" :aria-pressed="notifyOn"
          :title="notifyOn ? 'Turn off browser notifications' : 'Turn on browser notifications'"
          :aria-label="notifyOn ? 'Turn off browser notifications' : 'Turn on browser notifications'"
          @click="toggleNotifications"
        ><AppIcon :name="notifyOn ? 'notify-on' : 'notify-off'" :size="16" /></button>
        <QuotaPillBar :quotas="quotas" @refresh="refreshFleet" @open-quotas="selectTab('quotas')" @notify="notify" />
      </div>
    </header>

    <div v-if="connectionBanner" class="conn-banner" :class="connectionBanner.kind" role="alert">
      <div v-if="connectionBanner.kind === 'auth'" class="conn-text">
        <strong>Not authorised.</strong>
        Open the Web UI with <code>reeve web</code>, or append
        <code>?token=&lt;token&gt;</code> from <code>&lt;state dir&gt;/daemon.token</code> to the URL.
      </div>
      <div v-else class="conn-text"><strong>Disconnected.</strong> {{ connectionBanner.text }}</div>
      <button type="button" class="conn-retry" :disabled="retrying" @click="retryConnection">
        {{ retrying ? 'Retrying…' : 'Retry' }}
      </button>
    </div>

    <div class="layout" :class="{ 'nav-open': navOpen }">
      <button v-if="navOpen" type="button" class="navigation-backdrop" aria-label="Close navigation" @click="navOpen = false" />
      <aside v-if="navOpen" id="workspace-nav" class="sidebar" aria-label="Workspace navigation">
        <div class="project-control">
          <div class="section-row">
            <label for="project-select">Project</label>
            <button class="icon-button" type="button" title="Add project" aria-label="Add project" @click="showProjectBrowser = true"><AppIcon name="plus" :size="17" /></button>
          </div>
          <select id="project-select" :value="activeProject?.id || ''" @change="onProjectSelect">
            <option v-if="!projects.length" value="">No projects</option>
            <option v-for="project in projects" :key="project.id" :value="project.id">{{ attention?.projects[project.id]?.needs_attention ? '● ' : '' }}{{ project.name }}</option>
          </select>
        </div>

        <nav class="navigation" aria-label="Views">
          <button
            v-for="tab in tabs" :key="tab.id" type="button" :class="{ active: activeTab === tab.id }"
            :aria-current="activeTab === tab.id ? 'page' : undefined" @click="selectTab(tab.id)"
          >
            <AppIcon :name="tab.icon" :size="17" /><span>{{ tab.name }}</span>
            <span v-if="tab.id === 'worktrees' && merges.length" class="nav-count">{{ merges.length }}</span>
          </button>
        </nav>

        <div class="sessions">
          <div class="section-row">
            <h2>Sessions</h2>
            <button class="icon-button" type="button" title="New conversation" aria-label="New conversation" :disabled="(!activeProject && !defaultProjectDir) || creating" @click="newConversation">
              <AppIcon name="plus" :size="17" />
            </button>
          </div>
          <p v-if="!sessions.length" class="no-sessions">{{ activeProject ? 'No sessions yet.' : 'Open a project to create a session.' }}</p>
          <button
            v-for="s in sessions" :key="s.id" type="button" class="session-btn"
            :class="{ active: activeSession?.id === s.id }" :aria-current="activeSession?.id === s.id ? 'true' : undefined"
            :title="s.title" @click="activeSession?.id === s.id ? selectTab('console') : selectSession(s)"
          >
            <span class="session-title">{{ s.title }}</span>
            <span
              v-if="attention?.sessions[s.id]?.needs_attention" class="attention-dot" role="img"
              :aria-label="'Needs attention: ' + attentionSummary(attention.sessions[s.id])"
              :title="attentionSummary(attention.sessions[s.id])"
            />
            <span class="session-agent">{{ agentName(s.orchestrator_agent) }}</span>
          </button>
        </div>
        <div v-if="activeProject?.root_path" class="sidebar-foot" :title="activeProject.root_path">
          <AppIcon name="folder" :size="14" /><span>{{ activeProject.root_path }}</span>
        </div>
      </aside>

      <main class="content">
        <div class="toast-region" aria-live="polite" aria-atomic="true">
          <div v-if="toast" class="toast" :class="toast.kind" :role="toast.kind === 'error' ? 'alert' : 'status'">{{ toast.text }}</div>
        </div>

        <ConsoleView
          v-show="activeTab === 'console'" :project="activeProject" :session="activeSession" :runs="runs"
          :run-events="runEvents" :live-events="liveEvents" :agents="agents" :models="models"
          :connected="connected" :loading="loading" :load-error="loadError" :switching="switching"
          @refresh="refreshConversation" @sent="acceptRun" @switch-orchestrator="switchOrchestrator"
          @open-project="showProjectBrowser = true" @notify="notify"
        />

        <div v-if="activeTab !== 'console'" class="view">
          <WorktreesView
            v-if="activeTab === 'worktrees'" :project="activeProject" :session="activeSession"
            :workspaces="workspaces" :merges="merges" :agents="agents" :live-events="liveEvents" @refresh="refreshConversation" @notify="notify"
          />
          <MemoryView v-else-if="activeTab === 'memory'" :project="activeProject" :entries="memory" @refresh="refreshProjectData" @notify="notify" />
          <QuotasView v-else :quotas="quotas" :agents="agents" :models="models" @refresh="refreshFleet" @notify="notify" />
        </div>
      </main>
    </div>

    <ProjectBrowserModal
      v-if="showProjectBrowser" :default-orchestrator="activeSession?.orchestrator_agent || defaultOrchestrator"
      :existing-paths="projects.map(p => p.root_path)" @close="showProjectBrowser = false" @added="onProjectAdded" @notify="notify"
    />

    <ConfirmDialog v-if="confirmState.open && confirmState.options" :key="confirmState.id" />
  </div>
</template>

<style scoped>
.shell { display: flex; flex-direction: column; height: 100dvh; }
.topbar {
  position: relative;
  z-index: 20;
  min-height: 52px;
  display: flex;
  align-items: center;
  justify-content: space-between;
  flex-wrap: wrap;
  gap: 3px 14px;
  padding: 5px 14px;
  background: var(--bg-elev);
  border-bottom: 1px solid var(--border);
}
.brand { min-width: 0; display: flex; align-items: center; gap: 9px; }
.brand-name { display: flex; align-items: center; gap: 7px; font-size: 15px; font-weight: 720; letter-spacing: -0.035em; }
.brand-name svg { color: var(--primary); }
.brand-separator { background: var(--border-strong); height: 16px; width: 1px; flex-shrink: 0; }
.project-name { color: var(--text-muted); font-size: 13px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.layout { display: grid; grid-template-columns: minmax(0, 1fr); flex: 1; min-height: 0; position: relative; }
.layout.nav-open { grid-template-columns: 223px minmax(0, 1fr); }
.sidebar { display: flex; flex-direction: column; gap: 13px; padding: 10px; background: var(--bg-elev); border-right: 1px solid var(--border); overflow-y: auto; }
.project-control, .sessions { min-width: 0; }
.project-control select { width: 100%; }
.section-row { min-height: 32px; padding: 0 1px 0 3px; display: flex; align-items: center; justify-content: space-between; color: var(--text-muted); font-size: 12px; }
.section-row h2 { font-size: inherit; margin: 0; font-weight: 550; }
.navigation, .sessions { display: grid; gap: 2px; }
.navigation button, .session-btn { width: 100%; background: transparent; border-color: transparent; text-align: left; }
.navigation button { display: flex; align-items: center; gap: 8px; color: var(--text-muted); padding: 7px 8px; font-size: 13px; }
.navigation button.active, .session-btn.active { color: var(--text); background: var(--primary-bg); border-color: transparent; }
.navigation button.active svg { color: var(--primary); }
.nav-count { margin-left: auto; color: var(--amber); font-size: 11px; }
.sessions { align-content: start; border-top: 1px solid var(--border); padding-top: 7px; }
.session-btn { min-width: 0; display: grid; grid-template-columns: minmax(0, 1fr) auto; column-gap: 8px; gap: 0; color: var(--text-muted); padding: 6px 8px; }
.session-btn .session-agent { grid-column: 1; }
.attention-dot { grid-column: 2; grid-row: 1 / span 2; align-self: center; width: 8px; height: 8px; border-radius: 50%; background: var(--amber); }
.topbar-actions { min-width: 0; display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.attention-button {
  display: inline-flex; align-items: center; gap: 5px; min-height: 30px; padding: 3px 9px;
  color: var(--text-muted); background: transparent; border: 1px solid var(--border); border-radius: 999px; font-size: 12px;
}
.attention-button.flagged { color: var(--amber); background: var(--amber-bg); border-color: transparent; font-weight: 650; }
.notify-toggle[aria-pressed="true"] { color: var(--primary); }
.session-title, .sidebar-foot span { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.session-title { font-size: 13px; }
.session-agent { color: var(--text-muted); font-size: 11px; }
.no-sessions { margin: 0 3px; color: var(--text-muted); font-size: 12px; }
.sidebar-foot { display: flex; align-items: center; gap: 6px; color: var(--text-muted); margin-top: auto; padding: 7px 3px 2px; font-size: 11px; min-width: 0; }
.content { position: relative; display: flex; flex-direction: column; min-height: 0; min-width: 0; }
.view { flex: 1; overflow-y: auto; padding: 16px; }
.toast { position: fixed; bottom: 16px; right: 16px; z-index: 50; max-width: min(430px, calc(100% - 32px)); padding: 10px 14px; border-radius: 8px; border: 1px solid var(--border-strong); background: var(--bg-panel); box-shadow: 0 8px 24px #0007; overflow-wrap: anywhere; }
.toast.error { border-color: var(--red); color: var(--red); }
.conn-banner { display: flex; align-items: center; justify-content: space-between; gap: 12px; padding: 8px 16px; border-bottom: 1px solid #f8717173; background: #231116; color: var(--red); font-size: 13px; }
.conn-banner.offline { border-bottom-color: #fbbf2473; background: #221c0e; color: var(--amber); }
.conn-text { min-width: 0; overflow-wrap: anywhere; }
.conn-text code { font-family: var(--font-mono); background: #0000004d; padding: 0 4px; border-radius: 4px; }
.conn-retry { flex-shrink: 0; padding: 3px 10px; font-size: 12px; }
.navigation-backdrop { display: none; }
@media (max-width: 760px) {
  .layout.nav-open { grid-template-columns: minmax(0, 1fr); }
  .sidebar { position: absolute; inset: 0 auto 0 0; z-index: 16; width: min(255px, 88vw); box-shadow: 8px 0 24px #0003; }
  .navigation-backdrop { display: block; position: absolute; z-index: 15; inset: 0; border: 0; border-radius: 0; background: #080c1299; }
  .navigation-backdrop:hover:not(:disabled) { background: #080c1299; }
}
</style>
