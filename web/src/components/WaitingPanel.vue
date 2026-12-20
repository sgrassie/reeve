<script setup lang="ts">
import { agentName, delegationLabel } from '../chat'
import type { WaitingWorker } from '../waiting'
import AppIcon from './AppIcon.vue'

const props = defineProps<{ workers: WaitingWorker[] }>()
const emit = defineEmits<{ reveal: [runId: string] }>()

function heading() {
  const n = props.workers.length
  return n === 1 ? 'Waiting on 1 worker' : `Waiting on ${n} workers`
}
</script>

<template>
  <section class="waiting" aria-live="polite">
    <div class="waiting-head">
      <span class="waiting-dot" aria-hidden="true" />
      <strong>{{ heading() }}</strong>
    </div>
    <ul>
      <li v-for="w in workers" :key="w.run.id">
        <AppIcon name="branch" :size="14" />
        <strong class="who">{{ agentName(w.run.agent_id) }}</strong>
        <span class="muted kind" :title="w.run.model || undefined">{{ delegationLabel(w.run) }}</span>
        <code class="step" :title="w.activity">{{ w.activity }}</code>
        <span class="muted elapsed">{{ w.elapsed }}</span>
        <button
          type="button" class="link-button" :aria-label="`Show ${agentName(w.run.agent_id)}'s run`"
          @click="emit('reveal', w.run.id)"
        >Show</button>
      </li>
    </ul>
  </section>
</template>

<style scoped>
.waiting { margin: 6px 0; padding: 8px 10px; border: 1px solid var(--border); border-radius: 8px; font-size: 12.5px; color: var(--text-muted); }
.waiting-head { display: flex; align-items: center; gap: 7px; margin-bottom: 4px; }
.waiting-head strong { color: var(--text); font-weight: 600; }
.waiting-dot { width: 7px; height: 7px; border-radius: 50%; background: var(--primary); animation: waiting-pulse 1.4s ease-in-out infinite; }
@keyframes waiting-pulse { 50% { opacity: 0.35; } }
@media (prefers-reduced-motion: reduce) { .waiting-dot { animation: none; } }
ul { list-style: none; margin: 0; padding: 0; display: grid; gap: 4px; }
li { display: flex; align-items: center; gap: 7px; min-width: 0; }
.who { color: var(--text); font-weight: 600; }
.step { flex: 1; min-width: 0; overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.elapsed { font-variant-numeric: tabular-nums; }
</style>
