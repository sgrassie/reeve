import assert from 'node:assert/strict'
import { test } from 'node:test'
import { insertTemplatePrompt, templateLabel } from '../src/templates.ts'

test('labels templates with their agent and model', () => {
  assert.equal(templateLabel({ name: 'codex-review', agent: 'codex', model: 'gpt-6.3-astra', prompt: 'p' }), 'codex-review · Codex gpt-6.3-astra')
  assert.equal(templateLabel({ name: 'logs', agent: 'claude', prompt: 'p' }), 'logs · Claude')
})

test('puts a rendered template into the composer for review', () => {
  assert.equal(insertTemplatePrompt('', 'Use the template.'), 'Use the template.')
  assert.equal(insertTemplatePrompt('   ', 'Use the template.'), 'Use the template.')
  // Existing text becomes the template's extra instructions.
  assert.equal(insertTemplatePrompt('Focus on auth.', 'Use the template.'), 'Use the template.\n\nAdditional instructions:\nFocus on auth.')
})
