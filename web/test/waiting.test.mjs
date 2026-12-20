import assert from 'node:assert/strict'
import { test } from 'node:test'
import { buildThread } from '../src/chat.ts'
import { latestActivity, waitingOn } from '../src/waiting.ts'

const time = n => new Date(Date.UTC(2026, 11, 20, 10, 0, n)).toISOString()
const makeRun = (id, fields) => ({
  id, role: 'orchestrator', agent_id: 'claude', session_id: 's', workspace_id: 'main',
  safety_tier: 'read_only', status: 'running', started_at: time(0), prompt: 'Go.', ...fields,
})
const event = (type, seq, payload, second = seq) => ({ type: 'run.' + type, payload, seq, timestamp: time(second) })
const events = (...list) => new Map(list.map(item => [item.seq, item]))

function waitingTurn({ waitArgs = '{"run_ids":["w1"],"timeout_sec":1800}', workerEvents, parentDone = false, extraParent = [] } = {}) {
  const parent = makeRun('p', { status: parentDone ? 'completed' : 'running' })
  const w1 = makeRun('w1', { parent_run_id: 'p', role: 'worker', agent_id: 'opencode', started_at: time(2) })
  const w2 = makeRun('w2', { parent_run_id: 'p', role: 'worker', agent_id: 'codex', started_at: time(3), status: 'completed' })
  const [turn] = buildThread([parent, w1, w2], {
    p: events(
      event('tool_call', 1, { tool_name: 'mcp__reeve__fleet_delegate', tool_args: '{"async":true}' }, 1),
      event('tool_call', 2, { tool_name: 'mcp__reeve__fleet_wait', tool_args: waitArgs }, 4),
      ...extraParent,
    ),
    w1: workerEvents ?? events(
      event('tool_call', 1, { tool_name: 'Read', tool_args: '{}' }, 5),
      event('tool_call', 2, { tool_name: 'bash', tool_args: 'go test ./...' }, 6),
    ),
  })
  return turn
}

test('names the workers a fleet_wait is blocked on, with what each is doing now', () => {
  const waiting = waitingOn(waitingTurn(), Date.parse(time(66)))
  assert.equal(waiting.length, 1)
  assert.equal(waiting[0].run.id, 'w1')
  assert.equal(waiting[0].activity, 'bash')
  assert.equal(waiting[0].elapsed, '1m 4s')
})

test('falls back to every running worker when the wait arguments name none', () => {
  const waiting = waitingOn(waitingTurn({ waitArgs: '' }))
  assert.deepEqual(waiting.map(w => w.run.id), ['w1'])
})

test('matches the tool whatever prefix the orchestrator CLI gives it', () => {
  const parent = makeRun('p')
  const w1 = makeRun('w1', { parent_run_id: 'p', role: 'worker', started_at: time(2) })
  const [turn] = buildThread([parent, w1], {
    p: events(event('tool_call', 1, { tool_name: 'reeve.fleet_wait', tool_args: { run_ids: ['w1'] } }, 3)),
  })
  assert.deepEqual(waitingOn(turn).map(w => w.run.id), ['w1'])
})

test('a synchronous delegation waits on the worker it started', () => {
  const parent = makeRun('p')
  const w1 = makeRun('w1', { parent_run_id: 'p', role: 'worker', started_at: time(2) })
  const [turn] = buildThread([parent, w1], {
    p: events(event('tool_call', 1, { tool_name: 'mcp__reeve__fleet_delegate', tool_args: '{"agent":"opencode"}' }, 1)),
  })
  assert.deepEqual(waitingOn(turn).map(w => w.run.id), ['w1'])
})

test('nothing is waiting once the wait returns or the turn ends', () => {
  const returned = waitingTurn({ extraParent: [event('tool_result', 3, { tool_name: 'mcp__reeve__fleet_wait', tool_result: '{}' }, 9)] })
  assert.deepEqual(waitingOn(returned), [])
  assert.deepEqual(waitingOn(waitingTurn({ parentDone: true })), [])
  const parent = makeRun('p')
  const [plain] = buildThread([parent], { p: events(event('tool_call', 1, { tool_name: 'Read', tool_args: '{}' }, 1)) })
  assert.deepEqual(waitingOn(plain), [])
})

test('describes a worker by its latest step', () => {
  const [starting] = buildThread([makeRun('w')], {})
  assert.equal(latestActivity(starting), 'Starting…')
  const [thinking] = buildThread([makeRun('w')], { w: events(event('thought', 1, { text: 'Checking the cache layer.\nThen the tests.' })) })
  assert.equal(latestActivity(thinking), 'Thinking: Then the tests.')
  const long = 'x'.repeat(300)
  const [writing] = buildThread([makeRun('w')], { w: events(event('text', 1, { text: 'Done with step one.\n' + long })) })
  assert.equal(latestActivity(writing).length, 121)
  assert.ok(latestActivity(writing).endsWith('…'))
})
