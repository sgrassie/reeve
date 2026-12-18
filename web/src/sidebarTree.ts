import type { Session } from './types'

/** Milliseconds since the epoch, or undefined when the value is empty or not a date. */
function stamp(value: string): number | undefined {
  const parsed = Date.parse(value)
  return Number.isNaN(parsed) ? undefined : parsed
}

/** Descending order; an invalid timestamp sorts after every valid one. */
function newerFirst(a: string, b: string): number {
  const left = stamp(a)
  const right = stamp(b)
  if (left === undefined || right === undefined) {
    if (left === right) return 0
    return left === undefined ? 1 : -1
  }
  return right - left
}

/** Newest-created conversation first. The API orders by last update, so the sidebar sorts itself. */
export function sortConversations(sessions: readonly Session[]): Session[] {
  return sessions
    .map((session, index) => ({ session, index }))
    .sort((a, b) => newerFirst(a.session.created_at, b.session.created_at) || a.index - b.index)
    .map(entry => entry.session)
}

/** Adds or replaces one conversation and returns the list latest first. */
export function upsertConversation(sessions: readonly Session[], session: Session): Session[] {
  return sortConversations([session, ...sessions.filter(s => s.id !== session.id)])
}

/**
 * The conversation touched last, for resuming a project. This is deliberately not
 * the sidebar's display order (newest created first). Ties keep the earlier entry.
 */
export function mostRecentlyUpdated(sessions: readonly Session[]): Session | undefined {
  let best: Session | undefined
  for (const session of sessions) {
    if (!best || newerFirst(session.updated_at, best.updated_at) < 0) best = session
  }
  return best
}

/**
 * Combines a server list with local state. The server list wins; local-only
 * conversations survive only while protected (created here, not yet listed).
 */
export function mergeSessionList(
  local: readonly Session[],
  server: readonly Session[],
  protectedIds: ReadonlySet<string>,
): Session[] {
  const listed = new Set(server.map(s => s.id))
  const kept = local.filter(s => !listed.has(s.id) && protectedIds.has(s.id))
  return sortConversations([...kept, ...server])
}

/** Protected ids (id to the time it was protected) that have not yet expired. */
export function liveProtected(
  protectedAt: ReadonlyMap<string, number>,
  now: number,
  ttlMs: number,
): Map<string, number> {
  return new Map([...protectedAt].filter(([, at]) => now - at <= ttlMs))
}

/** Stops protecting every conversation that a server list now contains. */
export function withoutListed(
  protectedAt: ReadonlyMap<string, number>,
  server: readonly Session[],
): Map<string, number> {
  const listed = new Set(server.map(s => s.id))
  return new Map([...protectedAt].filter(([id]) => !listed.has(id)))
}

/** An explicit choice wins; otherwise only the active project starts expanded. */
export function isProjectExpanded(
  explicit: Readonly<Record<string, boolean>>,
  projectId: string,
  activeProjectId: string | undefined,
): boolean {
  return explicit[projectId] ?? projectId === activeProjectId
}

/** Accepts a stored expanded-state value only when it is a plain object of booleans. */
export function parseExpanded(raw: unknown): Record<string, boolean> {
  if (typeof raw !== 'object' || raw === null || Array.isArray(raw)) return {}
  const entries = Object.entries(raw)
  if (!entries.every(([, value]) => typeof value === 'boolean')) return {}
  return Object.fromEntries(entries) as Record<string, boolean>
}

/**
 * Drops choices for projects that no longer exist. Returns the same object when
 * nothing changes, and never prunes while no projects are known.
 */
export function pruneExpanded(
  explicit: Readonly<Record<string, boolean>>,
  projectIds: readonly string[],
): Readonly<Record<string, boolean>> {
  if (!projectIds.length) return explicit
  const known = new Set(projectIds)
  const entries = Object.entries(explicit)
  const kept = entries.filter(([id]) => known.has(id))
  return kept.length === entries.length ? explicit : Object.fromEntries(kept)
}

/** Runs the task for every item with at most `limit` in flight. Tasks must not throw. */
export async function forEachLimited<T>(
  items: readonly T[],
  limit: number,
  task: (item: T) => Promise<void>,
): Promise<void> {
  let next = 0
  const worker = async () => {
    while (next < items.length) await task(items[next++])
  }
  await Promise.all(Array.from({ length: Math.min(limit, items.length) }, worker))
}
