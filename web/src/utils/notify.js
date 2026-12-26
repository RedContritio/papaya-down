import { showToast } from 'vant'

/**
 * Lightweight bottom-anchored toast — never covers the center of the screen.
 */
export function notify(message, opts = {}) {
  const text = String(message || '').trim()
  if (!text) return
  showToast({
    message: text,
    position: 'bottom',
    duration: 2000,
    ...opts,
  })
}

export function notifyError(message, opts = {}) {
  notify(message, { duration: 2800, ...opts })
}
