<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { api, ApiError } from '../api'
import type { Instructions } from '../api.generated'
import { instructionsDraft } from '../instructions'
import type { Project } from '../types'

const props = defineProps<{ project: Project | null }>()
const emit = defineEmits<{ notify: [text: string, kind?: 'info' | 'error'] }>()

const saved = ref<Instructions | null>(null)
const maxBytes = ref(8192)
const text = ref('')
const loading = ref(false)
const saving = ref(false)
const loadError = ref('')
const versions = ref<Instructions[]>([])
const showHistory = ref(false)
let request = 0

const draft = computed(() => instructionsDraft(text.value, saved.value?.body ?? '', maxBytes.value))
const versionDate = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' })
function formatDate(value?: string) {
  const date = value ? new Date(value) : null
  return date && !Number.isNaN(date.getTime()) ? versionDate.format(date) : ''
}

async function load() {
  const projectId = props.project?.id
  const mine = ++request
  saved.value = null
  text.value = ''
  versions.value = []
  showHistory.value = false
  loadError.value = ''
  if (!projectId) return
  loading.value = true
  try {
    const res = await api.getInstructions(projectId)
    if (mine !== request) return
    saved.value = res.instructions
    maxBytes.value = res.max_bytes
    text.value = res.instructions.body
  } catch (err) {
    if (mine === request) loadError.value = (err as Error).message
  } finally {
    if (mine === request) loading.value = false
  }
}

watch(() => props.project?.id, load, { immediate: true })

async function save() {
  const projectId = props.project?.id
  if (!projectId || !saved.value || !draft.value.canSave || saving.value) return
  saving.value = true
  try {
    const res = await api.updateInstructions(projectId, { body: text.value, base_version: saved.value.version })
    if (props.project?.id !== projectId) return
    saved.value = res.instructions
    text.value = res.instructions.body
    if (showHistory.value) await loadHistory()
    emit('notify', res.instructions.body ? `Instructions saved as version ${res.instructions.version}.` : 'Instructions cleared.')
  } catch (err) {
    if (err instanceof ApiError && err.status === 409) {
      // Someone saved in the meantime. Keep this text, move the base forward, and let the user decide.
      const latest = await api.getInstructions(projectId).catch(() => null)
      if (latest && props.project?.id === projectId) saved.value = latest.instructions
      emit('notify', `Instructions were changed elsewhere (now version ${latest?.instructions.version ?? '?'}). Your text is kept: check it and save again to replace that version.`, 'error')
    } else {
      emit('notify', (err as Error).message, 'error')
    }
  } finally {
    saving.value = false
  }
}

async function loadHistory() {
  const projectId = props.project?.id
  if (!projectId) return
  try {
    const list = await api.listInstructionVersions(projectId)
    if (props.project?.id === projectId) versions.value = list
  } catch (err) {
    emit('notify', (err as Error).message, 'error')
  }
}

async function toggleHistory() {
  showHistory.value = !showHistory.value
  if (showHistory.value) await loadHistory()
}

function restore(v: Instructions) {
  text.value = v.body
  emit('notify', `Version ${v.version} is in the editor. Save to make it current.`)
}
</script>

<template>
  <section class="card instructions" aria-labelledby="instructions-heading">
    <div class="head-row">
      <div>
        <strong id="instructions-heading">Project instructions</strong>
        <span v-if="saved?.version" class="badge" style="margin-left: 8px">v{{ saved.version }}</span>
      </div>
      <button type="button" :disabled="!project || !saved?.version" :aria-expanded="showHistory" @click="toggleHistory">
        {{ showHistory ? 'Hide history' : 'History' }}
      </button>
    </div>
    <p class="muted intro">
      The goal, constraints and conventions every orchestrator and worker should follow. Unlike memory, they are not
      searched: they go into every agent's brief, ahead of memory, so keep them short.
    </p>
    <p v-if="loadError" class="muted" role="alert">Could not load instructions. {{ loadError }}
      <button type="button" @click="load">Retry</button>
    </p>
    <form v-else @submit.prevent="save">
      <textarea
        v-model="text" rows="7" :disabled="!project || loading" aria-label="Project instructions"
        :placeholder="loading ? 'Loading…' : 'e.g. Goal: ship v2 by March. Use British English. Never change the billing module without asking.'"
      />
      <div class="foot-row">
        <span class="muted counter" :class="{ over: draft.over }" aria-live="polite">{{ draft.counter }}</span>
        <div class="actions">
          <button type="button" :disabled="!draft.dirty || saving" @click="text = saved?.body ?? ''">Discard changes</button>
          <button type="submit" class="primary" :disabled="!draft.canSave || saving">{{ saving ? 'Saving…' : 'Save' }}</button>
        </div>
      </div>
    </form>
    <ol v-if="showHistory" class="history" aria-label="Instruction versions">
      <li v-for="v in versions" :key="v.version">
        <div class="history-head">
          <strong>v{{ v.version }}</strong>
          <time class="muted" :datetime="v.created_at">{{ formatDate(v.created_at) }}</time>
          <button v-if="v.version !== saved?.version" type="button" @click="restore(v)">Restore</button>
        </div>
        <div class="history-body">{{ v.body || '(cleared)' }}</div>
      </li>
    </ol>
  </section>
</template>

<style scoped>
.head-row, .foot-row, .history-head { display: flex; justify-content: space-between; align-items: center; gap: 10px; flex-wrap: wrap; }
.intro { margin: 6px 0 10px; }
textarea { width: 100%; resize: vertical; min-height: 120px; font-family: inherit; }
.foot-row { margin-top: 8px; }
.actions { display: flex; gap: 6px; }
.counter { font-size: 12px; font-variant-numeric: tabular-nums; }
.counter.over { color: var(--red); }
.history { list-style: none; margin: 12px 0 0; padding: 0; display: flex; flex-direction: column; gap: 8px; }
.history li { background: var(--bg); border: 1px solid var(--border); border-radius: 8px; padding: 8px 10px; }
.history-head { justify-content: flex-start; }
.history-head button { margin-left: auto; font-size: 12px; }
.history-body { white-space: pre-wrap; word-break: break-word; margin-top: 4px; font-size: 13px; }
</style>
