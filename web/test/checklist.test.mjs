import assert from 'node:assert/strict'
import { test } from 'node:test'
import { checklistView } from '../src/checklist.ts'

test('counts finished steps and labels each status', () => {
  const v = checklistView({
    session_id: 's', title: 'Fix login', updated_at: '2026-12-20T15:00:00Z',
    steps: [{ text: 'Reproduce', status: 'done' }, { text: 'Fix', status: 'active' }, { text: 'Test', status: 'pending' }],
  })
  assert.equal(v.title, 'Fix login')
  assert.equal(v.summary, '1 of 3 done')
  assert.deepEqual(v.steps.map(s => [s.text, s.status, s.label]), [
    ['Reproduce', 'done', 'Done'], ['Fix', 'active', 'In progress'], ['Test', 'pending', 'Not started'],
  ])
})

test('falls back to a plain title and handles no checklist', () => {
  assert.equal(checklistView({ session_id: 's', title: '', updated_at: '', steps: [{ text: 'a', status: 'done' }] }).title, 'Progress')
  assert.equal(checklistView(undefined), null)
})
