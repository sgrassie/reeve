// Decision cards: questions an agent put to the user with ask_user.
import type { Decision } from './api.generated'
import { agentName } from './chat.ts'

export interface DecisionCardOption {
  index: number
  label: string
  consequence: string
  recommended: boolean
}

export interface DecisionCard {
  asker: string
  note: string
  options: DecisionCardOption[]
}

export function describeDecision(d: Decision): DecisionCard {
  const asker = d.role === 'worker'
    ? `${d.agent_id ? agentName(d.agent_id) : 'A'} (worker) asks`
    : 'The orchestrator asks'
  const note = d.reversible
    ? 'It carries on with the recommended option until you answer.'
    : 'It has stopped until you answer.'
  return {
    asker,
    note,
    options: d.options.map((o, index) => ({
      index, label: o.label, consequence: o.consequence ?? '', recommended: index === d.recommended,
    })),
  }
}
