import { reactive } from 'vue'

export interface ConfirmInput {
  label: string
  placeholder?: string
  initial?: string
  required?: boolean
  /** Suggested values, offered through a datalist. */
  suggestions?: string[]
}

export interface ConfirmOptions {
  title: string
  message: string
  confirmLabel?: string
  cancelLabel?: string
  danger?: boolean
  input?: ConfirmInput
}

export interface ConfirmResult {
  confirmed: boolean
  value: string
}

interface ConfirmState {
  id: number
  open: boolean
  options: ConfirmOptions | null
  resolve: ((r: ConfirmResult) => void) | null
}

// One dialog for the whole app; ConfirmDialog.vue (mounted in App.vue) renders it.
export const confirmState = reactive<ConfirmState>({ id: 0, open: false, options: null, resolve: null })

export function askConfirm(options: ConfirmOptions): Promise<ConfirmResult> {
  // A new request cancels any dialog that is still open.
  if (confirmState.resolve) confirmState.resolve({ confirmed: false, value: '' })
  return new Promise((resolve) => {
    confirmState.id++
    confirmState.options = options
    confirmState.resolve = resolve
    confirmState.open = true
  })
}

export function settleConfirm(result: ConfirmResult) {
  const resolve = confirmState.resolve
  confirmState.open = false
  confirmState.options = null
  confirmState.resolve = null
  resolve?.(result)
}
