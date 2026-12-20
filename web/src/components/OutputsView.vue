<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { api } from '../api'
import type { Output } from '../api.generated'
import { formatBytes, outputRow } from '../outputs'
import type { Project } from '../types'
import { askConfirm } from '../composables/useConfirm'

const props = defineProps<{ project: Project | null; refreshKey?: number }>()
const emit = defineEmits<{ notify: [text: string, kind?: 'info' | 'error'] }>()

const list = ref<Output[]>([])
const dir = ref('')
const maxBytes = ref(0)
const loading = ref(false)
const loadError = ref('')
const uploading = ref(false)
const fileInput = ref<HTMLInputElement>()
let request = 0

const rows = computed(() => list.value.map(outputRow))
const updated = new Intl.DateTimeFormat(undefined, { dateStyle: 'medium', timeStyle: 'short' })
function formatDate(value: string) {
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? '' : updated.format(date)
}

async function load() {
  const projectId = props.project?.id
  const mine = ++request
  loadError.value = ''
  if (!projectId) {
    list.value = []
    dir.value = ''
    return
  }
  loading.value = true
  try {
    const res = await api.listOutputs(projectId)
    if (mine !== request) return
    list.value = res.outputs
    dir.value = res.dir
    maxBytes.value = res.max_file_bytes
  } catch (err) {
    if (mine === request) loadError.value = (err as Error).message
  } finally {
    if (mine === request) loading.value = false
  }
}

watch(() => [props.project?.id, props.refreshKey], load, { immediate: true })

function toBase64(buf: ArrayBuffer): string {
  const bytes = new Uint8Array(buf)
  let binary = ''
  for (let i = 0; i < bytes.length; i += 0x8000) binary += String.fromCharCode(...bytes.subarray(i, i + 0x8000))
  return btoa(binary)
}

async function upload(event: Event) {
  const input = event.target as HTMLInputElement
  const file = input.files?.[0]
  input.value = ''
  const projectId = props.project?.id
  if (!file || !projectId) return
  if (maxBytes.value && file.size > maxBytes.value) {
    emit('notify', `${file.name} is ${formatBytes(file.size)}; outputs are limited to ${formatBytes(maxBytes.value)}.`, 'error')
    return
  }
  // Keep the name within what the daemon accepts.
  const name = file.name.replace(/[^A-Za-z0-9._-]+/g, '-').replace(/^[.]+/, '') || 'upload'
  uploading.value = true
  try {
    const saved = await api.uploadOutput(projectId, name, toBase64(await file.arrayBuffer()))
    emit('notify', `Saved ${saved.path} to the project's outputs.`)
    await load()
  } catch (err) {
    emit('notify', (err as Error).message, 'error')
  } finally {
    uploading.value = false
  }
}

async function remove(o: Output) {
  const { confirmed } = await askConfirm({
    title: 'Delete output?',
    message: `Delete ${o.path} from the project's outputs? This removes the file from the daemon's machine.`,
    confirmLabel: 'Delete',
    cancelLabel: 'Keep',
  })
  if (!confirmed) return
  try {
    await api.deleteOutput(o.project_id, o.path)
    emit('notify', `Deleted ${o.path}.`)
    await load()
  } catch (err) {
    emit('notify', (err as Error).message, 'error')
  }
}
</script>

<template>
  <section class="card outputs">
    <div class="head-row">
      <div>
        <strong>Outputs</strong>
        <p class="muted hint">Reports, charts and other deliverables that agents save with <code>files_put</code>, kept outside the repository.</p>
      </div>
      <div class="actions">
        <button type="button" :disabled="!project || uploading" @click="fileInput?.click()">{{ uploading ? 'Uploading…' : 'Add file' }}</button>
        <button type="button" :disabled="!project || loading" @click="load">Refresh</button>
        <input ref="fileInput" type="file" hidden @change="upload" />
      </div>
    </div>

    <div v-if="!project" class="muted">Open a project to see its outputs.</div>
    <div v-else-if="loadError" class="muted" role="alert">{{ loadError }}</div>
    <div v-else-if="!loading && rows.length === 0" class="muted">No outputs yet. Ask an agent for a report and it will appear here.</div>
    <table v-else class="output-table">
      <thead>
        <tr><th>File</th><th>Size</th><th>Saved by</th><th>Updated</th><th><span class="sr-only">Actions</span></th></tr>
      </thead>
      <tbody>
        <tr v-for="row in rows" :key="row.output.id">
          <td>
            <a :href="row.href" :download="row.name" class="mono">{{ row.name }}</a>
            <span v-if="row.folder" class="muted folder">{{ row.folder }}/</span>
          </td>
          <td class="mono">{{ row.size }}</td>
          <td>{{ row.by }}</td>
          <td>{{ formatDate(row.output.updated_at) }}</td>
          <td class="row-actions">
            <a :href="row.href" :download="row.name" class="button-link">Download</a>
            <button type="button" class="danger-link" :aria-label="`Delete ${row.output.path}`" @click="remove(row.output)">Delete</button>
          </td>
        </tr>
      </tbody>
    </table>
    <p v-if="dir" class="muted folder-path">Folder on the daemon's machine: <span class="mono">{{ dir }}</span></p>
  </section>
</template>

<style scoped>
.head-row { display: flex; justify-content: space-between; align-items: flex-start; gap: 12px; margin-bottom: 12px; }
.hint { margin: 4px 0 0; font-size: 13px; }
.actions { display: flex; gap: 8px; }
.output-table { width: 100%; border-collapse: collapse; font-size: 13.5px; }
.output-table th { text-align: left; font-weight: 600; color: var(--text-muted); padding: 6px 8px; border-bottom: 1px solid var(--border); }
.output-table td { padding: 8px; border-bottom: 1px solid var(--border); vertical-align: middle; }
.folder { margin-left: 8px; font-size: 12px; }
.row-actions { text-align: right; white-space: nowrap; }
.button-link { margin-right: 10px; }
.danger-link { background: none; border: none; color: var(--red, #f87171); cursor: pointer; padding: 0; font: inherit; }
.folder-path { margin: 12px 0 0; font-size: 12.5px; }
.sr-only { position: absolute; width: 1px; height: 1px; overflow: hidden; clip: rect(0 0 0 0); }
</style>
