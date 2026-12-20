import assert from 'node:assert/strict'
import { test } from 'node:test'
import { instructionsDraft } from '../src/instructions.ts'

test('counts UTF-8 bytes against the limit, as the daemon does', () => {
  const d = instructionsDraft('café', '', 10)
  assert.equal(d.bytes, 5)
  assert.equal(d.over, false)
  assert.equal(d.counter, '5 / 10 bytes')
  assert.equal(instructionsDraft('x'.repeat(11), '', 10).over, true)
})

test('trims before comparing and counting, like the daemon', () => {
  const same = instructionsDraft('  Use British English.\n', 'Use British English.', 100)
  assert.equal(same.dirty, false)
  assert.equal(same.bytes, 'Use British English.'.length)
  assert.equal(instructionsDraft('Use British English. Small PRs.', 'Use British English.', 100).dirty, true)
})

test('can be saved only when changed and within the limit', () => {
  assert.equal(instructionsDraft('new', 'old', 10).canSave, true)
  assert.equal(instructionsDraft('old', 'old', 10).canSave, false)
  assert.equal(instructionsDraft('x'.repeat(11), 'old', 10).canSave, false)
  // Clearing them is a change and is allowed.
  assert.equal(instructionsDraft('', 'old', 10).canSave, true)
})
