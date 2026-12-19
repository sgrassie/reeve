<script setup lang="ts">
import { computed } from 'vue'
import { diffLinesWithKinds, splitChatText } from '../chatText'
import { parseMarkdown } from '../markdown'
import MarkdownBlocks from './MarkdownBlocks.vue'

const props = defineProps<{ text: string }>()
const blocks = computed(() => splitChatText(props.text).map(block => {
  if (block.kind !== 'code') return { ...block, markdown: parseMarkdown(block.text) }
  const lines = block.language.toLowerCase() === 'diff' ? diffLinesWithKinds(block.text) : undefined
  return { ...block, lines }
}))
</script>

<template>
  <div class="chat-text">
    <template v-for="(block, index) in blocks" :key="index">
      <div v-if="block.kind === 'text'" class="prose"><MarkdownBlocks :blocks="block.markdown" /></div>
      <div v-else class="code-block">
        <div v-if="block.language" class="code-language">{{ block.language }}</div>
        <pre tabindex="0" :aria-label="block.language ? block.language + ' code' : 'Code'"><code v-if="block.lines"><span v-for="(item, lineIndex) in block.lines" :key="lineIndex" :class="item.kind">{{ item.line }}</span></code><code v-else>{{ block.text }}</code></pre>
      </div>
    </template>
  </div>
</template>

<style scoped>
.chat-text {
  min-width: 0;
  display: grid;
  gap: 10px;
}
.prose {
  margin: 0;
  min-width: 0;
  display: grid;
  gap: 8px;
  white-space: pre-wrap;
  overflow-wrap: anywhere;
  font-size: var(--chat-text-size, 15px);
  line-height: var(--chat-text-leading, 1.75);
}
.code-block {
  min-width: 0;
  overflow: hidden;
  border: 1px solid var(--border-strong);
  border-radius: 8px;
  background: var(--bg);
  color: var(--text);
}
.code-language {
  padding: 5px 12px;
  border-bottom: 1px solid var(--border);
  color: var(--text-muted);
  background: var(--bg-elev);
  font: 12px var(--font-mono);
  overflow-wrap: anywhere;
}
pre {
  margin: 0;
  padding: 12px 14px;
  overflow: auto;
  white-space: pre;
  font: 13px/1.55 var(--font-mono);
}
pre:focus-visible { outline: 2px solid var(--primary); outline-offset: -2px; }
code { font: inherit; }
.prose :deep(.md-paragraph),
.prose :deep(.md-heading),
.prose :deep(.md-list),
.prose :deep(.md-quote) { margin: 0; }
.prose :deep(.md-heading) { font-weight: 650; line-height: 1.35; }
.prose :deep(h1.md-heading) { font-size: 1.35em; }
.prose :deep(h2.md-heading) { font-size: 1.2em; }
.prose :deep(h3.md-heading) { font-size: 1.08em; }
.prose :deep(h4.md-heading),
.prose :deep(h5.md-heading),
.prose :deep(h6.md-heading) { font-size: 1em; }
.prose :deep(.md-list) { padding-left: 1.5em; display: grid; gap: 4px; }
.prose :deep(.md-list li > * + *) { margin-top: 4px; }
.prose :deep(.md-list li.md-task-item) { list-style: none; margin-left: -1.2em; }
.prose :deep(.md-task) { margin: 0 6px 0 0; vertical-align: -1px; }
.prose :deep(.md-quote) {
  padding-left: 12px;
  border-left: 3px solid var(--border-strong);
  color: var(--text-muted);
  display: grid;
  gap: 8px;
}
.prose :deep(.md-rule) { width: 100%; border: 0; border-top: 1px solid var(--border); margin: 4px 0; }
.prose :deep(.md-code) {
  padding: 1px 5px;
  border-radius: 4px;
  background: var(--bg-elev);
  border: 1px solid var(--border);
  font: 0.88em var(--font-mono);
}
.prose :deep(a) { color: var(--accent); }
.prose :deep(.md-table-wrap) { overflow-x: auto; white-space: normal; }
.prose :deep(.md-table-wrap:focus-visible) { outline: 2px solid var(--primary); outline-offset: 2px; }
.prose :deep(.md-table) { border-collapse: collapse; font-size: 0.93em; }
.prose :deep(.md-table th),
.prose :deep(.md-table td) { padding: 5px 10px; border: 1px solid var(--border); text-align: left; vertical-align: top; }
.prose :deep(.md-table th) { background: var(--bg-elev); font-weight: 600; }
.added { color: var(--green); }
.removed { color: var(--red); }
.hunk { color: var(--accent); }
</style>
