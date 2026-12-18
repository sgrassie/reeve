<script setup lang="ts">
import { computed } from 'vue'
import { diffLineKind, splitChatText } from '../chatText'

const props = defineProps<{ text: string }>()
const blocks = computed(() => splitChatText(props.text).map(block => {
  if (block.kind !== 'code') return block
  const lines = block.language.toLowerCase() === 'diff' ? block.text.match(/[^\n]*\n|[^\n]+$/g) || [] : undefined
  return { ...block, lines }
}))
</script>

<template>
  <div class="chat-text">
    <template v-for="(block, index) in blocks" :key="index">
      <p v-if="block.kind === 'text'" class="prose">{{ block.text }}</p>
      <div v-else class="code-block">
        <div v-if="block.language" class="code-language">{{ block.language }}</div>
        <pre tabindex="0" :aria-label="block.language ? block.language + ' code' : 'Code'"><code v-if="block.lines"><span v-for="(line, lineIndex) in block.lines" :key="lineIndex" :class="diffLineKind(line)">{{ line }}</span></code><code v-else>{{ block.text }}</code></pre>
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
.added { color: var(--green); }
.removed { color: var(--red); }
.hunk { color: var(--accent); }
</style>
