import type { OffloadWindows, PoolStatus } from './types'

function compactTokens(n: number): string {
  if (n >= 1_000_000) return `${(n / 1_000_000).toFixed(1)}M`
  if (n >= 1_000) return `${(n / 1_000).toFixed(1)}k`
  return String(n)
}

// offloadLine describes how much generated work the free local pools took.
// It returns null when there is no local pool or no data, so the caller can
// hide the readout.
export function offloadLine(offload: OffloadWindows | undefined, pools: PoolStatus[]): string | null {
  const day = offload?.['24h']
  const week = offload?.['7d']
  if (!day || !week || !pools.some((ps) => ps.pool.plan_type === 'local')) return null
  const share = (pct: number | null, first: boolean) => {
    if (pct === null || pct === undefined) return 'no tokens generated'
    return first ? `${Math.round(pct)}% of generated tokens handled locally` : `${Math.round(pct)}%`
  }
  return `${share(day.local_share_pct, true)} (24h) · ${share(week.local_share_pct, false)} (7d) · ${compactTokens(week.local_tokens)} tokens (7d)`
}
