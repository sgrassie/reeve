<script setup lang="ts">
import type { MdBlock } from '../markdown'
import MarkdownInline from './MarkdownInline.vue'

defineProps<{ blocks: MdBlock[] }>()
</script>

<template>
  <template v-for="(block, index) in blocks" :key="index">
    <p v-if="block.kind === 'paragraph'" class="md-paragraph">
      <input v-if="block.checked !== undefined" type="checkbox" class="md-task" :checked="block.checked" disabled :aria-label="block.checked ? 'Done' : 'Not done'" />
      <MarkdownInline :nodes="block.children" />
    </p>
    <component :is="'h' + block.level" v-else-if="block.kind === 'heading'" class="md-heading">
      <MarkdownInline :nodes="block.children" />
    </component>
    <hr v-else-if="block.kind === 'rule'" class="md-rule" />
    <blockquote v-else-if="block.kind === 'quote'" class="md-quote">
      <MarkdownBlocks :blocks="block.children" />
    </blockquote>
    <component :is="block.ordered ? 'ol' : 'ul'" v-else-if="block.kind === 'list'" class="md-list" :start="block.ordered && block.start !== 1 ? block.start : undefined">
      <li v-for="(item, itemIndex) in block.items" :key="itemIndex" :class="{ 'md-task-item': item[0]?.kind === 'paragraph' && item[0].checked !== undefined }"><MarkdownBlocks :blocks="item" /></li>
    </component>
    <div v-else-if="block.kind === 'table'" class="md-table-wrap" tabindex="0">
      <table class="md-table">
        <thead>
          <tr>
            <th v-for="(cell, column) in block.header" :key="column" :style="block.align[column] ? { textAlign: block.align[column] } : undefined"><MarkdownInline :nodes="cell" /></th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="(row, rowIndex) in block.rows" :key="rowIndex">
            <td v-for="(cell, column) in row" :key="column" :style="block.align[column] ? { textAlign: block.align[column] } : undefined"><MarkdownInline :nodes="cell" /></td>
          </tr>
        </tbody>
      </table>
    </div>
  </template>
</template>
