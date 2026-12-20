// The orchestrator's progress checklist, shaped for the run inspector.
import type { Checklist } from './api.generated'

const statusLabels: Record<string, string> = { done: 'Done', active: 'In progress', pending: 'Not started' }

export interface ChecklistView {
  title: string
  summary: string
  steps: { text: string; status: string; label: string }[]
}

export function checklistView(c: Checklist | null | undefined): ChecklistView | null {
  if (!c) return null
  const done = c.steps.filter(s => s.status === 'done').length
  return {
    title: c.title || 'Progress',
    summary: `${done} of ${c.steps.length} done`,
    steps: c.steps.map(s => ({ text: s.text, status: s.status, label: statusLabels[s.status] ?? s.status })),
  }
}
