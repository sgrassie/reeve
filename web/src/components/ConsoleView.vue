<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { api } from '../api'
import { agentName, buildThread, clockTime, endpointKind, isRunning, modelName, readPreference, savePreference } from '../chat'
import { insertTemplatePrompt, templateLabel } from '../templates'
import { describeDecision } from '../decisions'
import type { Checklist, Decision, PRWatch, SessionReport } from '../api.generated'
import { prWatchView } from '../prWatch'
import { reportView } from '../projectChat'
import { checklistView } from '../checklist'
import { snoozeLabel, snoozeOptions } from '../snooze'
import type {
  AgentHealth, ModelInfo, Project, RouteCandidate, RouteRecommendation, Run, Session, SSEEnvelope, WorkflowTemplate,
} from '../types'
import { askConfirm } from '../composables/useConfirm'
import AppIcon from './AppIcon.vue'
import ChatActivity from './ChatActivity.vue'
import WaitingPanel from './WaitingPanel.vue'
import { waitingOn } from '../waiting'
import ChatText from './ChatText.vue'
import OrchestratorPicker from './OrchestratorPicker.vue'

const props = defineProps<{
  project: Project | null
  session: Session | null
  runs: Run[]
  runEvents: Record<string, Map<number, SSEEnvelope>>
  liveEvents: SSEEnvelope[]
  agents: AgentHealth[]
  models: ModelInfo[]
  connected: boolean
  loading: boolean
  loadError: string
  switching: boolean
  decisions?: Decision[]
  answering?: boolean
  checklist?: Checklist | null
  parent?: Session | null
  forking?: boolean
  reports?: SessionReport[]
  prWatches?: PRWatch[]
}>()

const watchedPRs = computed(() => (props.prWatches || []).map(w => ({ watch: w, view: prWatchView(w) })))
const prInput = ref('')
function submitPR() {
  const value = prInput.value.trim()
  if (!value) return
  emit('watchPr', value)
  prInput.value = ''
}

const isProjectChat = computed(() => props.session?.kind === 'project')
const updates = computed(() => [...(props.reports || [])].reverse().map(r => ({ report: r, view: reportView(r) })))
const reportTime = new Intl.DateTimeFormat(undefined, { hour: '2-digit', minute: '2-digit' })
function formatReportTime(value: string) {
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? '' : reportTime.format(date)
}

const progress = computed(() => checklistView(props.checklist))

const snoozedLabel = computed(() => snoozeLabel(props.session?.snoozed_until))
const snoozeChoices = ref(snoozeOptions())
function refreshSnoozeChoices() { snoozeChoices.value = snoozeOptions() }
function chooseSnooze(event: Event) {
  const select = event.target as HTMLSelectElement
  const choice = snoozeChoices.value[Number(select.value)]
  select.value = ''
  if (choice) emit('snooze', choice.until)
}
async function togglePause() {
  if (!props.project) return
  if (props.project.paused) { emit('pause', false); return }
  const { confirmed } = await askConfirm({
    title: 'Pause this project?',
    message: 'Every running agent in this project is cancelled, and no new runs start until you resume it. Conversations and worktrees are kept.',
    confirmLabel: 'Pause Project',
    cancelLabel: 'Keep Running',
  })
  if (confirmed) emit('pause', true)
}

const emit = defineEmits<{
  refresh: []
  sent: [run: Run]
  notify: [text: string, kind?: 'info' | 'error']
  switchOrchestrator: [agent: string, model: string]
  resolve: [resolved: boolean]
  snooze: [until: Date | null]
  pause: [paused: boolean]
  answer: [decisionId: string, option: number]
  openProject: []
  fork: []
  openSession: [session: Session]
  openSessionId: [sessionId: string]
  setPrWatching: [enabled: boolean]
  watchPr: [pr: string]
  unwatchPr: [watchId: string]
}>()

const userPlatform = navigator.platform
const inspect = ref(readPreference('inspector-open', window.innerWidth > 1080))
watch(inspect, value => savePreference('inspector-open', value))
const transcript = ref<HTMLElement>()
const thread = ref<HTMLElement>()
const promptField = ref<HTMLTextAreaElement>()
const following = ref(true)
const drafts = ref<Record<string, string>>({})
const positions = new Map<string, { top: number; following: boolean }>()
let restoringPosition = false
let expectedScroll: number | undefined
const submissions = ref<Record<string, { prompt: string; known: Set<string> }>>({})
let observer: ResizeObserver | undefined

const sessionID = computed(() => props.session?.id || '')
const prompt = computed({
  get: () => drafts.value[sessionID.value] || '',
  set: (value: string) => { drafts.value[sessionID.value] = value },
})
const recommendation = ref<RouteRecommendation>()
const recommending = ref(false)
const recommendationError = ref('')
const topCandidate = computed(() => recommendation.value?.candidates?.find((candidate) => !candidate.blocked))
let recommendationRequest = 0

function clearRecommendation() {
  recommendationRequest++
  recommendation.value = undefined
  recommendationError.value = ''
  recommending.value = false
}

watch([sessionID, prompt], clearRecommendation, { flush: 'sync' })
onBeforeUnmount(clearRecommendation)

async function recommendAgent() {
  if (!sessionID.value || !prompt.value.trim() || recommending.value) return
  const request = ++recommendationRequest
  recommendation.value = undefined
  recommendationError.value = ''
  recommending.value = true
  try {
    const result = await api.recommendAgent(sessionID.value, prompt.value.trim())
    if (request === recommendationRequest) recommendation.value = result
  } catch (err) {
    if (request === recommendationRequest) recommendationError.value = (err as Error).message
  } finally {
    if (request === recommendationRequest) recommending.value = false
  }
}

function isCurrentRoute(candidate: RouteCandidate) {
  return props.session?.orchestrator_agent === candidate.agent_id &&
    (props.session?.orchestrator_model || '') === candidate.model
}

// Workflow templates for this project; choosing one fills the composer with
// its orchestrator prompt for review before sending.
const templates = ref<WorkflowTemplate[]>([])
const applyingTemplate = ref(false)
watch(() => props.project?.id, async (id) => {
  templates.value = []
  if (!id) return
  try {
    const list = await api.listTemplates(id)
    if (props.project?.id === id) templates.value = list
  } catch (err) {
    emit('notify', `Could not load templates: ${(err as Error).message}`, 'error')
  }
}, { immediate: true })

async function applyTemplate(ev: Event) {
  const select = ev.target as HTMLSelectElement
  const name = select.value
  select.value = ''
  if (!name || !props.project) return
  const projectId = props.project.id
  const sessionId = props.session?.id
  applyingTemplate.value = true
  try {
    const rendered = await api.renderTemplate(name, projectId)
    // Drop the result if the user moved to another project or session meanwhile.
    if (props.project?.id !== projectId || props.session?.id !== sessionId) return
    prompt.value = insertTemplatePrompt(prompt.value, rendered)
    await nextTick()
    promptField.value?.focus()
  } catch (err) {
    if (props.project?.id !== projectId) return
    emit('notify', `Could not use template ${name}: ${(err as Error).message}`, 'error')
  } finally {
    applyingTemplate.value = false
  }
}

const turns = computed(() => buildThread(props.runs, props.runEvents))

// While an orchestrator blocks on workers, show what they are doing. A clock
// ticks only while something is waiting, to keep the elapsed times current.
const now = ref(Date.now())
const waiting = computed(() => {
  const out: Record<string, ReturnType<typeof waitingOn>> = {}
  for (const turn of turns.value) {
    const workers = waitingOn(turn, now.value)
    if (workers.length) out[turn.id] = workers
  }
  return out
})
let clock: ReturnType<typeof setInterval> | undefined
watch(() => Object.keys(waiting.value).length > 0, (any) => {
  if (any && !clock) clock = setInterval(() => { now.value = Date.now() }, 1000)
  if (!any && clock) { clearInterval(clock); clock = undefined }
}, { immediate: true })
onBeforeUnmount(() => { if (clock) clearInterval(clock) })

function revealRun(runId: string) {
  const el = document.getElementById('run-' + runId)
  if (el instanceof HTMLDetailsElement) el.open = true
  el?.scrollIntoView({ behavior: 'smooth', block: 'start' })
}
const delegates = computed(() => props.runs.filter(run => run.role !== 'orchestrator').slice().reverse())
const activeDelegates = computed(() => delegates.value.filter(run => isRunning(run.status)).length)

const cancelling = ref<Set<string>>(new Set())

async function cancelRun(run: Run) {
  const { confirmed } = await askConfirm({
    title: 'Cancel run?',
    message: `Stop the ${run.role} run on ${agentName(run.agent_id)} (${run.id}). Work in progress is interrupted; the worktree lock is released once the agent exits.`,
    confirmLabel: 'Cancel Run',
    cancelLabel: 'Keep Running',
    danger: true,
  })
  if (!confirmed) return
  cancelling.value = new Set(cancelling.value).add(run.id)
  try {
    await api.cancelRun(run.id)
    emit('notify', `Cancelling run ${run.id}`)
    emit('refresh')
  } catch (err) {
    emit('notify', (err as Error).message, 'error')
  } finally {
    const next = new Set(cancelling.value)
    next.delete(run.id)
    cancelling.value = next
  }
}
const submission = computed(() => submissions.value[sessionID.value])
const pendingPrompt = computed(() => {
  const pending = submission.value
  return pending && !props.runs.some(run =>
    run.role === 'orchestrator' && run.prompt === pending.prompt && !pending.known.has(run.id),
  ) ? pending.prompt : ''
})
const canSend = computed(() => Boolean(props.session && prompt.value.trim() && !submission.value && !props.switching && !props.loading))
const installedWorkers = computed(() => props.agents
  .filter(agent => agent.installed)
  .sort((a, b) => agentName(a.agent_id).localeCompare(agentName(b.agent_id))))

const systemEvents = computed(() => props.liveEvents.slice(-12).reverse().map(event => {
  const payload = event.payload
  const labels: Record<string, string> = {
    'quota.updated': 'Quotas refreshed',
    'merge.pending': 'Merge approval requested',
    'merge.rejected': 'Merge rejected',
    'workspace.merged': 'Workspace merged',
    'session.orchestrator_switched': 'Orchestrator updated',
  }
  return {
    label: labels[event.type] || event.type,
    detail: String(payload.workspace || payload.orchestrator_agent || payload.pool_id || ''),
    time: event.timestamp,
  }
}))

function onScroll() {
  const el = transcript.value
  if (!el || !el.clientHeight || restoringPosition) return
  if (expectedScroll !== undefined) {
    const expected = expectedScroll
    expectedScroll = undefined
    if (Math.abs(expected - el.scrollTop) < 1) return
  }
  following.value = el.scrollHeight - el.scrollTop - el.clientHeight < 55
}

function scrollTo(top: number) {
  const el = transcript.value
  if (!el?.clientHeight) return
  expectedScroll = Math.max(0, Math.min(top, el.scrollHeight - el.clientHeight))
  el.scrollTop = expectedScroll
}

function goLatest() {
  following.value = true
  scrollTo(transcript.value?.scrollHeight || 0)
}

function onTranscriptClick(event: MouseEvent) {
  // Keep the disclosure in view when the user deliberately expands an activity.
  if ((event.target as Element | null)?.closest('summary')) following.value = false
}

watch(sessionID, (id, previousID) => {
  if (previousID && transcript.value?.clientHeight) {
    positions.set(previousID, { top: transcript.value.scrollTop, following: following.value })
  }
  following.value = positions.get(id)?.following ?? true
  restoringPosition = true
})

watch([sessionID, () => props.loading], async ([id, loading]) => {
  if (loading || !restoringPosition) return
  await nextTick()
  if (sessionID.value !== id) return
  if (!transcript.value?.clientHeight) return
  if (following.value) goLatest()
  else scrollTo(positions.get(id)?.top ?? 0)
  restoringPosition = false
})

onMounted(() => {
  observer = new ResizeObserver(() => {
    if (restoringPosition && transcript.value?.clientHeight) {
      if (following.value) goLatest()
      else scrollTo(positions.get(sessionID.value)?.top ?? 0)
      restoringPosition = false
      return
    }
    if (following.value) goLatest()
  })
  if (thread.value) observer.observe(thread.value)
  if (transcript.value) observer.observe(transcript.value)
})
onBeforeUnmount(() => observer?.disconnect())

async function submitPrompt() {
  if (!canSend.value) return
  const id = sessionID.value
  const text = prompt.value.trim()
  const known = new Set(props.runs.map(run => run.id))
  submissions.value[id] = { prompt: text, known }
  drafts.value[id] = ''
  await nextTick()
  if (sessionID.value === id) goLatest()

  try {
    const run = await api.sendPrompt(id, text)
    emit('sent', run)
  } catch (err) {
    // Prompt delivery can fail after the daemon has already saved the failed turn.
    let saved = sessionID.value === id && !pendingPrompt.value
    if (!saved) {
      const snapshot = await api.getSession(id).catch(() => null)
      saved = Boolean(snapshot?.runs?.some(run => run.role === 'orchestrator' && run.prompt === text && !known.has(run.id)))
    }
    if (!saved && !drafts.value[id]) drafts.value[id] = text
    emit('notify', (err as Error).message, 'error')
  } finally {
    delete submissions.value[id]
    if (sessionID.value === id) emit('refresh')
  }
}

function jumpToRun(id: string) {
  const target = document.getElementById('run-' + id)
  if (!target) return
  following.value = false
  let element: HTMLElement | null = target
  while (element && element !== transcript.value) {
    if (element instanceof HTMLDetailsElement) element.open = true
    element = element.parentElement
  }
  target.scrollIntoView({ block: 'nearest' })
  if (target instanceof HTMLDetailsElement) target.querySelector('summary')?.focus({ preventScroll: true })
  if (window.innerWidth <= 1080) inspect.value = false
}

function insertDelegation(kind: 'worker' | 'model', target: string) {
  const line = kind === 'worker' ? `Delegate to the ${target} worker: ` : `Use the ${target} delegation model to `
  prompt.value += (prompt.value ? '\n\n' : '') + line
  if (window.innerWidth <= 1080) inspect.value = false
  promptField.value?.focus()
}
</script>

<template>
  <div class="console" :class="{ 'inspector-open': inspect }">
    <section class="chat" aria-label="Conversation">
      <header class="chat-header">
        <div class="chat-heading">
          <h1 :title="session?.title">{{ session?.title || 'Conversation' }}</h1>
          <div v-if="project" class="chat-context">
            <AppIcon name="branch" :size="13" />
            <span class="mono">{{ project.default_branch }}</span>
            <span class="context-divider" />
            <span class="connection" :data-connected="connected">
              {{ connected ? 'Live' : session ? 'Connecting…' : 'Offline' }}
            </span>
            <template v-if="parent">
              <span class="context-divider" />
              <span class="fork-origin">
                {{ session?.fork_checkpoint_id ? 'Forked from' : 'Side quest from' }}
                <button type="button" class="link-button" :title="`Open ${parent.title}`" @click="emit('openSession', parent)">{{ parent.title }}</button>
              </span>
            </template>
          </div>
        </div>
        <div class="chat-tools">
          <button
            v-if="session && !isProjectChat" type="button" class="resolve-button" :disabled="forking"
            title="Start a side quest: a new conversation for a separate question, so this one stays on track"
            @click="emit('fork')"
          >Side quest</button>
          <button
            v-if="session" type="button" class="resolve-button"
            :title="session.resolved ? 'Reopen this conversation' : 'Mark this conversation resolved: it needs nothing more from you'"
            @click="emit('resolve', !session.resolved)"
          >{{ session.resolved ? 'Reopen' : 'Resolve' }}</button>
          <button
            v-if="session && snoozedLabel" type="button" class="resolve-button" :title="`${snoozedLabel}. Unsnooze to bring it back now.`"
            @click="emit('snooze', null)"
          >Unsnooze</button>
          <select
            v-else-if="session && !session.resolved" class="snooze-select" aria-label="Snooze this conversation"
            title="Snooze: hide this conversation from what needs your attention until later" @focus="refreshSnoozeChoices" @change="chooseSnooze"
          >
            <option value="" selected disabled hidden>Snooze</option>
            <option v-for="(choice, i) in snoozeChoices" :key="choice.label" :value="i">{{ choice.label }}</option>
          </select>
          <button
            v-if="project" type="button" class="resolve-button"
            :title="project.paused ? 'Let agents in this project run again' : 'Stop every agent run in this project until you resume it'"
            @click="togglePause"
          >{{ project.paused ? 'Resume project' : 'Pause project' }}</button>
          <button type="button" class="icon-button" title="Refresh conversation" aria-label="Refresh conversation" :disabled="!session" @click="emit('refresh')">
            <AppIcon name="refresh" :size="17" />
          </button>
          <button type="button" class="icon-button inspector-toggle" :title="inspect ? 'Hide run inspector' : 'Open run inspector'" :aria-label="inspect ? 'Hide run inspector' : 'Open run inspector'" :aria-expanded="inspect" aria-controls="run-inspector" @click="inspect = !inspect">
            <AppIcon name="inspector" :size="18" />
          </button>
        </div>
      </header>

      <div v-if="project?.paused" class="paused-banner" role="status">
        This project is paused: no agent runs start until you resume it.
        <button type="button" class="link-button" @click="emit('pause', false)">Resume project</button>
      </div>
      <div v-else-if="snoozedLabel" class="paused-banner snoozed" role="status">
        {{ snoozedLabel }}. Sending a message wakes it.
      </div>
      <div
        ref="transcript" class="transcript" :class="{ following }" tabindex="0" aria-label="Conversation history"
        @scroll.passive="onScroll" @click="onTranscriptClick"
      >
        <div ref="thread" class="thread" :class="{ 'thread-empty': turns.length === 0 && !pendingPrompt }">
          <div v-if="loadError" class="empty-state">
            <p class="run-error">{{ loadError }}</p>
            <button type="button" @click="emit('refresh')">Retry</button>
          </div>
          <div v-else-if="loading && !turns.length" class="empty-state muted" role="status">Opening conversation…</div>
          <div v-else-if="!turns.length && !pendingPrompt" class="empty-state">
            <AppIcon class="empty-icon" name="terminal" :size="31" />
            <h2>{{ isProjectChat ? 'Project chat' : session ? 'Start with a task' : 'Open a project' }}</h2>
            <p v-if="isProjectChat">Tell {{ agentName(session!.orchestrator_agent) }} what you need. It sends each ask to the right conversation, or starts a new one, and keeps track of how they are going.</p>
            <p v-else-if="session">Ask {{ agentName(session.orchestrator_agent) }} to investigate a bug, plan a change or coordinate a worker.</p>
            <p v-else>Choose a Git repository to start a conversation.</p>
            <button v-if="!session" type="button" @click="emit('openProject')"><AppIcon name="folder" :size="15" /> Open project</button>
          </div>
          <template v-for="run in turns" :key="run.id">
            <article v-if="run.role === 'orchestrator'" class="turn" :id="'run-' + run.id">
              <div class="request">
                <div class="byline"><span>You</span><time :datetime="run.started_at">{{ clockTime(run.started_at) }}</time></div>
                <ChatText :text="run.prompt" />
              </div>
              <div class="answer">
                <div class="byline">
                  <span class="speaker"><AppIcon name="terminal" :size="16" /> {{ agentName(run.agent_id) }}</span>
                  <span v-if="run.model" class="mono" :title="run.model">{{ modelName(run.model) }}</span>
                  <button
                    v-if="isRunning(run.status)"
                    type="button"
                    class="danger cancel-btn"
                    :disabled="cancelling.has(run.id)"
                    :aria-label="`Cancel run ${run.id}`"
                    @click.stop="cancelRun(run)"
                  >{{ cancelling.has(run.id) ? 'Cancelling…' : 'Cancel' }}</button>
                  <span class="run-status" :data-status="run.status">{{ run.status }}</span>
                </div>
                <ChatActivity v-for="part in run.parts" :key="part.id" :part="part" />
                <WaitingPanel v-if="waiting[run.id]" :workers="waiting[run.id]" @reveal="revealRun" />
                <p v-if="run.error_text" class="run-error">{{ run.error_text }}</p>
                <p v-else-if="isRunning(run.status) && !waiting[run.id] && run.parts.at(-1)?.kind !== 'thinking'" class="working" role="status">{{ run.parts.length ? 'Working…' : 'Thinking…' }}</p>
              </div>
            </article>
            <ChatActivity v-else :part="{ kind: 'child', id: run.id, run }" />
          </template>
          <article v-if="pendingPrompt" class="turn">
            <div class="request">
              <div class="byline">You</div>
              <ChatText :text="pendingPrompt" />
            </div>
            <p class="working" role="status">Starting {{ agentName(session?.orchestrator_agent || '') }}…</p>
          </article>
        </div>
      </div>

      <div class="compose-area">
        <button v-if="!following" type="button" class="jump-latest" @click="goLatest"><AppIcon name="arrowDown" :size="15" /> Latest</button>
        <section
          v-for="d in decisions || []" :key="d.id" class="decision-card" role="group" :aria-labelledby="`question-${d.id}`"
        >
          <p class="decision-asker">{{ describeDecision(d).asker }}</p>
          <h2 :id="`question-${d.id}`" class="decision-question">{{ d.question }}</h2>
          <div class="decision-options">
            <button
              v-for="o in describeDecision(d).options" :key="o.index" type="button" class="decision-option"
              :class="{ recommended: o.recommended }" :disabled="answering" @click="emit('answer', d.id, o.index)"
            >
              <span class="decision-label">{{ o.label }}<span v-if="o.recommended" class="decision-rec">Recommended</span></span>
              <span v-if="o.consequence" class="decision-consequence">{{ o.consequence }}</span>
            </button>
          </div>
          <p class="decision-note">{{ describeDecision(d).note }}</p>
        </section>
        <div class="composer">
          <textarea
            ref="promptField" v-model="prompt" rows="2" aria-label="Message"
            :placeholder="session ? 'Message ' + agentName(session.orchestrator_agent) + '…' : 'Open a project to message an orchestrator'"
            :disabled="!session"
            @keydown.meta.enter.prevent="submitPrompt" @keydown.ctrl.enter.prevent="submitPrompt"
          />
          <div class="compose-controls">
            <OrchestratorPicker :session="session" :agents="agents" :disabled="Boolean(submission) || loading" :switching="switching" @change="(agent, model) => emit('switchOrchestrator', agent, model)" />
            <button
              class="recommend-button"
              type="button"
              :disabled="!session || !prompt.trim() || recommending || Boolean(submission) || loading"
              @click="recommendAgent"
            >
              Recommend agent
            </button>
            <select
              v-if="templates.length" class="template-picker" aria-label="Use a workflow template"
              :disabled="!session || applyingTemplate || Boolean(submission) || loading" @change="applyTemplate"
            >
              <option value="">Template…</option>
              <option v-for="t in templates" :key="t.name" :value="t.name" :title="t.description">{{ templateLabel(t) }}</option>
            </select>
            <span class="shortcut" aria-hidden="true">{{ /Mac/.test(userPlatform) ? '⌘' : 'Ctrl' }} + ↵</span>
            <button class="primary send" type="button" :disabled="!canSend" aria-label="Send message" @click="submitPrompt">
              <span>Send</span><AppIcon name="arrowUp" :size="16" />
            </button>
          </div>
          <div v-if="recommending" class="recommend-message" role="status">Finding an agent for this draft…</div>
          <div v-else-if="recommendationError" class="recommend-message" role="alert">
            Could not recommend an agent. {{ recommendationError }}
          </div>
          <section v-else-if="recommendation" class="agent-recommendation" aria-label="Agent recommendation">
            <header class="recommend-heading">
              <div role="status">
                <strong>Agent recommendation</strong>
                <span v-if="recommendation.task_kind" class="task-kind">{{ recommendation.task_kind.replace(/[_-]/g, ' ') }}</span>
              </div>
              <button type="button" class="icon-button" aria-label="Dismiss recommendation" @click="clearRecommendation">
                <AppIcon name="x" :size="15" />
              </button>
            </header>
            <p v-if="!recommendation.candidates?.length" class="muted">No agents are available for this draft.</p>
            <p v-else-if="!topCandidate" class="blocked-status" role="status">
              All candidate agents are blocked by quota limits.
            </p>
            <ol v-if="recommendation.candidates?.length" class="recommend-candidates">
              <li
                v-for="candidate in recommendation.candidates"
                :key="JSON.stringify([candidate.agent_id, candidate.model, candidate.pool])"
                :class="{ 'recommended-route': candidate === topCandidate }"
              >
                <div class="recommend-heading">
                  <div>
                    <div v-if="candidate === topCandidate" class="top-pick">Top pick</div>
                    <strong>{{ agentName(candidate.agent_id) }}</strong>
                    <span class="candidate-model">{{ candidate.model ? modelName(candidate.model) : 'CLI default' }}</span>
                  </div>
                  <span v-if="candidate.blocked" class="blocked-status">Quota blocked</span>
                  <span v-else-if="isCurrentRoute(candidate)" class="muted">In use</span>
                  <button
                    v-else
                    type="button"
                    :disabled="switching || Boolean(submission) || loading"
                    :aria-label="`Apply ${agentName(candidate.agent_id)} with ${candidate.model ? modelName(candidate.model) : 'CLI default'}`"
                    @click="emit('switchOrchestrator', candidate.agent_id, candidate.model)"
                  >
                    Apply
                  </button>
                </div>
                <div v-if="candidate.pool" class="muted candidate-pool">Quota pool <span class="mono">{{ candidate.pool }}</span></div>
                <ul v-if="candidate.reasons?.length" class="candidate-reasons">
                  <li v-for="reason in candidate.reasons" :key="reason">{{ reason }}</li>
                </ul>
              </li>
            </ol>
          </section>
        </div>
      </div>
    </section>

    <button v-if="inspect" class="inspector-backdrop" type="button" aria-label="Close run inspector" @click="inspect = false" />
    <aside v-if="inspect" id="run-inspector" class="inspector" aria-label="Run inspector">
      <header class="inspector-header">
        <h2>Run inspector</h2>
        <button type="button" class="icon-button" title="Hide run inspector" aria-label="Hide run inspector" @click="inspect = false"><AppIcon name="x" :size="16" /></button>
      </header>
      <div class="inspector-body">
        <section v-if="isProjectChat" class="inspector-section updates-section" aria-labelledby="updates-heading">
          <h3 id="updates-heading">Session updates</h3>
          <p v-if="!updates.length" class="inspector-empty">
            When a conversation in this project finishes a turn or needs you, a short update appears here. The coordinator reads new ones on its next turn.
          </p>
          <ol v-else class="updates">
            <li v-for="{ report: r, view } in updates" :key="r.id" :data-tone="view.tone">
              <button type="button" class="inspector-row update-row" :title="`Open ${r.session_title}`" @click="emit('openSessionId', r.session_id)">
                <span class="row-copy">
                  <strong>{{ r.session_title }} <span class="update-verb">{{ view.verb }}</span></strong>
                  <span class="update-summary">{{ r.summary }}</span>
                </span>
                <span class="update-meta">
                  <time :datetime="r.created_at">{{ formatReportTime(r.created_at) }}</time>
                  <span v-if="view.fresh" class="update-new" title="The coordinator has not read this yet">new</span>
                </span>
              </button>
            </li>
          </ol>
        </section>
        <section v-if="session && !isProjectChat" class="inspector-section pr-section" aria-labelledby="pr-heading">
          <h3 id="pr-heading">Pull requests</h3>
          <label class="pr-toggle">
            <input type="checkbox" :checked="!!project?.watch_prs" @change="emit('setPrWatching', ($event.target as HTMLInputElement).checked)" />
            Watch this project's pull requests
          </label>
          <p class="inspector-empty">
            {{ project?.watch_prs
              ? 'When this conversation links a pull request, Reeve checks it with gh and wakes the orchestrator on failing checks and new reviews.'
              : 'Off. When on, Reeve uses gh on this machine to wake the orchestrator on failing checks and new reviews.' }}
          </p>
          <ul v-if="watchedPRs.length" class="pr-list">
            <li v-for="{ watch: w, view } in watchedPRs" :key="w.id" :data-state="view.state">
              <span class="row-copy">
                <a v-if="view.href" :href="view.href" target="_blank" rel="noopener noreferrer"><strong>{{ view.name }}</strong></a>
                <strong v-else>{{ view.name }}</strong>
                <span>{{ view.label }}</span>
              </span>
              <button v-if="w.active" type="button" class="pr-stop" :aria-label="`Stop watching ${view.name}`" @click="emit('unwatchPr', w.id)">Stop</button>
            </li>
          </ul>
          <form v-if="project?.watch_prs" class="pr-add" @submit.prevent="submitPR">
            <input v-model="prInput" aria-label="Pull request to watch" placeholder="Pull request URL or owner/repo#12" />
            <button type="submit" :disabled="!prInput.trim()">Watch</button>
          </form>
        </section>
        <section v-if="progress" class="inspector-section progress-section" aria-labelledby="progress-heading">
          <h3 id="progress-heading">{{ progress.title }} <span class="active-count">{{ progress.summary }}</span></h3>
          <ol class="progress-steps">
            <li v-for="(step, i) in progress.steps" :key="i" :data-status="step.status">
              <span class="step-mark" aria-hidden="true" />
              <span class="step-text">{{ step.text }}</span>
              <span class="sr-only">({{ step.label }})</span>
            </li>
          </ol>
        </section>
        <section class="inspector-section">
          <h3>Delegated runs <span v-if="activeDelegates" class="active-count">{{ activeDelegates }} active</span></h3>
          <p v-if="!delegates.length" class="inspector-empty">Worker and model calls appear here as the conversation runs.</p>
          <div v-for="run in delegates" :key="run.id" class="delegate-row">
            <button type="button" class="inspector-row" @click="jumpToRun(run.id)">
              <AppIcon :name="run.role === 'model_call' ? 'chip' : 'branch'" :size="16" />
              <span class="row-copy">
                <strong>{{ agentName(run.agent_id) }}</strong>
                <span>{{ run.prompt || (run.role === 'model_call' ? 'Model call' : 'Worker') }}</span>
              </span>
              <span class="run-status" :data-status="run.status">{{ run.status }}</span>
            </button>
            <button
              v-if="isRunning(run.status)"
              type="button"
              class="danger cancel-btn"
              :disabled="cancelling.has(run.id)"
              :aria-label="`Cancel run ${run.id}`"
              @click="cancelRun(run)"
            >{{ cancelling.has(run.id) ? '…' : 'Cancel' }}</button>
          </div>
        </section>
        <section class="inspector-section">
          <h3>Delegation models</h3>
          <p v-if="!models.length" class="inspector-empty">No model endpoints configured.</p>
          <button v-for="model in models" :key="model.alias" type="button" class="inspector-row" :disabled="!session" :title="'Draft a request for ' + model.alias" @click="insertDelegation('model', model.alias)">
            <AppIcon name="chip" :size="16" />
            <span class="row-copy"><strong>{{ model.alias }}</strong><span class="mono">{{ model.model }}</span></span>
            <span class="endpoint">{{ endpointKind(model.base_url) }}</span>
          </button>
        </section>
        <section class="inspector-section">
          <h3>Worker agents</h3>
          <p v-if="!installedWorkers.length" class="inspector-empty">No CLI agents available.</p>
          <button v-for="worker in installedWorkers" :key="worker.agent_id" type="button" class="inspector-row" :disabled="!session" :title="'Draft a delegation for ' + agentName(worker.agent_id)" @click="insertDelegation('worker', worker.agent_id)">
            <AppIcon name="terminal" :size="16" />
            <span class="row-copy"><strong>{{ agentName(worker.agent_id) }}</strong></span>
            <AppIcon name="plus" :size="14" />
          </button>
        </section>
        <section v-if="systemEvents.length" class="inspector-section">
          <h3>Workspace activity</h3>
          <div v-for="(event, idx) in systemEvents" :key="event.time + ':' + event.label + ':' + idx" class="system-event">
            <div>{{ event.label }} <span v-if="event.detail" class="mono muted">{{ event.detail }}</span></div>
            <time class="muted" :datetime="event.time">{{ clockTime(event.time) }}</time>
          </div>
        </section>
      </div>
    </aside>
  </div>
</template>

<style scoped>
.pr-toggle { display: flex; align-items: center; gap: 6px; font-size: 13px; margin-bottom: 4px; }
.pr-list { list-style: none; margin: 6px 0; padding: 0; display: flex; flex-direction: column; gap: 4px; }
.pr-list li { display: flex; align-items: center; gap: 6px; padding: 4px 6px; border-inline-start: 2px solid var(--border); }
.pr-list li[data-state="ready"] { border-inline-start-color: var(--green); }
.pr-list li[data-state="error"] { border-inline-start-color: var(--red); }
.pr-list a { color: inherit; }
.pr-stop { margin-left: auto; font-size: 12px; padding: 2px 8px; }
.pr-add { display: flex; gap: 6px; }
.pr-add input { flex: 1; min-width: 0; }
.updates { list-style: none; margin: 0; padding: 0; display: flex; flex-direction: column; gap: 4px; }
.updates li { border-inline-start: 2px solid var(--border); }
.updates li[data-tone="attention"] { border-inline-start-color: var(--amber); }
.updates li[data-tone="error"] { border-inline-start-color: var(--red); }
.update-row { align-items: flex-start; }
.update-verb { font-weight: 400; color: var(--text-muted); }
.update-summary { white-space: pre-line; display: -webkit-box; -webkit-line-clamp: 3; -webkit-box-orient: vertical; overflow: hidden; }
.update-meta { display: flex; flex-direction: column; align-items: flex-end; gap: 2px; font-size: 11px; flex-shrink: 0; }
.update-new { color: var(--primary); font-weight: 600; }
.resolve-button { padding: 4px 10px; font-size: 12.5px; color: var(--text-muted); }
.snooze-select { padding: 4px 8px; font-size: 12.5px; color: var(--text-muted); background: transparent; border: 1px solid var(--border); border-radius: 6px; }
.paused-banner { padding: 8px 16px; font-size: 13px; background: var(--amber-bg); border-bottom: 1px solid var(--border); }
.paused-banner.snoozed { background: transparent; color: var(--text-muted); }
.console { display: grid; grid-template-columns: minmax(0, 1fr); flex: 1; min-height: 0; }
.console.inspector-open { grid-template-columns: minmax(0, 1fr) 267px; }
.chat { min-width: 0; min-height: 0; display: flex; flex-direction: column; }
.chat-header, .inspector-header {
  min-height: 72px;
  border-bottom: 1px solid var(--border);
  padding: 12px clamp(14px, 2.4vw, 30px);
  display: flex;
  justify-content: space-between;
  align-items: center;
  gap: 12px;
}
.chat-heading { min-width: 0; }
.chat-heading h1 { font-size: 18px; font-weight: 680; letter-spacing: -0.025em; margin: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.chat-context, .chat-tools { display: flex; align-items: center; gap: 8px; color: var(--text-muted); }
.chat-context { font-size: 12px; padding-top: 2px; }
.fork-origin { min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.link-button { border: 0; background: transparent; padding: 0; color: var(--primary); font-size: inherit; text-decoration: underline; cursor: pointer; }
.context-divider { height: 11px; width: 1px; background: var(--border-strong); }
.connection { display: inline-flex; align-items: center; gap: 5px; }
.connection::before { content: ''; width: 5px; height: 5px; background: var(--amber); border-radius: 50%; }
.connection[data-connected=true]::before { background: var(--green); }
.transcript { flex: 1; min-height: 0; overflow-y: auto; overscroll-behavior: contain; }
.transcript.following { overflow-anchor: none; }
.thread {
  width: min(100%, 790px);
  padding: 26px clamp(14px, 3.5vw, 40px) 22px;
  margin-inline: auto;
  display: grid;
  grid-template-columns: minmax(0, 1fr);
  gap: 22px;
}
.thread-empty { min-height: 100%; align-items: center; }
.empty-state { justify-self: center; text-align: center; max-width: 370px; padding: 18px 0 32px; color: var(--text-muted); }
.empty-icon { color: var(--primary); box-sizing: content-box; padding: 11px; background: var(--primary-bg); border: 1px solid var(--border); border-radius: 13px; }
.empty-state h2 { font-size: clamp(23px, 3vw, 29px); letter-spacing: -0.04em; color: var(--text); margin: 12px 0 0; font-weight: 680; }
.empty-state p { margin: 7px 0 15px; }
.turn { min-width: 0; display: grid; grid-template-columns: minmax(0, 1fr); gap: 14px; }
.turn + .turn { padding-top: 22px; border-top: 1px solid var(--border); }
.request { border: 1px solid var(--border); border-left-color: var(--primary); padding: 11px 14px; border-radius: 2px 8px 8px 2px; background: var(--bg-panel); }
.request { --chat-text-size: 14px; --chat-text-leading: 1.62; }
.request .chat-text { margin-top: 6px; }
.byline { display: flex; align-items: center; flex-wrap: wrap; gap: 8px; color: var(--text-muted); font-size: 12px; overflow-wrap: anywhere; }
.byline time { margin-left: auto; }
.speaker { color: var(--text); font-weight: 660; display: flex; align-items: center; gap: 6px; }
.speaker svg { color: var(--primary); }
.byline .run-status { margin-left: auto; }
.byline .cancel-btn { margin-left: auto; }
.byline .cancel-btn + .run-status { margin-left: 0; }
.cancel-btn { padding: 1px 8px; font-size: 11.5px; }
.delegate-row { display: flex; align-items: center; gap: 4px; }
.delegate-row .inspector-row { flex: 1; min-width: 0; }
.answer { min-width: 0; display: grid; grid-template-columns: minmax(0, 1fr); gap: 8px; }
.working { margin: 0; color: var(--text-muted); font-size: 13px; }
.compose-area { position: relative; width: min(100%, 790px); margin-inline: auto; padding: 8px clamp(14px, 3.5vw, 40px) 19px; }
.sr-only { position: absolute; width: 1px; height: 1px; overflow: hidden; clip-path: inset(50%); white-space: nowrap; }
.progress-steps { list-style: none; margin: 0; padding: 0; display: grid; gap: 6px; }
.progress-steps li { display: grid; grid-template-columns: 14px 1fr; gap: 8px; align-items: start; font-size: 13px; }
.progress-steps li[data-status=done] .step-text { color: var(--text-muted); }
.progress-steps li[data-status=active] .step-text { font-weight: 600; }
.step-mark { width: 10px; height: 10px; margin-top: 4px; border-radius: 50%; border: 1.5px solid var(--text-muted); box-sizing: border-box; }
li[data-status=done] .step-mark { background: var(--green); border-color: var(--green); }
li[data-status=active] .step-mark { border-color: var(--primary); background: var(--primary-bg); }
.decision-card { border: 1px solid var(--amber); border-radius: 12px; background: var(--amber-bg); padding: 12px 13px; margin-bottom: 10px; }
.decision-asker { margin: 0 0 2px; font-size: 12px; color: var(--text-muted); }
.decision-question { margin: 0 0 10px; font-size: 15px; font-weight: 650; }
.decision-options { display: grid; gap: 6px; grid-template-columns: repeat(auto-fit, minmax(180px, 1fr)); }
.decision-option { display: grid; gap: 3px; text-align: left; padding: 8px 10px; background: var(--bg-elev); }
.decision-option.recommended { border-color: var(--primary); }
.decision-label { font-weight: 600; display: flex; align-items: center; gap: 6px; }
.decision-rec { font-size: 11px; font-weight: 600; color: var(--primary); }
.decision-consequence { font-size: 12.5px; color: var(--text-muted); }
.decision-note { margin: 8px 0 0; font-size: 12px; color: var(--text-muted); }
.composer { border: 1px solid var(--border-strong); border-radius: 12px; background: var(--bg-elev); }
.composer:focus-within { border-color: var(--primary); }
.composer textarea { background: transparent; border: 0; display: block; width: 100%; resize: vertical; min-height: 58px; max-height: 32vh; padding: 12px 13px 3px; }
.compose-controls { display: flex; align-items: center; flex-wrap: wrap; gap: 9px; padding: 6px 9px 8px; }
.template-picker { max-width: 220px; min-height: 32px; font-size: 12px; }
.recommend-button { font-size: 12px; white-space: nowrap; }
.recommend-message, .agent-recommendation { border-top: 1px solid var(--border); padding: 9px 12px; font-size: 12px; }
.recommend-message { color: var(--text-muted); }
.agent-recommendation { max-height: 26vh; overflow: auto; overflow-wrap: anywhere; }
.agent-recommendation p { margin: 4px 0; }
.recommend-heading { display: flex; justify-content: space-between; align-items: center; gap: 10px; }
.task-kind, .candidate-model { margin-left: 8px; color: var(--text-muted); }
.task-kind { text-transform: capitalize; }
.recommend-candidates { list-style: none; display: grid; gap: 4px; margin: 5px 0 0; padding: 0; }
.recommend-candidates > li { border-inline-start: 2px solid transparent; padding: 6px 8px; }
.recommend-candidates > li.recommended-route { border-color: var(--primary); background: var(--primary-bg); }
.blocked-status { color: var(--amber); }
.candidate-pool { margin-top: 3px; }
.top-pick { color: var(--primary); margin-bottom: 2px; }
.candidate-reasons { margin: 3px 0 0; padding-inline-start: 16px; color: var(--text-muted); }
.shortcut { margin-left: auto; color: var(--text-muted); font-size: 11px; white-space: nowrap; }
.send { display: flex; align-items: center; gap: 7px; border-radius: 7px; padding: 6px 9px; }
.jump-latest { position: absolute; right: clamp(14px, 3.5vw, 40px); bottom: 100%; display: flex; align-items: center; gap: 5px; font-size: 12px; box-shadow: 0 3px 8px #0005; }
.inspector { min-height: 0; display: flex; flex-direction: column; background: var(--bg-elev); border-left: 1px solid var(--border); }
.inspector-header { padding-inline: 15px 10px; }
.inspector h2 { font-size: 14px; margin: 0; }
.inspector-body { overflow: auto; }
.inspector-section { padding: 15px 13px; border-bottom: 1px solid var(--border); }
.inspector h3 { margin: 0 3px 7px; font-size: 13px; font-weight: 650; }
.inspector-empty { margin: 0 3px; font-size: 12px; color: var(--text-muted); }
.active-count { margin-left: 3px; color: var(--amber); font-size: 11px; }
.inspector-row { display: flex; width: 100%; align-items: center; gap: 7px; background: transparent; border-color: transparent; text-align: left; padding: 5px 4px; color: var(--text-muted); }
.row-copy { min-width: 0; flex: 1; display: grid; }
.row-copy strong { color: var(--text); font-size: 12px; font-weight: 600; }
.row-copy strong, .row-copy span { display: block; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.row-copy span, .endpoint { font-size: 11px; }
.system-event { display: flex; justify-content: space-between; padding: 4px 3px; gap: 7px; font-size: 12px; overflow-wrap: anywhere; }
.system-event time { white-space: nowrap; }
.inspector-backdrop { display: none; }
@media (max-width: 1080px) {
  .console.inspector-open { grid-template-columns: minmax(0, 1fr); }
  .inspector { position: absolute; inset: 0 0 0 auto; z-index: 12; width: min(290px, 88vw); box-shadow: -8px 0 24px #0003; }
  .inspector-backdrop { display: block; position: absolute; z-index: 11; inset: 0; border: 0; border-radius: 0; background: #080c1299; }
  .inspector-backdrop:hover:not(:disabled) { background: #080c1299; }
}
@media (max-width: 480px) {
  .shortcut { display: none; }
  .send { margin-left: auto; }
  .chat-header { min-height: 65px; }
}
</style>
