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

test('renders markdown prose as elements without interpreting HTML', async () => {
  const server = await createServer({
    configFile: false,
    plugins: [vue()],
    server: { middlewareMode: true, hmr: false, ws: false, watch: null },
    appType: 'custom',
    optimizeDeps: { noDiscovery: true },
  })
  try {
    const { default: ChatText } = await server.ssrLoadModule('/src/components/ChatText.vue')
    // Drop SSR fragment markers so the assertions read like the DOM.
    const html = (await renderToString(createSSRApp(ChatText, {
      text: '## Plan\n\n- **Fix** `a.go`\n- [docs](https://example.com)\n\n| A | B |\n|---|--:|\n| 1 | <b>2</b> |\n\n> note\n\n```go\nx\n```',
    }))).replace(/<!--.*?-->/g, '')
    assert.match(html, /<h2[^>]*>Plan<\/h2>/)
    assert.match(html, /<ul[^>]*><li[^>]*>.*<strong[^>]*>Fix<\/strong>.*<code[^>]*>a\.go<\/code>/s)
    assert.match(html, /<a[^>]*href="https:\/\/example\.com"[^>]*rel="noopener noreferrer"[^>]*>docs<\/a>/)
    assert.match(html, /<table[^>]*>.*<th[^>]*>A<\/th>.*<td[^>]*style="text-align:right;?"[^>]*>&lt;b&gt;2&lt;\/b&gt;<\/td>/s)
    assert.match(html, /<blockquote[^>]*>.*note/s)
    assert.match(html, /<pre[^>]*aria-label="go code"/)
    assert.doesNotMatch(html, /<b>/)
  } finally {
    await server.close()
  }
})
