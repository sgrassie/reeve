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

test('lists each waited-on worker with its latest step and how long it has run', async () => {
  const { default: WaitingPanel } = await server.ssrLoadModule('/src/components/WaitingPanel.vue')
  const run = { id: 'run_w1', agent_id: 'opencode', role: 'worker', model: 'gpt-6', status: 'running', parts: [] }
  const html = (await renderToString(createSSRApp(WaitingPanel, {
    workers: [{ run, activity: 'bash', elapsed: '4m 2s' }],
  }))).replace(/<!--.*?-->/g, '')
  assert.match(html, /Waiting on 1 worker/)
  assert.match(html, /OpenCode/)
  assert.match(html, /bash/)
  assert.match(html, /4m 2s/)
  assert.match(html, /aria-label="Show OpenCode&#39;s run"|aria-label="Show OpenCode's run"/)
})
