export interface AgentHealth {
  agent_id: string
  pool: string
  installed: boolean
  binary: string
  error?: string
  default_model?: string
  model_choices?: string[]
}

export interface ModelInfo {
  alias: string
  model: string
  base_url: string
  pool: string
  kind: string
}

export interface UsageTotals {
  input_tokens: number
  output_tokens: number
  thinking_tokens: number
  cache_read_tokens: number
  cache_write_tokens: number
  total_tokens: number
  event_count: number
}

export interface WindowStatus {
  window_kind: string
  usage: UsageTotals
  soft_limit?: number
  utilization_pct?: number
  resets_at?: string
  resets_in_sec?: number
  source: string
  raw_meta_json?: string
}

export interface QuotaPool {
  id: string
  display_name: string
  provider: string
  plan_type: 'sub_5h_7d' | 'sub_shared' | 'local' | 'api' | string
  soft_limit_5h: number
  soft_limit_7d: number
}

export interface OffloadSummary {
  local_tokens: number
  local_generated: number
  paid_generated: number
  local_share_pct: number | null
}

export type OffloadWindows = Record<string, OffloadSummary>

export interface PoolStatus {
  pool: QuotaPool
  windows: Record<string, WindowStatus>
}

export interface Project {
  id: string
  name: string
  root_path: string
  default_branch: string
  default_orchestrator: string
  created_at: string
}

export interface RouteCandidate {
  agent_id: string
  model: string
  pool: string
  reasons: string[]
  blocked?: boolean
}

export interface RouteRecommendation {
  task_kind: string
  candidates: RouteCandidate[]
}

export interface Session {
  id: string
  project_id: string
  title: string
  orchestrator_agent: string
  orchestrator_model?: string
  status: string
  created_at: string
  updated_at: string
}

export interface Run {
  id: string
  session_id: string
  workspace_id: string
  parent_run_id?: string
  agent_id: string
  model?: string
  role: string
  safety_tier: string
  status: string
  prompt: string
  final_output?: string
  error_text?: string
  started_at: string
  ended_at?: string
}

export interface Checkpoint {
  id: string
  summary: string
  created_at: string
}

export interface Workspace {
  id: string
  project_id: string
  name: string
  path: string
  branch: string
  base_commit: string
  is_main: boolean
  lock_run_id?: string
  status: string
  created_at: string
}

export interface PendingMerge {
  id: string
  project_id: string
  workspace_id: string
  run_id?: string
  strategy: string
  status: string
  created_at: string
}

export interface MemoryEntry {
  id: string
  project_id: string
  workspace_id?: string
  topic_key: string
  kind: string
  status: 'draft' | 'canonical' | 'archived'
  content: string
  tags: string[]
  author_agent: string
  run_id?: string
  created_at: string
  updated_at: string
}

export interface SSEEnvelope {
  type: string
  session_id?: string
  run_id?: string
  seq?: number
  payload: Record<string, unknown>
  timestamp: string
}

export interface RunEvent {
  run_id: string
  seq: number
  kind: string
  payload_json: string
  created_at: string
}

export interface HealthResponse {
  status: string
  fleet: {
    agents: AgentHealth[]
    models: ModelInfo[]
    quotas: PoolStatus[]
  }
}

export interface BootstrapResponse {
  default_project_dir: string
  default_orchestrator: string
  require_merge_approval: boolean
  last_active_project_id?: string
}

export interface BrowseEntry {
  name: string
  path: string
  is_git_repo: boolean
}

export interface BrowseResponse {
  path: string
  parent: string
  home: string
  is_git_repo: boolean
  entries: BrowseEntry[]
}

export interface WorkflowTemplate {
  name: string
  description?: string
  agent: string
  model?: string
  workspace_mode?: string
  safety_tier?: string
  prompt: string
}
