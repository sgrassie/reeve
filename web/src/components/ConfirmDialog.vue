<script setup lang="ts">
import { computed, ref } from 'vue'
import { useModalFocus } from '../composables/useModalFocus'
import { confirmState, settleConfirm, type ConfirmOptions } from '../composables/useConfirm'

// Rendered by App.vue only while confirmState.open is true, so focus handling
// runs on every open.
const opts = computed<ConfirmOptions>(() => confirmState.options as ConfirmOptions)

const dialogEl = ref<HTMLElement | null>(null)
const inputEl = ref<HTMLInputElement | null>(null)
const cancelEl = ref<HTMLButtonElement | null>(null)
const value = ref(opts.value.input?.initial || '')

const uid = Math.random().toString(36).slice(2, 8)
const titleId = `confirm-title-${uid}`
const descId = `confirm-desc-${uid}`
const listId = `confirm-list-${uid}`

const canConfirm = computed(() => !opts.value.input?.required || value.value.trim() !== '')

function cancel() {
  settleConfirm({ confirmed: false, value: '' })
}

function confirm() {
  if (!canConfirm.value) return
  settleConfirm({ confirmed: true, value: value.value.trim() })
}

// Focus the input when there is one; otherwise focus Cancel so a stray Enter
// does not trigger a destructive action.
const initialFocus = computed(() => (opts.value.input ? inputEl.value : cancelEl.value))
useModalFocus(dialogEl, cancel, initialFocus)
</script>

<template>
  <div class="backdrop" @click.self="cancel">
    <div
      ref="dialogEl"
      class="dialog card"
      role="alertdialog"
      aria-modal="true"
      :aria-labelledby="titleId"
      :aria-describedby="descId"
      tabindex="-1"
    >
      <h2 :id="titleId" class="title">{{ opts.title }}</h2>
      <p :id="descId" class="message">{{ opts.message }}</p>

      <form @submit.prevent="confirm">
        <label v-if="opts.input" class="field">
          {{ opts.input.label }}
          <input
            ref="inputEl"
            v-model="value"
            class="mono"
            :placeholder="opts.input.placeholder"
            :list="opts.input.suggestions?.length ? listId : undefined"
            :required="opts.input.required"
            autocomplete="off"
          />
          <datalist v-if="opts.input.suggestions?.length" :id="listId">
            <option v-for="s in opts.input.suggestions" :key="s" :value="s" />
          </datalist>
        </label>

        <div class="actions">
          <button ref="cancelEl" type="button" @click="cancel">{{ opts.cancelLabel || 'Cancel' }}</button>
          <button type="submit" :class="opts.danger ? 'danger' : 'primary'" :disabled="!canConfirm">
            {{ opts.confirmLabel || 'Confirm' }}
          </button>
        </div>
      </form>
    </div>
  </div>
</template>

<style scoped>
.backdrop {
  position: fixed;
  inset: 0;
  z-index: 90;
  background: rgba(5, 8, 14, 0.72);
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 20px;
}
.dialog {
  width: min(440px, 100%);
  display: flex;
  flex-direction: column;
  gap: 10px;
  box-shadow: 0 20px 50px rgba(0, 0, 0, 0.6);
}
.dialog:focus {
  outline: none;
}
.title {
  margin: 0;
  font-size: 16px;
}
.message {
  margin: 0;
  color: var(--text-muted);
  white-space: pre-wrap;
  word-break: break-word;
}
.field {
  display: flex;
  flex-direction: column;
  gap: 4px;
  font-size: 12px;
  color: var(--text-muted);
  margin-bottom: 12px;
}
.actions {
  display: flex;
  justify-content: flex-end;
  gap: 8px;
}
</style>
