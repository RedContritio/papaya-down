import { computed, onBeforeUnmount, ref, watch } from 'vue'

const activePreviewKey = ref(null)
let pendingKey
let timer

export function stopAllCardPreviews() {
  clearTimeout(timer)
  pendingKey = null
  activePreviewKey.value = null
}

export function useCardPreview(src) {
  const key = Symbol()
  const isPreviewActive = computed(() => activePreviewKey.value === key)
  const previewReady = ref(false)
  const previewFailed = ref(false)
  let touchStart
  let suppressClickUntil = 0

  function cancelTimer() {
    if (pendingKey !== key) return
    clearTimeout(timer)
    pendingKey = null
  }

  function stop() {
    cancelTimer()
    if (isPreviewActive.value) activePreviewKey.value = null
  }

  function schedule(touch) {
    if (!src.value || previewFailed.value) return
    clearTimeout(timer)
    pendingKey = key
    timer = setTimeout(() => {
      pendingKey = null
      if (touch) suppressClickUntil = performance.now() + 500
      activePreviewKey.value = touch && isPreviewActive.value ? null : key
    }, touch ? 350 : 250)
  }

  function onPointerEnter(e) {
    if (e.pointerType === 'mouse') schedule(false)
  }

  function onPointerLeave(e) {
    if (e.pointerType === 'mouse') stop()
  }

  function onPointerDown(e) {
    suppressClickUntil = 0
    if (e.pointerType !== 'touch') return
    touchStart = { x: e.clientX, y: e.clientY }
    schedule(true)
  }

  function onPointerMove(e) {
    if (e.pointerType === 'touch' && touchStart &&
      Math.hypot(e.clientX - touchStart.x, e.clientY - touchStart.y) > 10) cancelTimer()
  }

  function onPointerUp(e) {
    if (e.pointerType !== 'touch') return
    cancelTimer()
    touchStart = null
    if (suppressClickUntil) suppressClickUntil = performance.now() + 500
  }

  function onPointerCancel() {
    touchStart = null
    stop()
  }

  function onClick(e) {
    if (e.detail && performance.now() < suppressClickUntil) {
      e.preventDefault()
      e.stopPropagation()
    }
    suppressClickUntil = 0
  }

  function onPreviewError() {
    previewFailed.value = true
    stop()
  }

  watch(isPreviewActive, () => { previewReady.value = false })
  watch(src, () => {
    stop()
    previewFailed.value = false
  })
  onBeforeUnmount(stop)

  return {
    isPreviewActive, previewReady, previewFailed, onPreviewError, onClick,
    onPointerEnter, onPointerLeave, onPointerDown, onPointerMove, onPointerUp, onPointerCancel,
  }
}
