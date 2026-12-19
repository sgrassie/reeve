import assert from 'node:assert/strict'
import { after, before, test } from 'node:test'
import vue from '@vitejs/plugin-vue'
import { createSSRApp } from 'vue'
import { renderToString } from 'vue/server-renderer'
import { createServer } from 'vite'

let server

before(async () => {
  server = await createServer({
    configFile: false,
    plugins: [vue()],
    server: { middlewareMode: true, hmr: false, ws: false, watch: null },
    appType: 'custom',
    optimizeDeps: { noDiscovery: true },
  })
})

after(async () => {
  await server?.close()
})

async function renderActivity(part) {
  const { default: ChatActivity } = await server.ssrLoadModule('/src/components/ChatActivity.vue')
  return (await renderToString(createSSRApp(ChatActivity, { part }))).replace(/<!--.*?-->/g, '')
}

test('renders a collapsed thinking rollup with nested thoughts and tools', async () => {
  const html = await renderActivity({
    kind: 'thinking',
    id: 'thinking-r1-1',
    active: false,
    items: [
      { kind: 'thought', id: 'r1-1', text: 'Inspecting the handler first.' },
      { kind: 'tool', id: 'r1-2', label: 'Grep', detail: '{"pattern":"foo"}' },
      { kind: 'tool', id: 'r1-3', label: 'Read', detail: '' },
    ],
  })
  assert.match(html, /<details class="thinking"/)
  assert.doesNotMatch(html, /<details[^>]*\bopen\b/)
  assert.match(html, /Thought/)
  assert.match(html, /2 tool calls/)
  assert.match(html, /Inspecting the handler first\./)
  assert.match(html, /<code[^>]*>Grep<\/code>/)
  assert.match(html, /<code[^>]*>Read<\/code>/)
})

test('renders an active thinking indicator with pulse and latest tool name', async () => {
  const html = await renderActivity({
    kind: 'thinking',
    id: 'thinking-r1-1',
    active: true,
    items: [
      { kind: 'tool', id: 'r1-1', label: 'Grep', detail: '{}' },
      { kind: 'tool', id: 'r1-2', label: 'Read', detail: '{}' },
    ],
  })
  assert.match(html, /class="thinking active"/)
  assert.match(html, /class="thinking-dot"/)
  assert.match(html, /<span[^>]*class="thinking-title"[^>]*role="status"[^>]*>Thinking…<\/span>|<span[^>]*role="status"[^>]*class="thinking-title"[^>]*>Thinking…<\/span>/)
  assert.match(html, /Thinking…/)
  assert.match(html, /2 tool calls · Read/)
})

test('renders delegated workers as top-level delegation cards outside thinking', async () => {
  const html = await renderActivity({
    kind: 'child',
    id: 'w1',
    run: {
      id: 'w1',
      role: 'worker',
      agent_id: 'opencode',
      session_id: 's1',
      workspace_id: 'w1',
      safety_tier: 'workspace_write',
      status: 'running',
      started_at: '2026-12-17T10:00:00Z',
      prompt: 'Fix the test.',
      parts: [
        {
          kind: 'thinking',
          id: 'thinking-w1-1',
          active: true,
          items: [{ kind: 'tool', id: 'w1-1', label: 'Bash', detail: 'go test ./...' }],
        },
      ],
    },
  })
  assert.match(html, /class="activity delegation" id="run-w1"/)
  assert.match(html, /<strong[^>]*>OpenCode<\/strong>/)
  assert.match(html, /Thinking…/)
  assert.match(html, /Bash/)
})
