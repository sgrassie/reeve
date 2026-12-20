import type { AttentionSnapshot } from './attention'
import { connection } from './connection'
import type {
  AddProjectRequest,
  AddProjectResponse,
  ApproveMergeResponse,
  BootstrapResponse,
  BrowseResponse,
  CalibrateQuotaRequest,
  CalibrateQuotaResponse,
  CancelRunResponse,
  CheckpointListResponse,
  CheckpointResponse,
  CreateCheckpointRequest,
  CreateSessionRequest,
  CreateSessionResponse,
  AnswerDecisionRequest,
  DecisionListResponse,
  DecisionResponse,
  DiffResponse,
  HandoffRequest,
  HandoffResponse,
  HealthResponse,
  MemoryEntryResponse,
  MemoryListResponse,
  MergeListResponse,
  ProjectListResponse,
  PromoteMemoryRequest,
  PromptRequest,
  PutMemoryRequest,
  QuotaProbeResponse,
  QuotaSummaryResponse,
  Recommendation,
  RejectMergeResponse,
  RenderTemplateRequest,
  RenderTemplateResponse,
  RollbackRequest,
  RollbackResponse,
  RunEventListResponse,
  RunResponse,
  SessionDetailResponse,
  SessionListResponse,
  SessionResponse,
  SetActiveProjectRequest,
  SetActiveProjectResponse,
  ResolveSessionRequest,
  SnoozeSessionRequest,
  PauseProjectRequest,
  OutputsResponse,
  OutputResponse,
  UploadOutputRequest,
  ForkSessionRequest,
  InstructionsResponse,
  PRWatchListResponse,
  PRWatchResponse,
  ProjectResponse,
  SetPRWatchingRequest,
  WatchPRRequest,
  ReportListResponse,
  InstructionVersionsResponse,
  UpdateInstructionsRequest,
  ForkSessionResponse,
  SwitchOrchestratorRequest,
  TemplateListResponse,
  WorkspaceDiffResponse,
  WorkspaceListResponse,
} from './api.generated'
import type { MemoryStatus, SSEEnvelope } from './types'

/** JSON-encodes a request body, checked against its generated type. */
function body<T>(value: T): string {
  return JSON.stringify(value)
}

/** Error raised for a non-2xx API response; status is 0 for network failures. */
export class ApiError extends Error {
  readonly status: number

  constructor(message: string, status: number) {
    super(message)
    this.name = 'ApiError'
    this.status = status
  }
}

async function req<T>(path: string, init?: RequestInit): Promise<T> {
  let res: Response
  try {
    // Same-origin requests carry the daemon's HttpOnly session cookie automatically.
    res = await fetch(path, {
      credentials: 'same-origin',
      ...init,
      headers: { 'Content-Type': 'application/json', ...(init?.headers || {}) },
    })
  } catch (err) {
    connection.apiDown = true
    connection.lastError = (err as Error).message || 'Network error'
    throw new ApiError(`Cannot reach the Reeve daemon: ${connection.lastError}`, 0)
  }
  connection.apiDown = false
  if (res.status === 401) {
    connection.unauthorised = true
    throw new ApiError('Not authorised', 401)
  }
  connection.unauthorised = false
  const text = await res.text()
  let data: Record<string, unknown> = {}
  if (text) {
    try {
      data = JSON.parse(text)
    } catch {
      if (!res.ok) throw new ApiError(text.slice(0, 200) || `HTTP ${res.status}`, res.status)
      throw new ApiError(`Invalid JSON from ${path}`, res.status)
    }
  }
  if (!res.ok) {
    throw new ApiError(typeof data.error === 'string' ? data.error : `HTTP ${res.status}`, res.status)
  }
  return data as T
}

export const api = {
  bootstrap: () => req<BootstrapResponse>('/api/v1/bootstrap'),
  health: () => req<HealthResponse>('/api/v1/health'),
  attention: () => req<AttentionSnapshot>('/api/v1/attention'),
  browseFS: (path = '', showHidden = false) => {
    const params = new URLSearchParams()
    if (path) params.set('path', path)
    if (showHidden) params.set('show_hidden', 'true')
    const qs = params.toString()
    return req<BrowseResponse>(`/api/v1/fs/browse${qs ? '?' + qs : ''}`)
  },
  listProjects: () => req<ProjectListResponse>('/api/v1/projects').then((r) => r.projects || []),
  addProject: (rootPath: string, orchestrator = '') =>
    req<AddProjectResponse>('/api/v1/projects', {
      method: 'POST',
      body: body<AddProjectRequest>({ root_path: rootPath, orchestrator }),
    }),
  setActiveProject: (projectId: string) =>
    req<SetActiveProjectResponse>('/api/v1/projects/active', {
      method: 'PUT',
      body: body<SetActiveProjectRequest>({ project_id: projectId }),
    }),
  listSessions: (projectId: string) =>
    req<SessionListResponse>(`/api/v1/sessions?project_id=${encodeURIComponent(projectId)}`).then(
      (r) => r.sessions || [],
    ),
  createSession: (payload: CreateSessionRequest) =>
    req<CreateSessionResponse>('/api/v1/sessions', {
      method: 'POST',
      body: body(payload),
    }),
  getSession: (sessionId: string) =>
    req<SessionDetailResponse>(`/api/v1/sessions/${encodeURIComponent(sessionId)}`),
  runEvents: (runId: string) =>
    req<RunEventListResponse>(`/api/v1/runs/${encodeURIComponent(runId)}/events`).then((r) => r.events || []),
  sendPrompt: (sessionId: string, prompt: string) =>
    req<RunResponse>(`/api/v1/sessions/${encodeURIComponent(sessionId)}/prompt`, {
      method: 'POST',
      body: body<PromptRequest>({ prompt }),
    }).then((r) => r.run),
  listTemplates: (projectId: string) =>
    req<TemplateListResponse>(`/api/v1/templates?project_id=${encodeURIComponent(projectId)}`)
      .then((r) => r.templates || []),
  renderTemplate: (name: string, projectId: string, extra = '') =>
    req<RenderTemplateResponse>(`/api/v1/templates/${encodeURIComponent(name)}/render`, {
      method: 'POST',
      body: body<RenderTemplateRequest>({ project_id: projectId, extra }),
    }).then((r) => r.prompt),
  recommendAgent: (sessionId: string, prompt: string) =>
    req<Recommendation>(`/api/v1/sessions/${encodeURIComponent(sessionId)}/recommend`, {
      method: 'POST',
      body: body<PromptRequest>({ prompt }),
    }),
  switchOrchestrator: (sessionId: string, agent: string, model = '') =>
    req<SessionResponse>(`/api/v1/sessions/${encodeURIComponent(sessionId)}/orchestrator`, {
      method: 'POST',
      body: body<SwitchOrchestratorRequest>({ agent, model }),
    }).then((r) => r.session),
  resolveSession: (sessionId: string, resolved: boolean) =>
    req<SessionResponse>(`/api/v1/sessions/${encodeURIComponent(sessionId)}/resolve`, {
      method: 'POST',
      body: body<ResolveSessionRequest>({ resolved }),
    }).then((r) => r.session),
  snoozeSession: (sessionId: string, until: Date | null) =>
    req<SessionResponse>(`/api/v1/sessions/${encodeURIComponent(sessionId)}/snooze`, {
      method: 'POST',
      body: body<SnoozeSessionRequest>({ until: until ? until.toISOString() : '' }),
    }).then((r) => r.session),
  pauseProject: (projectId: string, paused: boolean) =>
    req<ProjectResponse>(`/api/v1/projects/${encodeURIComponent(projectId)}/pause`, {
      method: 'PUT',
      body: body<PauseProjectRequest>({ paused }),
    }).then((r) => r.project),
  listOutputs: (projectId: string) =>
    req<OutputsResponse>(`/api/v1/projects/${encodeURIComponent(projectId)}/outputs`),
  uploadOutput: (projectId: string, path: string, contentBase64: string) =>
    req<OutputResponse>(`/api/v1/projects/${encodeURIComponent(projectId)}/outputs`, {
      method: 'POST',
      body: body<UploadOutputRequest>({ path, content_base64: contentBase64 }),
    }).then((r) => r.output),
  deleteOutput: (projectId: string, path: string) =>
    req<unknown>(`/api/v1/projects/${encodeURIComponent(projectId)}/outputs/file?path=${encodeURIComponent(path)}`, { method: 'DELETE' }),
  setPRWatching: (projectId: string, enabled: boolean) =>
    req<ProjectResponse>(`/api/v1/projects/${encodeURIComponent(projectId)}/pr-watching`, {
      method: 'PUT',
      body: body<SetPRWatchingRequest>({ enabled }),
    }).then((r) => r.project),
  listPRWatches: (sessionId: string) =>
    req<PRWatchListResponse>(`/api/v1/prs?session_id=${encodeURIComponent(sessionId)}`).then((r) => r.watches),
  watchPR: (sessionId: string, pr: string) =>
    req<PRWatchResponse>(`/api/v1/sessions/${encodeURIComponent(sessionId)}/prs`, {
      method: 'POST',
      body: body<WatchPRRequest>({ pr }),
    }).then((r) => r.watch),
  unwatchPR: (watchId: string) =>
    req<PRWatchResponse>(`/api/v1/prs/${encodeURIComponent(watchId)}/unwatch`, { method: 'POST' }).then((r) => r.watch),
  projectChat: (projectId: string) =>
    req<SessionResponse>(`/api/v1/projects/${encodeURIComponent(projectId)}/chat`, { method: 'POST' }).then((r) => r.session),
  listReports: (projectId: string, limit = 50) =>
    req<ReportListResponse>(`/api/v1/projects/${encodeURIComponent(projectId)}/reports?limit=${limit}`).then((r) => r.reports),
  getInstructions: (projectId: string, version?: number) =>
    req<InstructionsResponse>(`/api/v1/projects/${encodeURIComponent(projectId)}/instructions${version ? `?version=${version}` : ''}`),
  updateInstructions: (projectId: string, request: UpdateInstructionsRequest) =>
    req<InstructionsResponse>(`/api/v1/projects/${encodeURIComponent(projectId)}/instructions`, {
      method: 'PUT',
      body: body<UpdateInstructionsRequest>(request),
    }),
  listInstructionVersions: (projectId: string) =>
    req<InstructionVersionsResponse>(`/api/v1/projects/${encodeURIComponent(projectId)}/instructions/versions`).then((r) => r.versions),
  forkSession: (sessionId: string, opts: ForkSessionRequest = {}) =>
    req<ForkSessionResponse>(`/api/v1/sessions/${encodeURIComponent(sessionId)}/fork`, {
      method: 'POST',
      body: body<ForkSessionRequest>(opts),
    }),
  listDecisions: (sessionId: string, status = 'open') =>
    req<DecisionListResponse>(`/api/v1/decisions?session_id=${encodeURIComponent(sessionId)}&status=${encodeURIComponent(status)}`)
      .then((r) => r.decisions),
  answerDecision: (decisionId: string, option: number) =>
    req<DecisionResponse>(`/api/v1/decisions/${encodeURIComponent(decisionId)}/answer`, {
      method: 'POST',
      body: body<AnswerDecisionRequest>({ option }),
    }).then((r) => r.decision),
  cancelRun: (runId: string) =>
    req<CancelRunResponse>(`/api/v1/runs/${encodeURIComponent(runId)}/cancel`, { method: 'POST' }),

  listWorkspaces: (projectId: string) =>
    req<WorkspaceListResponse>(`/api/v1/workspaces?project_id=${encodeURIComponent(projectId)}`).then(
      (r) => r.workspaces || [],
    ),
  workspaceDiff: (workspaceId: string, against = 'base') =>
    req<WorkspaceDiffResponse>(
      `/api/v1/workspaces/${encodeURIComponent(workspaceId)}/diff?against=${encodeURIComponent(against)}`,
    ),
  handoffWorkspace: (
    workspaceId: string,
    payload: HandoffRequest,
  ) =>
    req<HandoffResponse>(`/api/v1/workspaces/${encodeURIComponent(workspaceId)}/handoff`, {
      method: 'POST',
      body: body(payload),
    }),

  listCheckpoints: (workspaceId: string) =>
    req<CheckpointListResponse>(
      `/api/v1/workspaces/${encodeURIComponent(workspaceId)}/checkpoints`,
    ),

  saveCheckpoint: (workspaceId: string, summary: string) =>
    req<CheckpointResponse>(`/api/v1/workspaces/${encodeURIComponent(workspaceId)}/checkpoints`, {
      method: 'POST',
      body: body<CreateCheckpointRequest>({ summary }),
    }).then((res) => res.checkpoint),

  compareCheckpoints: (workspaceId: string, from: string, to?: string) => {
    const params = new URLSearchParams({ from })
    if (to) params.set('to', to)
    return req<DiffResponse>(
      `/api/v1/workspaces/${encodeURIComponent(workspaceId)}/checkpoints/diff?${params}`,
    )
  },

  rollbackWorkspace: (workspaceId: string, checkpointId: string) =>
    req<RollbackResponse>(`/api/v1/workspaces/${encodeURIComponent(workspaceId)}/rollback`, {
      method: 'POST',
      body: body<RollbackRequest>({ checkpoint_id: checkpointId }),
    }),

  listMerges: (projectId: string, status = 'pending') =>
    req<MergeListResponse>(
      `/api/v1/merges?project_id=${encodeURIComponent(projectId)}&status=${encodeURIComponent(status)}`,
    ).then((r) => r.merges || []),
  approveMerge: (mergeId: string) =>
    req<ApproveMergeResponse>(`/api/v1/merges/${encodeURIComponent(mergeId)}/approve`, {
      method: 'POST',
    }),
  rejectMerge: (mergeId: string) =>
    req<RejectMergeResponse>(`/api/v1/merges/${encodeURIComponent(mergeId)}/reject`, {
      method: 'POST',
    }),

  listMemory: (projectId: string, q = '', status = '') => {
    const params = new URLSearchParams({ project_id: projectId })
    if (q.trim()) params.set('q', q.trim())
    if (status) params.set('status', status)
    return req<MemoryListResponse>(`/api/v1/memory?${params.toString()}`).then((r) => r.entries || [])
  },
  putMemory: (payload: PutMemoryRequest) =>
    req<MemoryEntryResponse>('/api/v1/memory', {
      method: 'POST',
      body: body(payload),
    }).then((r) => r.entry),
  promoteMemory: (id: string, status: MemoryStatus) =>
    req<MemoryEntryResponse>(`/api/v1/memory/${encodeURIComponent(id)}/promote`, {
      method: 'POST',
      body: body<PromoteMemoryRequest>({ status }),
    }).then((r) => r.entry),

  quotaSummary: () => req<QuotaSummaryResponse>('/api/v1/quota').then((r) => r.pools || []),
  quotaOffload: () => req<QuotaSummaryResponse>('/api/v1/quota').then((r) => r.offload),
  probeQuotas: () =>
    req<QuotaProbeResponse>('/api/v1/quota/probe', { method: 'POST' }),
  calibrateQuota: (poolId: string, windowKind: string, resetsIn: string) =>
    req<CalibrateQuotaResponse>(`/api/v1/quota/${encodeURIComponent(poolId)}/calibrate`, {
      method: 'POST',
      body: body<CalibrateQuotaRequest>({ window_kind: windowKind, resets_in: resetsIn }),
    }),
}

export interface EventStreamHandlers {
  onEvent: (env: SSEEnvelope) => void
  /** Called when the stream (re)connects. */
  onOpen?: () => void
  /** Called when the stream drops; the browser or this helper will retry. */
  onError?: () => void
}

const SSE_RETRY_MS = 5_000

/**
 * Subscribes to the daemon's SSE stream. EventSource retries transient drops by
 * itself; when the browser gives up (readyState CLOSED, e.g. after a 401 or the
 * daemon restarting), this helper reopens the stream after a short delay.
 */
export function subscribeEvents(sessionId: string, handlers: EventStreamHandlers): () => void {
  const url = sessionId ? `/api/v1/events?session_id=${encodeURIComponent(sessionId)}` : '/api/v1/events'
  const types = [
    'run.text',
    'run.thought',
    'run.tool_call',
    'run.tool_result',
    'run.usage',
    'run.model',
    'run.rate_limit',
    'run.handoff',
    'run.status',
    'run.error',
    'quota.updated',
    'attention.changed',
    'merge.pending',
    'workspace.merged',
    'merge.rejected',
    'session.created',
    'session.orchestrator_switched',
  ]
  let es: EventSource | null = null
  let retryTimer: number | null = null
  let stopped = false

  const markUp = () => {
    connection.streamDown = false
    handlers.onOpen?.()
  }

  function open() {
    if (stopped) return
    es = new EventSource(url, { withCredentials: true })
    es.addEventListener('open', markUp)
    es.addEventListener('connected', markUp)
    es.addEventListener('error', () => {
      connection.streamDown = true
      connection.lastError = 'Live event stream disconnected'
      handlers.onError?.()
      if (es && es.readyState === EventSource.CLOSED && !stopped) {
        es.close()
        es = null
        if (retryTimer === null) {
          retryTimer = window.setTimeout(() => {
            retryTimer = null
            open()
          }, SSE_RETRY_MS)
        }
      }
    })
    for (const t of types) {
      es.addEventListener(t, (ev: MessageEvent) => {
        try {
          handlers.onEvent(JSON.parse(ev.data) as SSEEnvelope)
        } catch {
          // ignore malformed frames
        }
      })
    }
  }

  open()
  return () => {
    stopped = true
    if (retryTimer !== null) window.clearTimeout(retryTimer)
    es?.close()
    es = null
  }
}

export function formatTokens(n: number): string {
  if (!n) return '0'
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(2)}M`
  if (n >= 1_000) return `${(n / 1_000).toFixed(1)}k`
  return String(n)
}

export function formatResetCountdown(sec?: number): string {
  if (!sec || sec <= 0) return '—'
  const mins = Math.max(1, Math.round(sec / 60))
  const days = Math.floor(mins / (60 * 24))
  const hours = Math.floor((mins % (60 * 24)) / 60)
  const remMins = mins % 60
  if (days > 0) return `${days}d ${hours}h`
  if (hours > 0) return `${hours}h ${String(remMins).padStart(2, '0')}m`
  return `${remMins}m`
}
