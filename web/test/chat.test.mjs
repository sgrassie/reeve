import assert from 'node:assert/strict'
import { test } from 'node:test'
import { buildThread, delegationLabel, endpointKind } from '../src/chat.ts'

const time = n => new Date(Date.UTC(2026, 11, 17, 10, 0, n)).toISOString()
const makeRun = (id, fields) => ({
  id,
  role: 'orchestrator',
  agent_id: 'codex',
  session_id: 'session',
  workspace_id: 'main',
  safety_tier: 'read_only',
  status: 'completed',
  started_at: time(0),
  prompt: 'Run the task.',
  ...fields,
})
const event = (type, seq, payload, second = seq) => ({
  type: 'run.' + type, payload, seq, timestamp: time(second),
})
const events = (...list) => new Map(list.map(item => [item.seq, item]))

test('keeps CLI messages and tools in order when history arrives out of order', () => {
  const run = makeRun('parent', { final_output: 'Tests pass.' })
  const [turn] = buildThread([run], {
    parent: events(
      event('text', 3, { text: 'Tests pass.' }),
      event('text', 1, { text: 'I’ll inspect the tests.' }),
      event('tool_call', 2, { tool_name: 'shell', tool_args: 'go test ./...' }),
    ),
  })
  assert.deepEqual(turn.parts.map(part => part.text || part.label), ['I’ll inspect the tests.', 'shell', 'Tests pass.'])
  assert.equal(turn.parts[1].detail, 'go test ./...')
})

test('joins Antigravity deltas and fills in the unstreamed final suffix', () => {
  const run = makeRun('parent', { agent_id: 'agy', final_output: 'Hello world!' })
  const [turn] = buildThread([run], {
    parent: events(event('text', 1, { text: 'Hello ' }), event('text', 2, { text: 'world' })),
  })
  assert.deepEqual(turn.parts.map(part => part.text), ['Hello world!'])
})

test('preserves separate complete messages and adds an unstreamed answer', () => {
  const run = makeRun('parent', { final_output: 'Done.' })
  const messages = events(event('text', 1, { text: 'I found a test.' }), event('text', 2, { text: 'I am running it.' }))
  const [turn] = buildThread([run], { parent: messages })
  assert.deepEqual(turn.parts.map(part => part.text), ['I found a test.', 'I am running it.', 'Done.'])
})

test('places delegated calls and nested model calls under the invoking turn', () => {
  const parent = makeRun('parent')
  const worker = makeRun('worker', { parent_run_id: 'parent', role: 'worker', started_at: time(2) })
  const model = makeRun('model', { parent_run_id: 'worker', role: 'model_call', started_at: time(4), final_output: 'Review complete.' })
  const [turn] = buildThread([parent, worker, model], {
    parent: events(event('text', 1, { text: 'I’m delegating this.' }), event('text', 2, { text: 'All done.' }, 8)),
  })
  assert.deepEqual(turn.parts.map(part => part.kind), ['text', 'child', 'text'])
  assert.equal(turn.parts[1].run.parts[0].run.parts[0].text, 'Review complete.')
})

test('distinguishes exact loopback and remote model hostnames', () => {
  assert.equal(endpointKind('http://127.0.0.1:8080'), 'Local')
  assert.equal(endpointKind('http://[::1]:8080'), 'Local')
  assert.equal(endpointKind('https://localhost.example.com'), 'Remote')
  assert.equal(endpointKind('https://127.0.0.1.example.com'), 'Remote')
})

test('fills a worker model from the CLI-reported model event', () => {
  const parent = makeRun('parent')
  const worker = makeRun('worker', { parent_run_id: 'parent', role: 'worker', agent_id: 'claude', started_at: time(2) })
  const [turn] = buildThread([parent, worker], {
    worker: events(event('model', 1, { kind: 'model', model: 'claude-sonnet-5-5' })),
  })
  assert.equal(turn.parts[0].run.model, 'claude-sonnet-5-5')
})

test('keeps a chosen worker model over the CLI-reported one', () => {
  const worker = makeRun('worker', { role: 'worker', model: 'opus' })
  const [turn] = buildThread([worker], { worker: events(event('model', 1, { model: 'claude-opus-5-5' })) })
  assert.equal(turn.model, 'opus')
})

test('labels delegated runs with their model', () => {
  assert.equal(delegationLabel({ role: 'worker', model: 'claude-fable-5-2' }), 'Worker · Claude Fable 5.2')
  assert.equal(delegationLabel({ role: 'worker' }), 'Worker')
  assert.equal(delegationLabel({ role: 'model_call', model: 'qwen3-coder' }), 'Model call · qwen3-coder')
})
