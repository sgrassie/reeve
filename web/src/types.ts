// API types come from the Go structs via `make schema`; see api.generated.ts.
// This file only adds the names the UI already uses and a few refinements.
import type { Envelope, OffloadSummary } from './api.generated'

export type {
  AddProjectResponse,
  ApproveMergeResponse,
  BootstrapResponse,
  BrowseEntry,
  BrowseResponse,
  CalibrateQuotaResponse,
  CancelRunResponse,
  Checkpoint,
  CreateSessionRequest,
  CreateSessionResponse,
  DiffResponse,
  Fleet,
  HandoffRequest,
  HandoffResponse,
  HealthResponse,
  MemoryEntry,
  ModelInfo,
  OffloadSummary,
  PendingMerge,
  PoolStatus,
  ProbeResult,
  Project,
  PutMemoryRequest,
  QuotaPool,
  QuotaProbeResponse,
  QuotaSummaryResponse,
  Recommendation,
  RecommendationCandidate,
  RejectMergeResponse,
  RollbackResponse,
  Run,
  RunEvent,
  Session,
  SessionDetailResponse,
  SetActiveProjectResponse,
  UsageTotals,
  WindowStatus,
  Workspace,
  WorkspaceDiffResponse,
} from './api.generated'

export type {
  HealthStatus as AgentHealth,
  Recommendation as RouteRecommendation,
  NamedTemplate as WorkflowTemplate,
  RecommendationCandidate as RouteCandidate,
} from './api.generated'

export type OffloadWindows = Record<string, OffloadSummary>

export type MemoryStatus = 'draft' | 'canonical' | 'archived'

/** A live event; payloads differ by event type, so they stay loosely typed. */
export interface SSEEnvelope extends Omit<Envelope, 'payload'> {
  payload: Record<string, unknown>
}

