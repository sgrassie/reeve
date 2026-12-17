<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { agentName, modelName, readPreference, savePreference } from '../chat'
import type { AgentHealth, Session } from '../types'
import AppIcon from './AppIcon.vue'

const props = defineProps<{ session: Session | null; agents: AgentHealth[]; disabled: boolean; switching: boolean }>()
const emit = defineEmits<{ change: [agent: string, model: string] }>()
const open = ref(false)
const agent = ref('')
const model = ref('')
const custom = ref(false)
const root = ref<HTMLElement>()
const trigger = ref<HTMLButtonElement>()
const agentSelect = ref<HTMLSelectElement>()
const customInput = ref<HTMLInputElement>()
const remembered = readPreference<Record<string, string>>('orchestrator-models', {}) || {}
const currentAgent = computed(() => props.agents.find(a => a.agent_id === props.session?.orchestrator_agent))
const currentModel = computed(() => props.session?.orchestrator_model || currentAgent.value?.default_model || '')
const agentChoices = computed(() => {
  const choices = [...props.agents].sort((a, b) => agentName(a.agent_id).localeCompare(agentName(b.agent_id)))
  const current = props.session?.orchestrator_agent
  if (current && !choices.some(a => a.agent_id === current)) {
    choices.push({ agent_id: current, installed: false, binary: '', pool: '' })
  }
  return choices
})
const selected = computed(() => agentChoices.value.find(a => a.agent_id === agent.value))
const choices = computed(() => selected.value?.model_choices || [])

function selectModel(value: string) {
  model.value = value
  custom.value = value !== '' && !choices.value.includes(value)
}

function selectAgent(value: string) {
  agent.value = value
  selectModel(value === props.session?.orchestrator_agent
    ? props.session?.orchestrator_model || ''
    : remembered[value] || '')
}

async function toggle() {
  if (open.value) {
    close()
    return
  }
  if (!props.session) return
  selectAgent(props.session.orchestrator_agent)
  open.value = true
  await nextTick()
  agentSelect.value?.focus()
}

function close(restoreFocus = false) {
  open.value = false
  if (restoreFocus) trigger.value?.focus()
}

async function onModelChange(ev: Event) {
  const value = (ev.target as HTMLSelectElement).value
  if (value !== 'custom') {
    selectModel(value.startsWith('model:') ? value.slice('model:'.length) : '')
    return
  }
  model.value = ''
  custom.value = true
  await nextTick()
  customInput.value?.focus()
}

function apply() {
  const value = model.value.trim()
  if (!agent.value || (custom.value && !value)) return
  if (props.session?.orchestrator_agent === agent.value && (props.session?.orchestrator_model || '') === value) {
    close(true)
    return
  }
  emit('change', agent.value, value)
}

function outsideClick(ev: PointerEvent) {
  if (open.value && !root.value?.contains(ev.target as Node)) close()
}
watch(() => props.session?.id, () => close())
watch(() => props.switching, (pending, wasPending) => {
  if (pending || !wasPending) return
  if (props.session?.orchestrator_agent !== agent.value || (props.session?.orchestrator_model || '') !== model.value.trim()) return
  remembered[agent.value] = model.value.trim()
  savePreference('orchestrator-models', remembered)
  close(open.value)
})
onMounted(() => document.addEventListener('pointerdown', outsideClick))
onBeforeUnmount(() => document.removeEventListener('pointerdown', outsideClick))
</script>

<template>
  <div ref="root" class="picker" @keydown.esc.stop="close(true)">
    <button
      ref="trigger" class="picker-trigger" type="button" :disabled="disabled || switching || !session"
      :title="currentModel || 'Orchestrator and model'" aria-label="Orchestrator and model"
      :aria-expanded="open" aria-controls="orchestrator-options" @click="toggle"
    >
      <AppIcon name="terminal" :size="16" />
      <strong>{{ session ? agentName(session.orchestrator_agent) : 'Orchestrator' }}</strong>
      <span class="picker-model">{{ currentModel ? modelName(currentModel) : 'CLI default' }}</span>
      <AppIcon name="down" :size="13" />
    </button>
    <form
      v-if="open" id="orchestrator-options" class="picker-menu"
      aria-label="Orchestrator and model settings" @submit.prevent="apply"
    >
      <label for="orchestrator-agent">Orchestrator</label>
      <select id="orchestrator-agent" ref="agentSelect" :value="agent" :disabled="switching" @change="selectAgent(($event.target as HTMLSelectElement).value)">
        <option v-for="choice in agentChoices" :key="choice.agent_id" :value="choice.agent_id" :disabled="!choice.installed && choice.agent_id !== session?.orchestrator_agent">
          {{ agentName(choice.agent_id) }}{{ choice.installed ? '' : ' (not installed)' }}
        </option>
      </select>
      <label for="orchestrator-model">CLI model</label>
      <select id="orchestrator-model" :value="custom ? 'custom' : model ? 'model:' + model : ''" :disabled="switching" @change="onModelChange">
        <option value="">{{ selected?.default_model ? 'Default (' + modelName(selected.default_model) + ')' : 'CLI default' }}</option>
        <option v-for="choice in choices" :key="choice" :value="'model:' + choice">
          {{ modelName(choice) === choice ? choice : modelName(choice) + ' (' + choice + ')' }}
        </option>
        <option value="custom">Custom model ID…</option>
      </select>
      <input
        v-if="custom" ref="customInput" v-model="model" aria-label="Custom model ID" placeholder="Enter a model ID"
        :disabled="switching" required spellcheck="false"
      />
      <button class="primary" type="submit" :disabled="switching || disabled || (custom && !model.trim())">
        {{ switching ? 'Applying…' : 'Apply' }}
      </button>
    </form>
  </div>
</template>

<style scoped>
.picker { position: relative; min-width: 0; }
.picker-trigger {
  display: flex;
  align-items: center;
  gap: 6px;
  border-color: transparent;
  background: transparent;
  padding: 6px 8px;
  max-width: 100%;
  text-align: left;
  font-size: 12px;
}
.picker-trigger svg:first-child { color: var(--primary); }
.picker-trigger strong { font-weight: 650; white-space: nowrap; }
.picker-model { color: var(--text-muted); overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.picker-menu {
  position: absolute;
  bottom: calc(100% + 14px);
  left: 0;
  z-index: 5;
  display: grid;
  gap: 7px;
  width: min(335px, calc(100vw - 44px));
  background: var(--bg-elev);
  border: 1px solid var(--border-strong);
  border-radius: 10px;
  box-shadow: 0 12px 30px #0006;
  padding: 14px;
}
.picker-menu label { color: var(--text-muted); font-size: 12px; }
.picker-menu input, .picker-menu select { width: 100%; }
.picker-menu button { justify-self: end; margin-top: 4px; }
</style>
