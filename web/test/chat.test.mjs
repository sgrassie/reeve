import assert from 'node:assert/strict'
import { test } from 'node:test'
import { buildThread, delegationLabel, endpointKind, rendersInThread, thinkingMeta } from '../src/chat.ts'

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
  assert.deepEqual(turn.parts.map(part => part.kind), ['text', 'thinking', 'text'])
  assert.equal(turn.parts[0].text, 'I’ll inspect the tests.')
  assert.deepEqual(turn.parts[1].items.map(item => [item.kind, item.label, item.detail]), [
    ['tool', 'shell', 'go test ./...'],
  ])
  assert.equal(turn.parts[1].active, false)
  assert.equal(turn.parts[2].text, 'Tests pass.')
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

test('rolls up consecutive thoughts and tool calls but keeps delegated workers outside', () => {
  const parent = makeRun('parent', { agent_id: 'claude' })
  const worker = makeRun('worker', { parent_run_id: 'parent', role: 'worker', agent_id: 'opencode', started_at: time(5) })
  const [turn] = buildThread([parent, worker], {
    parent: events(
      event('thought', 1, { text: 'Let me inspect the repository.' }, 1),
      event('tool_call', 2, { tool_name: 'Grep', tool_args: '{"pattern":"foo"}' }, 2),
      event('tool_call', 3, { tool_name: 'Read', tool_args: '{"path":"a.go"}' }, 3),
      event('tool_call', 4, { tool_name: 'mcp__reeve__fleet_delegate', tool_args: '{}' }, 4),
      event('tool_call', 5, { tool_name: 'mcp__reeve__fleet_wait', tool_args: '{}' }, 6),
      event('text', 6, { text: 'Delegated work finished.' }, 7),
    ),
    worker: events(
      event('tool_call', 1, { tool_name: 'Edit', tool_args: '{}' }, 5),
      event('tool_call', 2, { tool_name: 'Bash', tool_args: 'go test ./...' }, 6),
    ),
  })

  assert.deepEqual(turn.parts.map(part => part.kind), ['thinking', 'child', 'thinking', 'text'])
  assert.equal(turn.parts[0].id, 'thinking-parent-0')
  assert.deepEqual(turn.parts[0].items.map(item => item.kind === 'thought' ? item.text : item.label), [
    'Let me inspect the repository.',
    'Grep',
    'Read',
    'mcp__reeve__fleet_delegate',
  ])
  assert.equal(turn.parts[1].run.id, 'worker')
  assert.deepEqual(turn.parts[1].run.parts.map(part => part.kind), ['thinking'])
  assert.deepEqual(turn.parts[1].run.parts[0].items.map(item => item.label), ['Edit', 'Bash'])
  assert.deepEqual(turn.parts[2].items.map(item => item.label), ['mcp__reeve__fleet_wait'])
  assert.equal(turn.parts[3].text, 'Delegated work finished.')
})

test('marks only a trailing thinking block active while a run is still running', () => {
  const running = makeRun('r1', { status: 'running' })
  const [live] = buildThread([running], {
    r1: events(
      event('tool_call', 1, { tool_name: 'Grep', tool_args: '{}' }, 1),
      event('tool_call', 2, { tool_name: 'Read', tool_args: '{}' }, 2),
    ),
  })
  assert.equal(live.parts.length, 1)
  assert.equal(live.parts[0].kind, 'thinking')
  assert.equal(live.parts[0].active, true)
  assert.equal(thinkingMeta(live.parts[0]), '2 tool calls · Read')

  // Once a worker is delegated underneath, the earlier thinking block is no longer active.
  const worker = makeRun('w1', { parent_run_id: 'r1', role: 'worker', status: 'running', started_at: time(3) })
  const [delegating] = buildThread([running, worker], {
    r1: events(
      event('tool_call', 1, { tool_name: 'Grep', tool_args: '{}' }, 1),
      event('tool_call', 2, { tool_name: 'Read', tool_args: '{}' }, 2),
    ),
  })
  assert.deepEqual(delegating.parts.map(part => part.kind), ['thinking', 'child'])
  assert.equal(delegating.parts[0].active, false)
  assert.equal(thinkingMeta(delegating.parts[0]), '2 tool calls')
})

test('joins Antigravity thought deltas and ignores standalone whitespace text between tools', () => {
  const run = makeRun('agy-run', { agent_id: 'agy' })
  const [turn] = buildThread([run], {
    'agy-run': events(
      event('thought', 1, { text: 'Checking ' }),
      event('thought', 2, { text: 'files.' }),
      event('tool_call', 3, { tool_name: 'Read', tool_args: '{}' }),
      event('text', 4, { text: '\n\n' }),
      event('tool_call', 5, { tool_name: 'Grep', tool_args: '{}' }),
    ),
  })
  assert.equal(turn.parts.length, 1)
  assert.equal(turn.parts[0].kind, 'thinking')
  assert.deepEqual(turn.parts[0].items.map(item => item.kind === 'thought' ? item.text : item.label), [
    'Checking files.',
    'Read',
    'Grep',
  ])
})

test('thinkingMeta omits counts for pure thoughts and avoids double-counting tool results', () => {
  assert.equal(thinkingMeta({
    kind: 'thinking',
    id: 't1',
    active: false,
    items: [{ kind: 'thought', id: '1', text: 'Planning.' }],
  }), '')
  assert.equal(thinkingMeta({
    kind: 'thinking',
    id: 't2',
    active: false,
    items: [
      { kind: 'tool', id: '1', label: 'Read', detail: '{}' },
      { kind: 'tool', id: '2', label: 'Read', detail: 'ok', isResult: true },
    ],
  }), '1 tool call')
  assert.equal(thinkingMeta({
    kind: 'thinking',
    id: 't3',
    active: true,
    items: [{ kind: 'tool', id: '1', label: 'Grep', detail: '{}' }],
  }), 'Grep')
})

test('keeps thoughts in the thread event stream but skips usage and rate limits', () => {
  assert.equal(rendersInThread('run.thought'), true)
  assert.equal(rendersInThread('run.text'), true)
  assert.equal(rendersInThread('run.tool_call'), true)
  assert.equal(rendersInThread('run.usage'), false)
  assert.equal(rendersInThread('run.rate_limit'), false)
})

test('does not count workspace handoffs as tool calls', () => {
  const [turn] = buildThread([makeRun('h1')], {
    h1: events(event('handoff', 1, { workspace: 'wt-1', to_agent: 'codex' })),
  })
  assert.deepEqual(turn.parts[0].items.map(item => item.label), ['Workspace handoff'])
  assert.equal(thinkingMeta(turn.parts[0]), '')

  const [mixed] = buildThread([makeRun('h2')], {
    h2: events(
      event('tool_call', 1, { tool_name: 'Read', tool_args: '{}' }),
      event('handoff', 2, { workspace: 'wt-1' }),
    ),
  })
  assert.equal(thinkingMeta(mixed.parts[0]), '1 tool call')
})

test('keeps a thinking block id stable when an earlier event arrives late', () => {
  const run = makeRun('late')
  const [before] = buildThread([run], {
    late: events(
      event('tool_call', 2, { tool_name: 'Grep', tool_args: '{}' }),
      event('tool_call', 3, { tool_name: 'Read', tool_args: '{}' }),
    ),
  })
  const [after] = buildThread([run], {
    late: events(
      event('thought', 1, { text: 'Planning.' }),
      event('tool_call', 2, { tool_name: 'Grep', tool_args: '{}' }),
      event('tool_call', 3, { tool_name: 'Read', tool_args: '{}' }),
    ),
  })
  assert.equal(after.parts.length, 1)
  assert.equal(after.parts[0].id, before.parts[0].id)
})
