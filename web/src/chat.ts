import type { Run, SSEEnvelope } from './types'

export function agentName(id: string): string {
  const names: Record<string, string> = {
    agy: 'Antigravity',
    claude: 'Claude',
    codex: 'Codex',
    opencode: 'OpenCode',
  }
  return names[id] || id.replace(/^model:/, '')
}

export function modelName(id: string): string {
  const names: Record<string, string> = {
    'claude-fable-5-2': 'Claude Fable 5.2',
    'gpt-6.3-astra': 'GPT-6.3 Astra',
  }
  return names[id] || id
}

// delegationLabel names what kind of delegated run this is and, when known,
// which model it ran on.
export function delegationLabel(run: Pick<Run, 'role' | 'model'>): string {
  const kind = run.role === 'model_call' ? 'Model call' : 'Worker'
  return run.model ? `${kind} · ${modelName(run.model)}` : kind
}

export function isRunning(status?: string): boolean {
  return status === 'running' || status === 'queued'
}

export function endpointKind(baseURL: string): string {
  try {
    const host = new URL(baseURL).hostname
    return host === 'localhost' || host === '[::1]' || /^127\.\d+\.\d+\.\d+$/.test(host)
      ? 'Local'
      : 'Remote'
  } catch {
    return 'Endpoint'
  }
}

export function clockTime(iso: string): string {
  return new Date(iso).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
}

export function readPreference<T>(key: string, fallback: T): T {
  try {
    const stored = window.localStorage.getItem('reeve.' + key)
    return stored === null ? fallback : JSON.parse(stored) as T
  } catch {
    return fallback
  }
}

export function savePreference(key: string, value: unknown) {
  try {
    window.localStorage.setItem('reeve.' + key, JSON.stringify(value))
  } catch {
    // Preferences are optional, including where storage is unavailable.
  }
}

export interface ChatRun extends Run {
  parts: ChatPart[]
  workspace?: string
}

export type ThinkingItem =
  | { kind: 'thought'; id: string; text: string }
  | { kind: 'tool'; id: string; label: string; detail: string; isResult?: boolean; isHandoff?: boolean }

export type ChatPart =
  | { kind: 'text'; id: string; text: string }
  | { kind: 'thinking'; id: string; items: ThinkingItem[]; active: boolean }
  | { kind: 'child'; id: string; run: ChatRun }

export function thinkingMeta(part: Extract<ChatPart, { kind: 'thinking' }>): string {
  // A workspace handoff is reported alongside tools but is not a tool call.
  const tools = part.items.filter((item): item is Extract<ThinkingItem, { kind: 'tool' }> => item.kind === 'tool' && !item.isHandoff)
  if (!tools.length) return ''
  const calls = tools.filter(item => !item.isResult)
  const counted = calls.length ? calls : tools
  const count = counted.length === 1 ? '1 tool call' : `${counted.length} tool calls`
  if (part.active) {
    const latest = counted.at(-1)?.label
    if (latest) return counted.length === 1 ? latest : `${count} · ${latest}`
  }
  return count
}

// Usage and rate-limit events feed the quota views, not the conversation thread.
const NON_THREAD_EVENTS = new Set(['run.usage', 'run.rate_limit'])

export function rendersInThread(type: string): boolean {
  return !NON_THREAD_EVENTS.has(type)
}

const textValue = (value: unknown) => typeof value === 'string' ? value : ''

const toolDetailCache = new WeakMap<SSEEnvelope, string>()

function toolDetail(value: unknown): string {
  if (value == null || value === '') return ''
  if (typeof value === 'string') {
    try {
      return JSON.stringify(JSON.parse(value), null, 2)
    } catch {
      return value
    }
  }
  return JSON.stringify(value, null, 2)
}

function cachedToolDetail(event: SSEEnvelope, value: unknown): string {
  const hit = toolDetailCache.get(event)
  if (hit !== undefined) return hit
  const detail = toolDetail(value)
  toolDetailCache.set(event, detail)
  return detail
}

function toolItem(event: SSEEnvelope, id: string): Extract<ThinkingItem, { kind: 'tool' }> | undefined {
  const p = event.payload
  switch (event.type) {
    case 'run.tool_call':
      return { kind: 'tool', id, label: textValue(p.tool_name) || 'Tool call', detail: cachedToolDetail(event, p.tool_args) }
    case 'run.tool_result':
      return { kind: 'tool', id, label: textValue(p.tool_name) || 'Tool result', detail: cachedToolDetail(event, p.tool_result ?? p.text), isResult: true }
    case 'run.handoff':
      return {
        kind: 'tool', id, label: 'Workspace handoff', isHandoff: true,
        detail: [p.workspace, p.to_agent, p.checkpoint_id].filter(Boolean).join(' / '),
      }
  }
}

export function buildThread(runs: Run[], eventsByRun: Record<string, Map<number, SSEEnvelope>>): ChatRun[] {
  const children = new Map<string, Run[]>()
  const runIds = new Set(runs.map(run => run.id))
  for (const run of runs) {
    if (!run.parent_run_id || !runIds.has(run.parent_run_id)) continue
    const siblings = children.get(run.parent_run_id) || []
    siblings.push(run)
    children.set(run.parent_run_id, siblings)
  }

  function project(run: Run): ChatRun {
    const events = [...(eventsByRun[run.id]?.values() || [])].sort((a, b) => (a.seq || 0) - (b.seq || 0))
    // Keep the CLI sequence intact while inserting delegated work at its start time.
    let nextChild = 0
    const delegated = (children.get(run.id) || []).slice().sort((a, b) => Date.parse(a.started_at) - Date.parse(b.started_at))
    const parts: ChatPart[] = []
    let workspace: string | undefined
    let model = run.model
    let error = run.error_text
    const appendChildrenThrough = (time: string) => {
      while (nextChild < delegated.length && Date.parse(delegated[nextChild].started_at) <= Date.parse(time)) {
        const child = delegated[nextChild++]
        parts.push({ kind: 'child', id: child.id, run: project(child) })
      }
    }

    // Ids follow block order within the run, so a late event joining a block keeps its key
    // and Vue does not remount (and collapse) a block the user expanded.
    let thinkingBlocks = 0
    const appendThinking = (item: ThinkingItem, mergeThoughtDelta = false) => {
      const last = parts.at(-1)
      if (last?.kind === 'thinking') {
        const prev = last.items.at(-1)
        if (mergeThoughtDelta && item.kind === 'thought' && prev?.kind === 'thought') {
          prev.text += item.text
        } else {
          last.items.push(item)
        }
      } else {
        parts.push({ kind: 'thinking', id: `thinking-${run.id}-${thinkingBlocks++}`, items: [item], active: false })
      }
    }

    for (const event of events) {
      appendChildrenThrough(event.timestamp)
      const id = `${run.id}-${event.seq}`
      const p = event.payload
      if (event.type === 'run.text' && typeof p.text === 'string') {
        const last = parts.at(-1)
        if (last?.kind === 'text' && (p.delta === true || run.agent_id === 'agy')) last.text += p.text
        else if (p.text.trim()) parts.push({ kind: 'text', id, text: p.text })
      } else if (event.type === 'run.thought' && typeof p.text === 'string') {
        const delta = p.delta === true || run.agent_id === 'agy'
        if (delta || p.text.trim()) {
          appendThinking({ kind: 'thought', id, text: p.text }, delta)
        }
      } else if (event.type === 'run.model') {
        // The CLI reports the model it resolved to when none was chosen.
        if (!model && typeof p.model === 'string') model = p.model
      } else if (event.type === 'run.status' && typeof p.workspace === 'string') {
        workspace = p.workspace
      } else if (event.type === 'run.error' && !error) {
        error = textValue(p.error) || textValue(p.text)
      } else {
        const item = toolItem(event, id)
        if (item) appendThinking(item)
      }
    }
    for (const child of delegated.slice(nextChild)) {
      parts.push({ kind: 'child', id: child.id, run: project(child) })
    }

    const final = run.final_output?.trim()
    if (final) {
      const texts = parts.filter(part => part.kind === 'text')
      const combined = texts.map(part => part.text).join('')
      const separated = texts.map(part => part.text.trim()).join('\n\n')
      const last = texts.at(-1)
      if (!last) {
        parts.push({ kind: 'text', id: run.id + '-final', text: final })
      } else if (!combined.trim().endsWith(final) && !separated.endsWith(final)) {
        // A CLI result may include all streamed text, complete the last fragment,
        // or provide a separate final answer after progress messages.
        const prefix = combined.trimStart()
        if (prefix && final.startsWith(prefix)) last.text += final.slice(prefix.length)
        else if (last.text.trim() && final.startsWith(last.text.trim())) last.text = final
        else parts.push({ kind: 'text', id: run.id + '-final', text: final })
      }
    }
    const trailing = parts.at(-1)
    if (isRunning(run.status) && trailing?.kind === 'thinking') {
      trailing.active = true
    }
    return { ...run, model, parts, workspace, error_text: error }
  }

  return runs.filter(run => !run.parent_run_id || !runIds.has(run.parent_run_id)).map(project)
}
