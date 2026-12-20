import assert from 'node:assert/strict'
import { test } from 'node:test'
import { filterModelChoices, groupModelChoices, MODEL_FILTER_MIN, showModelFilter } from '../src/modelChoices.ts'

test('filters model choices case-insensitively and keeps the current selection', () => {
  const choices = ['anthropic/claude-fable-5', 'openai/gpt-6', 'gpt-6.3-astra']
  assert.deepEqual(filterModelChoices(choices, 'GPT'), ['openai/gpt-6', 'gpt-6.3-astra'])
  assert.deepEqual(filterModelChoices(choices, 'claude', 'openai/gpt-6'), ['anthropic/claude-fable-5', 'openai/gpt-6'])
  assert.deepEqual(filterModelChoices(choices, '   '), choices)
})

test('groups provider-prefixed model IDs by provider', () => {
  const groups = groupModelChoices(['anthropic/a', 'openai/b', 'anthropic/c', 'plain'])
  assert.deepEqual(groups, [
    { label: 'anthropic', choices: ['anthropic/a', 'anthropic/c'] },
    { label: 'openai', choices: ['openai/b'] },
    { label: 'Models', choices: ['plain'] },
  ])
  assert.deepEqual(groupModelChoices(['one', 'two']), [{ label: 'Models', choices: ['one', 'two'] }])
})

test('shows the model filter only for lists longer than one page, as the TUI does', () => {
  assert.equal(MODEL_FILTER_MIN, 6)
  assert.equal(showModelFilter(6), false)
  assert.equal(showModelFilter(7), true)
})
