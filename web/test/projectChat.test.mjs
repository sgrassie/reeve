import assert from 'node:assert/strict'
import { test } from 'node:test'
import { mergeReports, reportView, splitProjectChat } from '../src/projectChat.ts'

const sess = (id, kind) => ({ id, project_id: 'p', title: id, orchestrator_agent: 'claude', status: 'idle', created_at: '', updated_at: '', ...(kind ? { kind } : {}) })
const rep = (id, created_at, extra = {}) => ({ id, project_id: 'p', session_id: 's1', session_title: 'Fix login', kind: 'turn_finished', summary: 'Done.', created_at, ...extra })

test('splits the project chat from the work sessions, keeping their order', () => {
  const { chat, work } = splitProjectChat([sess('a'), sess('chat', 'project'), sess('b')])
  assert.equal(chat?.id, 'chat')
  assert.deepEqual(work.map(s => s.id), ['a', 'b'])
  assert.equal(splitProjectChat([sess('a')]).chat, undefined)
})

test('merges reports by id, oldest first, keeping the newest up to the cap', () => {
  const merged = mergeReports([rep('r1', '2026-01-01T00:00:00Z'), rep('r2', '2026-01-02T00:00:00Z')],
    [rep('r2', '2026-01-02T00:00:00Z', { summary: 'changed' }), rep('r3', '2026-01-03T00:00:00Z')], 2)
  assert.deepEqual(merged.map(r => r.id), ['r2', 'r3'])
  assert.equal(merged[0].summary, 'changed')
})

test('describes each kind of report in words', () => {
  assert.equal(reportView(rep('r', '')).verb, 'finished a turn')
  assert.equal(reportView(rep('r', '', { kind: 'turn_failed' })).verb, 'failed')
  const asks = reportView(rep('r', '', { kind: 'decision_opened' }))
  assert.equal(asks.verb, 'asks you')
  assert.equal(asks.tone, 'attention')
  assert.equal(reportView(rep('r', '', { delivered_at: '2026-01-01T00:00:00Z' })).fresh, false)
  assert.equal(reportView(rep('r', '')).fresh, true)
})
