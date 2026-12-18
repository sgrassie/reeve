import assert from 'node:assert/strict'
import { test } from 'node:test'
import { diffLineKind, splitChatText } from '../src/chatText.ts'
import { buildThread } from '../src/chat.ts'

test('separates prose and fenced diff code without interpreting HTML', () => {
  const text = 'Changes follow.\n\n```diff\n@@ -1 +1 @@\n-<old>\n+<script>alert(1)</script>\n```\n\nDone.'
  assert.deepEqual(splitChatText(text), [
    { kind: 'text', text: 'Changes follow.' },
    { kind: 'code', language: 'diff', text: '@@ -1 +1 @@\n-<old>\n+<script>alert(1)</script>' },
    { kind: 'text', text: 'Done.' },
  ])
})

test('longer fences can contain shorter fences and other markers', () => {
  const text = '````markdown\n```diff\n+line\n```\n~~~\n`````\nAfter'
  assert.deepEqual(splitChatText(text), [
    { kind: 'code', language: 'markdown', text: '```diff\n+line\n```\n~~~' },
    { kind: 'text', text: 'After' },
  ])
})

test('supports tilde fences, indentation, CRLF, and multiple blocks', () => {
  const text = '  ~~~go title\r\n  func main() {}\r\n    indented\r\n  ~~~\r\n```\r\nraw\r\n```'
  assert.deepEqual(splitChatText(text), [
    { kind: 'code', language: 'go', text: 'func main() {}\n  indented' },
    { kind: 'code', language: '', text: 'raw' },
  ])
})

test('shows unfinished code while streaming and keeps non-fence text intact', () => {
  assert.deepEqual(splitChatText('```diff\n+first\n'), [{ kind: 'code', language: 'diff', text: '+first\n' }])
  assert.deepEqual(splitChatText('Use `go test`.\n```bad`info'), [
    { kind: 'text', text: 'Use `go test`.\n```bad`info' },
  ])
  assert.deepEqual(splitChatText('    ```not a fence'), [{ kind: 'text', text: '    ```not a fence' }])
})

test('classifies diff content without colouring file headers as changes', () => {
  assert.equal(diffLineKind('+added'), 'added')
  assert.equal(diffLineKind('-removed'), 'removed')
  assert.equal(diffLineKind('@@ -1 +1 @@'), 'hunk')
  assert.equal(diffLineKind('+++ b/file'), '')
  assert.equal(diffLineKind('--- a/file'), '')
  assert.equal(diffLineKind(' context'), '')
})

test('parses fences after streamed text fragments have been joined', () => {
  const run = { id: 'r', agent_id: 'agy', role: 'orchestrator' }
  const fragments = ['`', '``di', 'ff\n+first', '\n```']
  const events = new Map(fragments.map((text, seq) => [seq, {
    type: 'run.text', seq, timestamp: '2026-12-18T00:00:00Z', payload: { text },
  }]))
  const [turn] = buildThread([run], { r: events })
  assert.equal(turn.parts.length, 1)
  assert.deepEqual(splitChatText(turn.parts[0].text), [{ kind: 'code', language: 'diff', text: '+first' }])
})
