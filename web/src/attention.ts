// Needs-attention helpers for the Web UI. The daemon derives the state; this
// module only decides how to label it, where to jump and when to notify.

export type AttentionReason = 'pending_merge' | 'run_failed' | 'rate_limited' | 'draft_memory' | string

export interface AttentionStatus {
  needs_attention: boolean
  reasons: AttentionReason[]
}

export interface AttentionSnapshot {
  sessions: Record<string, AttentionStatus>
  projects: Record<string, AttentionStatus>
}

export type AttentionTarget = { kind: 'session' | 'project'; id: string }

const labels: Record<string, string> = {
  pending_merge: 'Merge awaiting approval',
  run_failed: 'Run failed',
  rate_limited: 'Quota limit reached',
  draft_memory: 'Draft memory to review',
}

export function reasonLabel(reason: AttentionReason): string {
  return labels[reason] ?? reason.replace(/_/g, ' ')
}

export function attentionSummary(status: AttentionStatus | undefined): string {
  return status?.needs_attention ? status.reasons.map(reasonLabel).join(' · ') : ''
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

export function notificationsEnabled(storage: Pick<Storage, 'getItem'> = localStorage): boolean {
  return storage.getItem(storageKey) === 'on'
}

export function setNotificationsEnabled(on: boolean, storage: Pick<Storage, 'setItem'> = localStorage) {
  storage.setItem(storageKey, on ? 'on' : 'off')
}
