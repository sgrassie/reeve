// The TUI shows six model rows at a time; the Web UI shows its filter once a
// list is longer than that, so both offer filtering at the same size.
export const MODEL_FILTER_MIN = 6

export function showModelFilter(count: number): boolean {
  return count > MODEL_FILTER_MIN
}

export interface ModelChoiceGroup {
  label: string
  choices: string[]
}

// Keep the current model visible even while a filter hides its option, so the
// select still shows what is selected.
export function filterModelChoices(choices: string[], filter: string, keep = ''): string[] {
  const needle = filter.trim().toLowerCase()
  if (!needle) return choices
  return choices.filter(choice => choice.toLowerCase().includes(needle) || choice === keep)
}

// Provider-prefixed IDs (for example opencode's "anthropic/...") are grouped by
// provider. Unprefixed IDs share one group.
export function groupModelChoices(choices: string[]): ModelChoiceGroup[] {
  const groups = new Map<string, string[]>()
  for (const choice of choices) {
    const slash = choice.indexOf('/')
    const label = slash > 0 ? choice.slice(0, slash) : 'Models'
    const group = groups.get(label)
    if (group) group.push(choice)
    else groups.set(label, [choice])
  }
  return [...groups].map(([label, groupChoices]) => ({ label, choices: groupChoices }))
}

export function modelOptionLabel(choice: string, pretty: (value: string) => string): string {
  const name = pretty(choice)
  return name === choice ? choice : `${name} (${choice})`
}
