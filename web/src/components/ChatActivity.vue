<script setup lang="ts">
import { agentName, isRunning, type ChatPart } from '../chat'
import AppIcon from './AppIcon.vue'

defineProps<{ part: ChatPart }>()
</script>

<template>
  <p v-if="part.kind === 'text'" class="reply-text">{{ part.text }}</p>
  <details v-else-if="part.kind === 'tool' && part.detail" class="activity">
    <summary>
      <AppIcon class="activity-arrow" name="right" :size="13" />
      <AppIcon name="tool" :size="15" />
      <code>{{ part.label }}</code>
    </summary>
    <pre>{{ part.detail }}</pre>
  </details>
  <div v-else-if="part.kind === 'tool'" class="activity quiet-tool">
    <AppIcon name="tool" :size="15" />
    <code>{{ part.label }}</code>
  </div>
  <details v-else class="activity delegation" :id="'run-' + part.run.id">
    <summary>
      <AppIcon class="activity-arrow" name="right" :size="13" />
      <AppIcon :name="part.run.role === 'model_call' ? 'chip' : 'branch'" :size="16" />
      <strong>{{ agentName(part.run.agent_id) }}</strong>
      <span class="muted activity-kind">{{ part.run.role === 'model_call' ? 'Model call' : 'Worker' }}</span>
      <span class="run-status" :data-status="part.run.status">{{ part.run.status }}</span>
    </summary>
    <div class="delegation-body">
      <div v-if="part.run.workspace || part.run.model" class="delegation-meta">
        <span v-if="part.run.workspace"><AppIcon name="folder" :size="13" /> {{ part.run.workspace }}</span>
        <code v-if="part.run.model">{{ part.run.model }}</code>
      </div>
      <p v-if="part.run.prompt" class="delegate-prompt">{{ part.run.prompt }}</p>
      <ChatActivity v-for="item in part.run.parts" :key="item.id" :part="item" />
      <p v-if="part.run.error_text" class="run-error">{{ part.run.error_text }}</p>
      <p v-else-if="isRunning(part.run.status) && !part.run.parts.length" class="muted">Awaiting output…</p>
    </div>
  </details>
</template>

<style scoped>
.reply-text {
  margin: 0;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  font-size: 15px;
  line-height: 1.75;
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
.activity summary { cursor: pointer; list-style: none; }
.activity summary::-webkit-details-marker { display: none; }
.activity summary:hover { color: var(--text); }
.activity[open] > summary .activity-arrow { transform: rotate(90deg); }
.activity code, .delegation-meta { font-size: 12px; }
.quiet-tool { padding-left: 31px; }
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
  gap: 10px;
  padding: 12px 14px;
  border-top: 1px solid var(--border);
  overflow-wrap: anywhere;
}
.delegation-meta { display: flex; flex-wrap: wrap; gap: 6px 12px; color: var(--text-muted); }
.delegation-body p { margin: 0; }
.delegate-prompt { white-space: pre-wrap; color: var(--text-muted); }
</style>
