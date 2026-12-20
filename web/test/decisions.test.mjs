import assert from 'node:assert/strict'
import { test } from 'node:test'
import { describeDecision } from '../src/decisions.ts'

const decision = (over = {}) => ({
  id: 'dec_1', project_id: 'p', session_id: 's', role: 'orchestrator', question: 'Which database?',
  options: [{ label: 'SQLite', consequence: 'One binary.' }, { label: 'Postgres' }],
  recommended: 0, reversible: true, status: 'open', created_at: '2026-12-20T15:00:00Z',
  ...over,
})

test('marks the recommended option and keeps option order', () => {
  const card = describeDecision(decision({ recommended: 1 }))
  assert.deepEqual(card.options.map(o => [o.index, o.label, o.recommended]), [[0, 'SQLite', false], [1, 'Postgres', true]])
  assert.equal(card.options[0].consequence, 'One binary.')
})

test('names who asked and whether work continues', () => {
  assert.equal(describeDecision(decision()).asker, 'The orchestrator asks')
  assert.equal(describeDecision(decision({ role: 'worker', agent_id: 'codex' })).asker, 'Codex (worker) asks')
  assert.match(describeDecision(decision()).note, /carries on with the recommended option/)
  assert.match(describeDecision(decision({ reversible: false })).note, /stopped until you answer/)
})
