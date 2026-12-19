<script setup lang="ts">
import { agentName, delegationLabel, isRunning, thinkingMeta, type ChatPart } from '../chat'
import AppIcon from './AppIcon.vue'
import ChatText from './ChatText.vue'

defineProps<{ part: ChatPart }>()
</script>

<template>
  <ChatText v-if="part.kind === 'text'" :text="part.text" />
  <details v-else-if="part.kind === 'thinking'" class="thinking" :class="{ active: part.active }">
    <summary>
      <AppIcon class="activity-arrow" name="right" :size="13" />
      <span v-if="part.active" class="thinking-dot" aria-hidden="true" />
      <span class="thinking-title" role="status">{{ part.active ? 'Thinking…' : 'Thought' }}</span>
      <span v-if="thinkingMeta(part)" class="thinking-meta">· {{ thinkingMeta(part) }}</span>
    </summary>
    <div class="thinking-body">
      <template v-for="item in part.items" :key="item.id">
        <ChatText v-if="item.kind === 'thought'" class="thought-text" :text="item.text" />
        <details v-else-if="item.detail" class="activity nested-tool">
          <summary>
            <AppIcon class="activity-arrow" name="right" :size="12" />
            <AppIcon name="tool" :size="14" />
            <code>{{ item.label }}</code>
          </summary>
          <pre>{{ item.detail }}</pre>
        </details>
        <div v-else class="activity quiet-tool nested-tool">
          <AppIcon name="tool" :size="14" />
          <code>{{ item.label }}</code>
        </div>
      </template>
    </div>
  </details>
  <details v-else class="activity delegation" :id="'run-' + part.run.id">
    <summary>
      <AppIcon class="activity-arrow" name="right" :size="13" />
      <AppIcon :name="part.run.role === 'model_call' ? 'chip' : 'branch'" :size="16" />
      <strong>{{ agentName(part.run.agent_id) }}</strong>
      <span class="muted activity-kind" :title="part.run.model || undefined">{{ delegationLabel(part.run) }}</span>
      <span class="run-status" :data-status="part.run.status">{{ part.run.status }}</span>
    </summary>
    <div class="delegation-body">
      <div v-if="part.run.workspace" class="delegation-meta">
        <span><AppIcon name="folder" :size="13" /> {{ part.run.workspace }}</span>
      </div>
      <ChatText v-if="part.run.prompt" class="delegate-prompt" :text="part.run.prompt" />
      <ChatActivity v-for="item in part.run.parts" :key="item.id" :part="item" />
      <p v-if="part.run.error_text" class="run-error">{{ part.run.error_text }}</p>
      <p v-else-if="isRunning(part.run.status) && !part.run.parts.length" class="muted">Awaiting output…</p>
    </div>
  </details>
</template>

<style scoped>
.activity-arrow { transition: transform 0.12s ease; }
.thinking {
  margin: 0;
  color: var(--text-muted);
  font-size: 12.5px;
  min-width: 0;
}
.thinking > summary {
  display: flex;
  align-items: center;
  gap: 7px;
  padding: 4px 6px;
  margin-inline: -6px;
  border-radius: 6px;
  cursor: pointer;
  list-style: none;
  user-select: none;
  min-width: 0;
}
.thinking > summary::-webkit-details-marker { display: none; }
.thinking > summary:hover {
  color: var(--text);
  background: var(--bg-elev);
}
.thinking[open] > summary > .activity-arrow { transform: rotate(90deg); }
.thinking-title { font-weight: 500; white-space: nowrap; }
.thinking.active .thinking-title { color: var(--text); }
.thinking-dot {
  width: 6px;
  height: 6px;
  border-radius: 50%;
  background: var(--primary);
  flex-shrink: 0;
  animation: thinking-pulse 1.4s ease-in-out infinite;
}
@keyframes thinking-pulse {
  0%, 100% { opacity: 0.35; }
  50% { opacity: 1; }
}
@media (prefers-reduced-motion: reduce) {
  .thinking-dot { animation: none; opacity: 0.85; }
}
.thinking-meta {
  color: var(--text-muted);
  opacity: 0.8;
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
  min-width: 0;
}
.thinking-body {
  margin: 6px 0 2px 6px;
  padding-left: 14px;
  border-left: 1px solid var(--border);
  display: grid;
  grid-template-columns: minmax(0, 1fr);
  gap: 6px;
  min-width: 0;
}
.thought-text {
  color: var(--text-muted);
  --chat-text-size: 13px;
  --chat-text-leading: 1.55;
}
.activity {
  margin: 0;
  color: var(--text-muted);
  border: 1px solid var(--border);
  background: var(--bg-elev);
  border-radius: 7px;
  font-size: 12px;
  min-width: 0;
}
.activity summary, .quiet-tool {
  min-height: 33px;
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 5px 10px;
  overflow-wrap: anywhere;
}
.nested-tool summary, .nested-tool.quiet-tool {
  min-height: 29px;
  padding: 3px 9px;
}
.activity summary { cursor: pointer; list-style: none; }
.activity summary::-webkit-details-marker { display: none; }
.activity summary:hover { color: var(--text); }
.activity[open] > summary .activity-arrow { transform: rotate(90deg); }
.activity code, .delegation-meta { font-size: 12px; }
.quiet-tool { padding-left: 31px; }
.nested-tool.quiet-tool { padding-left: 29px; }
.activity pre {
  max-height: 20em;
  overflow: auto;
  margin: 0;
  padding: 10px 13px;
  border-top: 1px solid var(--border);
  background: var(--bg);
  color: var(--text);
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}
.delegation summary strong { color: var(--text); font-weight: 600; }
.delegation summary .run-status { margin-left: auto; }
.delegation-body {
  color: var(--text);
  display: grid;
  grid-template-columns: minmax(0, 1fr);
  min-width: 0;
  gap: 10px;
  padding: 12px 14px;
  border-top: 1px solid var(--border);
  overflow-wrap: anywhere;
}
.delegation-meta { display: flex; flex-wrap: wrap; gap: 6px 12px; color: var(--text-muted); }
.delegation-body p { margin: 0; }
.delegate-prompt { color: var(--text-muted); --chat-text-size: 14px; }
</style>
