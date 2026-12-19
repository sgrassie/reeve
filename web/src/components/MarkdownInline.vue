<script setup lang="ts">
import type { MdInline } from '../markdown'

defineProps<{ nodes: MdInline[] }>()
</script>

<template>
  <template v-for="(node, index) in nodes" :key="index">
    <template v-if="node.kind === 'text'">{{ node.text }}</template>
    <code v-else-if="node.kind === 'code'" class="md-code">{{ node.text }}</code>
    <strong v-else-if="node.kind === 'strong'"><MarkdownInline :nodes="node.children" /></strong>
    <em v-else-if="node.kind === 'em'"><MarkdownInline :nodes="node.children" /></em>
    <del v-else-if="node.kind === 'del'"><MarkdownInline :nodes="node.children" /></del>
    <a v-else-if="node.kind === 'link'" :href="node.href" target="_blank" rel="noopener noreferrer"><MarkdownInline :nodes="node.children" /></a>
    <br v-else-if="node.kind === 'break'" />
  </template>
</template>
