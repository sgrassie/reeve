// Editing state for a project's standing instructions.

export interface InstructionsDraft {
  /** UTF-8 size of the trimmed text, which is what the daemon stores and limits. */
  bytes: number
  over: boolean
  dirty: boolean
  canSave: boolean
  counter: string
}

const encoder = new TextEncoder()

export function instructionsDraft(text: string, saved: string, maxBytes: number): InstructionsDraft {
  const trimmed = text.trim()
  const bytes = encoder.encode(trimmed).length
  const over = bytes > maxBytes
  const dirty = trimmed !== saved
  return { bytes, over, dirty, canSave: dirty && !over, counter: `${bytes} / ${maxBytes} bytes` }
}
