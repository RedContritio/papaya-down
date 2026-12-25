import { watch } from 'vue'

export function usePopupFocus(open) {
  let trigger
  watch(open, shown => {
    if (shown) trigger = document.activeElement
  }, { flush: 'sync' })

  function restoreFocus() {
    if (!open()) trigger?.focus({ preventScroll: true })
  }

  function trapFocus(event) {
    const controls = event.currentTarget.querySelectorAll('button:not(:disabled), input:not(:disabled):not([type="hidden"]):not([hidden]), textarea:not(:disabled), select:not(:disabled)')
    const first = controls[0]
    const last = controls[controls.length - 1]
    const active = document.activeElement
    if (!first) {
      event.preventDefault()
      event.currentTarget.focus()
      return
    }
    if (event.shiftKey ? active !== first && active !== event.currentTarget : active !== last) return
    event.preventDefault()
    const next = event.shiftKey ? last : first
    next?.focus()
  }

  return { restoreFocus, trapFocus }
}
