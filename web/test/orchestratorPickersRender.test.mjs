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

async function render(componentPath, props) {
  const { default: component } = await server.ssrLoadModule(componentPath)
  return (await renderToString(createSSRApp(component, props))).replace(/<!--.*?-->/g, '')
}

const agents = [
  {
    agent_id: 'codex', installed: true, binary: 'codex', pool: 'codex-sub',
    model_choices: ['configured-model', 'live-a', 'live-b', 'live-c', 'live-d', 'live-e', 'live-f'],
  },
  {
    agent_id: 'claude', installed: true, binary: 'claude', pool: 'claude-sub',
    model_choices: ['claude-fable-5-2', 'claude-opus-5-5'],
  },
  {
    agent_id: 'opencode', installed: true, binary: 'opencode', pool: 'opencode-sub',
    model_choices: ['anthropic/claude-fable-5', 'openai/gpt-6'],
  },
]

const session = {
  id: 's1', project_id: 'p1', title: 'Demo', status: 'idle',
  orchestrator_agent: 'codex', orchestrator_model: '', created_at: '', updated_at: '',
}

test('model select renders discovered models with filter, CLI default and custom option', async () => {
  const html = await render('/src/components/ModelSelect.vue', {
    id: 'orchestrator-model', modelValue: '', custom: false, choices: agents[0].model_choices,
  })
  for (const model of agents[0].model_choices) assert.match(html, new RegExp(model))
  assert.match(html, /aria-label="Filter models"/)
  assert.match(html, /CLI default/)
  assert.match(html, /Custom model ID/)
})

test('model select hides the filter for a short list', async () => {
  const html = await render('/src/components/ModelSelect.vue', {
    id: 'orchestrator-model', modelValue: '', custom: false, choices: ['a', 'b', 'c'],
  })
  assert.doesNotMatch(html, /Filter models/)
})

test('new conversation dialog renders discovered models for the selected orchestrator', async () => {
  const projects = [{ id: 'p1', name: 'Demo', root_path: '/tmp/demo', default_orchestrator: 'codex' }]
  const html = await render('/src/components/NewConversationDialog.vue', {
    projects, agents, activeProjectId: 'p1', activeOrchestrator: 'codex', activeModel: undefined, creating: false,
  })
  for (const model of agents[0].model_choices) assert.match(html, new RegExp(model))
  // The dialog uses the shared ModelSelect component.
  assert.match(html, /<label for="new-conversation-model-[^"]+"[^>]*>CLI model<\/label>/)
  assert.match(html, /aria-label="Filter models"/)
  assert.match(html, /CLI default/)
  assert.match(html, /Custom model ID/)
})

test('new conversation dialog hides the filter for a short model list', async () => {
  const projects = [{ id: 'p1', name: 'Demo', root_path: '/tmp/demo', default_orchestrator: 'claude' }]
  const html = await render('/src/components/NewConversationDialog.vue', {
    projects, agents, activeProjectId: undefined, activeOrchestrator: undefined, activeModel: undefined, creating: false,
  })
  assert.match(html, /claude-opus-5-5/)
  assert.doesNotMatch(html, /Filter models/)
})

test('new conversation dialog groups provider-prefixed models from discovered choices', async () => {
  const projects = [{ id: 'p1', name: 'Demo', root_path: '/tmp/demo', default_orchestrator: 'opencode' }]
  const html = await render('/src/components/NewConversationDialog.vue', {
    projects, agents, activeProjectId: undefined, activeOrchestrator: undefined, activeModel: undefined, creating: false,
  })
  assert.match(html, /<optgroup label="anthropic"[^>]*>/)
  assert.match(html, /<optgroup label="openai"[^>]*>/)
  assert.match(html, /anthropic\/claude-fable-5/)
  assert.match(html, /openai\/gpt-6/)
})
