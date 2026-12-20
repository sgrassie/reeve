// While an orchestrator blocks on its workers (fleet_wait, or a synchronous
// fleet_delegate), its own stream goes quiet. These helpers say which workers
// it is waiting on and what each is doing, so the wait does not look hung.
import { agentName, isRunning, type ChatPart, type ChatRun, type ThinkingItem } from './chat.ts'

export interface WaitingWorker {
  run: ChatRun
  activity: string
  elapsed: string
}

type ToolItem = Extract<ThinkingItem, { kind: 'tool' }>

const BLOCKING_TOOLS = /(^|[_.:\-])(fleet_wait|fleet_task_status|fleet_delegate|fleet_handoff)$/

const MAX_ACTIVITY = 120

function clip(text: string): string {
  const line = text.split('\n').map(l => l.trim()).filter(Boolean).at(-1) ?? ''
  return line.length > MAX_ACTIVITY ? line.slice(0, MAX_ACTIVITY) + '…' : line
}

export function formatElapsed(ms: number): string {
  const s = Math.max(0, Math.floor(ms / 1000))
  if (s < 60) return `${s}s`
  if (s < 3600) return `${Math.floor(s / 60)}m ${s % 60}s`
  return `${Math.floor(s / 3600)}h ${Math.floor((s % 3600) / 60)}m`
}

/** latestActivity is a one-line summary of the newest thing a run did. */
export function latestActivity(run: ChatRun): string {
  const last: ChatPart | undefined = run.parts.at(-1)
  if (!last) return 'Starting…'
  if (last.kind === 'text') return clip(last.text) || 'Writing…'
  if (last.kind === 'child') return `Delegated to ${agentName(last.run.agent_id)}`
  const item = last.items.at(-1)
  if (!item) return 'Thinking…'
  if (item.kind === 'thought') return clip('Thinking: ' + (item.text.split('\n').map(l => l.trim()).filter(Boolean).at(-1) ?? ''))
  return item.label
}

function waitedRunIds(call: ToolItem): string[] {
  try {
    const args = JSON.parse(call.detail)
    if (Array.isArray(args?.run_ids)) return args.run_ids.filter((id: unknown) => typeof id === 'string')
    if (typeof args?.run_id === 'string') return [args.run_id]
  } catch {
    // No usable arguments: fall back to every running worker.
  }
  return []
}

/**
 * waitingOn returns the workers a running orchestrator turn is blocked on,
 * or nothing when its newest step is not a blocking fleet call.
 */
export function waitingOn(turn: ChatRun, now = Date.now()): WaitingWorker[] {
  if (!isRunning(turn.status)) return []
  let lastTool: ToolItem | undefined
  let afterTool = false
  for (const part of turn.parts) {
    if (part.kind === 'thinking') {
      for (const item of part.items) {
        if (item.kind === 'tool' && !item.isHandoff) {
          lastTool = item
          afterTool = false
        } else if (item.kind === 'thought') {
          afterTool = true
        }
      }
    } else if (part.kind === 'text') {
      afterTool = true
    }
  }
  if (!lastTool || lastTool.isResult || afterTool || !BLOCKING_TOOLS.test(lastTool.label)) return []

  const children = turn.parts.filter((p): p is Extract<ChatPart, { kind: 'child' }> => p.kind === 'child').map(p => p.run)
  const ids = waitedRunIds(lastTool)
  const waited = ids.length
    ? children.filter(run => ids.includes(run.id) && isRunning(run.status))
    : children.filter(run => isRunning(run.status))
  return waited.map(run => ({
    run,
    activity: latestActivity(run),
    elapsed: formatElapsed(now - Date.parse(run.started_at)),
  }))
}
