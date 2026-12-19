import { agentName } from './chat.ts'
import type { WorkflowTemplate } from './types.ts'

export function templateLabel(t: Pick<WorkflowTemplate, 'name' | 'agent' | 'model'>): string {
  return `${t.name} · ${agentName(t.agent)}${t.model ? ' ' + t.model : ''}`
}

// insertTemplatePrompt fills the composer with a rendered template. Text the
// user had already typed is kept as extra instructions.
export function insertTemplatePrompt(current: string, rendered: string): string {
  const extra = current.trim()
  return extra ? `${rendered}\n\nAdditional instructions:\n${extra}` : rendered
}
