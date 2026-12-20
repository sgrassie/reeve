<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { agentName, modelName } from '../chat'
import { focusNavigationToggle, useModalFocus } from '../composables/useModalFocus'
import { filterModelChoices, groupModelChoices } from '../modelChoices'
import type { AgentHealth, Project } from '../types'

const props = defineProps<{
  projects: Project[]
  agents: AgentHealth[]
  activeProjectId: string | undefined
  /** The open conversation's orchestrator, offered as the default for the active project. */
  activeOrchestrator: string | undefined
  activeModel: string | undefined
  creating: boolean
}>()

const emit = defineEmits<{
  close: []
  'add-project': []
  create: [project: Project, orchestrator: string, model?: string]
}>()

const dialogEl = ref<HTMLElement | null>(null)
const projectEl = ref<HTMLSelectElement | null>(null)
const customModelInput = ref<HTMLInputElement | null>(null)

function fallbackProjectId(): string {
  return props.projects.find(p => p.id === props.activeProjectId)?.id || props.projects[0]?.id || ''
}
const projectId = ref(fallbackProjectId())
const project = computed(() => props.projects.find(p => p.id === projectId.value))
// The chosen project can be removed while the dialog is open.
watch(() => props.projects.map(p => p.id), ids => {
  if (!ids.includes(projectId.value)) projectId.value = fallbackProjectId()
})

const byName = (a: string, b: string) => agentName(a).localeCompare(agentName(b))
const installedIds = computed(() => props.agents.filter(a => a.installed).map(a => a.agent_id).sort(byName))

// In the active project the open conversation's orchestrator (and model) is the starting point.
const inherited = computed(() => {
  const p = project.value
  if (!p || p.id !== props.activeProjectId || !props.activeOrchestrator) return null
  return { agent: props.activeOrchestrator, model: props.activeModel }
})
const defaultAgent = computed(
  () => inherited.value?.agent || project.value?.default_orchestrator || installedIds.value[0] || '',
)
const orchestrator = ref(defaultAgent.value)
// Once the user picks an orchestrator, changing project or its default no longer resets it.
const orchestratorTouched = ref(false)
// A model choice starts from the open conversation's model for the same orchestrator.
const inheritedModelFor = (agentId: string) => (inherited.value?.agent === agentId ? inherited.value.model || '' : '')
const model = ref(inheritedModelFor(orchestrator.value))
const modelTouched = ref(false)
const custom = ref(false)
const modelFilter = ref('')
const selectedAgent = computed(() => props.agents.find(a => a.agent_id === orchestrator.value))
const modelChoices = computed(() => selectedAgent.value?.model_choices || [])
const filteredModelChoices = computed(() => filterModelChoices(modelChoices.value, modelFilter.value, model.value))
const modelGroups = computed(() => groupModelChoices(filteredModelChoices.value))

function setModel(value: string, choices = modelChoices.value) {
  model.value = value
  custom.value = value !== '' && !choices.includes(value)
}
setModel(model.value)

watch(defaultAgent, value => {
  if (!orchestratorTouched.value) {
    orchestrator.value = value
    if (!modelTouched.value) setModel(inheritedModelFor(value))
  }
})
watch(projectId, () => {
  modelFilter.value = ''
  if (!orchestratorTouched.value) orchestrator.value = defaultAgent.value
  if (!modelTouched.value) setModel(inheritedModelFor(orchestrator.value))
})
watch(() => inherited.value?.model, () => {
  if (!modelTouched.value) setModel(inheritedModelFor(orchestrator.value))
})
watch(modelChoices, choices => {
  if (model.value) custom.value = !choices.includes(model.value)
})

function selectOrchestrator(value: string) {
  orchestrator.value = value
  orchestratorTouched.value = true
  modelTouched.value = false
  modelFilter.value = ''
  setModel(inheritedModelFor(value), props.agents.find(a => a.agent_id === value)?.model_choices || [])
}

async function onModelChange(ev: Event) {
  modelTouched.value = true
  modelFilter.value = ''
  const value = (ev.target as HTMLSelectElement).value
  if (value === 'custom') {
    custom.value = true
    model.value = ''
    await nextTick()
    customModelInput.value?.focus()
    return
  }
  custom.value = false
  model.value = value.startsWith('model:') ? value.slice('model:'.length) : ''
}

const agentChoices = computed(() => {
  const ids = new Set(installedIds.value)
  if (orchestrator.value) ids.add(orchestrator.value)
  // Until the fleet has loaded nothing is known to be missing.
  const known = props.agents.length > 0
  return [...ids].sort(byName).map(id => ({
    id,
    label: known && !installedIds.value.includes(id) ? `${agentName(id)} (not installed)` : agentName(id),
  }))
})

const uid = Math.random().toString(36).slice(2, 8)
const titleId = `new-conversation-title-${uid}`

function submit() {
  if (!project.value || props.creating || (custom.value && !model.value.trim())) return
  emit('create', project.value, orchestrator.value, model.value.trim() || undefined)
}

// Close only when the press and the release both landed on the backdrop, so a
// text-selection drag that ends there does not dismiss the dialog.
let pressedBackdrop = false
function onBackdropDown(ev: PointerEvent) {
  pressedBackdrop = ev.target === ev.currentTarget
}
function onBackdropClick(ev: MouseEvent) {
  const close = pressedBackdrop && ev.target === ev.currentTarget
  pressedBackdrop = false
  if (close) emit('close')
}

useModalFocus(dialogEl, () => emit('close'), projectEl, focusNavigationToggle)
</script>

<template>
  <div class="backdrop" @pointerdown="onBackdropDown" @click="onBackdropClick">
    <div ref="dialogEl" class="dialog card" role="dialog" aria-modal="true" :aria-labelledby="titleId" tabindex="-1">
      <h2 :id="titleId" class="title">New conversation</h2>
      <form @submit.prevent="submit">
        <p v-if="!projects.length" class="note">No projects yet. Add a project to start a conversation.</p>
        <label class="field">
          Project
          <select ref="projectEl" v-model="projectId" :disabled="!projects.length">
            <option v-if="!projects.length" value="">No projects</option>
            <option v-for="p in projects" :key="p.id" :value="p.id">{{ p.name }}</option>
          </select>
        </label>
        <p v-if="project" class="path mono" :title="project.root_path">{{ project.root_path }}</p>
        <button type="button" class="link" @click="emit('add-project')">Add project…</button>

        <label class="field">
          Orchestrator
          <select :value="orchestrator" :disabled="!project || !agentChoices.length" @change="selectOrchestrator(($event.target as HTMLSelectElement).value)">
            <option v-if="!agentChoices.length" value="" disabled>Default orchestrator</option>
            <option v-for="choice in agentChoices" :key="choice.id" :value="choice.id">{{ choice.label }}</option>
          </select>
        </label>
        <p v-if="project && !agentChoices.length" class="note">No orchestrator is available, so the project’s default will be used.</p>

        <label class="field">
          CLI model
          <input
            v-if="modelChoices.length" v-model="modelFilter" class="model-filter" type="search" aria-label="Filter models"
            placeholder="Filter models…" :disabled="!project || creating" autocomplete="off"
          />
          <select :value="custom ? 'custom' : model ? 'model:' + model : ''" :disabled="!project || creating" @change="onModelChange">
            <option value="">{{ selectedAgent?.default_model ? 'Default (' + modelName(selectedAgent.default_model) + ')' : 'CLI default' }}</option>
            <optgroup v-for="group in modelGroups" :key="group.label" :label="group.label">
              <option v-for="choice in group.choices" :key="choice" :value="'model:' + choice">
                {{ modelName(choice) === choice ? choice : modelName(choice) + ' (' + choice + ')' }}
              </option>
            </optgroup>
            <option v-if="modelChoices.length && !filteredModelChoices.length" value="" disabled>No matching models</option>
            <option value="custom">Custom model ID…</option>
          </select>
          <input
            v-if="custom" ref="customModelInput" v-model="model" class="custom-model" aria-label="Custom model ID"
            placeholder="Enter a model ID" :disabled="!project || creating" spellcheck="false" autocomplete="off"
          />
        </label>

        <div class="actions">
          <button type="button" @click="emit('close')">Cancel</button>
          <button type="submit" class="primary" :disabled="!project || creating || (custom && !model.trim())">
            {{ creating ? 'Creating…' : 'Create conversation' }}
          </button>
        </div>
      </form>
    </div>
  </div>
</template>

<style scoped>
.backdrop { position: fixed; inset: 0; z-index: 90; background: rgba(5, 8, 14, 0.72); display: flex; align-items: center; justify-content: center; padding: 20px; }
.dialog { width: min(420px, 100%); display: flex; flex-direction: column; gap: 10px; box-shadow: 0 20px 50px rgba(0, 0, 0, 0.6); }
.dialog:focus { outline: none; }
.title { margin: 0; font-size: 16px; }
form { display: grid; gap: 10px; }
.field { display: flex; flex-direction: column; gap: 4px; font-size: 12px; color: var(--text-muted); }
.field select, .field input { width: 100%; }
.field .model-filter { font-size: 12px; }
.note { margin: 0; color: var(--text-muted); font-size: 12px; }
.path { margin: -4px 0 0; color: var(--text-muted); font-size: 11px; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.link { justify-self: start; border-color: transparent; background: transparent; color: var(--primary); padding: 2px 4px; font-size: 12px; }
.actions { display: flex; justify-content: flex-end; gap: 8px; margin-top: 4px; }
</style>
