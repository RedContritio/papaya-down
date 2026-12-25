<template>
  <div class="detail-page">
    <header class="detail-bar">
      <button class="icon-btn detail-back" type="button" :title="t('detail.back')" :aria-label="t('detail.back')" @click="close">
        <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false">
          <path d="M15 5l-7 7 7 7" />
        </svg>
      </button>
      <van-button v-if="code" class="detail-bar-title detail-code" size="small" plain icon="description"
        :aria-label="t('detail.copyCodeAria', { code })" @click="copyCode">{{ code }}</van-button>
      <div v-else class="detail-bar-title">{{ t('detail.title') }}</div>
      <button v-if="detail?.url && !loading" type="button" class="icon-btn detail-favorite" :class="{ 'is-active': favorite }"
        :title="favorite ? t('detail.unfavorite') : t('detail.favorite')" :aria-label="favorite ? t('detail.unfavorite') : t('detail.favorite')"
        :aria-pressed="favorite" :disabled="favoritePending" @click="emit('toggle-favorite')">
        <svg viewBox="0 0 24 24" :fill="favorite ? 'currentColor' : 'none'" stroke="currentColor"
          stroke-width="1.7" stroke-linejoin="round" aria-hidden="true" focusable="false">
          <path d="m12 3 2.8 5.7 6.2.9-4.5 4.4 1.1 6.2-5.6-3-5.6 3 1.1-6.2L3 9.6l6.2-.9L12 3Z" />
        </svg>
      </button>
      <span v-else class="detail-bar-spacer"></span>
    </header>

    <div class="detail-scroll">
      <div v-if="loading" class="detail-loading">
        <div class="skeleton skeleton-cover"></div>
        <div class="skeleton skeleton-line w70"></div>
        <div class="skeleton skeleton-line w50"></div>
        <div class="loading-hint"><van-loading size="18" /> {{ t('detail.loading') }}</div>
      </div>

      <div v-else-if="error" class="detail-error" role="alert">
        <p>{{ translateServerMessage(error) }}</p>
        <van-button size="small" type="primary" @click="emit('retry-detail')">{{ t('detail.retry') }}</van-button>
      </div>

      <template v-else-if="detail">
        <div class="hero" v-if="detail.cover || detail.preview">
          <div v-if="detail.preview" class="media-switch" role="group" :aria-label="t('detail.media')">
            <button type="button" :aria-pressed="!showPreview" @click="selectCover">{{ t('detail.cover') }}</button>
            <button type="button" :aria-pressed="showPreview" @click="selectPreview">{{ t('detail.preview') }}</button>
          </div>
          <div v-show="!showPreview" class="hero-cover">
            <img v-if="detail.cover" :key="detail.cover" :src="coverUrl(detail)" alt="" @error="hideImg" />
            <div v-else class="hero-empty">{{ t('detail.noCover') }}</div>
            <button v-if="detail.kind === 'single' && canPlayDetail" class="hero-play" type="button"
              :title="t('detail.play')" :aria-label="t('detail.play')" @click="playDetail">
              <svg viewBox="0 0 24 24" fill="currentColor" aria-hidden="true" focusable="false">
                <path d="M7 5.2v13.6c0 .8.9 1.3 1.6.9l10.8-6.8c.6-.4.6-1.4 0-1.8L8.6 4.3C7.9 3.9 7 4.4 7 5.2Z" />
              </svg>
            </button>
          </div>
          <div v-if="showPreview" class="hero-video">
            <div ref="previewEl" class="preview-art" />
            <div v-if="previewError" class="media-feedback" role="alert">
              <span>{{ t('detail.previewError') }}</span>
              <van-button size="small" @click="retryPreview">{{ t('detail.retry') }}</van-button>
            </div>
            <div v-else-if="previewLoading" class="media-feedback buffering" role="status">
              <van-loading size="18" /> {{ t('detail.previewLoading') }}
            </div>
          </div>
        </div>

        <div class="detail-content">
          <h2 class="detail-title">{{ detail.title }}</h2>
          <div class="detail-sub">{{ detail.code || detail.slug }} · {{ detail.site }} · {{ detail.provider }}</div>
          <dl v-if="detail.release_date || metadataGroups.length" class="detail-metadata">
            <div v-if="detail.release_date"><dt>{{ t('detail.releaseDate') }}</dt><dd>{{ detail.release_date }}</dd></div>
            <div v-for="metadata in metadataGroups" :key="metadata.kind">
              <dt>{{ kindLabel(metadata.kind) }}</dt>
              <dd class="bookmark-list" v-auto-animate>
                <div v-for="{ query, saved } in visibleEntries(metadata)" :key="query" class="bookmark-chip">
                  <button type="button" class="bookmark-label" :aria-label="t('detail.searchMetaAria', { kind: kindLabel(metadata.kind), query })"
                    @click="emit('quick-search', { query, kind: metadata.kind, group })"><span>{{ query }}</span></button>
                  <button type="button" class="bookmark-side bookmark-star" :aria-pressed="saved"
                    :aria-label="t('detail.bookmarkMetaAria', { kind: kindLabel(metadata.kind), query })" :disabled="pendingBookmarks.has(bookmarkKey(query, group, metadata.kind))"
                    @click="emit('toggle-bookmark', { query, kind: metadata.kind, group })">{{ saved ? '★' : '☆' }}</button>
                </div>
                <button v-if="metadata.kind === 'genre' && metadata.entries.length > 6" type="button"
                  class="bookmark-control" :aria-expanded="genresExpanded" @click="genresExpanded = !genresExpanded">
                  {{ genresExpanded ? t('detail.collapse') : `+${metadata.entries.length - 6}` }}
                </button>
              </dd>
            </div>
          </dl>

          <template v-if="detail.kind === 'series'">
            <div class="list-title">{{ t('detail.episodesTitle', { selected: episodeSel.length, total: episodes.length }) }}</div>
            <div class="eps" v-auto-animate>
              <button type="button" v-for="ep in episodes" :key="ep.url" class="ep" :class="{ active: episodeSel.includes(ep.url) }" :aria-pressed="episodeSel.includes(ep.url)" @click="toggleEpisode(ep.url)">
                {{ ep.name }}
              </button>
            </div>
            <div class="task-actions">
              <van-button size="small" plain @click="episodeSel = episodes.map(e => e.url)">{{ t('detail.selectAll') }}</van-button>
              <van-button size="small" plain @click="episodeSel = []">{{ t('detail.clearSelection') }}</van-button>
            </div>
          </template>

          <template v-else>
            <template v-if="streams.length > 1">
              <div class="list-title">{{ isMultiStreamSelect ? t('detail.streamsTitle', { selected: streamSel.length, total: streams.length }) : t('detail.streamsSingleTitle', { total: streams.length }) }}</div>
              <div class="eps" v-auto-animate>
                <button type="button" v-for="st in streams" :key="st.id" class="ep"
                  :class="isMultiStreamSelect ? { active: streamSel.includes(st.id), current: activeStreamId === st.id } : { active: activeStreamId === st.id }"
                  :aria-pressed="isMultiStreamSelect ? streamSel.includes(st.id) : activeStreamId === st.id"
                  @click="onStreamClick(st.id)">
                  {{ st.label || st.id }}
                </button>
              </div>
              <div v-if="isMultiStreamSelect" class="task-actions">
                <van-button size="small" plain @click="streamSel = streams.map(s => s.id)">{{ t('detail.selectAll') }}</van-button>
                <van-button size="small" plain @click="streamSel = activeStreamId ? [activeStreamId] : []">{{ t('detail.currentOnly') }}</van-button>
              </div>
            </template>

            <div class="list-title">{{ t('detail.quality') }}<span v-if="streamProbing">{{ t('detail.probing') }}</span></div>
            <div role="radiogroup" :aria-label="t('detail.quality')" v-auto-animate>
              <button v-for="v in displayedVariants" :key="v.label" type="button" role="radio" class="variant"
                :class="{ active: quality === v.label }" :aria-checked="quality === v.label"
                :disabled="!playableVariant(v)" @click="quality = v.label">
                <span>
                  <span class="k">{{ v.label }}</span>
                  <span class="v">{{ v.width }}×{{ v.height }} · {{ fmtEta(v.duration) }}</span>
                </span>
                <span class="v">{{ fmtBytes(v.size_est) }}</span>
              </button>
            </div>
            <div v-if="!streamProbing && variants.length === 0" class="hint">{{ t('detail.noVariants') }}</div>
          </template>
        </div>
      </template>
    </div>

    <div class="detail-bottom" v-if="detail && !loading">
      <div class="detail-dock">
        <div v-if="taskInProgress" class="dock-progress" role="status">
          <van-progress class="task-progress" :percentage="taskPct(dockTask)" :show-pivot="false" />
          <div class="task-line">
            <span>{{ translateServerMessage(dockTask.message) || phaseLabel(dockTask.phase) || taskStatusLabel(dockTask.status) }}</span>
            <span v-if="dockTask.phase === 'download'">{{ fmtSpeed(dockTask.speed) }} · {{ t('detail.segments', { done: dockTask.done, total: dockTask.total }) }}</span>
            <span v-else-if="dockTask.total > 0">{{ t('detail.segments', { done: dockTask.done, total: dockTask.total }) }}</span>
          </div>
        </div>
        <div v-else-if="taskNeedsRetry" class="dock-status" role="status">
          <span class="status" :class="dockTask.status">{{ taskStatusLabel(dockTask.status) }}</span>
          <span>{{ translateServerMessage(dockTask.error || dockTask.message) }}</span>
        </div>
        <div class="dock-actions">
          <template v-if="taskInProgress">
            <van-button type="primary" @click="playDetail">{{ t('detail.play') }}</van-button>
            <van-button plain @click="emit('tasks')">{{ t('detail.tasks') }}</van-button>
          </template>
          <template v-else-if="dockTask?.status === 'done'">
            <van-button type="primary" @click="playDetail">{{ t('detail.play') }}</van-button>
            <van-button plain :loading="creating" :disabled="downloadDisabled" @click="emit('download', { force: true })">{{ t('detail.redownload') }}</van-button>
          </template>
          <template v-else-if="taskNeedsRetry">
            <van-button type="primary" :loading="pendingTasks.get(dockTask.id) === 'retry'" :disabled="pendingTasks.has(dockTask.id) || creating" @click="emit('retry', dockTask)">
              {{ dockTask.status === 'error' ? t('detail.retry') : t('detail.resume') }}
            </van-button>
            <van-button plain v-if="isLiveTask(dockTask) || streamSrc" @click="playDetail">{{ t('detail.play') }}</van-button>
            <van-button plain :loading="creating" :disabled="pendingTasks.has(dockTask.id) || downloadDisabled" @click="emit('download', { force: true })">{{ t('detail.redownload') }}</van-button>
          </template>
          <template v-else>
            <van-button type="primary" :loading="creating" :disabled="downloadDisabled" @click="emit('download', { force: false })">
              {{ downloadBtnLabel }}
            </van-button>
            <van-button v-if="detail.kind === 'single' && canPlayDetail" plain @click="playDetail">{{ t('detail.play') }}</van-button>
            <van-button v-if="seriesCreated" plain @click="emit('tasks')">{{ t('detail.tasks') }}</van-button>
          </template>
        </div>
      </div>
    </div>
  </div>
</template>

<script setup>
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { hlsPlaylistUrl, url } from '../api'
import { copyPath } from '../host'
import { t, translateServerMessage, useI18n } from '../i18n/index.js'
import { bookmarkKey, bookmarkKinds, findBookmark, seriesPrefix } from '../utils/bookmarks'
import { coverUrl, findTaskForMedia, fmtBytes, fmtEta, fmtSpeed, hideImg, mediaIdentityKey, playableVariant, taskPct, uniqueVariants } from '../utils/format'
import { notify, notifyError } from '../utils/notify'

const { locale } = useI18n()
const kindLabel = kind => Object.hasOwn(bookmarkKinds, kind) ? t(`search.kind.${kind}`) : kind
const KNOWN_PHASES = new Set(['probe', 'download', 'finalize', 'remux', 'transcode', 'meta', 'upload'])
const phaseLabel = phase => KNOWN_PHASES.has(phase) ? t(`detail.phase.${phase}`) : ''
const KNOWN_STATUSES = new Set(['queued', 'running', 'paused', 'done', 'error'])
const taskStatusLabel = status => KNOWN_STATUSES.has(status) ? t(`detail.status.${status}`) : status

const props = defineProps(['detail', 'loading', 'error', 'variants', 'episodes', 'streams', 'activeStreamId', 'streamProbing',
  'tasks', 'pendingTasks', 'creating', 'seriesCreated',
  'bookmarks', 'pendingBookmarks', 'group', 'favorite', 'favoritePending'])
const emit = defineEmits(['close', 'download', 'retry', 'retry-detail', 'play', 'play-online', 'tasks', 'quick-search', 'toggle-bookmark', 'toggle-favorite', 'select-stream'])
const quality = defineModel('quality', { type: String })
const episodeSel = defineModel('episodeSel', { type: Array })
const streamSel = defineModel('streamSel', { type: Array, default: () => [] })
const code = computed(() => props.detail?.code || props.detail?.slug)
const genresExpanded = ref(false)
const activeStream = computed(() =>
  (props.streams || []).find(s => s.id === props.activeStreamId) || props.streams?.[0] || null
)
const isMultiStreamSelect = computed(() => (props.streams?.length || 0) > 1 && props.detail?.stream_mode === 'all')
const multiStreamSelectionDiffers = computed(() =>
  isMultiStreamSelect.value && (
    streamSel.value.some(id => id !== activeStream.value?.id) ||
    !streamSel.value.includes(activeStream.value?.id)
  )
)
const downloadBtnLabel = computed(() => {
  if (props.detail?.kind === 'series') return t('detail.downloadEpisodes', { count: episodeSel.value.length })
  if (isMultiStreamSelect.value) {
    return t('detail.downloadStreams', { count: streamSel.value.length })
  }
  const q = quality.value === 'auto' ? t('detail.qualityAuto') : quality.value
  return t('detail.downloadQuality', { quality: q })
})

function onStreamClick(id) {
  if (!isMultiStreamSelect.value) {
    streamSel.value = [id]
    if (id !== props.activeStreamId) emit('select-stream', id)
    return
  }
  if (id === props.activeStreamId) {
    if (streamSel.value.includes(id)) streamSel.value = streamSel.value.filter(x => x !== id)
    else streamSel.value = [...streamSel.value, id]
    return
  }
  if (!streamSel.value.includes(id)) streamSel.value = [...streamSel.value, id]
  emit('select-stream', id)
}

async function copyCode() {
  const value = code.value
  if (await copyPath(value)) notify(t('detail.copied', { value }))
  else notifyError(t('detail.copyFailed'))
}

function visibleEntries({ kind, entries }) {
  return kind === 'genre' && !genresExpanded.value ? entries.slice(0, 6) : entries
}

const metadataGroups = computed(() => {
  const media = props.detail
  return [
    { kind: 'cast', queries: media?.cast || [] },
    { kind: 'genre', queries: media?.genres || [] },
    { kind: 'studio', queries: [media?.studio] },
    { kind: 'director', queries: [media?.director] },
    { kind: 'series', queries: [seriesPrefix(media?.code) || seriesPrefix(media?.slug)] },
  ].map(({ kind, queries }) => ({
    kind,
    entries: [...new Set(queries.map(query => query?.trim()).filter(Boolean))]
      .map(query => ({ query, saved: Boolean(findBookmark(props.bookmarks, query, props.group, kind)) })),
  })).filter(metadata => metadata.entries.length)
})

const displayedVariants = computed(() => uniqueVariants(props.variants))
const activeTask = computed(() => {
  if (props.detail?.kind !== 'single') return undefined
  const streamKey = activeStream.value?.key || ''
  return findTaskForMedia(props.tasks, props.detail, { quality: quality.value, streamKey, latestFirst: true })
    || findTaskForMedia(props.tasks, props.detail, { streamKey, latestFirst: true })
})
const dockTask = computed(() => (multiStreamSelectionDiffers.value ? undefined : activeTask.value))
const downloadDisabled = computed(() => {
  if (props.streamProbing) return true
  if (props.detail?.kind === 'series') return episodeSel.value.length === 0
  if (isMultiStreamSelect.value && streamSel.value.length === 0) return true
  if (!multiStreamSelectionDiffers.value && (props.variants?.length || 0) > 0 && !displayedVariants.value.some(playableVariant)) {
    return true
  }
  return false
})
const streamSrc = computed(() => {
  const d = props.detail
  if (!d || d.kind !== 'single') return ''
  const st = activeStream.value
  const selected = displayedVariants.value.find(v => v.label === quality.value && playableVariant(v))
    || displayedVariants.value.find(playableVariant)
  const raw = selected?.url || st?.url || d.meta?.sources?.master || ''
  const referer = st?.referer || d.referer || d.meta?.referer || ''
  return raw ? hlsPlaylistUrl(raw, referer) : ''
})
const isLiveTask = task => Boolean(task?.id && ['running', 'queued', 'paused'].includes(task.status))
const canPlayDetail = computed(() => activeTask.value?.status === 'done' || isLiveTask(activeTask.value) || Boolean(streamSrc.value))
function playDetail() {
  if (activeTask.value?.status === 'done' || isLiveTask(activeTask.value)) {
    emit('play', activeTask.value)
  } else if (streamSrc.value) {
    const d = props.detail
    const st = activeStream.value
    const referer = st?.referer || d?.referer || d?.meta?.referer || ''
    const playable = displayedVariants.value.filter(playableVariant)
    const selected = playable.find(v => v.label === quality.value) || playable[0]
    const qualities = playable.map(v => ({
      html: v.label,
      url: hlsPlaylistUrl(v.url, referer),
      default: v.label === selected?.label,
    }))
    const mediaKey = mediaIdentityKey(d, st?.key || '') || streamSrc.value
    emit('play-online', {
      src: streamSrc.value,
      title: (props.streams?.length || 0) > 1 && st?.label ? `${d?.title || code.value} · ${st.label}` : (d?.title || code.value),
      poster: coverUrl(d),
      mediaKey,
      qualities: qualities.length > 1 ? qualities : [],
    })
  }
}
const taskInProgress = computed(() => ['queued', 'running'].includes(dockTask.value?.status))
const taskNeedsRetry = computed(() => ['paused', 'error'].includes(dockTask.value?.status))

const previewEl = ref(null)
const showPreview = ref(false)
const previewLoading = ref(false)
const previewError = ref(false)
const attempt = ref(0)
let previewSession = null
const previewSrc = computed(() => {
  const d = props.detail
  if (!d?.preview) return undefined
  const params = new URLSearchParams({ url: d.preview, slug: d.slug || '', page: d.url })
  if (attempt.value) params.set('t', attempt.value)
  return url('/api/v1/preview?' + params)
})

function pausePreview() {
  if (!previewSession) return
  previewSession.autoplay = false
  const video = previewSession.art?.video
  if (video) {
    video.autoplay = false
    video.pause()
  }
}

function selectCover() {
  showPreview.value = false
}

function selectPreview() {
  showPreview.value = true
}

function retryPreview() {
  attempt.value++
}

watch([showPreview, previewSrc, () => props.loading], async ([show, src, loading], _, onCleanup) => {
  previewLoading.value = false
  previewError.value = false
  if (!show || !src || loading) return

  const session = { art: null, autoplay: true }
  previewSession = session
  previewLoading.value = true
  onCleanup(() => {
    previewSession = null
    session.art?.destroy()
  })

  const setBuffering = value => {
    if (previewSession === session && !previewError.value) previewLoading.value = value
  }
  const fail = () => {
    if (previewSession !== session) return
    previewLoading.value = false
    previewError.value = true
  }

  try {
    await nextTick()
    if (previewSession !== session) return
    const { default: Artplayer } = await import('artplayer')
    if (previewSession !== session || !previewEl.value) return
    const useWebFullscreen = !document.fullscreenEnabled
    Artplayer.DBCLICK_FULLSCREEN = !useWebFullscreen
    Artplayer.RECONNECT_TIME_MAX = 0
    const art = session.art = new Artplayer({
      container: previewEl.value,
      url: src,
      theme: '#ff783d',
      lang: locale.value === 'en' ? 'en' : 'zh-cn',
      autoplay: session.autoplay,
      playsInline: true,
      playbackRate: true,
      fullscreen: !useWebFullscreen,
      fullscreenWeb: useWebFullscreen,
      moreVideoAttr: {
        controls: false, playsinline: '', 'webkit-playsinline': '', 'x5-playsinline': '',
        'x5-video-player-type': 'h5',
      },
      autoOrientation: useWebFullscreen,
      gesture: true,
      fastForward: true,
      miniProgressBar: true,
      setting: true,
    })
    art.video.setAttribute('playsinline', '')
    art.video.setAttribute('webkit-playsinline', '')
    art.video.setAttribute('x5-playsinline', '')
    art.video.setAttribute('aria-label', t('detail.preview'))
    for (const event of ['ready', 'video:canplay', 'video:playing', 'video:pause']) {
      art.on(event, () => setBuffering(false))
    }
    art.on('video:waiting', () => setBuffering(true))
    art.on('video:error', fail)
  } catch {
    fail()
  }
}, { flush: 'sync' })

function close() {
  selectCover()
  emit('close')
}

function toggleEpisode(episodeUrl) {
  episodeSel.value = episodeSel.value.includes(episodeUrl)
    ? episodeSel.value.filter(u => u !== episodeUrl)
    : [...episodeSel.value, episodeUrl]
}

watch(() => props.detail?.url, () => {
  selectCover()
  attempt.value = 0
  genresExpanded.value = false
}, { flush: 'sync' })
function onKeydown(event) {
  if (event.key !== 'Escape' || event.repeat || event.defaultPrevented || document.fullscreenElement) return
  const popupOpen = Array.from(document.querySelectorAll('.van-popup, .van-dialog')).some(el =>
    el.getClientRects().length > 0 && getComputedStyle(el).visibility === 'visible')
  if (!popupOpen) close()
}

onMounted(() => window.addEventListener('keydown', onKeydown))
onBeforeUnmount(() => {
  window.removeEventListener('keydown', onKeydown)
  selectCover()
})
defineExpose({ pausePreview })
</script>
