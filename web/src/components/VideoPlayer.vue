<template>
  <transition name="player-slide">
    <div v-if="show" class="player-shell" :class="{ 'is-web-fullscreen': webFullscreen }"
      role="dialog" aria-modal="false" :aria-label="displayTitle">
      <div class="player-page" @pointermove="onPlayerActivity">
        <div v-if="!terminalStatus" ref="containerEl" class="player-art" />
        <div v-if="!terminalStatus" class="player-topbar" :class="{ 'is-hidden': !topbarVisible }"
          @pointerenter="setTopbarHover(true)" @pointerleave="setTopbarHover(false)" @click="onTopbarClick">
          <button class="player-close" type="button" :title="t('player.close')" :aria-label="t('player.close')" @click="close">
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false">
              <path d="M15 18l-6-6 6-6" />
            </svg>
          </button>
          <span class="player-title">{{ displayTitle }}</span>
        </div>
        <div v-if="terminalStatus" class="media-feedback terminal" role="status">
          <strong>{{ terminalStatus }}</strong>
          <span v-if="task.error">{{ translateServerMessage(task.error) }}</span>
          <span v-if="task.message && task.message !== task.error">{{ translateServerMessage(task.message) }}</span>
          <div class="terminal-actions">
            <van-button v-if="task?.status === 'error'" size="small" type="primary" @click="emit('retry', task)">{{ t('player.retry') }}</van-button>
            <van-button size="small" @click="close">{{ t('player.close') }}</van-button>
          </div>
        </div>
        <div v-else-if="failed" class="media-feedback" role="alert">
          <span>{{ t('player.loadFailed') }}</span>
          <van-button size="small" @click="retry">{{ t('player.retry') }}</van-button>
        </div>
        <div v-else-if="loading" class="media-feedback buffering" role="status">
          <van-loading size="18" /> {{ t('player.loading') }}
        </div>
      </div>
    </div>
  </transition>
</template>

<script setup>
import { computed, onBeforeUnmount, ref, watch } from 'vue'
import { taskLiveUrl, taskStreamUrl } from '../api'
import { t, useI18n, translateServerMessage } from '../i18n/index.js'
import { mediaIdentityKey } from '../utils/format'
import {
  PLAYBACK_RATES, clearResumeTime, fmtClock, loadPlayerRate, loadResumeTime,
  savePlayerRate, saveResumeTime,
} from '../utils/playerPrefs'

const { locale } = useI18n()

const AUTO_HIDE_MS = 1500
const CLICK_DELAY_MS = 220
const TAIL_MARGIN_SEC = 5
const props = defineProps({
  show: Boolean,
  task: Object,
  src: String,
  title: String,
  poster: String,
  mediaKey: String,
  qualities: { type: Array, default: () => [] },
})
const emit = defineEmits(['close', 'retry'])
const containerEl = ref(null)
const loading = ref(false)
const failed = ref(false)
const controlsVisible = ref(true)
const webFullscreen = ref(false)
let session = null

const isRawTS = task => /\.ts$/i.test(task?.out || '')
const displayTitle = computed(() => props.title || props.task?.title || props.task?.slug || t('player.defaultTitle'))
const effectiveMediaKey = computed(() => props.mediaKey || mediaIdentityKey(props.task) || props.src || '')
const topbarVisible = computed(() => controlsVisible.value || loading.value || failed.value)

const source = computed(() => {
  const { task, src } = props
  if (src) return src
  if (task?.status === 'done') return isRawTS(task) ? `${taskLiveUrl(task.id)}?done=1` : taskStreamUrl(task.id)
  if (task?.id && ['running', 'queued', 'paused'].includes(task.status)) return taskLiveUrl(task.id)
  return ''
})

const terminalLabelKeys = new Map([
  ['error', 'player.statusError'],
  ['deleted', 'player.statusDeleted'],
])
const terminalStatus = computed(() => {
  if (!props.show || source.value) return ''
  const key = terminalLabelKeys.get(props.task?.status)
  return key ? t(key) : ''
})

function isActive(current) {
  return session === current && props.show && (props.src ? current.requestedSource === props.src : props.task?.id === current.taskId)
}

function isCurrentSource(current) {
  return isActive(current) && (!source.value || source.value === current.requestedSource)
}

function clearHideTimer(current) {
  if (current?.hideTimer) {
    clearTimeout(current.hideTimer)
    current.hideTimer = null
  }
}

function scheduleHide(current) {
  if (!current || !isActive(current)) return
  clearHideTimer(current)
  current.hideTimer = setTimeout(() => {
    current.hideTimer = null
    if (!isActive(current) || !current.art) return
    const { art } = current
    if (loading.value || failed.value || art.setting.show || art.controls.isHover || current.topbarHover || current.gestureActive) {
      scheduleHide(current)
      return
    }
    art.controls.show = false
    art.mask.show = false
    controlsVisible.value = false
  }, AUTO_HIDE_MS)
}

function setTopbarHover(hover) {
  if (!session) return
  session.topbarHover = hover
  if (hover) clearHideTimer(session)
  else if (controlsVisible.value) scheduleHide(session)
}

function onTopbarClick(event) {
  if (event.target?.closest?.('.player-close')) return
  const art = session?.art
  if (!art) return
  art.isFocus = true
  art.template.$player?.focus?.({ preventScroll: true })
}

function onPlayerActivity(event) {
  if (!session?.art || event.pointerType === 'touch') return
  const now = Date.now()
  if (now - session.lastMoveAt < 180) return
  session.lastMoveAt = now
  if (!session.art.controls.show) session.art.controls.show = true
  scheduleHide(session)
}

function persistProgress(current, force = false) {
  if (!current?.art?.video || !current.mediaKey || !current.hasStarted) return
  const now = Date.now()
  if (!force && now - current.lastSaveAt < 3000) return
  current.lastSaveAt = now
  const { currentTime, duration } = current.art.video
  saveResumeTime(current.mediaKey, currentTime, duration)
}

function clearMediaSession() {
  if (typeof navigator === 'undefined' || !('mediaSession' in navigator)) return
  try {
    navigator.mediaSession.metadata = null
    for (const action of ['play', 'pause', 'seekbackward', 'seekforward', 'seekto']) {
      navigator.mediaSession.setActionHandler(action, null)
    }
  } catch { /* ignore */ }
}

function setupMediaSession(current) {
  if (typeof navigator === 'undefined' || !('mediaSession' in navigator)) return
  try {
    const artwork = props.poster ? [{ src: new URL(props.poster, location.href).href }] : []
    if (typeof MediaMetadata === 'function') {
      navigator.mediaSession.metadata = new MediaMetadata({ title: displayTitle.value, artwork })
    }
    navigator.mediaSession.setActionHandler('play', () => current.art?.play())
    navigator.mediaSession.setActionHandler('pause', () => current.art?.pause())
    navigator.mediaSession.setActionHandler('seekbackward', d => seekBy(current, -(d?.seekOffset || 15)))
    navigator.mediaSession.setActionHandler('seekforward', d => seekBy(current, d?.seekOffset || 15))
    navigator.mediaSession.setActionHandler('seekto', d => {
      if (current.art && Number.isFinite(d?.seekTime)) {
        current.art.seek = clampSeekTarget(d.seekTime, current.art.duration)
      }
    })
  } catch { /* ignore unsupported handlers */ }
}

function release() {
  const current = session
  session = null
  webFullscreen.value = false
  if (!current) return
  persistProgress(current, true)
  clearHideTimer(current)
  if (current.tapTimer) clearTimeout(current.tapTimer)
  if (current.clickTimer) clearTimeout(current.clickTimer)
  current.cleanupClick?.()
  current.cleanupTouch?.()
  clearMediaSession()
  if (current.ArtplayerRef) current.ArtplayerRef.TOUCH_MOVE_RATIO = 0.5
  current.hls?.destroy()
  current.art?.destroy()
}

function play(current) {
  if (isActive(current) && current.autoplay && current.resumeAt === null && !current.userPaused) {
    current.art.video.play().catch(() => {})
  }
}

function clampSeekTarget(target, duration) {
  if (!Number.isFinite(target)) return 0
  if (!Number.isFinite(duration) || duration <= 0) return Math.max(0, target)
  const maxTarget = duration > TAIL_MARGIN_SEC ? duration - TAIL_MARGIN_SEC : 0
  return Math.max(0, Math.min(maxTarget, target))
}

function seekBy(current, deltaSec, noticeLabel = '') {
  if (!current?.art?.video) return
  const { video } = current.art
  const next = clampSeekTarget((video.currentTime || 0) + deltaSec, video.duration)
  current.art.seek = next
  const label = noticeLabel || (deltaSec >= 0 ? t('player.seekForward', { sec: Math.round(deltaSec) }) : t('player.seekBackward', { sec: Math.round(-deltaSec) }))
  current.art.notice.show = label
}

function bindDesktopClick(current, art, useWebFullscreen) {
  const video = art.video
  if (!video) return () => {}
  const onVideoClick = e => {
    if (!isActive(current)) return
    e.stopImmediatePropagation()
    if (art.setting.show) {
      art.setting.show = false
      return
    }
    if (current.clickTimer) {
      clearTimeout(current.clickTimer)
      current.clickTimer = null
      art.emit('dblclick', e)
      if (!art.isLock) {
        if (useWebFullscreen) art.fullscreenWeb = !art.fullscreenWeb
        else art.fullscreen = !art.fullscreen
      }
      return
    }
    art.controls.show = true
    scheduleHide(current)
    current.clickTimer = setTimeout(() => {
      current.clickTimer = null
      if (!isActive(current) || art.isLock) return
      art.emit('click', e)
      art.toggle()
    }, CLICK_DELAY_MS)
  }
  video.addEventListener('click', onVideoClick, true)
  return () => video.removeEventListener('click', onVideoClick, true)
}

function bindTouchGestures(current, art) {
  const el = art.template.$player
  if (!el) return () => {}
  let startX = 0
  let startY = 0
  let mode = ''
  let baseVal = 1
  let rect = null

  const ignoredTarget = target => Boolean(target?.closest?.('.art-bottom, .art-settings, .art-controls, .player-topbar'))

  const onTouchStart = e => {
    if (e.touches.length !== 1 || art.isLock || ignoredTarget(e.target)) return
    const touch = e.touches[0]
    startX = touch.clientX
    startY = touch.clientY
    mode = ''
    rect = el.getBoundingClientRect()
  }

  const onTouchMove = e => {
    if (!rect || e.touches.length !== 1 || art.isLock) return
    const touch = e.touches[0]
    const dx = touch.clientX - startX
    const dy = touch.clientY - startY
    if (!mode) {
      if (Math.abs(dy) < 14 || Math.abs(dy) < Math.abs(dx) * 1.4) return
      mode = startX < rect.left + rect.width / 2 ? 'brightness' : 'volume'
      baseVal = mode === 'brightness' ? current.brightness : art.volume
      current.gestureActive = true
      clearHideTimer(current)
    }
    if (e.cancelable) e.preventDefault()
    const delta = -(dy / Math.max(180, rect.height * 0.65))
    if (mode === 'brightness') {
      const next = Math.max(0.4, Math.min(1.2, baseVal + delta * 0.8))
      current.brightness = next
      art.video.style.filter = Math.abs(next - 1) < 0.01 ? '' : `brightness(${next.toFixed(2)})`
      art.notice.show = t('player.brightness', { pct: Math.round(((next - 0.4) / 0.8) * 100) })
    } else {
      const next = Math.max(0, Math.min(1, baseVal + delta))
      art.volume = next
      art.notice.show = t('player.volume', { pct: Math.round(next * 100) })
    }
  }

  const onTouchEnd = () => {
    if (mode) {
      current.gestureActive = false
      if (controlsVisible.value) scheduleHide(current)
    }
    mode = ''
    rect = null
  }

  el.addEventListener('touchstart', onTouchStart, { passive: true })
  el.addEventListener('touchmove', onTouchMove, { passive: false })
  el.addEventListener('touchend', onTouchEnd, { passive: true })
  el.addEventListener('touchcancel', onTouchEnd, { passive: true })
  return () => {
    el.removeEventListener('touchstart', onTouchStart)
    el.removeEventListener('touchmove', onTouchMove)
    el.removeEventListener('touchend', onTouchEnd)
    el.removeEventListener('touchcancel', onTouchEnd)
  }
}

async function attachHls(current, video, url) {
  if (!isActive(current)) return
  const prevTime = Number.isFinite(video.currentTime) ? video.currentTime : 0
  if (current.hasStarted && current.resumeAt === null && prevTime > 0) {
    current.resumeAt = prevTime
  }
  if (current.hls) {
    current.switching = true
    current.hls.destroy()
    current.hls = null
  }
  current.src = url
  if (video.canPlayType('application/vnd.apple.mpegurl')) {
    if (!current.hasStarted) current.resumeAt ??= 0
    video.src = url
    return
  }

  try {
    const { default: Hls } = await import('hls.js')
    if (!isActive(current) || current.src !== url || current.hls) return
    if (Hls.isSupported()) {
      const hls = current.hls = new Hls({
        startPosition: current.resumeAt ?? -1,
        startFragPrefetch: true,
        maxBufferLength: 30,
        maxMaxBufferLength: 60,
        backBufferLength: 30,
        nudgeMaxRetry: 5,
        fragLoadPolicy: {
          default: {
            maxTimeToFirstByteMs: 30000,
            maxLoadTimeMs: 60000,
            timeoutRetry: { maxNumRetry: 3, retryDelayMs: 500, maxRetryDelayMs: 2000 },
            errorRetry: { maxNumRetry: 3, retryDelayMs: 500, maxRetryDelayMs: 2000 },
          },
        },
      })
      hls.on(Hls.Events.MANIFEST_PARSED, () => {
        if (current.hls === hls) {
          current.switching = false
          play(current)
        }
      })
      hls.on(Hls.Events.FRAG_LOADED, () => {
        if (current.hls === hls) {
          current.networkRecovered = false
          current.mediaRecovered = false
        }
      })
      hls.on(Hls.Events.ERROR, (_, data) => {
        if (current.hls === hls) handleHlsError(current, data, Hls)
      })
      hls.loadSource(url)
      hls.attachMedia(video)
    } else {
      fail(current)
    }
  } catch {
    fail(current)
  }
}

async function load(src, resumeAt = undefined, autoplay = true, requestedSource = src, playbackRate = loadPlayerRate()) {
  release()
  const container = containerEl.value
  if (!src || !container) return
  const mediaKey = effectiveMediaKey.value
  const savedResume = resumeAt === undefined ? loadResumeTime(mediaKey) : resumeAt
  const current = {
    src, requestedSource, container, mediaKey,
    resumeAt: savedResume, resumedNotice: savedResume !== null && resumeAt === undefined,
    autoplay, playbackRate, taskId: props.task?.id,
    live: /\.m3u8(?:[?#]|$)/i.test(src) || /\/hls\/playlist(?:[?#]|$)/i.test(src),
    ended: false, hasStarted: false, userPaused: !autoplay, switching: false,
    art: null, ArtplayerRef: null, hls: null, networkRecovered: false, mediaRecovered: false,
    hideTimer: null, topbarHover: false, gestureActive: false, lastMoveAt: 0, lastSaveAt: 0,
    brightness: 1, tapDelta: 0, tapDir: 0, tapTimer: null, clickTimer: null, cleanupClick: null, cleanupTouch: null,
  }
  session = current
  loading.value = true
  failed.value = false
  controlsVisible.value = true

  try {
    const { default: Artplayer } = await import('artplayer')
    if (!isCurrentSource(current) || containerEl.value !== container) return
    current.ArtplayerRef = Artplayer
    Artplayer.TOUCH_MOVE_RATIO = 0.5
    Artplayer.SEEK_STEP = 5
    Artplayer.CONTROL_HIDE_TIME = AUTO_HIDE_MS
    Artplayer.PLAYBACK_RATE = PLAYBACK_RATES
    Artplayer.FAST_FORWARD_VALUE = 2
    Artplayer.MOBILE_CLICK_PLAY = false
    Artplayer.MOBILE_DBCLICK_PLAY = false
    const useWebFullscreen = !document.fullscreenEnabled
    Artplayer.DBCLICK_FULLSCREEN = !useWebFullscreen
    Artplayer.CONTEXTMENU = false
    Artplayer.LOG_VERSION = false
    Artplayer.RECONNECT_TIME_MAX = 0

    const isMobile = /Android|webOS|iPhone|iPad|iPod|BlackBerry|IEMobile|Opera Mini/i.test(navigator.userAgent)
      || Boolean(window.matchMedia?.('(pointer: coarse)').matches)
    const option = {
      container,
      url: src,
      poster: props.poster || '',
      type: current.live ? 'm3u8' : '',
      theme: '#ff783d',
      lang: locale.value === 'en' ? 'en' : 'zh-cn',
      autoplay,
      playsInline: true,
      playbackRate: true,
      aspectRatio: true,
      setting: true,
      pip: true,
      fullscreen: !useWebFullscreen,
      fullscreenWeb: useWebFullscreen,
      moreVideoAttr: {
        controls: false, playsinline: '', 'webkit-playsinline': '', 'x5-playsinline': '',
        'x5-video-player-type': 'h5',
      },
      hotkey: true,
      lock: true,
      fastForward: true,
      gesture: true,
      miniProgressBar: true,
      autoOrientation: true,
      customType: {
        m3u8: (video, url) => attachHls(current, video, url),
      },
    }
    if (props.qualities?.length > 1) {
      option.quality = props.qualities.map(q => ({ ...q }))
    }

    const art = current.art = new Artplayer(option)
    art.video.setAttribute('playsinline', '')
    art.video.setAttribute('webkit-playsinline', '')
    art.video.setAttribute('x5-playsinline', '')
    art.video.defaultPlaybackRate = playbackRate
    art.video.playbackRate = playbackRate
    art.video.setAttribute('aria-label', displayTitle.value)
    art.template.$player?.setAttribute('tabindex', '-1')
    const focusPlayer = () => {
      if (!isActive(current) || current.art !== art) return
      art.isFocus = true
      art.template.$player?.focus?.({ preventScroll: true })
    }
    focusPlayer()
    requestAnimationFrame(focusPlayer)
    if (!isMobile) current.cleanupClick = bindDesktopClick(current, art, useWebFullscreen)
    current.cleanupTouch = bindTouchGestures(current, art)
    setupMediaSession(current)

    art.on('fullscreenWeb', state => {
      if (isActive(current)) webFullscreen.value = Boolean(state)
    })
    art.on('control', state => {
      if (!isActive(current)) return
      controlsVisible.value = Boolean(state)
      if (state) {
        if (art.video.paused && !loading.value && !failed.value) art.mask.show = true
        scheduleHide(current)
      } else {
        art.mask.show = false
        clearHideTimer(current)
      }
    })
    art.on('dblclick', event => {
      if (!isActive(current) || !isMobile || art.isLock) return
      const rect = art.template.$player.getBoundingClientRect()
      const ratio = (event.clientX - rect.left) / Math.max(1, rect.width)
      if (ratio >= 0.3 && ratio <= 0.7) {
        art.toggle()
        return
      }
      const dir = ratio < 0.3 ? -1 : 1
      if (current.tapDir !== dir) current.tapDelta = 0
      current.tapDir = dir
      current.tapDelta += dir * 10
      if (current.tapTimer) clearTimeout(current.tapTimer)
      current.tapTimer = setTimeout(() => {
        current.tapDelta = 0
        current.tapDir = 0
      }, 900)
      const label = current.tapDelta > 0 ? t('player.seekForward', { sec: current.tapDelta }) : t('player.seekBackward', { sec: -current.tapDelta })
      seekBy(current, dir * 10, label)
    })
    art.on('seek', (actual, requested) => {
      if (!isActive(current)) return
      const dur = art.duration
      if (!Number.isFinite(dur) || dur <= TAIL_MARGIN_SEC) return
      const maxTarget = dur - TAIL_MARGIN_SEC
      if (actual > maxTarget + 0.05 || (Number.isFinite(requested) && requested > maxTarget)) {
        art.video.currentTime = maxTarget
        art.emit('setBar', 'played', maxTarget / dur)
        art.notice.show = `${fmtClock(maxTarget)} / ${fmtClock(dur)}`
      }
    })
    art.on('video:ratechange', () => {
      if (!isActive(current)) return
      const r = art.video.playbackRate
      if (PLAYBACK_RATES.includes(r)) {
        current.playbackRate = r
        savePlayerRate(r)
      }
    })
    art.on('video:durationchange', () => {
      if (isActive(current) && art.duration > 0) {
        const fullSwipeSec = Math.min(300, Math.max(90, art.duration * 0.08))
        Artplayer.TOUCH_MOVE_RATIO = Math.min(0.5, fullSwipeSec / art.duration)
      }
    })
    art.on('video:loadedmetadata', () => restorePlayback(current))
    art.on('video:timeupdate', () => {
      if (isActive(current)) persistProgress(current, false)
    })
    art.on('video:play', () => {
      current.hasStarted = true
      current.userPaused = false
      current.ended = false
      if (controlsVisible.value) scheduleHide(current)
    })
    art.on('video:pause', () => {
      if (current.resumeAt === null && current.hasStarted && art.video.paused && !art.video.ended) {
        current.userPaused = true
      }
      persistProgress(current, true)
      if (isActive(current)) {
        controlsVisible.value = true
        scheduleHide(current)
      }
    })
    art.on('video:waiting', () => {
      if (isActive(current) && !failed.value && !current.ended) loading.value = true
    })
    const onPlaying = () => {
      if (isActive(current)) {
        loading.value = false
        if (!art.isFocus && !document.activeElement?.matches?.('input, textarea, select')) {
          art.isFocus = true
        }
        if (controlsVisible.value) scheduleHide(current)
      }
    }
    art.on('video:loadstart', () => {
      if (isActive(current)) current.switching = false
    })
    art.on('ready', onPlaying)
    art.on('video:canplay', onPlaying)
    art.on('video:playing', onPlaying)
    art.on('video:ended', () => onEnded(current))
    art.on('video:error', () => {
      if (!current.hls && !current.switching) fail(current)
    })
  } catch {
    fail(current)
  }
}

function playbackTime(current) {
  return current.resumeAt ?? current.art?.video.currentTime ?? null
}

function switchSource(current, src, requestedSource = src, shouldPlay = !current.userPaused) {
  const { art, hls } = current
  const resumeAt = playbackTime(current)
  const playbackRate = art?.video.playbackRate ?? current.playbackRate
  if (!art) {
    load(src, resumeAt, shouldPlay, requestedSource, playbackRate)
    return
  }

  current.switching = true
  current.hls = null
  hls?.destroy()

  Object.assign(current, {
    src, requestedSource, resumeAt, resumedNotice: false, autoplay: shouldPlay, playbackRate,
    live: /\.m3u8(?:[?#]|$)/i.test(src) || /\/hls\/playlist(?:[?#]|$)/i.test(src),
    userPaused: !shouldPlay, ended: false, networkRecovered: false, mediaRecovered: false,
  })
  loading.value = true
  failed.value = false
  art.video.autoplay = shouldPlay
  art.video.defaultPlaybackRate = playbackRate
  art.option.type = current.live ? 'm3u8' : ''
  art.url = src
}

function fail(current) {
  if (!isActive(current)) return
  current.hls?.stopLoad()
  clearHideTimer(current)
  loading.value = false
  failed.value = true
  controlsVisible.value = true
}

function handleHlsError(current, data, Hls) {
  if (!isActive(current) || props.task?.status === 'deleted' || !data.fatal) return
  const { hls } = current
  if (data.type === Hls.ErrorTypes.NETWORK_ERROR && data.response?.code !== 404 && !current.networkRecovered) {
    current.networkRecovered = true
    if ([Hls.ErrorDetails.MANIFEST_LOAD_ERROR, Hls.ErrorDetails.MANIFEST_LOAD_TIMEOUT].includes(data.details)) {
      hls.loadSource(current.src)
    } else {
      hls.startLoad()
    }
    return
  } else if (data.type === Hls.ErrorTypes.MEDIA_ERROR && !current.mediaRecovered) {
    current.mediaRecovered = true
    hls.recoverMediaError()
    return
  }
  fail(current)
}

function restorePlayback(current) {
  if (!isActive(current)) return
  const { video } = current.art
  const { resumeAt } = current
  video.defaultPlaybackRate = current.playbackRate
  video.playbackRate = current.playbackRate
  if (resumeAt !== null) {
    current.resumeAt = null
    const target = Math.min(resumeAt, Number.isFinite(video.duration) ? Math.max(0, video.duration - 2) : resumeAt)
    video.currentTime = target
    if (current.resumedNotice && target >= 5) {
      current.resumedNotice = false
      current.art.notice.show = t('player.resumed', { time: fmtClock(target) })
    }
  }
  play(current)
}

function onEnded(current) {
  if (!isActive(current)) return
  current.ended = true
  loading.value = false
  clearResumeTime(current.mediaKey)
  controlsVisible.value = true
  scheduleHide(current)
}

function retry() {
  if (!session) return
  const nextSource = session.src || source.value || session.requestedSource
  switchSource(session, nextSource, session.requestedSource || nextSource, true)
}

function close() {
  release()
  emit('close')
}

watch([() => props.show, containerEl, () => props.task?.id, effectiveMediaKey, source],
  ([show, container, taskId, mediaKey, src]) => {
    if (!show || !container || !src) {
      release()
      loading.value = false
      failed.value = false
      controlsVisible.value = true
    } else if (!session || session.taskId !== taskId || session.mediaKey !== mediaKey || session.container !== container) {
      load(src)
    } else if (src !== session.requestedSource) {
      switchSource(session, src, src)
    }
  }, { flush: 'post' })

function onKeydown(event) {
  if (!props.show) return
  if (event.key === 'Escape') {
    if (event.repeat) return
    if (document.fullscreenElement) return
    event.preventDefault()
    event.stopImmediatePropagation()
    if (session?.art?.fullscreenWeb) {
      session.art.fullscreenWeb = false
      return
    }
    close()
    return
  }
  if (event.defaultPrevented) return
  if (event.target?.matches?.('input, textarea, select')) return
  if (!session?.art) return
  if (event.shiftKey && event.key === 'ArrowLeft') {
    event.preventDefault()
    seekBy(session, -30)
  } else if (event.shiftKey && event.key === 'ArrowRight') {
    event.preventDefault()
    seekBy(session, 30)
  } else if (!event.metaKey && !event.ctrlKey && !event.altKey && (event.key === 'j' || event.key === 'J')) {
    event.preventDefault()
    seekBy(session, -15)
  } else if (!event.metaKey && !event.ctrlKey && !event.altKey && (event.key === 'l' || event.key === 'L')) {
    event.preventDefault()
    seekBy(session, 15)
  }
}

watch(() => props.show, (show, _, onCleanup) => {
  if (!show) return
  if (document.activeElement instanceof HTMLElement) {
    document.activeElement.blur()
  }
  window.addEventListener('keydown', onKeydown, true)
  onCleanup(() => window.removeEventListener('keydown', onKeydown, true))
}, { immediate: true })

onBeforeUnmount(release)
</script>
