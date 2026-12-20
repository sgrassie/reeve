// Needs-attention helpers for the Web UI. The daemon derives the state; this
// module only decides how to label it, where to jump and when to notify.

export type AttentionReason = 'decision_open' | 'pending_merge' | 'pr_ready' | 'run_failed' | 'rate_limited' | 'draft_memory' | string

export type SessionState = 'waiting_on_you' | 'ready_for_review' | 'working' | 'resolved' | 'snoozed' | 'idle'

export interface AttentionStatus {
  needs_attention: boolean
  reasons: AttentionReason[]
  // Set for sessions only.
  state?: SessionState
}

export interface AttentionSnapshot {
  sessions: Record<string, AttentionStatus>
  projects: Record<string, AttentionStatus>
}

export type AttentionTarget = { kind: 'session' | 'project'; id: string }

const labels: Record<string, string> = {
  pending_merge: 'Merge awaiting approval',
  pr_ready: 'Pull request checks passed',
  run_failed: 'Run failed',
  rate_limited: 'Quota limit reached',
  draft_memory: 'Draft memory to review',
  decision_open: 'Question awaiting your answer',
}

export function reasonLabel(reason: AttentionReason): string {
  return labels[reason] ?? reason.replace(/_/g, ' ')
}

export function attentionSummary(status: AttentionStatus | undefined): string {
  return status?.needs_attention ? status.reasons.map(reasonLabel).join(' · ') : ''
}

export interface SessionIndicator {
  state: Exclude<SessionState, 'idle'>
  label: string
}

const stateLabels: Record<SessionIndicator['state'], string> = {
  waiting_on_you: 'Waiting on you',
  ready_for_review: 'Ready for review',
  working: 'Working',
  resolved: 'Resolved',
  snoozed: 'Snoozed',
}

// sessionIndicator says which state marker a session shows in the sidebar,
// or null for an idle session. A daemon that predates session states sends
// only the attention flag, so a flagged session counts as waiting on you.
export function sessionIndicator(status: AttentionStatus | undefined): SessionIndicator | null {
  if (!status) return null
  const state = status.state ?? (status.needs_attention ? 'waiting_on_you' : 'idle')
  if (state === 'idle') return null
  const reasons = status.reasons.map(reasonLabel).join(' · ')
  return { state, label: reasons ? `${stateLabels[state]}: ${reasons}` : stateLabels[state] }
}

function flagged(statuses: Record<string, AttentionStatus> | undefined, id: string): boolean {
  return statuses?.[id]?.needs_attention === true
}

// nextAttentionTarget picks the next flagged session in the active project
// after the open one, wrapping round; failing that, the next flagged project.
export function nextAttentionTarget(
  snapshot: AttentionSnapshot | undefined,
  projects: { id: string }[],
  sessions: { id: string }[],
  activeProjectId: string | undefined,
  activeSessionId: string | undefined,
): AttentionTarget | null {
  if (!snapshot) return null
  const start = sessions.findIndex(s => s.id === activeSessionId)
  for (let step = 1; step <= sessions.length; step++) {
    const candidate = sessions[(start + step + sessions.length) % sessions.length]
    if (candidate.id !== activeSessionId && flagged(snapshot.sessions, candidate.id)) {
      return { kind: 'session', id: candidate.id }
    }
  }
  const from = projects.findIndex(p => p.id === activeProjectId)
  for (let step = 1; step < projects.length + (from < 0 ? 1 : 0); step++) {
    const candidate = projects[(from + step + projects.length) % projects.length]
    if (candidate.id !== activeProjectId && flagged(snapshot.projects, candidate.id)) {
      return { kind: 'project', id: candidate.id }
    }
  }
  return null
}

export interface AttentionBadge {
  flagged: boolean
  sessions: number
  projects: number
  label: string
}

function countFlagged(statuses: Record<string, AttentionStatus> | undefined): number {
  return Object.values(statuses ?? {}).filter(s => s.needs_attention).length
}

function plural(n: number, noun: string): string {
  return `${n} ${noun}${n === 1 ? ' needs' : 's need'} attention`
}

// attentionBadge summarises the snapshot for the top-bar button. Project
// state includes project-only reasons (draft memory, unattributed merges),
// so the button is flagged when anything is; the label counts sessions when
// there are any, and projects otherwise.
export function attentionBadge(snapshot: AttentionSnapshot | undefined): AttentionBadge {
  const sessions = countFlagged(snapshot?.sessions)
  const projects = countFlagged(snapshot?.projects)
  const label = sessions > 0 ? plural(sessions, 'session')
    : projects > 0 ? plural(projects, 'project')
      : 'Nothing needs your attention'
  return { flagged: sessions + projects > 0, sessions, projects, label }
}

// newlyFlagged lists sessions that need attention now but did not before.
export function newlyFlagged(before: AttentionSnapshot | undefined, after: AttentionSnapshot): string[] {
  if (!before) return []
  return Object.keys(after.sessions)
    .filter(id => flagged(after.sessions, id) && !flagged(before.sessions, id))
    .sort()
}

export interface NotifyContext {
  enabled: boolean
  permission: NotificationPermission | 'unsupported'
  visible: boolean
  focused: boolean
  activeSessionId: string | undefined
  sessionId: string
}

// shouldNotify is true unless notifications are off or the user is already
// looking at that session.
export function shouldNotify(ctx: NotifyContext): boolean {
  if (!ctx.enabled || ctx.permission !== 'granted') return false
  return !(ctx.visible && ctx.focused && ctx.sessionId === ctx.activeSessionId)
}

const storageKey = 'reeve.notifications'

// notificationsEnabled is true when the user turned notifications on and the
// browser still grants permission, so a revoked permission shows as off.
export function notificationsEnabled(
  storage: Pick<Storage, 'getItem'> = localStorage,
  permission: NotificationPermission | 'unsupported' = typeof Notification === 'undefined' ? 'unsupported' : Notification.permission,
): boolean {
  return permission === 'granted' && storage.getItem(storageKey) === 'on'
}

export function setNotificationsEnabled(on: boolean, storage: Pick<Storage, 'setItem'> = localStorage) {
  storage.setItem(storageKey, on ? 'on' : 'off')
}
