// Shared utilisation-severity thresholds for quota pills, bars and badges.

export type Severity = 'green' | 'amber' | 'red'

export const SEVERITY_AMBER_PCT = 60
export const SEVERITY_RED_PCT = 85

/** Maps a utilisation percentage to a severity level. Undefined counts as healthy. */
export function severityLevel(pct?: number): Severity {
  if (pct === undefined || pct === null || Number.isNaN(pct)) return 'green'
  if (pct >= SEVERITY_RED_PCT) return 'red'
  if (pct >= SEVERITY_AMBER_PCT) return 'amber'
  return 'green'
}

/** Returns the worst severity across several utilisation percentages. */
export function worstSeverity(...pcts: Array<number | undefined>): Severity {
  const known = pcts.filter((p): p is number => typeof p === 'number' && !Number.isNaN(p))
  if (known.length === 0) return 'green'
  return severityLevel(Math.max(...known))
}

/** CSS colour for a progress bar. Unknown utilisation uses the primary colour. */
export function severityColour(pct?: number): string {
  if (pct === undefined) return 'var(--primary)'
  return `var(--${severityLevel(pct)})`
}
