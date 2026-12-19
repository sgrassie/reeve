import { connection } from './connection'
import type {
  OffloadWindows,
  BootstrapResponse,
  BrowseResponse,
  Checkpoint,
  HealthResponse,
  MemoryEntry,
  PendingMerge,
  PoolStatus,
  Project,
  RouteRecommendation,
  Run,
  RunEvent,
  Session,
  SSEEnvelope,
  Workspace,
  WorkflowTemplate,
} from './types'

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
  browseFS: (path = '', showHidden = false) => {
    const params = new URLSearchParams()
    if (path) params.set('path', path)
    if (showHidden) params.set('show_hidden', 'true')
    const qs = params.toString()
    return req<BrowseResponse>(`/api/v1/fs/browse${qs ? '?' + qs : ''}`)
  },
  listProjects: () => req<{ projects: Project[] }>('/api/v1/projects').then((r) => r.projects || []),
  addProject: (rootPath: string, orchestrator = '') =>
    req<{ project: Project; workspace: Workspace }>('/api/v1/projects', {
      method: 'POST',
      body: JSON.stringify({ root_path: rootPath, orchestrator }),
    }),
  setActiveProject: (projectId: string) =>
    req<{ active_project_id: string; project: Project }>('/api/v1/projects/active', {
      method: 'PUT',
      body: JSON.stringify({ project_id: projectId }),
    }),
  listSessions: (projectId: string) =>
    req<{ sessions: Session[] }>(`/api/v1/sessions?project_id=${encodeURIComponent(projectId)}`).then(
      (r) => r.sessions || [],
    ),
  createSession: (body: {
    project_dir: string
    title?: string
    orchestrator?: string
    model?: string
  }) =>
    req<{ project: Project; session: Session }>('/api/v1/sessions', {
      method: 'POST',
      body: JSON.stringify(body),
    }),
  getSession: (sessionId: string) =>
    req<{ session: Session; runs: Run[] }>(`/api/v1/sessions/${encodeURIComponent(sessionId)}`),
  runEvents: (runId: string) =>
    req<{ events: RunEvent[] }>(`/api/v1/runs/${encodeURIComponent(runId)}/events`).then((r) => r.events || []),
  sendPrompt: (sessionId: string, prompt: string) =>
    req<{ run: Run }>(`/api/v1/sessions/${encodeURIComponent(sessionId)}/prompt`, {
      method: 'POST',
      body: JSON.stringify({ prompt }),
    }).then((r) => r.run),
  listTemplates: (projectId: string) =>
    req<{ templates: WorkflowTemplate[] }>(`/api/v1/templates?project_id=${encodeURIComponent(projectId)}`)
      .then((r) => r.templates || []),
  renderTemplate: (name: string, projectId: string, extra = '') =>
    req<{ prompt: string }>(`/api/v1/templates/${encodeURIComponent(name)}/render`, {
      method: 'POST',
      body: JSON.stringify({ project_id: projectId, extra }),
    }).then((r) => r.prompt),
  recommendAgent: (sessionId: string, prompt: string) =>
    req<RouteRecommendation>(`/api/v1/sessions/${encodeURIComponent(sessionId)}/recommend`, {
      method: 'POST',
      body: JSON.stringify({ prompt }),
    }),
  switchOrchestrator: (sessionId: string, agent: string, model = '') =>
    req<{ session: Session }>(`/api/v1/sessions/${encodeURIComponent(sessionId)}/orchestrator`, {
      method: 'POST',
      body: JSON.stringify({ agent, model }),
    }).then((r) => r.session),
  cancelRun: (runId: string) =>
    req<{ cancelled: boolean }>(`/api/v1/runs/${encodeURIComponent(runId)}/cancel`, { method: 'POST' }),

  listWorkspaces: (projectId: string) =>
    req<{ workspaces: Workspace[] }>(`/api/v1/workspaces?project_id=${encodeURIComponent(projectId)}`).then(
      (r) => r.workspaces || [],
    ),
  workspaceDiff: (workspaceId: string, against = 'base') =>
    req<{ workspace: string; stat: string; patch: string }>(
      `/api/v1/workspaces/${encodeURIComponent(workspaceId)}/diff?against=${encodeURIComponent(against)}`,
    ),
  handoffWorkspace: (
    workspaceId: string,
    body: { session_id: string; to_agent: string; model?: string; instruction: string; async?: boolean },
  ) =>
    req<Record<string, unknown>>(`/api/v1/workspaces/${encodeURIComponent(workspaceId)}/handoff`, {
      method: 'POST',
      body: JSON.stringify(body),
    }),

  listCheckpoints: (workspaceId: string) =>
    req<{ checkpoints: Checkpoint[] }>(
      `/api/v1/workspaces/${encodeURIComponent(workspaceId)}/checkpoints`,
    ),

  saveCheckpoint: (workspaceId: string, summary: string) =>
    req<{ checkpoint: Checkpoint }>(`/api/v1/workspaces/${encodeURIComponent(workspaceId)}/checkpoints`, {
      method: 'POST',
      body: JSON.stringify({ summary }),
    }).then((res) => res.checkpoint),

  compareCheckpoints: (workspaceId: string, from: string, to?: string) => {
    const params = new URLSearchParams({ from })
    if (to) params.set('to', to)
    return req<{ stat: string; patch: string }>(
      `/api/v1/workspaces/${encodeURIComponent(workspaceId)}/checkpoints/diff?${params}`,
    )
  },

  rollbackWorkspace: (workspaceId: string, checkpointId: string) =>
    req<{ rolled_back: boolean }>(`/api/v1/workspaces/${encodeURIComponent(workspaceId)}/rollback`, {
      method: 'POST',
      body: JSON.stringify({ checkpoint_id: checkpointId }),
    }),

  listMerges: (projectId: string, status = 'pending') =>
    req<{ merges: PendingMerge[] }>(
      `/api/v1/merges?project_id=${encodeURIComponent(projectId)}&status=${encodeURIComponent(status)}`,
    ).then((r) => r.merges || []),
  approveMerge: (mergeId: string) =>
    req<{ approved: boolean; commit_sha: string }>(`/api/v1/merges/${encodeURIComponent(mergeId)}/approve`, {
      method: 'POST',
    }),
  rejectMerge: (mergeId: string) =>
    req<{ rejected: boolean }>(`/api/v1/merges/${encodeURIComponent(mergeId)}/reject`, {
      method: 'POST',
    }),

  listMemory: (projectId: string, q = '', status = '') => {
    const params = new URLSearchParams({ project_id: projectId })
    if (q.trim()) params.set('q', q.trim())
    if (status) params.set('status', status)
    return req<{ entries: MemoryEntry[] }>(`/api/v1/memory?${params.toString()}`).then((r) => r.entries || [])
  },
  putMemory: (body: { project_id: string; topic_key: string; kind: string; content: string; tags?: string[] }) =>
    req<{ entry: MemoryEntry }>('/api/v1/memory', {
      method: 'POST',
      body: JSON.stringify(body),
    }).then((r) => r.entry),
  promoteMemory: (id: string, status: 'canonical' | 'archived' | 'draft') =>
    req<{ entry: MemoryEntry }>(`/api/v1/memory/${encodeURIComponent(id)}/promote`, {
      method: 'POST',
      body: JSON.stringify({ status }),
    }).then((r) => r.entry),

  quotaSummary: () => req<{ pools: PoolStatus[] }>('/api/v1/quota').then((r) => r.pools || []),
  quotaOffload: () => req<{ offload?: OffloadWindows }>('/api/v1/quota').then((r) => r.offload),
  probeQuotas: () =>
    req<{ results: unknown[]; pools: PoolStatus[] }>('/api/v1/quota/probe', { method: 'POST' }),
  calibrateQuota: (poolId: string, windowKind: string, resetsIn: string) =>
    req<{ pool_id: string; resets_at: string }>(`/api/v1/quota/${encodeURIComponent(poolId)}/calibrate`, {
      method: 'POST',
      body: JSON.stringify({ window_kind: windowKind, resets_in: resetsIn }),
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
    'run.rate_limit',
    'run.handoff',
    'run.status',
    'run.error',
    'quota.updated',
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
