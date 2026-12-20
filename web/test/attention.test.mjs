import assert from 'node:assert/strict'
import { test } from 'node:test'
import {
  attentionBadge, attentionSummary, newlyFlagged, nextAttentionTarget, notificationsEnabled, reasonLabel, sessionIndicator, shouldNotify,
} from '../src/attention.ts'

const flag = (...reasons) => ({ needs_attention: reasons.length > 0, reasons })
const snapshot = (sessions = {}, projects = {}) => ({ sessions, projects })

test('labels each reason in plain words', () => {
  assert.equal(reasonLabel('pending_merge'), 'Merge awaiting approval')
  assert.equal(reasonLabel('run_failed'), 'Run failed')
  assert.equal(reasonLabel('rate_limited'), 'Quota limit reached')
  assert.equal(reasonLabel('draft_memory'), 'Draft memory to review')
  assert.equal(reasonLabel('something_new'), 'something new')
  assert.equal(attentionSummary(flag('run_failed', 'rate_limited')), 'Run failed · Quota limit reached')
  assert.equal(attentionSummary(undefined), '')
})

test('jumps to the next flagged session in the project, wrapping round', () => {
  const sessions = [{ id: 'a' }, { id: 'b' }, { id: 'c' }]
  const snap = snapshot({ a: flag('run_failed'), b: flag(), c: flag('pending_merge') }, { p1: flag('run_failed') })
  const projects = [{ id: 'p1' }]
  assert.deepEqual(nextAttentionTarget(snap, projects, sessions, 'p1', 'a'), { kind: 'session', id: 'c' })
  assert.deepEqual(nextAttentionTarget(snap, projects, sessions, 'p1', 'c'), { kind: 'session', id: 'a' })
  assert.deepEqual(nextAttentionTarget(snap, projects, sessions, 'p1', undefined), { kind: 'session', id: 'a' })
})

test('moves to another flagged project when this one has nothing left', () => {
  const sessions = [{ id: 'a' }]
  const snap = snapshot({ a: flag(), x: flag('pending_merge') }, { p1: flag(), p2: flag(), p3: flag('pending_merge') })
  const projects = [{ id: 'p1' }, { id: 'p2' }, { id: 'p3' }]
  assert.deepEqual(nextAttentionTarget(snap, projects, sessions, 'p1', 'a'), { kind: 'project', id: 'p3' })
  // The current session only counts when it is not the one already open.
  const only = snapshot({ a: flag('run_failed') }, { p1: flag('run_failed') })
  assert.equal(nextAttentionTarget(only, [{ id: 'p1' }], sessions, 'p1', 'a'), null)
  assert.equal(nextAttentionTarget(snapshot(), projects, sessions, 'p1', 'a'), null)
})

test('finds sessions that newly need attention', () => {
  const before = snapshot({ a: flag('run_failed'), b: flag() })
  const after = snapshot({ a: flag('run_failed', 'rate_limited'), b: flag('pending_merge'), c: flag('run_failed') })
  assert.deepEqual(newlyFlagged(before, after), ['b', 'c'])
  assert.deepEqual(newlyFlagged(undefined, after), [], 'the first snapshot is not a transition')
})

test('notifies only when enabled and not already looking at that session', () => {
  const base = { enabled: true, permission: 'granted', visible: true, focused: true, activeSessionId: 'a' }
  assert.equal(shouldNotify({ ...base, sessionId: 'a' }), false)
  assert.equal(shouldNotify({ ...base, sessionId: 'b' }), true)
  assert.equal(shouldNotify({ ...base, sessionId: 'a', focused: false }), true)
  assert.equal(shouldNotify({ ...base, sessionId: 'a', visible: false }), true)
  assert.equal(shouldNotify({ ...base, sessionId: 'b', enabled: false }), false)
  assert.equal(shouldNotify({ ...base, sessionId: 'b', permission: 'denied' }), false)
})

test('counts project-only attention in the badge', () => {
  const quiet = { needs_attention: false, reasons: [] }
  assert.deepEqual(attentionBadge(undefined), { flagged: false, sessions: 0, projects: 0, label: 'Nothing needs your attention' })
  const projectOnly = { sessions: { a: quiet }, projects: { p1: flag('draft_memory'), p2: quiet } }
  assert.deepEqual(attentionBadge(projectOnly), { flagged: true, sessions: 0, projects: 1, label: '1 project needs attention' })
  const both = { sessions: { a: flag('run_failed'), b: flag('pending_merge') }, projects: { p1: flag('run_failed'), p2: flag('draft_memory') } }
  assert.deepEqual(attentionBadge(both), { flagged: true, sessions: 2, projects: 2, label: '2 sessions need attention' })
})

test('notifications are only on while the browser still grants permission', () => {
  const on = { getItem: () => 'on' }
  assert.equal(notificationsEnabled(on, 'granted'), true)
  assert.equal(notificationsEnabled(on, 'denied'), false, 'revoked in the browser')
  assert.equal(notificationsEnabled(on, 'default'), false)
  assert.equal(notificationsEnabled(on, 'unsupported'), false)
  assert.equal(notificationsEnabled({ getItem: () => 'off' }, 'granted'), false)
})

test('describes each session state for the sidebar, leaving idle sessions plain', () => {
  const st = (state, ...reasons) => ({ needs_attention: reasons.length > 0, reasons, state })
  assert.deepEqual(sessionIndicator(st('waiting_on_you', 'run_failed')), { state: 'waiting_on_you', label: 'Waiting on you: Run failed' })
  assert.deepEqual(sessionIndicator(st('ready_for_review', 'pending_merge')), { state: 'ready_for_review', label: 'Ready for review: Merge awaiting approval' })
  assert.deepEqual(sessionIndicator(st('working')), { state: 'working', label: 'Working' })
  assert.deepEqual(sessionIndicator(st('resolved')), { state: 'resolved', label: 'Resolved' })
  assert.equal(sessionIndicator(st('idle')), null)
  assert.equal(sessionIndicator(undefined), null)
  // An older daemon sends no state: fall back to the attention flag.
  assert.deepEqual(sessionIndicator(flag('run_failed')), { state: 'waiting_on_you', label: 'Waiting on you: Run failed' })
  assert.equal(sessionIndicator(flag()), null)
})
