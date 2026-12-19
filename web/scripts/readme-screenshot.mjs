// Renders docs/images/web.png from the built Web UI with a scripted demo session.
// Usage: cd web && npm run build && node scripts/readme-screenshot.mjs
// No daemon is needed: every /api/v1 request is answered from the fixtures below.
// Playwright is not a project dependency; a global install found through NODE_PATH works.
import { createRequire } from 'node:module'
import { readFile } from 'node:fs/promises'
import { extname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

const { chromium } = createRequire(import.meta.url)('playwright')

const webDir = resolve(fileURLToPath(new URL('..', import.meta.url)))
const distDir = join(webDir, 'dist')
const output = resolve(webDir, '..', 'docs/images/web.png')

const at = (minute, second = 0) => `2026-12-17T10:${String(minute).padStart(2, '0')}:${String(second).padStart(2, '0')}Z`

const project = {
  id: 'p-atlas', name: 'Atlas', root_path: '/projects/atlas', default_branch: 'main',
  default_orchestrator: 'codex', created_at: at(0),
}
const session = (id, title, agent, minute) => ({
  id, project_id: project.id, title, orchestrator_agent: agent, orchestrator_model: agent === 'codex' ? 'gpt-6.3-astra' : undefined,
  status: 'idle', created_at: at(minute), updated_at: at(minute),
})
const sessions = [
  session('s-etag', 'Add conditional requests', 'codex', 24),
  session('s-pages', 'Document API pagination', 'claude', 12),
  session('s-health', 'Review health checks', 'opencode', 5),
]

const runs = [
  {
    id: 'r-codex', session_id: 's-etag', workspace_id: 'w-main', agent_id: 'codex', model: 'gpt-6.3-astra',
    role: 'orchestrator', safety_tier: 'workspace_write', status: 'completed', started_at: at(24), ended_at: at(31),
    prompt: 'Add ETag support to the catalogue API. Delegate an independent test review and prepare the change for merge approval.',
    final_output: 'The catalogue now returns ETags and responds with HTTP 304 for matching requests. The delegated review confirmed that changed and missing ETags return the full response. The worktree is ready for merge approval.',
  },
  {
    id: 'r-claude', session_id: 's-etag', workspace_id: 'w-etag', parent_run_id: 'r-codex', agent_id: 'claude',
    role: 'worker', safety_tier: 'workspace_write', status: 'completed', started_at: at(27), ended_at: at(29),
    prompt: 'Review conditional request handling and verify the ETag test coverage.',
    final_output: 'All three cases passed. Matching ETags return 304 with an empty body, while changed and missing ETags return 200 with the catalogue.',
  },
]

const event = (runId, seq, kind, payload, minute, second) => ({
  id: seq, run_id: runId, seq, kind, payload_json: JSON.stringify(payload), created_at: at(minute, second),
})
const runEvents = {
  'r-codex': [
    event('r-codex', 1, 'text', { text: 'I’ll implement conditional reads in the catalogue worktree and delegate the ETag test review to Claude.' }, 24, 10),
    event('r-codex', 2, 'thought', { text: 'The catalogue handler already hashes the response body for caching, so the ETag can reuse that digest. I’ll check how the handler builds its response before adding the If-None-Match comparison.' }, 24, 20),
    event('r-codex', 3, 'tool_call', { tool_name: 'rg', tool_args: 'rg -n "func .*Catalogue" internal/api' }, 24, 30),
    event('r-codex', 4, 'tool_call', { tool_name: 'apply_patch', tool_args: '*** Update File: internal/api/catalogue.go' }, 25, 0),
    event('r-codex', 5, 'tool_call', { tool_name: 'go test', tool_args: 'go test ./internal/api/...' }, 26, 0),
    event('r-codex', 6, 'tool_call', { tool_name: 'fleet_delegate', tool_args: '{"agent":"claude","workspace":"catalogue-etags"}' }, 26, 50),
    event('r-codex', 7, 'tool_call', { tool_name: 'fleet_wait', tool_args: '{"run_id":"r-claude"}' }, 29, 30),
    event('r-codex', 8, 'thought', { text: 'The review passed, so the worktree can go to merge approval.' }, 29, 40),
    event('r-codex', 9, 'tool_call', { tool_name: 'workspace_merge', tool_args: '{"workspace":"catalogue-etags"}' }, 30, 0),
  ],
  'r-claude': [
    event('r-claude', 1, 'status', { workspace: 'catalogue-etags' }, 27, 1),
    event('r-claude', 2, 'thought', { text: 'I’ll read the new handler, then run the conditional request tests.' }, 27, 10),
    event('r-claude', 3, 'tool_call', { tool_name: 'Read', tool_args: '{"file_path":"internal/api/catalogue.go"}' }, 27, 20),
    event('r-claude', 4, 'tool_call', { tool_name: 'Bash', tool_args: 'go test ./internal/api -run TestCatalogueETag' }, 28, 0),
  ],
}

const window = (kind, pct, source = 'cli_live', meta) => ({
  window_kind: kind, utilization_pct: pct, soft_limit: 100, source, raw_meta_json: meta && JSON.stringify(meta),
  usage: { input_tokens: 0, output_tokens: 0, thinking_tokens: 0, cache_read_tokens: 0, cache_write_tokens: 0, total_tokens: 0, event_count: 0 },
})
const pool = (id, name, provider, plan, windows) => ({
  pool: { id, display_name: name, provider, plan_type: plan, soft_limit_5h: 0, soft_limit_7d: 0, config_json: '{}' }, windows,
})
const quotas = [
  pool('codex-sub', 'Codex', 'openai', 'sub_5h_7d', { '5h': window('5h', 29), '7d': window('7d', 46) }),
  pool('claude-sub', 'Claude', 'anthropic', 'sub_5h_7d', { '5h': window('5h', 42), '7d': window('7d', 73) }),
  pool('local-llama', 'local-llama', 'local', 'local', { local: window('local', 25, 'local_probe', { active_slots: 1, total_slots: 4 }) }),
]
const agent = (id, pool, model) => ({ agent_id: id, pool, installed: true, binary: id, default_model: model })
const fleet = {
  agents: [agent('claude', 'claude-sub', 'claude-opus-5-5'), agent('codex', 'codex-sub', 'gpt-6.3-astra'), agent('opencode', 'local-llama')],
  models: [{
    alias: 'local-review', model: 'qwen3-coder', base_url: 'http://127.0.0.1:8080/v1', pool: 'local-llama', kind: 'local',
    context_tokens: 32768, free: true, max_parallel: 4, reachable: true,
  }],
  quotas,
}

function apiResponse(url) {
  const path = url.pathname
  if (path === '/api/v1/bootstrap') return { default_project_dir: project.root_path, default_orchestrator: 'codex', require_merge_approval: true, last_active_project_id: project.id }
  if (path === '/api/v1/health') return { status: 'ok', fleet }
  if (path === '/api/v1/attention') return { sessions: {}, projects: {} }
  if (path === '/api/v1/projects') return { projects: [project] }
  if (path === '/api/v1/projects/active') return { project }
  if (path === '/api/v1/sessions') return { sessions }
  if (path === '/api/v1/quota') return { pools: quotas, offload: {} }
  if (path === '/api/v1/workspaces') return { workspaces: [] }
  if (path === '/api/v1/merges') return { merges: [] }
  if (path === '/api/v1/memory') return { entries: [] }
  if (path === '/api/v1/templates') return { templates: [] }
  let match = path.match(/^\/api\/v1\/sessions\/([^/]+)$/)
  if (match) {
    const found = sessions.find(s => s.id === match[1]) || sessions[0]
    return { session: found, runs: runs.filter(run => run.session_id === found.id) }
  }
  match = path.match(/^\/api\/v1\/runs\/([^/]+)\/events$/)
  if (match) return { events: runEvents[match[1]] || [] }
  return {}
}

const types = { '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml', '.png': 'image/png' }

const browser = await chromium.launch()
try {
  const context = await browser.newContext({ viewport: { width: 1200, height: 870 }, deviceScaleFactor: 2, colorScheme: 'dark', locale: 'en-GB', timezoneId: 'UTC' })
  // Keep the live indicator on without a daemon: a stream that opens and stays quiet.
  await context.addInitScript(() => {
    class QuietEventSource extends EventTarget {
      constructor(url) {
        super()
        this.url = url
        this.readyState = 0
        setTimeout(() => { this.readyState = 1; this.onopen?.(new Event('open')); this.dispatchEvent(new Event('open')) }, 0)
      }
      close() { this.readyState = 2 }
    }
    QuietEventSource.CONNECTING = 0
    QuietEventSource.OPEN = 1
    QuietEventSource.CLOSED = 2
    window.EventSource = QuietEventSource
    Object.defineProperty(navigator, 'platform', { get: () => 'MacIntel' })
    localStorage.setItem('reeve.inspector-open', 'true')
    localStorage.setItem('reeve.navigation-open', 'true')
  })
  await context.route('http://reeve.test/**', async route => {
    const url = new URL(route.request().url())
    if (url.pathname.startsWith('/api/')) {
      return route.fulfill({ contentType: 'application/json', body: JSON.stringify(apiResponse(url)) })
    }
    const file = url.pathname === '/' ? 'index.html' : url.pathname.slice(1)
    try {
      return route.fulfill({ contentType: types[extname(file)] || 'application/octet-stream', body: await readFile(join(distDir, file)) })
    } catch {
      return route.fulfill({ status: 404, body: '' })
    }
  })

  const page = await context.newPage()
  await page.goto('http://reeve.test/')
  await page.locator('.thinking').last().waitFor()
  // Show one rollup open so the README shows thoughts and tool calls under a thinking block.
  await page.locator('.delegation > summary').first().click()
  await page.locator('.delegation .thinking > summary').first().click()
  await page.getByRole('button', { name: /Latest/ }).click()
  await page.mouse.move(0, 0)
  await page.waitForTimeout(300)
  await page.screenshot({ path: output })
  console.log(`Wrote ${output}`)
} finally {
  await browser.close()
}
