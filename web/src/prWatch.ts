// Watched pull requests, shaped for the run inspector.
import type { PRWatch } from './api.generated'

export interface PRWatchView {
  name: string
  state: 'watching' | 'ready' | 'stopped' | 'error'
  label: string
  /** The pull request's page, only when it is on github.com. */
  href?: string
}

export function prWatchView(w: PRWatch): PRWatchView {
  const name = `${w.owner}/${w.repo}#${w.number}`
  const href = w.url.startsWith('https://github.com/') ? w.url : undefined
  if (w.last_error) return { name, state: 'error', label: `Could not check it: ${w.last_error}`, href }
  if (!w.active) return { name, state: 'stopped', label: 'No longer watched', href }
  if (w.ready) return { name, state: 'ready', label: 'Checks passed: ready for your review', href }
  return { name, state: 'watching', label: 'Watching checks and reviews', href }
}
