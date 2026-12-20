// Snooze choices and labels for a conversation. A snoozed conversation drops
// out of "needs attention" until the time passes or someone prompts it.

export interface SnoozeOption {
  label: string
  until: Date
}

function at9(d: Date, addDays: number): Date {
  return new Date(d.getFullYear(), d.getMonth(), d.getDate() + addDays, 9, 0)
}

export function snoozeOptions(now: Date = new Date()): SnoozeOption[] {
  // Days until the next Monday, counting a full week when today is Monday.
  const toMonday = ((8 - now.getDay()) % 7) || 7
  return [
    { label: '1 hour', until: new Date(now.getTime() + 3600_000) },
    { label: 'Tomorrow 9:00', until: at9(now, 1) },
    { label: 'Next Monday 9:00', until: at9(now, toMonday) },
  ]
}

export function snoozeLabel(until: string | undefined, now: Date = new Date()): string {
  if (!until) return ''
  const t = new Date(until)
  if (Number.isNaN(t.getTime()) || t <= now) return ''
  const when = t.toLocaleString(undefined, { weekday: 'short', hour: '2-digit', minute: '2-digit' })
  return `Snoozed until ${when}`
}
