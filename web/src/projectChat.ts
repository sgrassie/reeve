// The project chat: the coordinator conversation above a project's sessions,
// and the session updates queued for it.
import type { SessionReport } from './api.generated'
import type { Session } from './types'

export function splitProjectChat(sessions: readonly Session[]): { chat?: Session; work: Session[] } {
  const chat = sessions.find(s => s.kind === 'project')
  return { chat, work: sessions.filter(s => s.kind !== 'project') }
}

/** Adds incoming reports to the list by id, oldest first, keeping the newest max. */
export function mergeReports(existing: readonly SessionReport[], incoming: readonly SessionReport[], max = 50): SessionReport[] {
  const byId = new Map(existing.map(r => [r.id, r]))
  for (const r of incoming) byId.set(r.id, r)
  const sorted = [...byId.values()].sort((a, b) => Date.parse(a.created_at) - Date.parse(b.created_at))
  return sorted.slice(Math.max(0, sorted.length - max))
}

export interface ReportView {
  verb: string
  tone: 'ok' | 'error' | 'attention'
  /** Not yet read by the coordinator. */
  fresh: boolean
}

export function reportView(r: SessionReport): ReportView {
  const fresh = !r.delivered_at
  switch (r.kind) {
    case 'turn_failed':
      return { verb: 'failed', tone: 'error', fresh }
    case 'decision_opened':
      return { verb: 'asks you', tone: 'attention', fresh }
    default:
      return { verb: 'finished a turn', tone: 'ok', fresh }
  }
}
