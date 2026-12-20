<script setup lang="ts">
defineProps<{ name: string; size?: number }>()

const paths: Record<string, string> = {
  logo: 'M3 19V5l5 5 4-5 4 5 5-5v14M8 19v-4m8 4v-4',
  sidebar: 'M3 5h18v14H3zM9 5v14',
  inspector: 'M3 5h18v14H3zM15 5v14',
  chat: 'M3 5h18v11H9l-5 4v-4H3z',
  branch: 'M7 8v8m10-8v2a4 4 0 0 1-4 4H7M7 4a2 2 0 1 0 0 4 2 2 0 0 0 0-4m0 12a2 2 0 1 0 0 4 2 2 0 0 0 0-4M17 4a2 2 0 1 0 0 4 2 2 0 0 0 0-4',
  memory: 'M5 3h14v18H5zm4 5h6m-6 4h6m-6 4h3',
  gauge: 'M4 17a8 8 0 1 1 16 0M12 14l4-4M4 17h16',
  plus: 'M12 5v14M5 12h14',
  folder: 'M3 6h7l2 2h9v11H3z',
  file: 'M6 3h8l4 4v14H6zm8 0v4h4M9 13h6m-6 4h6',
  terminal: 'm5 7 5 5-5 5m8 0h6',
  tool: 'M14 6l4 4 3-3a5 5 0 0 1-6 6l-7 7a2 2 0 0 1-3-3l7-7a5 5 0 0 1 6-6z',
  chip: 'M7 7h10v10H7zm3 3h4v4h-4zM10 4v3m4-3v3M10 17v3m4-3v3M4 10h3m-3 4h3m10-4h3m-3 4h3',
  user: 'M8 20v-2a4 4 0 0 1 8 0v2m0-12a4 4 0 1 1-8 0 4 4 0 0 1 8 0',
  down: 'm6 9 6 6 6-6',
  right: 'm9 6 6 6-6 6',
  arrowUp: 'M12 19V5m-6 6 6-6 6 6',
  arrowDown: 'M12 5v14m-6-6 6 6 6-6',
  refresh: 'M20 11a8 8 0 1 0-2 6m2-12v6h-6',
  x: 'm6 6 12 12M18 6 6 18',
  flag: 'M5 21V4h12l-2.5 4 2.5 4H5',
  'notify-on': 'M6 17v-6a6 6 0 0 1 12 0v6l2 2H4zm4 3h4',
  'notify-off': 'M6 17v-6a6 6 0 0 1 9-5.2M18 11v6l2 2H4m6 1h4M4 4l16 16',
}
</script>

<template>
  <svg
    :width="size || 18" :height="size || 18" viewBox="0 0 24 24"
    fill="none" stroke="currentColor" stroke-width="1.65" stroke-linecap="round" stroke-linejoin="round"
    aria-hidden="true"
  >
    <path :d="paths[name]" />
  </svg>
</template>

<style scoped>
svg { flex-shrink: 0; vertical-align: middle; }
</style>
