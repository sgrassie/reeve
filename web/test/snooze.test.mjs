import assert from 'node:assert/strict'
import { test } from 'node:test'
import { snoozeOptions, snoozeLabel } from '../src/snooze.ts'
import { sessionIndicator } from '../src/attention.ts'

// Wednesday 16 December 2026, 14:30 local time.
const now = new Date(2026, 11, 16, 14, 30)

test('offers an hour, tomorrow morning and next Monday morning', () => {
  const opts = snoozeOptions(now)
  assert.deepEqual(opts.map((o) => o.label), ['1 hour', 'Tomorrow 9:00', 'Next Monday 9:00'])
  assert.equal(opts[0].until.getTime(), now.getTime() + 3600_000)
  assert.deepEqual(opts[1].until, new Date(2026, 11, 17, 9, 0))
  assert.deepEqual(opts[2].until, new Date(2026, 11, 21, 9, 0))
})

test('next Monday is a week away when today is Monday', () => {
  const monday = new Date(2026, 11, 21, 8, 0)
  assert.deepEqual(snoozeOptions(monday)[2].until, new Date(2026, 11, 28, 9, 0))
})

test('says when a snooze ends, or nothing once it has passed', () => {
  assert.equal(snoozeLabel(undefined, now), '')
  assert.equal(snoozeLabel('2026-12-16T10:00:00Z', new Date('2026-12-16T11:00:00Z')), '')
  const later = new Date(2026, 11, 17, 9, 0)
  assert.match(snoozeLabel(later.toISOString(), now), /^Snoozed until /)
})

test('a snoozed session shows a snoozed marker', () => {
  const ind = sessionIndicator({ needs_attention: false, reasons: ['decision_open'], state: 'snoozed' })
  assert.equal(ind?.state, 'snoozed')
  assert.match(ind.label, /^Snoozed/)
})
