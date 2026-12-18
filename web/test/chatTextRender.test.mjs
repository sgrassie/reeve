import assert from 'node:assert/strict'
import { test } from 'node:test'
import vue from '@vitejs/plugin-vue'
import { createSSRApp } from 'vue'
import { renderToString } from 'vue/server-renderer'
import { createServer } from 'vite'

test('renders fenced code as escaped text with diff styling', async () => {
  const server = await createServer({
    configFile: false,
    plugins: [vue()],
    server: { middlewareMode: true, hmr: false, ws: false, watch: null },
    appType: 'custom',
    // Nothing here needs pre-bundling, and a scan cut short by close() logs an error.
    optimizeDeps: { noDiscovery: true },
  })
  try {
    const { default: ChatText } = await server.ssrLoadModule('/src/components/ChatText.vue')
    const html = await renderToString(createSSRApp(ChatText, {
      text: 'Before\n````diff\n+<script>alert(1)</script>\n```\n````\nAfter',
    }))
    assert.match(html, /<pre[^>]*aria-label="diff code"/)
    assert.match(html, /class="added"[^>]*>\+&lt;script&gt;alert\(1\)&lt;\/script&gt;/)
    assert.match(html, /```/)
    assert.doesNotMatch(html, /<script>/)
  } finally {
    await server.close()
  }
})
