<template>
  <van-popup v-model:show="open" teleport="body" round class="host-popup batch-popup" aria-modal="true" aria-labelledby="batch-links-title"
    :close-on-click-overlay="!busy" @opened="onOpened" @closed="restoreFocus" @keydown.tab="trapFocus" @keydown.esc.prevent="close">
    <div class="batch-head">
      <h3 id="batch-links-title">{{ t('batch.title') }}</h3>
      <template v-if="!result">
        <input ref="fileInput" type="file" accept=".txt,.csv,text/plain" hidden @change="onFileChange" />
        <van-button size="mini" plain :disabled="busy" @click="fileInput?.click()">{{ t('batch.importFile') }}</van-button>
      </template>
    </div>

    <div v-if="result" class="batch-result">
      <p class="batch-result-summary" role="status">{{ summaryText }}</p>
      <ul v-if="resultItems.length" class="batch-result-list">
        <li v-for="(item, idx) in resultItems" :key="idx" class="batch-result-item" :class="`is-${item.kind}`">
          <span class="batch-result-url" :title="item.url">{{ shortUrl(item.url) }}</span>
          <span class="batch-result-msg">{{ translateServerMessage(item.message) }}</span>
        </li>
      </ul>
      <div class="host-actions">
        <van-button v-if="retryUrls.length" size="small" plain @click="keepFailed">{{ t('batch.keepFailed') }}</van-button>
        <van-button size="small" type="primary" @click="finish">{{ t('batch.done') }}</van-button>
      </div>
    </div>

    <form v-else @submit.prevent="submit">
      <textarea ref="input" v-model="text" class="token-input batch-links-input" rows="6" :aria-label="t('batch.inputAria')"
        :placeholder="t('batch.placeholder')" aria-describedby="batch-links-count" :disabled="busy" />
      <p id="batch-links-count" class="hint batch-status" role="status">
        <span>{{ t('batch.count', { n: urls.length }) }}</span>
        <span v-if="stats.disabled" class="batch-warn">{{ t('batch.disabledSites', { n: stats.disabled }) }}</span>
        <span v-if="stats.unmatched" class="batch-warn">{{ t('batch.unmatchedSites', { n: stats.unmatched }) }}</span>
      </p>

      <div class="batch-options">
        <div class="batch-field">
          <label for="batch-quality">{{ t('batch.quality') }}</label>
          <select id="batch-quality" v-model="selectedQuality" :disabled="busy">
            <option v-for="option in qualities" :key="option" :value="option">{{ option === 'auto' ? t('batch.qualityAuto') : option }}</option>
          </select>
        </div>
        <div class="batch-field">
          <label for="batch-multistream">{{ t('batch.multiStream') }}</label>
          <select id="batch-multistream" v-model="multiStream" :disabled="busy">
            <option value="first">{{ t('batch.stream.first') }}</option>
            <option value="all">{{ t('batch.stream.all') }}</option>
            <option value="ask">{{ t('batch.stream.ask') }}</option>
          </select>
        </div>
        <div class="batch-toggle">
          <label for="batch-all-episodes">{{ t('batch.allEpisodes') }}</label>
          <van-switch id="batch-all-episodes" v-model="allEpisodes" size="18px" :disabled="busy" />
        </div>
        <div class="batch-toggle">
          <label for="batch-paused">{{ t('batch.paused') }}</label>
          <van-switch id="batch-paused" v-model="paused" size="18px" :disabled="busy" />
        </div>
        <div v-if="stats.direct > 0" class="batch-field batch-field-wide">
          <input v-model.trim="referer" class="token-input batch-referer" type="url" aria-label="Referer"
            :placeholder="t('batch.refererPlaceholder')" :disabled="busy" />
        </div>
      </div>

      <div v-if="busy" class="batch-progress" role="status">
        <div class="batch-progress-head">
          <span>{{ t('batch.progress', { done: progress.done, total: progress.total }) }}</span>
        </div>
        <div class="batch-progress-track">
          <div class="batch-progress-bar" :style="{ width: progressPercent + '%' }" />
        </div>
      </div>

      <div class="host-actions">
        <template v-if="busy">
          <van-button size="small" type="danger" plain :disabled="stopping" @click="stop">{{ t('batch.stop') }}</van-button>
        </template>
        <template v-else>
          <van-button size="small" plain @click="close">{{ t('batch.cancel') }}</van-button>
          <van-button size="small" type="primary" native-type="submit"
            :disabled="!urls.length || creating">{{ t('batch.submit') }}</van-button>
        </template>
      </div>
    </form>
  </van-popup>
</template>

<script setup>
import { computed, nextTick, onUnmounted, ref } from 'vue'
import { usePopupFocus } from '../composables/usePopupFocus'
import { t, translateServerMessage } from '../i18n/index.js'
import { classifyBatchUrls, collectKnownHosts, extractUrls } from '../utils/links'

const props = defineProps(['defaultQuality', 'creating', 'submitBatch', 'sites'])
const open = defineModel({ type: Boolean })
const { restoreFocus, trapFocus } = usePopupFocus(() => open.value)

const input = ref(null)
const fileInput = ref(null)
const text = ref('')
const quality = ref('')
const multiStream = ref('first')
const allEpisodes = ref(false)
const paused = ref(false)
const referer = ref('')
const busy = ref(false)
const stopping = ref(false)
const progress = ref({ done: 0, total: 0, created: 0, skipped: 0, failed: 0 })
const result = ref(null)
let abortController = null

const selectedQuality = computed({
  get: () => quality.value || props.defaultQuality || 'auto',
  set: value => { quality.value = value },
})

const knownHosts = computed(() => collectKnownHosts(props.sites))
const urls = computed(() => extractUrls(text.value, knownHosts.value))
const stats = computed(() => classifyBatchUrls(urls.value, props.sites))
const qualities = computed(() => [...new Set(['2160p', '1080p', '720p', '480p', '360p', 'auto', props.defaultQuality].filter(Boolean))])
const progressPercent = computed(() => {
  if (!progress.value.total) return 0
  return Math.min(100, Math.round((progress.value.done / progress.value.total) * 100))
})

const summaryText = computed(() => {
  const r = result.value
  if (!r) return ''
  const parts = [
    t('batch.summary.created', { n: r.created?.length || 0 }),
    t('batch.summary.skipped', { n: r.skipped?.length || 0 }),
    t('batch.summary.failed', { n: r.failed?.length || 0 }),
  ]
  if (r.remaining?.length) parts.push(t('batch.summary.remaining', { n: r.remaining.length }))
  return parts.join(' · ')
})

const resultItems = computed(() => {
  const r = result.value
  if (!r) return []
  const items = []
  const failedUrls = new Set()
  for (const item of r.failed || []) {
    if (item?.url) failedUrls.add(item.url)
    items.push({ kind: 'failed', url: item?.url || '', message: item?.message || t('batch.item.failed') })
  }
  for (const item of r.need_streams || []) {
    if (item?.url && failedUrls.has(item.url)) continue
    items.push({ kind: 'failed', url: item?.url || '', message: t('batch.item.needStreams') })
  }
  for (const item of r.skipped || []) {
    items.push({ kind: 'skipped', url: item?.url || '', message: item?.message || t('batch.item.skipped') })
  }
  for (const u of r.remaining || []) {
    items.push({ kind: 'remaining', url: u, message: t('batch.item.stopped') })
  }
  return items
})

const retryUrls = computed(() => {
  const r = result.value
  if (!r) return []
  const seen = new Set()
  const list = []
  for (const item of r.failed || []) {
    if (item?.url && !seen.has(item.url)) {
      seen.add(item.url)
      list.push(item.url)
    }
  }
  for (const item of r.need_streams || []) {
    if (item?.url && !seen.has(item.url)) {
      seen.add(item.url)
      list.push(item.url)
    }
  }
  for (const u of r.remaining || []) {
    if (u && !seen.has(u)) {
      seen.add(u)
      list.push(u)
    }
  }
  return list
})

function shortUrl(rawUrl) {
  try {
    const u = new URL(rawUrl)
    const path = u.pathname === '/' ? '' : u.pathname
    return u.hostname + path + u.search
  } catch {
    return rawUrl
  }
}

function onOpened() {
  if (!result.value) input.value?.focus()
}

function close() {
  if (busy.value) return
  if (result.value) {
    finish()
    return
  }
  open.value = false
}

function finish() {
  text.value = ''
  quality.value = ''
  referer.value = ''
  result.value = null
  open.value = false
}

async function keepFailed() {
  text.value = retryUrls.value.join('\n')
  result.value = null
  await nextTick()
  input.value?.focus()
}

async function onFileChange(event) {
  const file = event.target?.files?.[0]
  if (event.target) event.target.value = ''
  if (!file) return
  try {
    const content = await file.text()
    if (!content) return
    text.value = text.value.trim() ? `${text.value.trimEnd()}\n${content}` : content
  } catch {
    // ignore unreadable file
  }
}

function stop() {
  if (!busy.value || stopping.value) return
  stopping.value = true
  abortController?.abort()
}

async function submit() {
  if (!urls.value.length || busy.value || props.creating) return
  busy.value = true
  stopping.value = false
  const controller = new AbortController()
  abortController = controller
  progress.value = { done: 0, total: urls.value.length, created: 0, skipped: 0, failed: 0 }

  const payload = {
    urls: urls.value,
    quality: selectedQuality.value,
    multi_stream: multiStream.value,
    all_episodes: allEpisodes.value,
    paused: paused.value,
    chunkSize: 1,
    signal: controller.signal,
    onProgress: p => { progress.value = p },
  }
  if (stats.value.direct > 0 && referer.value) {
    payload.referer = referer.value
  }

  try {
    const res = await props.submitBatch(payload, { toast: 'success' })
    if (!res) return
    const hasIssues = Boolean(
      res.failed?.length || res.need_streams?.length || res.cancelled || res.remaining?.length
    )
    if (!hasIssues) {
      finish()
    } else {
      result.value = res
    }
  } finally {
    abortController = null
    busy.value = false
    stopping.value = false
    await nextTick()
    if (open.value && !result.value) input.value?.focus()
  }
}

onUnmounted(() => {
  abortController?.abort()
})
</script>
