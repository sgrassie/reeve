<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, shallowRef, watch } from 'vue'
import { api, subscribeEvents } from './api'
import { isRunning, readPreference, rendersInThread, savePreference } from './chat'
import {
  attentionBadge, attentionSummary, newlyFlagged, nextAttentionTarget, notificationsEnabled, setNotificationsEnabled, shouldNotify,
  type AttentionSnapshot,
} from './attention'
import { connection } from './connection'
import { confirmState } from './composables/useConfirm'
import { NAVIGATION_TOGGLE_ID } from './composables/useModalFocus'
import ConfirmDialog from './components/ConfirmDialog.vue'
import AppIcon from './components/AppIcon.vue'
import ConsoleView from './components/ConsoleView.vue'
import NewConversationDialog from './components/NewConversationDialog.vue'
import SidebarNav from './components/SidebarNav.vue'
import MemoryView from './components/MemoryView.vue'
import OutputsView from './components/OutputsView.vue'
import ProjectBrowserModal from './components/ProjectBrowserModal.vue'
import QuotaPillBar from './components/QuotaPillBar.vue'
import QuotasView from './components/QuotasView.vue'
import WorktreesView from './components/WorktreesView.vue'
import {
  forEachLimited, liveProtected, mergeSessionList, mostRecentlyUpdated, upsertConversation, withoutListed,
} from './sidebarTree'
import type { Checklist, Decision, PRWatch, SessionReport } from './api.generated'
import { mergeReports } from './projectChat'
import type {
  AgentHealth, MemoryEntry, ModelInfo, PendingMerge, PoolStatus, Project, Run, Session, SSEEnvelope, Workspace,
} from './types'

type Tab = 'console' | 'worktrees' | 'memory' | 'outputs' | 'quotas'
const tabs: { id: Tab; name: string; icon: string }[] = [
  { id: 'worktrees', name: 'Worktrees & diffs', icon: 'branch' },
  { id: 'memory', name: 'Shared memory', icon: 'memory' },
  { id: 'outputs', name: 'Outputs', icon: 'file' },
  { id: 'quotas', name: 'Quotas & fleet', icon: 'gauge' },
]

const activeTab = ref<Tab>('console')
// Bumped when an output is saved or deleted, so the Outputs view reloads.
const outputsVersion = ref(0)
const navOpen = ref(readPreference('navigation-open', window.innerWidth > 760))
watch(navOpen, value => savePreference('navigation-open', value))
const showProjectBrowser = ref(false)
const defaultProjectDir = ref('')
const defaultOrchestrator = ref('claude')
const projects = ref<Project[]>([])
const activeProject = ref<Project | null>(null)
// Conversations (API "sessions") per project id, latest created first.
const sessionsByProject = ref<Record<string, Session[]>>({})
// The active project's conversations, for attention navigation.
const sessions = computed(() => sessionsByProject.value[activeProject.value?.id ?? ''] || [])
const showNewConversation = ref(false)
const activeSession = ref<Session | null>(null)
const forking = ref(false)
// The open session's unanswered decisions, oldest first.
const decisions = ref<Decision[]>([])
const answering = ref(false)
// The orchestrator's latest progress checklist for the open session.
const checklist = ref<Checklist | null>(null)
// Session updates for the project chat, when it is the open conversation.
const reports = ref<SessionReport[]>([])
// Pull requests watched for the open session.
const prWatches = ref<PRWatch[]>([])
const runs = ref<Run[]>([])
const liveEvents = ref<SSEEnvelope[]>([])
const runEvents = shallowRef<Record<string, Map<number, SSEEnvelope>>>({})
const eventSeqSeen = new Map<string, Set<number>>()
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
  if (!rendersInThread(env.type)) return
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
    checklist.value = detail.checklist ?? null
    void loadDecisions(id, version)
    if (detail.session.kind === 'project') void loadReports(detail.session.project_id, id, version)
    else void loadPRWatches(id, version)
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

async function loadPRWatches(sessionId: string, version = contextVersion) {
  try {
    const list = await api.listPRWatches(sessionId)
    if (version === contextVersion && activeSession.value?.id === sessionId) prWatches.value = list
  } catch (err) {
    if (version === contextVersion) report(err)
  }
}

/** Turns pull request watching on or off for the active project. */
async function setPRWatching(enabled: boolean) {
  const project = activeProject.value
  if (!project) return
  try {
    const updated = await api.setPRWatching(project.id, enabled)
    projects.value = projects.value.map(p => p.id === updated.id ? updated : p)
    if (activeProject.value?.id === updated.id) activeProject.value = updated
    notify(enabled ? 'Pull request watching is on for this project.' : 'Pull request watching is off for this project.')
  } catch (err) {
    report(err)
  }
}

async function watchPR(pr: string) {
  const session = activeSession.value
  if (!session) return
  try {
    await api.watchPR(session.id, pr)
    await loadPRWatches(session.id)
  } catch (err) {
    report(err)
  }
}

async function unwatchPR(watchId: string) {
  const session = activeSession.value
  try {
    await api.unwatchPR(watchId)
    if (session) await loadPRWatches(session.id)
  } catch (err) {
    report(err)
  }
}

async function loadReports(projectId: string, sessionId: string, version = contextVersion) {
  try {
    const list = await api.listReports(projectId)
    if (version === contextVersion && activeSession.value?.id === sessionId) reports.value = mergeReports(reports.value, list)
  } catch (err) {
    if (version === contextVersion) report(err)
  }
}

async function loadDecisions(sessionId: string, version = contextVersion) {
  try {
    const open = await api.listDecisions(sessionId)
    if (version === contextVersion && activeSession.value?.id === sessionId) decisions.value = open
  } catch (err) {
    if (version === contextVersion) report(err)
  }
}

async function answerDecision(decisionId: string, option: number) {
  const session = activeSession.value
  if (!session || answering.value) return
  answering.value = true
  try {
    const answered = await api.answerDecision(decisionId, option)
    decisions.value = decisions.value.filter(d => d.id !== answered.id)
    notify(`Answered: ${answered.options[option]?.label ?? option + 1}`)
  } catch (err) {
    report(err)
    void loadDecisions(session.id)
  } finally {
    answering.value = false
  }
}

// Every write to sessionsByProject from the server goes through applySessionList.
const SESSION_LIST_CONCURRENCY = 4
const PROTECT_MS = 30_000
// Conversations created here (id to creation time). A list fetched before the
// server knew about one must not drop it; protection ends once a list contains
// it, or after PROTECT_MS.
let protectedAt = new Map<string, number>()
// Bumped per project when its conversations change locally (create, orchestrator
// switch). A list requested before the change is discarded instead of undoing it.
const localMutations = new Map<string, number>()
const appliedListRequest = new Map<string, number>()
let listRequest = 0
const listErrors = ref<Record<string, boolean>>({})

function noteLocalMutation(projectId: string) {
  localMutations.set(projectId, (localMutations.get(projectId) ?? 0) + 1)
}

function setListError(projectId: string, failed: boolean) {
  if (!!listErrors.value[projectId] === failed) return
  const next = { ...listErrors.value }
  if (failed) next[projectId] = true
  else delete next[projectId]
  listErrors.value = next
}

function applySessionList(
  projectId: string, server: Session[], started: { request: number; mutations: number },
) {
  if (started.request < (appliedListRequest.get(projectId) ?? 0)) return
  if (started.mutations !== (localMutations.get(projectId) ?? 0)) return
  appliedListRequest.set(projectId, started.request)
  const live = liveProtected(protectedAt, Date.now(), PROTECT_MS)
  sessionsByProject.value = {
    ...sessionsByProject.value,
    [projectId]: mergeSessionList(sessionsByProject.value[projectId] || [], server, new Set(live.keys())),
  }
  protectedAt = withoutListed(live, server)
}

/** Fetches one project's conversations. A failure keeps the previous list and is flagged for the sidebar. */
async function loadSessionList(projectId: string, onError?: (err: unknown) => void): Promise<boolean> {
  const started = { request: ++listRequest, mutations: localMutations.get(projectId) ?? 0 }
  try {
    applySessionList(projectId, await api.listSessions(projectId), started)
    setListError(projectId, false)
    return true
  } catch (err) {
    setListError(projectId, true)
    onError?.(err)
    return false
  }
}

// Resolves to whether the conversation list loaded.
async function refreshProjectData(): Promise<boolean> {
  const pid = activeProject.value?.id
  if (!pid) return false
  const request = ++projectRequest
  const listing = loadSessionList(pid, err => {
    if (activeProject.value?.id === pid) report(err)
  })
  try {
    const [wsList, mrgList, memList] = await Promise.all([
      api.listWorkspaces(pid), api.listMerges(pid, 'pending'), api.listMemory(pid),
    ])
    if (activeProject.value?.id === pid && request >= appliedProject) {
      appliedProject = request
      workspaces.value = wsList
      merges.value = mrgList
      memory.value = memList
    }
  } catch (err) {
    if (activeProject.value?.id === pid && request >= appliedProject) report(err)
  }
  return listing
}

// Keeps the sidebar tree current. SSE is attached only to the active session, so
// other projects' lists can lag by up to one poll interval. The active project is
// skipped when refreshProjectData already covers it.
async function refreshAllSessions(skipProjectId?: string) {
  const targets = projects.value.filter(project => project.id !== skipProjectId)
  await forEachLimited(targets, SESSION_LIST_CONCURRENCY, async project => {
    await loadSessionList(project.id)
  })
}

function retryConversations(project: Project) {
  void loadSessionList(project.id)
}

/** Records a conversation created here, whatever happens to the selection afterwards. */
function addCreated(project: Project, session: Session) {
  if (!projects.value.some(p => p.id === project.id)) projects.value.push(project)
  noteLocalMutation(project.id)
  protectedAt.set(session.id, Date.now())
  sessionsByProject.value = {
    ...sessionsByProject.value,
    [project.id]: upsertConversation(sessionsByProject.value[project.id] || [], session),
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
    if (env.type === 'output.saved' || env.type === 'output.deleted') {
      outputsVersion.value++
    }
    if (env.type.startsWith('pr.')) {
      if (activeSession.value && activeSession.value.kind !== 'project') void loadPRWatches(activeSession.value.id)
      return
    }
    if (env.type === 'report.created') {
      const next = env.payload as unknown as SessionReport
      if (activeSession.value?.kind === 'project' && next.project_id === activeSession.value.project_id) {
        reports.value = mergeReports(reports.value, [next])
      }
      return
    }
    if (env.type === 'checklist.updated') {
      const next = env.payload as unknown as Checklist
      if (next.session_id === activeSession.value?.id) checklist.value = next
      return
    }
    if (env.type.startsWith('decision.')) {
      if (activeSession.value) void loadDecisions(activeSession.value.id)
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
  decisions.value = []
  checklist.value = null
  reports.value = []
  prWatches.value = []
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

// target: open exactly this conversation instead of the first one (or a new one).
async function selectProject(project: Project, persist = true, target?: Session) {
  resetSession()
  const version = contextVersion
  activeProject.value = project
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
  const loaded = await refreshProjectData()
  if (version !== contextVersion) return
  if (target) {
    await selectSession(target)
    return
  }
  // Resume the last-active conversation. The sidebar lists newest created first, so
  // display order and resume order differ and the latter is by updated_at.
  const recent = mostRecentlyUpdated(sessionsByProject.value[project.id] || [])
  if (recent) {
    await selectSession(recent)
  } else if (loaded) {
    await createSession({ projectDir: project.root_path, orchestrator: project.default_orchestrator })
    if (version === contextVersion) loading.value = false
  } else {
    // Never create a stray conversation just because the list could not be read.
    loadError.value = 'Could not load this project’s conversations.'
    loading.value = false
  }
}

async function onProjectAdded(project: Project) {
  showProjectBrowser.value = false
  if (!projects.value.some(p => p.id === project.id)) projects.value.push(project)
  await selectProject(project, false)
  notify(`Opened project "${project.name}"`)
}

function openConversation(session: Session) {
  if (activeSession.value?.id === session.id) {
    selectTab('console')
    return
  }
  if (session.project_id === activeProject.value?.id) {
    void selectSession(session)
    return
  }
  const project = projects.value.find(p => p.id === session.project_id)
  if (project) void selectProject(project, true, session)
}

/** Opens the project's coordinator conversation, creating it the first time. */
async function openProjectChat(project: Project) {
  try {
    const session = await api.projectChat(project.id)
    if (!(sessionsByProject.value[project.id] || []).some(s => s.id === session.id)) addCreated(project, session)
    openConversation(session)
  } catch (err) {
    report(err)
  }
}

/** Opens a conversation of the active project by id, as the project chat links to them. */
function openSessionById(sessionId: string) {
  const project = activeProject.value
  if (!project) return
  const find = () => (sessionsByProject.value[project.id] || []).find(s => s.id === sessionId)
  const session = find()
  if (session) {
    openConversation(session)
    return
  }
  void loadSessionList(project.id).then(() => {
    const found = find()
    if (found) openConversation(found)
  })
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
    // The conversation exists on the server, so it is listed even when the user has
    // moved on; only selecting it is skipped.
    addCreated(project, session)
    if (version !== contextVersion) return
    if (activeProject.value && activeProject.value.id !== project.id) {
      // Switch project context properly (clears workspaces, merges, memory) and open exactly this conversation.
      await selectProject(project, true, session)
      return
    }
    activeProject.value = project
    await selectSession(session)
    await refreshProjectData()
  } catch (err) {
    if (version === contextVersion) report(err)
  } finally {
    if (creatingVersion === version) creating.value = false
  }
}

function openNewConversation() {
  if (projects.value.length) showNewConversation.value = true
  else if (defaultProjectDir.value) void createSession({ projectDir: defaultProjectDir.value })
  else showProjectBrowser.value = true
}

function createFromDialog(project: Project, orchestrator: string, model?: string) {
  showNewConversation.value = false
  void createSession({ projectDir: project.root_path, orchestrator: orchestrator || project.default_orchestrator, model })
}

function addProjectFromDialog() {
  showNewConversation.value = false
  showProjectBrowser.value = true
}

// In the active project a new conversation starts like the open one; elsewhere the project default applies.
function createInProject(project: Project) {
  const open = project.id === activeProject.value?.id ? activeSession.value : null
  void createSession(open
    ? { projectDir: project.root_path, orchestrator: open.orchestrator_agent, model: open.orchestrator_model || undefined }
    : { projectDir: project.root_path, orchestrator: project.default_orchestrator })
}

async function resolveSession(resolved: boolean) {
  const session = activeSession.value
  if (!session) return
  try {
    const updated = await api.resolveSession(session.id, resolved)
    noteLocalMutation(updated.project_id)
    sessionsByProject.value = {
      ...sessionsByProject.value,
      [updated.project_id]: (sessionsByProject.value[updated.project_id] || []).map(s => s.id === updated.id ? updated : s),
    }
    if (activeSession.value?.id === updated.id) activeSession.value = updated
    notify(updated.resolved ? 'Conversation resolved.' : 'Conversation reopened.')
  } catch (err) {
    report(err)
  }
}

async function snoozeSession(until: Date | null) {
  const session = activeSession.value
  if (!session) return
  try {
    const updated = await api.snoozeSession(session.id, until)
    noteLocalMutation(updated.project_id)
    sessionsByProject.value = {
      ...sessionsByProject.value,
      [updated.project_id]: (sessionsByProject.value[updated.project_id] || []).map(s => s.id === updated.id ? updated : s),
    }
    if (activeSession.value?.id === updated.id) activeSession.value = updated
    notify(until ? 'Conversation snoozed.' : 'Conversation unsnoozed.')
  } catch (err) {
    report(err)
  }
}

async function pauseProject(paused: boolean) {
  const project = activeProject.value
  if (!project) return
  try {
    const updated = await api.pauseProject(project.id, paused)
    projects.value = projects.value.map(p => p.id === updated.id ? updated : p)
    if (activeProject.value?.id === updated.id) activeProject.value = updated
    notify(paused ? 'Project paused. Running agents were stopped.' : 'Project resumed.')
  } catch (err) {
    report(err)
  }
}

/**
 * Starts a side quest from the open conversation, or, with a checkpoint, a fork in
 * a new worktree holding that checkpoint's files, and opens it.
 */
async function forkSession(checkpointId?: string) {
  const session = activeSession.value
  const project = activeProject.value
  if (!session || !project || forking.value) return
  forking.value = true
  try {
    const { session: child, workspace } = await api.forkSession(session.id, { checkpoint_id: checkpointId })
    addCreated(project, child)
    notify(workspace ? `Forked into worktree ${workspace.name}.` : 'Side quest started.')
    if (activeProject.value?.id !== project.id) return
    await selectSession(child)
    await refreshProjectData()
  } catch (err) {
    report(err)
  } finally {
    forking.value = false
  }
}

/** The conversation the open one was forked from, when it is listed. */
const parentSession = computed(() => {
  const parentId = activeSession.value?.parent_session_id
  if (!parentId || !activeProject.value) return null
  return (sessionsByProject.value[activeProject.value.id] || []).find(s => s.id === parentId) || null
})

async function switchOrchestrator(agent: string, model: string) {
  const session = activeSession.value
  if (!session || switching.value) return
  if (session.orchestrator_agent === agent && (session.orchestrator_model || '') === model) return
  const version = contextVersion
  switching.value = true
  try {
    const updated = await api.switchOrchestrator(session.id, agent, model)
    // Lists requested before this point must not restore the old label, even if the user has moved on.
    noteLocalMutation(updated.project_id)
    sessionsByProject.value = {
      ...sessionsByProject.value,
      [updated.project_id]: (sessionsByProject.value[updated.project_id] || []).map(s => s.id === updated.id ? updated : s),
    }
    if (version !== contextVersion) return
    // Requests launched before the mutation must not restore the old selection.
    appliedDetail = ++detailRequest
    activeSession.value = updated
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
  // Retry after the project's conversations failed to load: try opening the project again.
  if (!activeSession.value && loadError.value && activeProject.value) {
    void selectProject(activeProject.value, false)
    return
  }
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
      const target = restored || projs[0]
      void refreshAllSessions(target.id) // selectProject loads the target's own list
      await selectProject(target, !restored)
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
  void refreshAllSessions(activeProject.value?.id)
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
          :id="NAVIGATION_TOGGLE_ID" aria-controls="workspace-nav" @click="navOpen = !navOpen"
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
      <SidebarNav
        v-if="navOpen" :tabs="tabs" :active-tab="activeTab" :pending-merges="merges.length"
        :projects="projects" :conversations="sessionsByProject" :load-errors="listErrors" :active-project-id="activeProject?.id"
        :active-session-id="activeSession?.id" :attention="attention" :creating="creating" :can-create="!!(projects.length || defaultProjectDir)"
        @select-tab="selectTab($event as Tab)" @new-conversation="openNewConversation"
        @new-project="showProjectBrowser = true" @create-in-project="createInProject"
        @select-conversation="openConversation" @retry-conversations="retryConversations" @open-project-chat="openProjectChat"
      />

      <main class="content">
        <div class="toast-region" aria-live="polite" aria-atomic="true">
          <div v-if="toast" class="toast" :class="toast.kind" :role="toast.kind === 'error' ? 'alert' : 'status'">{{ toast.text }}</div>
        </div>

        <ConsoleView
          v-show="activeTab === 'console'" :project="activeProject" :session="activeSession" :runs="runs"
          :run-events="runEvents" :live-events="liveEvents" :agents="agents" :models="models"
          :connected="connected" :loading="loading" :load-error="loadError" :switching="switching"
          @refresh="refreshConversation" @sent="acceptRun" @switch-orchestrator="switchOrchestrator" @resolve="resolveSession" @snooze="snoozeSession" @pause="pauseProject"
          :parent="parentSession" :forking="forking" :reports="reports" @open-session-id="openSessionById"
          :pr-watches="prWatches" @set-pr-watching="setPRWatching" @watch-pr="watchPR" @unwatch-pr="unwatchPR" @fork="forkSession()" @open-session="openConversation"
          :decisions="decisions" :answering="answering" :checklist="checklist" @answer="answerDecision"
          @open-project="showProjectBrowser = true" @notify="notify"
        />

        <div v-if="activeTab !== 'console'" class="view">
          <WorktreesView
            v-if="activeTab === 'worktrees'" :project="activeProject" :session="activeSession"
            :workspaces="workspaces" :merges="merges" :agents="agents" :live-events="liveEvents" @refresh="refreshConversation" @notify="notify"
            :forking="forking" @fork="forkSession"
          />
          <MemoryView v-else-if="activeTab === 'memory'" :project="activeProject" :entries="memory" @refresh="refreshProjectData" @notify="notify" />
          <OutputsView v-else-if="activeTab === 'outputs'" :project="activeProject" :refresh-key="outputsVersion" @notify="notify" />
          <QuotasView v-else :quotas="quotas" :agents="agents" :models="models" @refresh="refreshFleet" @notify="notify" />
        </div>
      </main>
    </div>

    <ProjectBrowserModal
      v-if="showProjectBrowser" :default-orchestrator="activeSession?.orchestrator_agent || defaultOrchestrator"
      :existing-paths="projects.map(p => p.root_path)" @close="showProjectBrowser = false" @added="onProjectAdded" @notify="notify"
    />

    <NewConversationDialog
      v-if="showNewConversation" :projects="projects" :agents="agents" :active-project-id="activeProject?.id"
      :active-orchestrator="activeSession?.orchestrator_agent" :active-model="activeSession?.orchestrator_model"
      :creating="creating" @close="showNewConversation = false" @add-project="addProjectFromDialog" @create="createFromDialog"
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
.topbar-actions { min-width: 0; display: flex; align-items: center; gap: 8px; flex-wrap: wrap; }
.attention-button {
  display: inline-flex; align-items: center; gap: 5px; min-height: 30px; padding: 3px 9px;
  color: var(--text-muted); background: transparent; border: 1px solid var(--border); border-radius: 999px; font-size: 12px;
}
.attention-button.flagged { color: var(--amber); background: var(--amber-bg); border-color: transparent; font-weight: 650; }
.notify-toggle[aria-pressed="true"] { color: var(--primary); }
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
  .navigation-backdrop { display: block; position: absolute; z-index: 15; inset: 0; border: 0; border-radius: 0; background: #080c1299; }
  .navigation-backdrop:hover:not(:disabled) { background: #080c1299; }
}
</style>
