import { computed, ref, watch } from 'vue'
import { api } from '../api'
import { t } from '../i18n/index.js'
import { stopAllCardPreviews } from './useCardPreview'
import { findTaskForMedia, playableVariant } from '../utils/format'
import { notify } from '../utils/notify'

const DETAIL_CACHE_TTL_MS = 5 * 60 * 1000

export function useDetail({
  tasks,
  creating,
  createTasks,
  showCreatedTasks,
  getLastSearchGroup,
  toastError,
}) {
  const detailOpen = ref(false)
  const detailLoading = ref(false)
  const detailError = ref('')
  const detail = ref(null)
  const detailSource = ref(null)
  const resolveId = ref('')
  const streams = ref([])
  const activeStreamId = ref('')
  const streamSel = ref([])
  const streamProbes = ref({})
  const streamProbing = ref(false)
  const variants = ref([])
  const quality = ref('')
  const streamQualities = ref({})
  const episodes = ref([])
  const episodeSel = ref([])
  const seriesCreated = ref(false)
  const detailCache = new Map()
  let detailRequest = 0
  let detailController = null
  let probeRequest = 0
  let probeController = null

  const activeStream = computed(() =>
    streams.value.find(s => s.id === activeStreamId.value) || streams.value[0] || null
  )

  watch(quality, q => {
    if (activeStreamId.value && q) {
      streamQualities.value = { ...streamQualities.value, [activeStreamId.value]: q }
    }
  })

  watch(detailOpen, open => {
    if (open) return
    detailRequest++
    probeRequest++
    detailController?.abort()
    detailController = null
    probeController?.abort()
    probeController = null
    detailLoading.value = false
    streamProbing.value = false
  }, { flush: 'sync' })

  function applyStreamVariants(streamId, list) {
    variants.value = list || []
    const remembered = streamQualities.value[streamId]
    if (remembered && variants.value.some(v => v.label === remembered && playableVariant(v))) {
      quality.value = remembered
      return
    }
    const st = streams.value.find(s => s.id === streamId) || streams.value[0] || null
    const existing = detail.value?.kind === 'single'
      ? findTaskForMedia(tasks?.value, detail.value, { streamKey: st?.key || '', latestFirst: true })
      : undefined
    if (existing?.quality) {
      const qLower = existing.quality.toLowerCase()
      const matched = variants.value.find(v => v.label.toLowerCase() === qLower && playableVariant(v))
      if (matched) {
        quality.value = matched.label
        return
      }
    }
    quality.value = variants.value.find(playableVariant)?.label || 'auto'
  }

  function applyDetail(r) {
    resolveId.value = r.resolve_id || ''
    detail.value = r.media
    streams.value = r.media?.streams || []
    streamProbes.value = { ...(r.stream_probes || {}) }
    streamQualities.value = {}
    const firstId = streams.value[0]?.id || ''
    activeStreamId.value = firstId
    streamSel.value = firstId ? [firstId] : []
    const firstVariants = (firstId && streamProbes.value[firstId]?.variants) || r.variants || []
    applyStreamVariants(firstId, firstVariants)
    episodes.value = r.media.episodes || []
    episodeSel.value = episodes.value.map(e => e.url)
  }

  async function selectStream(streamId) {
    if (!streamId || streamId === activeStreamId.value) return
    activeStreamId.value = streamId
    probeRequest++
    probeController?.abort()
    probeController = null
    streamProbing.value = false

    const cached = streamProbes.value[streamId]
    if (cached) {
      applyStreamVariants(streamId, cached.variants || [])
      return
    }
    variants.value = []
    quality.value = 'auto'
    if (!resolveId.value) return
    const reqId = probeRequest
    const snapId = resolveId.value
    probeController = new AbortController()
    streamProbing.value = true
    try {
      const res = await api.probe(
        { resolve_id: snapId, stream_id: streamId },
        { signal: probeController.signal },
      )
      if (reqId !== probeRequest || snapId !== resolveId.value) return
      streamProbes.value = {
        ...streamProbes.value,
        [streamId]: { ok: Boolean(res.ok), error: res.error || '', variants: res.variants || [] },
      }
      if (activeStreamId.value === streamId) {
        applyStreamVariants(streamId, res.variants || [])
      }
    } catch (e) {
      if (reqId !== probeRequest || probeController?.signal?.aborted) return
      if (e?.status === 409 || e?.code === 'conflict') {
        notify(t('detail.snapshotExpired'))
        if (detailSource.value) openDetail(detailSource.value, { bypassCache: true })
        return
      }
      streamProbes.value = {
        ...streamProbes.value,
        [streamId]: { ok: false, error: e?.message || t('detail.probeFailed'), variants: [] },
      }
    } finally {
      if (reqId === probeRequest) {
        probeController = null
        streamProbing.value = false
      }
    }
  }

  function openSearchDetail(hit) {
    return openDetail({ ...hit, group: getLastSearchGroup() })
  }

  function retryDetail() {
    if (detailSource.value) openDetail(detailSource.value, { bypassCache: true })
  }

  async function openDetail(hit, { bypassCache = false } = {}) {
    stopAllCardPreviews()
    const request = ++detailRequest
    probeRequest++
    detailController?.abort()
    detailController = null
    probeController?.abort()
    probeController = null
    streamProbing.value = false

    const key = `${hit.url}|${hit.provider || ''}`
    detailOpen.value = true
    seriesCreated.value = false
    detail.value = null
    detailError.value = ''
    detailSource.value = hit
    resolveId.value = ''
    streams.value = []
    activeStreamId.value = ''
    streamSel.value = []
    streamProbes.value = {}
    variants.value = []
    episodes.value = []
    episodeSel.value = []

    const cached = !bypassCache ? detailCache.get(key) : null
    if (cached && cached.expires > Date.now()) {
      detailLoading.value = false
      applyDetail(cached.data)
      return
    }
    detailCache.delete(key)

    const controller = new AbortController()
    detailController = controller
    detailLoading.value = true
    try {
      const r = await api.resolve(
        { url: hit.url, provider: hit.provider || '', bypass_cache: Boolean(bypassCache) },
        { signal: controller.signal },
      )
      if (request !== detailRequest || controller.signal.aborted) return
      if (detailCache.size > 40) detailCache.clear()
      detailCache.set(key, { data: r, expires: Date.now() + DETAIL_CACHE_TTL_MS })
      applyDetail(r)
    } catch (e) {
      if (request !== detailRequest || controller.signal.aborted) return
      detailController = null
      detailError.value = e.message || t('detail.resolveFailed')
    } finally {
      if (request === detailRequest) {
        detailController = null
        detailLoading.value = false
      }
    }
  }

  async function startDownload(opts) {
    if (!detail.value || creating.value) return
    const isSeries = detail.value.kind === 'series'
    if (isSeries && episodeSel.value.length === 0) {
      notify(t('detail.selectEpisodes'))
      return
    }
    const isMultiStream = !isSeries && streams.value.length > 1 && detail.value.stream_mode === 'all'
    if (isMultiStream && streamSel.value.length === 0) {
      notify(t('detail.selectStreams'))
      return
    }

    let payload
    if (isSeries) {
      const selectedEpisodes = episodes.value.map(ep => ep.url).filter(u => episodeSel.value.includes(u))
      payload = resolveId.value
        ? { resolve_id: resolveId.value, quality: quality.value, episodes: selectedEpisodes, force: Boolean(opts?.force) }
        : { url: detail.value.url, provider: detail.value.provider, quality: quality.value, episodes: selectedEpisodes, force: Boolean(opts?.force) }
    } else {
      const selectedIds = isMultiStream
        ? streams.value.map(s => s.id).filter(id => streamSel.value.includes(id))
        : [activeStreamId.value || streams.value[0]?.id || 's1']
      payload = {
        resolve_id: resolveId.value,
        streams: selectedIds.map(id => ({
          id,
          quality: id === activeStreamId.value
            ? (quality.value || 'auto')
            : (streamQualities.value[id] || 'auto'),
        })),
        force: Boolean(opts?.force),
      }
    }

    const request = detailRequest
    try {
      const r = await createTasks(payload)
      showCreatedTasks(r)
      if (r.created?.length && request === detailRequest && isSeries) {
        seriesCreated.value = true
      }
    } catch (e) {
      if (e?.status === 409 || e?.code === 'conflict') {
        notify(t('detail.snapshotExpired'))
        if (detailSource.value) openDetail(detailSource.value, { bypassCache: true })
        return
      }
      toastError(e)
    }
  }

  function cleanupDetail() {
    detailRequest++
    probeRequest++
    detailController?.abort()
    probeController?.abort()
  }

  return {
    detailOpen,
    detailLoading,
    detailError,
    detail,
    detailSource,
    resolveId,
    streams,
    activeStreamId,
    activeStream,
    streamSel,
    streamProbes,
    streamProbing,
    variants,
    quality,
    episodes,
    episodeSel,
    seriesCreated,
    selectStream,
    openDetail,
    openSearchDetail,
    retryDetail,
    startDownload,
    cleanupDetail,
  }
}
