<script setup lang="ts">
import { ref, watch } from 'vue'
import { api } from '../api'
import { askConfirm } from '../composables/useConfirm'
import InstructionsCard from './InstructionsCard.vue'
import type { MemoryEntry, Project } from '../types'

const props = defineProps<{
  project: Project | null
  entries: MemoryEntry[]
}>()

const emit = defineEmits<{
  refresh: []
  notify: [text: string, kind?: 'info' | 'error']
}>()

const query = ref('')
const statusFilter = ref('')
const filtered = ref<MemoryEntry[]>(props.entries)

const topicKey = ref('')
const kind = ref('decision')
const content = ref('')
const tagsText = ref('')
const saving = ref(false)
const pendingIds = ref(new Set<string>())
let searchRequest = 0

watch(
  () => props.project?.id,
  () => {
    searchRequest++
    query.value = ''
    statusFilter.value = ''
    filtered.value = props.entries
    pendingIds.value = new Set()
  },
)

watch(
  () => props.entries,
  (val) => {
    if (!query.value.trim() && !statusFilter.value) {
      filtered.value = val
    }
  },
)

async function runSearch() {
  const projectId = props.project?.id
  if (!projectId) return
  const req = ++searchRequest
  try {
    const res = await api.listMemory(projectId, query.value, statusFilter.value)
    if (req !== searchRequest || props.project?.id !== projectId) return
    filtered.value = res
  } catch (err) {
    if (req !== searchRequest || props.project?.id !== projectId) return
    emit('notify', (err as Error).message, 'error')
  }
}

async function addMemory() {
  if (!props.project || !topicKey.value.trim() || !content.value.trim()) return
  saving.value = true
  try {
    const tags = tagsText.value
      .split(',')
      .map((s) => s.trim())
      .filter(Boolean)
    await api.putMemory({
      project_id: props.project.id,
      topic_key: topicKey.value.trim(),
      kind: kind.value,
      content: content.value.trim(),
      tags,
    })
    topicKey.value = ''
    content.value = ''
    tagsText.value = ''
    emit('notify', 'Saved canonical project memory')
    emit('refresh')
    if (query.value.trim() || statusFilter.value) {
      await runSearch()
    }
  } catch (err) {
    emit('notify', (err as Error).message, 'error')
  } finally {
    saving.value = false
  }
}

async function setStatus(id: string, status: 'canonical' | 'archived') {
  if (pendingIds.value.has(id)) return
  const projectId = props.project?.id
  if (status === 'archived') {
    const entry = filtered.value.find((e) => e.id === id)
    const { confirmed } = await askConfirm({
      title: 'Archive memory entry?',
      message: `Archive "${entry?.topic_key || id}". Archived entries are excluded from searches and worker Project Briefs.`,
      confirmLabel: 'Archive',
      danger: true,
    })
    if (!confirmed || props.project?.id !== projectId) return
  }
  pendingIds.value = new Set(pendingIds.value).add(id)
  try {
    await api.promoteMemory(id, status)
    emit('notify', `Memory ${id} -> ${status}`)
    emit('refresh')
    if (query.value.trim() || statusFilter.value) {
      await runSearch()
    }
  } catch (err) {
    emit('notify', (err as Error).message, 'error')
  } finally {
    const next = new Set(pendingIds.value)
    next.delete(id)
    pendingIds.value = next
  }
}
</script>

<template>
  <div class="mem-grid">
    <InstructionsCard class="span-all" :project="project" @notify="(text, kind) => emit('notify', text, kind)" />
    <section class="card">
      <div class="head-row">
        <strong>Shared Project Memory (FTS5)</strong>
        <div class="search-row">
          <input v-model="query" placeholder="Search memory…" aria-label="Search memory" @keyup.enter="runSearch" />
          <select v-model="statusFilter" aria-label="Status filter" @change="runSearch">
            <option value="">Active (canonical + draft)</option>
            <option value="canonical">Canonical only</option>
            <option value="draft">Drafts only</option>
          </select>
          <button @click="runSearch">Search</button>
        </div>
      </div>

      <div v-if="filtered.length === 0" class="muted">No memory entries found.</div>
      <div v-else class="mem-list">
        <div v-for="e in filtered" :key="e.id" class="mem-item">
          <div class="mem-head">
            <div>
              <span class="badge" :class="e.status === 'canonical' ? 'green' : 'amber'">{{ e.status }}</span>
              <span class="badge" style="margin-left: 6px">{{ e.kind }}</span>
              <strong class="mono" style="margin-left: 8px">{{ e.topic_key }}</strong>
            </div>
            <div class="mem-actions">
              <span class="muted mono" style="font-size: 12px">by {{ e.author_agent }}</span>
              <button v-if="e.status === 'draft'" class="success" :disabled="pendingIds.has(e.id)" @click="setStatus(e.id, 'canonical')">
                Promote
              </button>
              <button class="danger" :disabled="pendingIds.has(e.id)" @click="setStatus(e.id, 'archived')">Archive</button>
            </div>
          </div>
          <div class="mem-content">{{ e.content }}</div>
        </div>
      </div>
    </section>

    <section class="card">
      <strong>Add Canonical Memory</strong>
      <p class="muted" style="margin: 6px 0 12px">
        User-authored entries are saved directly as <span class="mono">canonical</span> and included in worker Project Briefs.
      </p>
      <form class="add-form" @submit.prevent="addMemory">
        <label>
          Topic key
          <input v-model="topicKey" placeholder="e.g. arch/auth-middleware" required />
        </label>
        <label>
          Kind
          <select v-model="kind">
            <option value="decision">decision</option>
            <option value="fact">fact</option>
            <option value="pitfall">pitfall</option>
            <option value="todo">todo</option>
          </select>
        </label>
        <label>
          Content
          <textarea v-model="content" rows="4" placeholder="Concise architectural fact or rule…" required />
        </label>
        <label>
          Tags (comma-separated)
          <input v-model="tagsText" placeholder="auth, backend" />
        </label>
        <button type="submit" class="primary" :disabled="saving || !project">
          {{ saving ? 'Saving…' : 'Save Canonical Entry' }}
        </button>
      </form>
    </section>
  </div>
</template>

<style scoped>
.mem-grid {
  display: grid;
  grid-template-columns: minmax(0, 1.5fr) 360px;
  gap: 14px;
}
.span-all {
  grid-column: 1 / -1;
}
.head-row {
  display: flex;
  justify-content: space-between;
  align-items: center;
  gap: 12px;
  margin-bottom: 12px;
  flex-wrap: wrap;
}
.search-row {
  display: flex;
  flex-wrap: wrap;
  gap: 6px;
}
.mem-list {
  display: flex;
  flex-direction: column;
  gap: 10px;
}
.mem-item {
  background: var(--bg);
  border: 1px solid var(--border);
  border-radius: 8px;
  padding: 10px 12px;
}
.mem-head {
  display: flex;
  flex-wrap: wrap;
  justify-content: space-between;
  align-items: center;
  gap: 8px;
  margin-bottom: 6px;
}
.mem-actions {
  display: flex;
  align-items: center;
  gap: 6px;
}
.mem-content {
  white-space: pre-wrap;
  word-break: break-word;
}
.add-form {
  display: flex;
  flex-direction: column;
  gap: 10px;
}
.add-form label {
  display: flex;
  flex-direction: column;
  gap: 4px;
  font-size: 12px;
  color: var(--text-muted);
}
@media (max-width: 900px) {
  .mem-grid {
    grid-template-columns: minmax(0, 1fr);
  }
}
</style>
