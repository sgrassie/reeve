<script setup lang="ts">
import { ref, watch } from 'vue'
import { agentName, readPreference, savePreference } from '../chat'
import { isProjectExpanded, nestForks, parseExpanded, pruneExpanded } from '../sidebarTree'
import { splitProjectChat } from '../projectChat'
import { sessionIndicator, type AttentionSnapshot } from '../attention'
import type { Project, Session } from '../types'
import AppIcon from './AppIcon.vue'

export interface SidebarTab { id: string; name: string; icon: string }

const props = defineProps<{
  tabs: SidebarTab[]
  activeTab: string
  pendingMerges: number
  projects: Project[]
  /** Conversations per project id, already latest first. Missing means not loaded yet. */
  conversations: Record<string, Session[]>
  /** Project ids whose last conversation-list request failed. */
  loadErrors: Record<string, boolean>
  activeProjectId: string | undefined
  activeSessionId: string | undefined
  creating: boolean
  canCreate: boolean
  attention?: AttentionSnapshot
}>()

const emit = defineEmits<{
  'select-tab': [tab: string]
  'new-conversation': []
  'new-project': []
  'create-in-project': [project: Project]
  'select-conversation': [session: Session]
  'open-project-chat': [project: Project]
  'retry-conversations': [project: Project]
}>()

const PREFERENCE = 'sidebar-expanded-projects'
const explicit = ref<Readonly<Record<string, boolean>>>(parseExpanded(readPreference<unknown>(PREFERENCE, {})))

function chatOf(project: Project): Session | undefined {
  return splitProjectChat(props.conversations[project.id] || []).chat
}

function workRows(project: Project) {
  return nestForks(splitProjectChat(props.conversations[project.id] || []).work)
}

function indicator(sessionId: string) {
  return sessionIndicator(props.attention?.sessions[sessionId])
}

function expanded(project: Project): boolean {
  return isProjectExpanded(explicit.value, project.id, props.activeProjectId)
}

function setExpanded(projectId: string, value: boolean) {
  explicit.value = { ...explicit.value, [projectId]: value }
  savePreference(PREFERENCE, explicit.value)
}

function toggle(project: Project) {
  setExpanded(project.id, !expanded(project))
}

// Forget choices for projects that were removed, once the project list is known.
watch(() => props.projects.map(p => p.id), ids => {
  const pruned = pruneExpanded(explicit.value, ids)
  if (pruned === explicit.value) return
  explicit.value = pruned
  savePreference(PREFERENCE, pruned)
}, { immediate: true })

// The open conversation is always visible: a new or newly opened one reveals its project,
// even when that project is already active and was collapsed by hand.
watch(() => [props.activeProjectId, props.activeSessionId], () => {
  const id = props.activeProjectId
  if (id && !isProjectExpanded(explicit.value, id, props.activeProjectId)) setExpanded(id, true)
})

function createIn(project: Project) {
  setExpanded(project.id, true)
  emit('create-in-project', project)
}
</script>

<template>
  <aside id="workspace-nav" class="sidebar" aria-label="Workspace navigation">
    <div class="navigation">
      <button type="button" :disabled="!canCreate || creating" @click="emit('new-conversation')">
        <AppIcon name="plus" :size="17" /><span>New conversation</span>
      </button>
      <nav class="navigation" aria-label="Views">
        <button
          v-for="tab in tabs" :key="tab.id" type="button" :class="{ active: activeTab === tab.id }"
          :aria-current="activeTab === tab.id ? 'page' : undefined" @click="emit('select-tab', tab.id)"
        >
          <AppIcon :name="tab.icon" :size="17" /><span>{{ tab.name }}</span>
          <span v-if="tab.id === 'worktrees' && pendingMerges" class="nav-count">{{ pendingMerges }}</span>
        </button>
      </nav>
    </div>

    <div class="navigation">
      <button type="button" @click="emit('new-project')">
        <AppIcon name="folder" :size="17" /><span>New project</span>
      </button>
    </div>

    <section class="projects" aria-labelledby="sidebar-projects-heading">
      <h2 id="sidebar-projects-heading" class="section-title">Projects</h2>
      <p v-if="!projects.length" class="empty">No projects yet.</p>
      <ul class="tree" role="list">
        <li v-for="project in projects" :key="project.id" class="project">
          <div class="project-row" :class="{ active: project.id === activeProjectId }">
            <button
              type="button" class="project-toggle" :title="project.root_path" :aria-expanded="expanded(project)"
              :aria-controls="`conversations-${project.id}`" @click="toggle(project)"
            >
              <AppIcon :name="expanded(project) ? 'down' : 'right'" :size="13" class="chevron" />
              <AppIcon name="folder" :size="16" class="folder" />
              <span class="project-name">{{ project.name }}</span>
              <span
                v-if="attention?.projects[project.id]?.needs_attention" class="attention-dot project-dot" role="img"
                aria-label="Needs attention" title="A conversation here needs attention"
              />
              <span v-if="project.id === activeProjectId" class="sr-only"> (current project)</span>
            </button>
            <button
              type="button" class="icon-button add" :disabled="creating"
              :title="`New conversation in ${project.name}`" :aria-label="`New conversation in ${project.name}`"
              @click="createIn(project)"
            >
              <AppIcon name="plus" :size="15" />
            </button>
          </div>
          <ul v-show="expanded(project)" :id="`conversations-${project.id}`" class="conversations" role="list" :aria-label="`Conversations in ${project.name}`">
            <li v-if="!conversations[project.id] && loadErrors[project.id]" class="empty">
              Could not load conversations.
              <button type="button" class="retry" @click="emit('retry-conversations', project)">Retry</button>
            </li>
            <li v-else-if="!conversations[project.id]" class="empty">Loading conversations…</li>
            <li v-if="conversations[project.id]">
              <button
                type="button" class="session-btn project-chat" :class="{ active: !!chatOf(project) && activeSessionId === chatOf(project)!.id }"
                :aria-current="chatOf(project) && activeSessionId === chatOf(project)!.id ? 'true' : undefined"
                title="Talk to the coordinator that routes work to this project's conversations"
                @click="emit('open-project-chat', project)"
              >
                <span class="session-title">Project chat</span>
                <span
                  v-if="chatOf(project) && indicator(chatOf(project)!.id)" class="state-dot" :data-state="indicator(chatOf(project)!.id)!.state" role="img"
                  :aria-label="indicator(chatOf(project)!.id)!.label" :title="indicator(chatOf(project)!.id)!.label"
                />
                <span class="session-agent">{{ chatOf(project) ? agentName(chatOf(project)!.orchestrator_agent) : 'Coordinator' }}</span>
              </button>
            </li>
            <li v-if="conversations[project.id] && !workRows(project).length" class="empty">No conversations yet.</li>
            <li v-for="{ session: s, depth } in workRows(project)" :key="s.id" :style="depth ? { paddingInlineStart: `${Math.min(depth, 3) * 12}px` } : undefined">
              <button
                type="button" class="session-btn" :class="{ active: activeSessionId === s.id, forked: depth > 0 }"
                :aria-current="activeSessionId === s.id ? 'true' : undefined" :title="s.title"
                @click="emit('select-conversation', s)"
              >
                <span class="session-title"><span v-if="depth" class="fork-mark" aria-hidden="true">↳ </span>{{ s.title }}</span>
                <span
                  v-if="indicator(s.id)" class="state-dot" :data-state="indicator(s.id)!.state" role="img"
                  :aria-label="indicator(s.id)!.label" :title="indicator(s.id)!.label"
                />
                <span class="session-agent">{{ agentName(s.orchestrator_agent) }}</span>
              </button>
            </li>
          </ul>
        </li>
      </ul>
    </section>
  </aside>
</template>

<style scoped>
.sidebar { display: flex; flex-direction: column; gap: 10px; padding: 10px; background: var(--bg-elev); border-right: 1px solid var(--border); overflow-y: auto; overflow-x: hidden; min-height: 0; overscroll-behavior: contain; }
.navigation { display: grid; gap: 2px; flex-shrink: 0; }
.navigation button, .session-btn, .project-toggle { width: 100%; background: transparent; border-color: transparent; text-align: left; }
.navigation button { display: flex; align-items: center; gap: 8px; color: var(--text-muted); padding: 7px 8px; font-size: 13px; }
.navigation button.active, .session-btn.active { color: var(--text); background: var(--primary-bg); border-color: transparent; }
/* The global button hover adds a border; these rows only get a background. */
.session-btn:not(.active):hover:not(:disabled), .project-toggle:hover:not(:disabled) { border-color: transparent; background: var(--bg-hover); }
.navigation button.active svg { color: var(--primary); }
.nav-count { margin-left: auto; color: var(--amber); font-size: 11px; }
.projects { flex-shrink: 0; min-width: 0; border-top: 1px solid var(--border); padding-top: 8px; }
.section-title { margin: 0; padding: 0 3px 4px; color: var(--text-muted); font-size: 12px; font-weight: 550; }
.tree, .conversations { list-style: none; margin: 0; padding: 0; grid-template-columns: minmax(0, 1fr); }
.tree { display: grid; gap: 2px; }
.conversations li { min-width: 0; }
.project { min-width: 0; }
.project-row { display: flex; align-items: center; border-radius: 6px; }
.project-toggle { min-width: 0; display: flex; align-items: center; gap: 6px; padding: 6px 6px; color: var(--text-muted); font-size: 13px; }
.project-row.active .project-toggle { color: var(--text); font-weight: 600; }
.project-row.active .folder { color: var(--primary); }
.project-name, .session-title, .session-agent { min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.add { flex-shrink: 0; min-width: 26px; min-height: 26px; opacity: 0; }
.project-row:hover .add, .project-row:focus-within .add, .project-row.active .add, .add:focus-visible { opacity: 1; }
@media (hover: none) { .add { opacity: 1; } }
/* Last, and as specific as the reveal rules, so a disabled button stays dimmed on hover and focus. */
.project-row .add:disabled { opacity: 0.5; }
.conversations { display: grid; gap: 1px; margin: 1px 0 4px 13px; padding-left: 7px; border-left: 1px solid var(--border); }
.session-btn { min-width: 0; display: grid; grid-template-columns: minmax(0, 1fr) auto; column-gap: 8px; gap: 0; color: var(--text-muted); padding: 5px 8px; }
.session-btn .session-agent { grid-column: 1; }
.attention-dot { flex-shrink: 0; width: 8px; height: 8px; border-radius: 50%; background: var(--amber); }
/* Session state markers: amber needs you, green waits for review, a pulsing
   primary dot is working, a hollow ring is resolved. */
.state-dot { grid-column: 2; grid-row: 1 / span 2; align-self: center; flex-shrink: 0; width: 8px; height: 8px; border-radius: 50%; box-sizing: border-box; }
.state-dot[data-state=waiting_on_you] { background: var(--amber); }
.state-dot[data-state=ready_for_review] { background: var(--green); }
.state-dot[data-state=working] { background: var(--primary); animation: state-pulse 1.4s ease-in-out infinite; }
.state-dot[data-state=resolved] { border: 1.5px solid var(--text-muted); }
.state-dot[data-state=snoozed] { border: 1.5px dashed var(--text-muted); }
@keyframes state-pulse { 50% { opacity: 0.35; } }
@media (prefers-reduced-motion: reduce) { .state-dot[data-state=working] { animation: none; } }
.project-dot { margin-left: auto; }
.session-title { font-size: 13px; }
.fork-mark { color: var(--text-muted); }
.project-chat .session-title { font-weight: 600; }
.session-agent { color: var(--text-muted); font-size: 11px; }
.empty { margin: 0; padding: 3px 8px; color: var(--text-muted); font-size: 12px; }
.retry { margin-left: 4px; padding: 1px 7px; font-size: 11px; }
.sr-only { position: absolute; width: 1px; height: 1px; overflow: hidden; clip-path: inset(50%); white-space: nowrap; }
@media (max-width: 760px) {
  .sidebar { position: absolute; inset: 0 auto 0 0; z-index: 16; width: min(255px, 88vw); box-shadow: 8px 0 24px #0003; }
}
</style>
