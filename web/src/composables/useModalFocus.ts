import { nextTick, onBeforeUnmount, onMounted, type Ref } from 'vue'

const FOCUSABLE =
  'a[href], button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])'

/** The top-bar navigation toggle: always mounted, so a safe place to land when the sidebar is gone. */
export const NAVIGATION_TOGGLE_ID = 'navigation-toggle'
export const focusNavigationToggle = () => document.getElementById(NAVIGATION_TOGGLE_ID)

/**
 * Gives a modal dialog initial focus, closes it on Escape, keeps Tab focus
 * inside it, and returns focus to the previously focused element on unmount.
 */
export function useModalFocus(
  root: Ref<HTMLElement | null>,
  onClose: () => void,
  initial?: { readonly value: HTMLElement | null },
  /** Where focus goes on close when the opening element is gone (or was only the page body). */
  fallback?: () => HTMLElement | null,
) {
  let previous: HTMLElement | null = null

  function focusables(): HTMLElement[] {
    if (!root.value) return []
    return Array.from(root.value.querySelectorAll<HTMLElement>(FOCUSABLE)).filter(
      (el) => el.offsetParent !== null || el === document.activeElement,
    )
  }

  function onKeydown(ev: KeyboardEvent) {
    if (ev.key === 'Escape') {
      ev.preventDefault()
      ev.stopPropagation()
      onClose()
      return
    }
    if (ev.key !== 'Tab' || !root.value) return
    const items = focusables()
    if (items.length === 0) {
      ev.preventDefault()
      root.value.focus()
      return
    }
    const first = items[0]
    const last = items[items.length - 1]
    const active = document.activeElement as HTMLElement | null
    const inside = active ? root.value.contains(active) : false
    if (ev.shiftKey && (active === first || !inside)) {
      ev.preventDefault()
      last.focus()
    } else if (!ev.shiftKey && (active === last || !inside)) {
      ev.preventDefault()
      first.focus()
    }
  }

  onMounted(async () => {
    previous = document.activeElement as HTMLElement | null
    document.addEventListener('keydown', onKeydown, true)
    await nextTick()
    const target = initial?.value || focusables()[0] || root.value
    target?.focus()
  })

  onBeforeUnmount(() => {
    document.removeEventListener('keydown', onKeydown, true)
    if (previous && previous !== document.body && document.contains(previous)) previous.focus()
    else fallback?.()?.focus()
  })
}
