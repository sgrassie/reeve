<script setup lang="ts">
import { computed, nextTick, ref, watch } from 'vue'
import { modelName } from '../chat'
import { filterModelChoices, groupModelChoices, modelOptionLabel, showModelFilter } from '../modelChoices'

const props = withDefaults(defineProps<{
  id: string
  label?: string
  modelValue: string
  choices: string[]
  defaultModel?: string
  disabled?: boolean
  custom: boolean
}>(), { label: 'CLI model', defaultModel: '', disabled: false })

const emit = defineEmits<{
  'update:modelValue': [value: string]
  'update:custom': [value: boolean]
}>()

const filter = ref('')
const customInput = ref<HTMLInputElement>()
const filtered = computed(() => filterModelChoices(props.choices, filter.value, props.modelValue))
const groups = computed(() => groupModelChoices(filtered.value))
const selectValue = computed(() => props.custom
  ? 'custom'
  : props.modelValue ? `model:${props.modelValue}` : '')

function onSelect(ev: Event) {
  const value = (ev.target as HTMLSelectElement).value
  if (value === 'custom') {
    emit('update:custom', true)
    emit('update:modelValue', '')
    void nextTick(() => customInput.value?.focus())
    return
  }
  emit('update:custom', false)
  emit('update:modelValue', value.startsWith('model:') ? value.slice('model:'.length) : '')
}

watch(() => props.custom, async custom => {
  if (custom) {
    await nextTick()
    customInput.value?.focus()
  }
})
</script>

<template>
  <label :for="id">{{ label }}</label>
  <input
    v-if="showModelFilter(choices.length)" v-model="filter" class="model-filter" type="search"
    aria-label="Filter models" placeholder="Filter models…" :disabled="disabled"
    autocomplete="off" spellcheck="false"
  />
  <select :id="id" :value="selectValue" :disabled="disabled" @change="onSelect">
    <option value="">{{ defaultModel ? 'Default (' + modelName(defaultModel) + ')' : 'CLI default' }}</option>
    <optgroup v-for="group in groups" :key="group.label" :label="group.label">
      <option v-for="choice in group.choices" :key="choice" :value="'model:' + choice">
        {{ modelOptionLabel(choice, modelName) }}
      </option>
    </optgroup>
    <option v-if="filter && !filtered.length" value="" disabled>No matching models</option>
    <option value="custom">Custom model ID…</option>
  </select>
  <input
    v-if="custom" ref="customInput" :value="modelValue" aria-label="Custom model ID"
    placeholder="Enter a model ID" :disabled="disabled" required spellcheck="false" autocomplete="off"
    @input="emit('update:modelValue', ($event.target as HTMLInputElement).value)"
  />
</template>

<style scoped>
label { color: var(--text-muted); font-size: 12px; }
.model-filter, select, input { width: 100%; }
.model-filter { margin-bottom: -2px; }
</style>
