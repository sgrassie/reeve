<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { api } from '../api'
import { focusNavigationToggle, useModalFocus } from '../composables/useModalFocus'
import type { BrowseEntry, Project } from '../types'

const props = defineProps<{
  initialPath?: string
  defaultOrchestrator: string
  existingPaths: string[]
}>()

const emit = defineEmits<{
  close: []
  added: [project: Project]
  notify: [text: string, kind?: 'info' | 'error']
}>()

const currentPath = ref('')
const pathInput = ref('')
const parentPath = ref('')
const homePath = ref('')
const isGitRepo = ref(false)
const showHidden = ref(false)
const filterText = ref('')
const entries = ref<BrowseEntry[]>([])
const loading = ref(false)
const adding = ref(false)
const errorMsg = ref('')

const existingSet = computed(() => new Set(props.existingPaths))

const breadcrumbs = computed(() => {
  if (!currentPath.value) return []
  const parts = currentPath.value.split('/').filter(Boolean)
  const crumbs: Array<{ label: string; path: string }> = [{ label: '/', path: '/' }]
  let acc = ''
  for (const part of parts) {
    acc += '/' + part
    crumbs.push({ label: part, path: acc })
  }
  return crumbs
})

const filteredEntries = computed(() => {
  const q = filterText.value.trim().toLowerCase()
  if (!q) return entries.value
  return entries.value.filter((e) => e.name.toLowerCase().includes(q))
})

let loadRequest = 0
let unmounted = false

onBeforeUnmount(() => {
  unmounted = true
})

async function loadDir(dir = '') {
  const req = ++loadRequest
  loading.value = true
  errorMsg.value = ''
  try {
    const res = await api.browseFS(dir, showHidden.value)
    if (unmounted || req !== loadRequest) return
    currentPath.value = res.path
    pathInput.value = res.path
    parentPath.value = res.parent
    homePath.value = res.home
    isGitRepo.value = res.is_git_repo
    entries.value = res.entries || []
    filterText.value = ''
  } catch (err) {
    if (unmounted || req !== loadRequest) return
    errorMsg.value = (err as Error).message
  } finally {
    if (!unmounted && req === loadRequest) loading.value = false
  }
}

async function addFolder(dirPath: string) {
  adding.value = true
  errorMsg.value = ''
  try {
    const { project } = await api.addProject(dirPath, props.defaultOrchestrator)
    if (unmounted) return
    emit('added', project)
  } catch (err) {
    if (unmounted) return
    errorMsg.value = (err as Error).message
    emit('notify', (err as Error).message, 'error')
  } finally {
    if (!unmounted) adding.value = false
  }
}

const dialogEl = ref<HTMLElement | null>(null)
const pathInputEl = ref<HTMLInputElement | null>(null)
// Initial focus on the path field; Escape closes; Tab stays inside the dialog.
useModalFocus(dialogEl, () => emit('close'), pathInputEl, focusNavigationToggle)

onMounted(() => {
  void loadDir(props.initialPath || '')
})
</script>

<template>
  <div class="backdrop" @click.self="emit('close')">
    <div
      ref="dialogEl"
      class="modal card"
      role="dialog"
      aria-modal="true"
      aria-labelledby="project-browser-title"
      tabindex="-1"
    >
      <div class="modal-head">
        <div>
          <strong id="project-browser-title">Add Project</strong>
          <div class="muted" style="font-size: 12px">
            Browse to any git repository folder on this machine.
          </div>
        </div>
        <button type="button" aria-label="Close" title="Close" @click="emit('close')">✕</button>
      </div>

      <form class="path-bar" @submit.prevent="loadDir(pathInput)">
        <button type="button" :disabled="!parentPath || loading" title="Parent folder" aria-label="Parent folder" @click="loadDir(parentPath)">
          ↑ Up
        </button>
        <button type="button" :disabled="!homePath || loading" title="Home folder" aria-label="Home folder" @click="loadDir(homePath)">
          ~
        </button>
        <input
          ref="pathInputEl"
          v-model="pathInput"
          class="mono path-input"
          aria-label="Folder path"
          placeholder="/Users/..."
        />
        <button type="submit" :disabled="loading">Go</button>
      </form>

      <div class="crumbs-row">
        <div class="crumbs mono">
          <template v-for="(c, idx) in breadcrumbs" :key="c.path">
            <span v-if="idx > 1" class="muted">/</span>
            <button type="button" class="crumb-btn" @click="loadDir(c.path)">{{ c.label }}</button>
          </template>
        </div>
        <label class="hidden-toggle muted">
          <input v-model="showHidden" type="checkbox" @change="loadDir(currentPath)" />
          Hidden
        </label>
      </div>

      <input
        v-model="filterText"
        class="filter-input"
        aria-label="Filter folders"
        placeholder="Filter folders in current directory…"
      />

      <div v-if="errorMsg" class="err-box" role="alert">{{ errorMsg }}</div>

      <div class="dir-list">
        <div v-if="loading" class="muted pad">Loading folders…</div>
        <div v-else-if="filteredEntries.length === 0" class="muted pad">No subdirectories found.</div>
        <div
          v-for="entry in filteredEntries"
          :key="entry.path"
          class="dir-row"
        >
          <button type="button" class="dir-open" @click="loadDir(entry.path)">
            <span class="folder-icon" aria-hidden="true">{{ entry.is_git_repo ? '⎇' : '▸' }}</span>
            <span class="mono dir-name">{{ entry.name }}</span>
            <span v-if="entry.is_git_repo" class="badge green">git</span>
            <span v-if="existingSet.has(entry.path)" class="badge">added</span>
          </button>
          <button
            v-if="entry.is_git_repo"
            type="button"
            class="select-btn"
            :class="{ primary: !existingSet.has(entry.path) }"
            :disabled="adding"
            @click="addFolder(entry.path)"
          >
            {{ existingSet.has(entry.path) ? 'Open' : 'Add' }}
          </button>
        </div>
      </div>

      <div class="modal-foot">
        <div class="foot-status">
          <span v-if="isGitRepo" class="badge green">Current folder is a git repo</span>
          <span v-else class="muted" style="font-size: 12px">
            Open a folder with a <span class="mono">.git</span> directory to add it.
          </span>
        </div>
        <div class="foot-actions">
          <button type="button" @click="emit('close')">Cancel</button>
          <button
            type="button"
            class="primary"
            :disabled="!isGitRepo || adding"
            @click="addFolder(currentPath)"
          >
            {{ adding ? 'Adding…' : 'Add Current Folder' }}
          </button>
        </div>
      </div>
    </div>
  </div>
</template>

<style scoped>
.backdrop {
  position: fixed;
  inset: 0;
  z-index: 80;
  background: rgba(5, 8, 14, 0.72);
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 20px;
}
.modal:focus {
  outline: none;
}
.modal {
  width: min(680px, 100%);
  max-height: 82vh;
  display: flex;
  flex-direction: column;
  gap: 10px;
  box-shadow: 0 20px 50px rgba(0, 0, 0, 0.6);
}
.modal-head {
  display: flex;
  justify-content: space-between;
  align-items: flex-start;
  gap: 12px;
}
.path-bar {
  display: flex;
  gap: 6px;
}
.path-input {
  flex: 1;
  font-size: 12.5px;
}
.crumbs-row {
  display: flex;
  justify-content: space-between;
  align-items: center;
  gap: 10px;
}
.crumbs {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 2px;
  font-size: 12px;
}
.crumb-btn {
  border: none;
  background: transparent;
  padding: 2px 4px;
  color: var(--accent);
}
.crumb-btn:hover {
  background: var(--bg-hover);
}
.hidden-toggle {
  display: inline-flex;
  align-items: center;
  gap: 5px;
  font-size: 12px;
  cursor: pointer;
  white-space: nowrap;
}
.filter-input {
  width: 100%;
  font-size: 12.5px;
}
.err-box {
  color: var(--red);
  background: var(--red-bg);
  border: 1px solid rgba(248, 113, 113, 0.4);
  border-radius: 6px;
  padding: 7px 10px;
  font-size: 12.5px;
}
.dir-list {
  flex: 1;
  min-height: 220px;
  max-height: 360px;
  overflow-y: auto;
  border: 1px solid var(--border);
  border-radius: 8px;
  background: var(--bg);
  padding: 6px;
  display: flex;
  flex-direction: column;
  gap: 4px;
}
.pad {
  padding: 12px;
}
.dir-row {
  display: flex;
  align-items: center;
  gap: 6px;
}
.dir-open {
  flex: 1;
  min-width: 0;
  display: flex;
  align-items: center;
  gap: 8px;
  text-align: left;
  border-color: transparent;
  background: transparent;
  padding: 6px 8px;
}
.dir-open:hover {
  background: var(--bg-hover);
  border-color: var(--border);
}
.folder-icon {
  color: var(--text-muted);
  width: 14px;
  text-align: center;
}
.dir-name {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}
.select-btn {
  padding: 4px 10px;
  font-size: 12px;
  flex-shrink: 0;
}
.modal-foot {
  display: flex;
  justify-content: space-between;
  align-items: center;
  gap: 10px;
  padding-top: 8px;
  border-top: 1px solid var(--border);
}
.foot-actions {
  display: flex;
  gap: 8px;
}
@media (max-width: 600px) {
  .modal-foot {
    flex-direction: column;
    align-items: stretch;
  }
  .foot-actions {
    justify-content: flex-end;
  }
  .modal {
    max-height: 92vh;
  }
}
</style>
