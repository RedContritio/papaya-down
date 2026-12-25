<template>
  <div class="app" :class="{ 'has-player': playerOpen }">
    <nav class="rail" :aria-label="t('nav.main')">
      <div class="brand">
        <span class="brand-mark" aria-hidden="true">
          <svg viewBox="0 0 512 512" fill="none">
            <path fill="#FF783D" stroke="#103F32" stroke-width="22"
                  d="M276 36C373 36 382 121 414 192C434 236 448 272 448 309C448 408 367 476 256 476C145 476 64 408 64 309C64 249 92 205 124 157C164 97 189 36 276 36Z"/>
            <g fill="#103F32">
              <ellipse cx="256" cy="124" rx="21" ry="26" transform="rotate(12 256 124)"/>
              <ellipse cx="256" cy="196" rx="22" ry="27" transform="rotate(-8 256 196)"/>
              <ellipse cx="256" cy="268" rx="22" ry="27"/>
              <ellipse cx="154" cy="276" rx="22" ry="28" transform="rotate(-43 154 276)"/>
              <ellipse cx="205" cy="330" rx="22" ry="28" transform="rotate(-43 205 330)"/>
              <path d="M233 380C233 349 279 349 279 380C279 394 265 412 256 412C247 412 233 394 233 380Z"/>
              <ellipse cx="307" cy="330" rx="22" ry="28" transform="rotate(43 307 330)"/>
              <ellipse cx="358" cy="276" rx="22" ry="28" transform="rotate(43 358 276)"/>
            </g>
          </svg>
        </span>
        {{ t('app.name') }}
      </div>
      <button v-for="item in tabs" :key="item.id" class="nav-item" :class="{ active: tab === item.id }"
        :aria-current="tab === item.id ? 'page' : undefined" @click="selectTab(item.id)">
        <svg class="nav-icon" viewBox="0 0 24 24" width="18" height="18" fill="none" stroke="currentColor"
          stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false">
          <path :d="item.icon" />
        </svg>
        <span>{{ item.name }}</span>
        <span v-if="item.id === 'tasks' && activeTaskCount" class="nav-count">{{ activeTaskCount }}</span>
        <span v-if="item.id === 'favorites' && favorites.length" class="nav-count">{{ favorites.length }}</span>
      </button>
      <div class="rail-foot">
        <div v-if="boot">{{ boot.version }}</div>
        <div v-if="boot">{{ t('nav.siteCount', { n: (sites ?? boot).sites.length }) }}</div>
      </div>
    </nav>

    <main class="main">
      <div class="topbar">
        <h1>{{ currentTitle }}</h1>
        <button v-if="boot?.ffmpeg && !boot.ffmpeg.found" type="button" class="pill warning pill-btn" @click="openFFmpegHelp">
          ● {{ t('ffmpeg.missing') }}
        </button>
      </div>

      <Transition name="feedback">
        <div v-if="bootstrapError" class="panel">
          <div role="alert">{{ bootstrapError }}</div>
          <div class="task-actions">
            <van-button size="small" type="primary" :loading="bootstrapPending" @click="initializeSession">{{ t('common.retry') }}</van-button>
          </div>
        </div>
      </Transition>

      <SearchView ref="searchView" v-show="tab === 'search'" :active="tab === 'search'" v-model:query="searchQ" v-model:group="group" v-model:search-kind="searchKind"
        v-model:active-provider="activeSearchProvider"
        :boot="sites ?? boot" :group-choices="groupChoices" :searching="searching" :sections="sections" :tasks="tasks"
        :pending-pages="pendingSearchPages" :sort="searchSort" :filter="searchFilter" :undownloaded-only="undownloadedOnly" :bookmarks="bookmarks" :pending-bookmarks="pendingBookmarks" :last-query="lastSearchQ"
        :favorite-urls="favoriteUrls" :pending-favorites="pendingFavorites" :history="history" :history-pending="historyPending"
        @toggle-favorite="toggleSearchFavorite" @remove-history="removeHistory" @clear-history="clearSearchHistory"
        @batch="batchOpen = true" @search="startSearch" @page-change="changeSearchPage"
        @sort-change="changeSearchSort" @filter-change="changeSearchFilter" @detail="openSearchDetail" @sites="selectTab('sites')"
        @quick-search="quickSearch" @toggle-bookmark="toggleBookmark" @remove-bookmark="removeBookmark" />
      <FavoritesView v-show="tab === 'favorites'" :favorites="favorites" :tasks="tasks" :pending-favorites="pendingFavorites"
        :bookmarks="bookmarks" :pending-bookmarks="pendingBookmarks" :creating="creating" :submit-batch="submitBatch"
        :group-choices="groupChoices" :site-groups="siteGroupByProvider"
        @search="selectTab('search')"
        @detail="openDetail" @toggle-favorite="toggleFavorite" @quick-search="quickSearch" @remove-bookmark="removeBookmark" />
      <TasksView v-show="tab === 'tasks'" :tasks="tasks" :pending-tasks="pendingTasks" :retrying="retryingFailed"
        :pausing-all="pausingAll" :resuming-all="resumingAll"
        :favorite-urls="favoriteUrls" :pending-favorites="pendingFavorites"
        @detail="openDetail" @play="playTask" @cancel="cancelTask" @retry="retryTask" @prioritize="prioritizeTask"
        @delete="deleteTask" @toggle-favorite="toggleFavorite" @retry-failed="retryAllFailed"
        @pause-all="pauseAll" @resume-all="resumeAll"
        @batch-cancel="batchCancelTasks" @batch-retry="batchRetryTasks" @batch-delete="batchDeleteTasks" />
      <SitesView v-show="tab === 'sites'" ref="sitesView" :sites-data="sites ?? boot"
        :active="authenticated && tab === 'sites'" :toast-error="toastError" />
      <SettingsView ref="settingsView" :active="tab === 'settings'" :boot="boot"
        :host-mode="hostMode" :toast-error="toastError" @ffmpeg-help="openFFmpegHelp" />
    </main>

    <nav class="bottom-nav" :aria-label="t('nav.main')">
      <button v-for="item in tabs" :key="item.id" :class="{ active: tab === item.id }"
        :aria-current="tab === item.id ? 'page' : undefined" @click="selectTab(item.id)">
        <svg class="nav-icon" viewBox="0 0 24 24" width="18" height="18" fill="none" stroke="currentColor"
          stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false">
          <path :d="item.icon" />
        </svg>
        <span>{{ item.name }}</span>
        <span v-if="item.id === 'tasks' && activeTaskCount" class="nav-count">{{ activeTaskCount }}</span>
        <span v-if="item.id === 'favorites' && favorites.length" class="nav-count">{{ favorites.length }}</span>
      </button>
    </nav>

    <van-popup :show="authOpen" :close-on-click-overlay="false" round class="host-popup" aria-labelledby="auth-title">
      <form @submit.prevent="submitToken">
        <h3 id="auth-title">{{ t('auth.title') }}</h3>
        <input v-model="accessToken" class="token-input" type="password" :aria-label="t('auth.title')"
          :placeholder="t('auth.placeholder')" @input="authError = ''" />
        <div v-if="authError" class="hint" role="alert" style="color: var(--danger); margin-top: 8px">{{ authError }}</div>
        <div class="host-actions">
          <van-button size="small" type="primary" native-type="submit" :loading="authSubmitting" :disabled="!accessToken.trim()">{{ t('auth.continue') }}</van-button>
        </div>
      </form>
    </van-popup>

    <BatchLinksPopup v-model="batchOpen" :default-quality="boot?.settings?.download?.quality"
      :creating="creating" :submit-batch="submitBatch" :sites="(sites ?? boot)?.sites || []" />

    <ConfirmPopup :show="Boolean(deleteChoice)" :title="t('deleteTask.title')" :message="deleteChoiceLabel"
      :confirm-text="t('tasks.delete')" danger
      :checkbox-label="allowDeleteFiles ? t('deleteTask.alsoDeleteFiles') : ''"
      v-model:checked="deleteFilesChecked"
      @cancel="deleteChoice = null" @confirm="confirmDelete(allowDeleteFiles && deleteFilesChecked)" />

    <van-popup v-model:show="ffmpegHelpOpen" teleport="body" round class="host-popup" aria-modal="true" aria-labelledby="ffmpeg-help-title">
      <h3 id="ffmpeg-help-title">FFmpeg</h3>
      <template v-if="supportsInstallFFmpeg">
        <div v-if="ffmpegInstallStatus" class="hint">{{ ffmpegInstallStatus }}</div>
        <div class="host-actions">
          <van-button size="small" plain :disabled="ffmpegInstalling" @click="ffmpegHelpOpen = false">{{ t('common.cancel') }}</van-button>
          <van-button size="small" type="primary" :loading="ffmpegInstalling" @click="runHostFFmpegInstall">{{ t('ffmpeg.autoInstall') }}</van-button>
        </div>
      </template>
      <template v-else>
        <div class="ffmpeg-guide-row">
          <code class="ffmpeg-guide-code">{{ ffmpegInstallCmd }}</code>
          <button type="button" class="icon-btn" :title="t('ffmpeg.copyCmd')" :aria-label="t('ffmpeg.copyCmd')" @click="copyFFmpegText(ffmpegInstallCmd)">
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
              <rect x="9" y="9" width="11" height="11" rx="2" />
              <path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1" />
            </svg>
          </button>
        </div>
        <div v-if="boot?.ffmpeg?.install_dir" class="ffmpeg-guide-row">
          <code class="ffmpeg-guide-code">{{ boot.ffmpeg.install_dir }}</code>
          <button type="button" class="icon-btn" :title="t('ffmpeg.copyDir')" :aria-label="t('ffmpeg.copyDir')" @click="copyFFmpegText(boot.ffmpeg.install_dir)">
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
              <rect x="9" y="9" width="11" height="11" rx="2" />
              <path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1" />
            </svg>
          </button>
        </div>
        <div class="host-actions">
          <van-button size="small" plain tag="a" href="https://ffmpeg.org/download.html" target="_blank" rel="noopener noreferrer">{{ t('ffmpeg.officialDownload') }}</van-button>
          <van-button size="small" type="primary" :loading="ffmpegRechecking" @click="recheckFFmpeg">{{ t('ffmpeg.recheck') }}</van-button>
          <van-button size="small" plain @click="ffmpegHelpOpen = false">{{ t('common.close') }}</van-button>
        </div>
      </template>
    </van-popup>

    <transition name="page-slide">
      <DetailView v-if="detailOpen" ref="detailView" v-model:quality="quality" v-model:episode-sel="episodeSel" v-model:stream-sel="streamSel"
        :detail="detail" :loading="detailLoading" :error="detailError" :variants="variants" :episodes="episodes"
        :streams="streams" :active-stream-id="activeStreamId" :stream-probing="streamProbing"
        :tasks="tasks" :pending-tasks="pendingTasks" :creating="creating" :series-created="seriesCreated"
        :bookmarks="bookmarks" :pending-bookmarks="pendingBookmarks" :group="detailGroup"
        :favorite="detailFavorite"
        :favorite-pending="detailFavoritePending" @toggle-favorite="toggleDetailFavorite"
        @select-stream="selectStream"
        @close="detailOpen = false" @download="startDownload" @retry="retryTask" @retry-detail="retryDetail"
        @play="playTask" @play-online="playOnline" @tasks="viewTasks"
        @quick-search="quickSearch" @toggle-bookmark="toggleBookmark" />
    </transition>
    <VideoPlayer :show="Boolean(playerOpen)" :task="playerTask" :src="playerSrc" :title="playerTitle"
      :poster="playerPoster" :media-key="playerMediaKey" :qualities="playerQualities" @close="closePlayer" @retry="retryTask" />
  </div>
</template>

<script setup>
import { ref, computed, nextTick, onMounted, onUnmounted, watch } from 'vue'
import { BASE, api, taskCoverUrl } from './api'
import { useBookmarkMutations, useFavoriteMutations, useHistoryMutations, usePapayaDown } from './composables/usePapayaDown'
import { stopAllCardPreviews } from './composables/useCardPreview'
import { useDetail } from './composables/useDetail'
import { useSearch } from './composables/useSearch'
import { bookmarkKey, findBookmark, normalizeKind } from './utils/bookmarks'
import { consumeAddLink, stripTokenParam } from './utils/links'
import { canonicalUrl, coverUrl, favoriteLookupKey, findFavorite, isFavoritePendingState, isFavoriteState, mediaIdentityKey, mediaSlugKey } from './utils/format'
import { notify, notifyError } from './utils/notify'
import { detectHost, setServerChannel, handleAuthCallback, canInstallFFmpeg, installFFmpeg, openMediaFile, copyPath } from './host'
import { useI18n } from './i18n/index.js'

import BatchLinksPopup from './components/BatchLinksPopup.vue'
import ConfirmPopup from './components/ConfirmPopup.vue'
import SearchView from './components/SearchView.vue'
import FavoritesView from './components/FavoritesView.vue'
import DetailView from './components/DetailView.vue'
import TasksView from './components/TasksView.vue'
import SitesView from './components/SitesView.vue'
import SettingsView from './components/SettingsView.vue'
import VideoPlayer from './components/VideoPlayer.vue'

const { t, translateServerMessage } = useI18n()

const tabs = computed(() => [
  { id: 'search', name: t('nav.search'), icon: 'M20 20l-4-4m2-5a7 7 0 1 1-14 0 7 7 0 0 1 14 0Z' },
  { id: 'favorites', name: t('nav.favorites'), icon: 'm12 3 2.8 5.7 6.2.9-4.5 4.4 1.1 6.2-5.6-3-5.6 3 1.1-6.2L3 9.6l6.2-.9L12 3Z' },
  { id: 'tasks', name: t('nav.tasks'), icon: 'M12 3v12m-4-4 4 4 4-4M4 16v3a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2v-3' },
  { id: 'sites', name: t('nav.sites'), icon: 'M21 12a9 9 0 1 1-18 0 9 9 0 0 1 18 0ZM3 12h18m-9-9c2.2 2.5 3.3 5.5 3.3 9s-1.1 6.5-3.3 9c-2.2-2.5-3.3-5.5-3.3-9s1.1-6.5 3.3-9Z' },
  { id: 'settings', name: t('nav.settings'), icon: 'M4 6h5m4 0h7M9 3v6M4 12h9m4 0h3m-3-3v6M4 18h2m4 0h10M6 15v6' },
])
const TAB_IDS = new Set(['search', 'favorites', 'tasks', 'sites', 'settings'])

function readTabFromLocation() {
  if (typeof location === 'undefined') return 'search'
  const pathname = location.pathname || '/'
  const rel = pathname.startsWith(BASE) ? pathname.slice(BASE.length) : pathname.replace(/^\/+/, '')
  const seg = rel.split('/')[0]
  return TAB_IDS.has(seg) ? seg : 'search'
}

function tabPathname(id) {
  return id === 'search' ? BASE : `${BASE}${id}`
}

let syncingFromPopState = false
function syncTabHistory(id, { push = true } = {}) {
  if (typeof location === 'undefined' || typeof history === 'undefined') return
  const targetPath = tabPathname(id)
  if (location.pathname === targetPath) return
  let nextSearch = ''
  if (location.search) {
    const params = new URLSearchParams(location.search)
    if (params.has('token')) {
      const kept = new URLSearchParams()
      kept.set('token', params.get('token') || '')
      nextSearch = `?${kept.toString()}`
    }
  }
  const nextUrl = `${targetPath}${nextSearch}`
  try {
    if (push) history.pushState(history.state, '', nextUrl)
    else history.replaceState(history.state, '', nextUrl)
  } catch { /* ignore history restrictions */ }
}

const tab = ref(readTabFromLocation())
const tabScroll = new Map()
watch(tab, async (next, prev) => {
  if (prev) tabScroll.set(prev, window.scrollY)
  if (!syncingFromPopState) syncTabHistory(next, { push: true })
  stopAllCardPreviews()
  await nextTick()
  window.scrollTo(0, tabScroll.get(next) || 0)
})

function onPopState() {
  if (playerOpen.value) closePlayer()
  if (detailOpen.value) detailOpen.value = false
  const next = readTabFromLocation()
  if (next === tab.value) return
  syncingFromPopState = true
  tab.value = next
  queueMicrotask(() => { syncingFromPopState = false })
}
const authenticated = ref(false)
const {
  boot, bookmarks, favorites, history, invalidateHistory, sites, taskData, tasks, creating, createTasks, checkSession,
  retryFailedTasks, pauseAllTasks, resumeAllTasks, batchTasks: batchTasksRequest,
  cancelTask: cancelTaskRequest, retryTask: retryTaskRequest, prioritizeTask: prioritizeTaskRequest, recordTaskPlay, deleteTask: deleteTaskRequest,
} = usePapayaDown(authenticated)
const { addBookmark, deleteBookmark } = useBookmarkMutations()
const { isPending: retryingFailed, mutateAsync: retryFailed } = retryFailedTasks
const { isPending: pausingAll, mutateAsync: pauseAllRequest } = pauseAllTasks
const { isPending: resumingAll, mutateAsync: resumeAllRequest } = resumeAllTasks
const batchOpen = ref(false)
const deleteChoice = ref(null)
const deleteFilesChecked = ref(false)
const deleteChoiceLabel = computed(() => {
  if (Array.isArray(deleteChoice.value)) return t('deleteTask.selectedCount', { n: deleteChoice.value.length })
  return deleteChoice.value?.title || deleteChoice.value?.slug || deleteChoice.value?.url || ''
})
const allowDeleteFiles = computed(() => boot.value?.settings?.download?.allow_delete_files === true)
const { addFavorite, deleteFavorite } = useFavoriteMutations()
const { deleteHistory, clearHistory } = useHistoryMutations()
const favoriteUrls = computed(() => {
  const map = new Map()
  for (const favorite of favorites.value) {
    const urlKey = canonicalUrl(favorite.url)
    if (urlKey) map.set(urlKey, favorite)
    const slugKey = mediaSlugKey(favorite)
    if (slugKey && !map.has(slugKey)) map.set(slugKey, favorite)
  }
  return map
})
const pendingFavorites = ref(new Map())
const historyPending = ref(false)
const pendingBookmarks = ref(new Set())
const pendingTasks = ref(new Map())
const detailView = ref(null)
const sitesView = ref(null)
const settingsView = ref(null)
const selectedTask = ref(null)
const onlineMedia = ref(null)
const playerOpen = computed(() => Boolean(selectedTask.value || onlineMedia.value))
const playerSrc = computed(() => onlineMedia.value?.src || '')
const playerTitle = computed(() => onlineMedia.value?.title || '')
const playerPoster = computed(() => {
  if (onlineMedia.value?.poster) return onlineMedia.value.poster
  const task = selectedTask.value
  if (!task) return ''
  if (task.status === 'done' && (task.folder || task.out)) return taskCoverUrl(task.id)
  return coverUrl(task)
})
const playerTask = computed(() => {
  const snapshot = selectedTask.value
  if (!snapshot?.id || !taskData.value) return snapshot
  return tasks.value.find(task => task.id === snapshot.id) ?? {
    ...snapshot, status: 'deleted', out: '', message: t('toast.taskDeleted'),
  }
})
const playerMediaKey = computed(() => onlineMedia.value?.mediaKey || mediaIdentityKey(playerTask.value || selectedTask.value))
const playerQualities = computed(() => onlineMedia.value?.qualities || [])
const activeTaskCount = computed(() => tasks.value.filter(task => task.status !== 'done').length)
const hostMode = ref('Web')
const authOpen = ref(false)
const accessToken = ref('')
const authError = ref('')
const authSubmitting = ref(false)
const bootstrapError = ref('')
const bootstrapPending = ref(false)
const ffmpegHelpOpen = ref(false)
const ffmpegInstalling = ref(false)
const ffmpegInstallStatus = ref('')
const ffmpegRechecking = ref(false)
const supportsInstallFFmpeg = computed(() => {
  void hostMode.value
  return canInstallFFmpeg()
})
const ffmpegInstallCmd = computed(() => {
  const os = boot.value?.ffmpeg?.os || ''
  if (os === 'windows') return 'winget install Gyan.FFmpeg'
  if (os === 'darwin') return 'brew install ffmpeg'
  return 'sudo apt install ffmpeg'
})
let mounted = false

const currentTitle = computed(() => tabs.value.find(item => item.id === tab.value)?.name || t('app.name'))
const groupChoices = computed(() => (sites.value ?? boot.value)?.groups || [])
const siteGroupByProvider = computed(() => new Map(((sites.value ?? boot.value)?.sites || []).map(s => [s.id, s.group || ''])))

function toastError(e) {
  if (e?.code !== 'auth') {
    const raw = typeof e === 'string' ? e : (e?.message || String(e))
    notifyError(translateServerMessage(raw))
  }
}

function showCreatedTasks(r) {
  const parts = []
  if (r.created?.length) parts.push(t('toast.tasksAdded', { n: r.created.length }))
  if (r.skipped?.length) parts.push(t('toast.tasksSkipped', { n: r.skipped.length }))
  if (r.need_streams?.length) parts.push(t('toast.tasksNeedStreams', { n: r.need_streams.length }))
  if (r.failed?.length) parts.push(t('toast.tasksFailed', { n: r.failed.length, msg: translateServerMessage(r.failed[0].message) }))
  if (r.remaining?.length) parts.push(t('toast.tasksRemaining', { n: r.remaining.length }))
  notify(parts.join(t('common.listSep')) || t('toast.tasksNone'))
}

let searchApi
const {
  detailOpen, detailLoading, detailError, detail, detailSource,
  streams, activeStreamId, streamSel, streamProbing,
  variants, quality, episodes, episodeSel, seriesCreated,
  selectStream, openDetail, openSearchDetail, retryDetail, startDownload, cleanupDetail,
} = useDetail({
  tasks,
  creating,
  createTasks,
  showCreatedTasks,
  getLastSearchGroup: () => searchApi?.getLastSearchGroup() || '',
  toastError,
})
const detailGroup = computed(() =>
  detailSource.value?.group ||
  siteGroupByProvider.value.get(detail.value?.provider || detailSource.value?.provider) ||
  group.value
)
const detailFavoriteMedia = computed(() => {
  const source = detailSource.value || {}
  const resolved = detail.value || {}
  return {
    ...source,
    ...resolved,
    url: resolved.url || source.url || '',
    provider: resolved.provider || source.provider || '',
    slug: resolved.slug || source.slug || '',
  }
})
const detailFavorite = computed(() =>
  isFavoriteState(favoriteUrls.value, pendingFavorites.value, detailFavoriteMedia.value) ||
  isFavoriteState(favoriteUrls.value, pendingFavorites.value, detailSource.value)
)
const detailFavoritePending = computed(() =>
  isFavoritePendingState(pendingFavorites.value, detailFavoriteMedia.value) ||
  isFavoritePendingState(pendingFavorites.value, detailSource.value)
)
searchApi = useSearch({
  boot,
  groupChoices,
  creating,
  detailLoading,
  createTasks,
  showCreatedTasks,
  invalidateHistory,
  openDetail,
  switchTab: next => { tab.value = next },
  pauseDetailPreview: () => detailView.value?.pausePreview(),
  closeDetail: () => { detailOpen.value = false },
  toastError,
})
const {
  searchQ, searchKind, group, searching, sections, activeSearchProvider, pendingSearchPages, searchView, searchSort, searchFilter, undownloadedOnly, lastSearchQ,
  getLastSearchGroup, startSearch, changeSearchSort, changeSearchFilter, changeSearchPage, resetSearch, quickSearch,
} = searchApi

async function runBookmarkAction(query, group, kind, action) {
  const key = bookmarkKey(query, group, kind)
  if (pendingBookmarks.value.has(key)) return
  pendingBookmarks.value.add(key)
  try {
    await action()
  } catch (e) {
    toastError(e)
  } finally {
    pendingBookmarks.value.delete(key)
  }
}

function removeBookmark(bookmark) {
  return runBookmarkAction(bookmark.query, bookmark.group, bookmark.kind, () => deleteBookmark(bookmark.id))
}

function toggleBookmark({ query, kind: requestedKind, group: bookmarkGroup = group.value, addOnly = false }) {
  const kind = normalizeKind(requestedKind)
  const saved = findBookmark(bookmarks.value, query, bookmarkGroup, kind)
  if (saved) return addOnly ? undefined : removeBookmark(saved)
  return runBookmarkAction(query, bookmarkGroup, kind, () => addBookmark({ query, kind, group: bookmarkGroup || undefined }))
}

async function toggleFavorite(media, key) {
  const saved = findFavorite(favoriteUrls.value, media)
  const pendingKey = key || favoriteLookupKey(saved || media)
  if (!pendingKey || pendingFavorites.value.has(pendingKey)) return
  pendingFavorites.value.set(pendingKey, !saved)
  try {
    if (saved) {
      await deleteFavorite(saved.id)
    } else {
      const { url, provider, group: itemGroup, slug, code, version, title, cover, preview, duration, site } = media
      const resolvedGroup = itemGroup || siteGroupByProvider.value.get(provider) || ''
      await addFavorite({ url, provider, group: resolvedGroup, slug, code, version, title, cover, preview, duration, site })
    }
  } catch (e) {
    toastError(e)
  } finally {
    pendingFavorites.value.delete(pendingKey)
  }
}

function toggleSearchFavorite(hit) {
  return toggleFavorite({ ...hit, group: getLastSearchGroup() })
}

function toggleDetailFavorite() {
  const source = detailSource.value || {}
  const resolved = detail.value || {}
  return toggleFavorite({
    ...source,
    ...resolved,
    group: detailGroup.value,
    version: resolved.version || source.version,
    preview: resolved.preview || source.preview,
    duration: resolved.duration || source.duration,
  })
}

async function runHistoryAction(action) {
  if (historyPending.value) return
  historyPending.value = true
  try {
    await action()
  } catch (e) {
    toastError(e)
  } finally {
    historyPending.value = false
  }
}

function removeHistory(id) {
  return runHistoryAction(() => deleteHistory(id))
}

function clearSearchHistory() {
  return runHistoryAction(clearHistory)
}

function showAuthPrompt() {
  if (playerOpen.value) closePlayer()
  if (detailOpen.value) detailOpen.value = false
  bootstrapError.value = ''
  authOpen.value = true
  authenticated.value = false
  batchOpen.value = false
  deleteChoice.value = null
}

async function submitToken() {
  const token = accessToken.value.trim()
  if (!token || authSubmitting.value) return
  authSubmitting.value = true
  authError.value = ''
  try {
    await api('/api/v1/auth/login', { token })
    await initializeSession()
    accessToken.value = ''
  } catch (e) {
    authError.value = (e && e.message ? translateServerMessage(e.message) : '') || t('auth.failed')
  } finally {
    authSubmitting.value = false
  }
}

async function initializeSession() {
  if (bootstrapPending.value) return
  bootstrapPending.value = true
  let data
  try {
    data = await checkSession()
  } catch (e) {
    if (!mounted) return
    if (e?.status === 401 || e?.code === 'auth') {
      showAuthPrompt()
    } else {
      authOpen.value = false
      bootstrapError.value = t('err.loadConfig')
    }
    return
  } finally {
    bootstrapPending.value = false
  }
  if (!mounted) return
  bootstrapError.value = ''
  stripTokenParam(window.location, window.history)
  setServerChannel(data.channel)
  authenticated.value = true
  authOpen.value = false
  const addUrl = consumeAddLink(window.location, window.history)
  if (addUrl) {
    tab.value = 'search'
    searchQ.value = addUrl
    void openDetail({ url: addUrl })
  }
  hostMode.value = await detectHost({ hostScript: data.host_script, channel: data.channel })
  if (mounted && authenticated.value) await applyAuthCallback()
}

async function submitBatch(payload, { toast = true } = {}) {
  if (creating.value) return null
  try {
    const result = await createTasks(payload)
    const hasIssues = Boolean(
      result.failed?.length || result.need_streams?.length || result.cancelled || result.remaining?.length
    )
    if (toast === true || (toast === 'success' && !hasIssues)) {
      showCreatedTasks(result)
    }
    return result
  } catch (error) {
    toastError(error)
    return null
  }
}

async function runTaskAction(task, action, request) {
  if (pendingTasks.value.has(task.id)) return
  pendingTasks.value.set(task.id, action)
  try {
    await request()
  } catch (e) {
    if (e !== 'cancel') toastError(e)
  } finally {
    pendingTasks.value.delete(task.id)
  }
}

function cancelTask(task) {
  return runTaskAction(task, 'cancel', () => cancelTaskRequest(task.id))
}

function retryTask(task) {
  return runTaskAction(task, 'retry', () => retryTaskRequest(task.id))
}

function prioritizeTask(task) {
  return runTaskAction(task, 'prioritize', () => prioritizeTaskRequest(task.id))
}

function deleteTask(task) {
  if (!task || pendingTasks.value.has(task.id)) return
  deleteFilesChecked.value = false
  deleteChoice.value = task
}

function confirmDelete(deleteFiles) {
  const target = deleteChoice.value
  deleteChoice.value = null
  deleteFilesChecked.value = false
  if (!target || (deleteFiles && !allowDeleteFiles.value)) return
  if (Array.isArray(target)) {
    return runBatchTasks(target.map(item => item.id), 'delete', deleteFiles)
  }
  return runTaskAction(target, 'delete', () => deleteTaskRequest({ id: target.id, deleteFiles }))
}

async function runBatchTasks(ids, action, deleteFiles) {
  const targetIds = ids.filter(id => id && !pendingTasks.value.has(id))
  if (!targetIds.length) return
  for (const id of targetIds) pendingTasks.value.set(id, action)
  try {
    const r = await batchTasksRequest({ action, ids: targetIds, delete_files: Boolean(deleteFiles) })
    if (r.failed?.length) toastError(r.failed[0].message)
  } catch (e) {
    toastError(e)
  } finally {
    for (const id of targetIds) pendingTasks.value.delete(id)
  }
}

function batchCancelTasks(ids) {
  return runBatchTasks(ids, 'cancel', false)
}

function batchRetryTasks(ids) {
  return runBatchTasks(ids, 'retry', false)
}

function batchDeleteTasks(selected) {
  if (!selected.length) return
  deleteFilesChecked.value = false
  deleteChoice.value = selected
}

async function runBatchTaskAction(request) {
  try {
    await request()
  } catch (error) {
    toastError(error)
  }
}

function retryAllFailed() {
  if (!retryingFailed.value) return runBatchTaskAction(retryFailed)
}

function pauseAll() {
  if (!pausingAll.value) return runBatchTaskAction(pauseAllRequest)
}

function resumeAll() {
  if (!resumingAll.value) return runBatchTaskAction(resumeAllRequest)
}

async function playTask(task) {
  stopAllCardPreviews()
  detailView.value?.pausePreview()
  if (task?.id) void recordTaskPlay(task.id).catch(() => {})
  if (task?.status === 'done' && task.out && await openMediaFile(task.out)) return
  onlineMedia.value = null
  selectedTask.value = task
}
function playOnline(media) {
  if (!media?.src) return
  stopAllCardPreviews()
  detailView.value?.pausePreview()
  selectedTask.value = null
  onlineMedia.value = media
}
function selectTab(id) {
  if (playerOpen.value) closePlayer()
  if (detailOpen.value) detailOpen.value = false
  tab.value = id
}

function closePlayer() {
  selectedTask.value = null
  onlineMedia.value = null
}
function viewTasks() {
  detailView.value?.pausePreview()
  detailOpen.value = false
  tab.value = 'tasks'
}

function openFFmpegHelp() {
  ffmpegInstallStatus.value = ''
  ffmpegHelpOpen.value = true
}

async function copyFFmpegText(value) {
  if (await copyPath(value)) notify(t('toast.copied'))
  else notifyError(t('toast.copyFailed'))
}

async function recheckFFmpeg() {
  if (ffmpegRechecking.value) return
  ffmpegRechecking.value = true
  try {
    const data = await checkSession()
    if (data?.ffmpeg?.found) {
      ffmpegHelpOpen.value = false
      notify(t('ffmpeg.ready'))
    } else {
      notify(t('ffmpeg.stillMissing'))
    }
  } catch (e) {
    toastError(e)
  } finally {
    ffmpegRechecking.value = false
  }
}

async function runHostFFmpegInstall() {
  if (ffmpegInstalling.value) return
  ffmpegInstalling.value = true
  ffmpegInstallStatus.value = t('ffmpeg.installing')
  try {
    const ff = boot.value?.ffmpeg || {}
    const r = await installFFmpeg({
      os: ff.os || '',
      arch: ff.arch || '',
      installDir: ff.install_dir || '',
      onProgress(p) {
        if (p?.message) ffmpegInstallStatus.value = translateServerMessage(p.message)
        else if (typeof p?.percent === 'number') ffmpegInstallStatus.value = t('ffmpeg.installingPct', { pct: Math.round(p.percent) })
      },
    })
    if (r?.status === 'ok') {
      const data = await checkSession()
      if (data?.ffmpeg?.found) {
        ffmpegHelpOpen.value = false
        notify(t('ffmpeg.ready'))
      } else {
        ffmpegInstallStatus.value = t('ffmpeg.installedRecheck')
      }
    } else if (r?.status === 'cancel') {
      ffmpegInstallStatus.value = ''
    } else if (r?.status === 'error') {
      ffmpegInstallStatus.value = (r.msg ? translateServerMessage(r.msg) : '') || t('ffmpeg.installFailed')
    }
  } catch (e) {
    ffmpegInstallStatus.value = (e?.message ? translateServerMessage(e.message) : '') || t('ffmpeg.installFailed')
  } finally {
    ffmpegInstalling.value = false
  }
}

async function applyAuthCallback() {
  try {
    const cb = await handleAuthCallback()
    if (!cb) return
    if (cb.status === 'path') {
      if (cb.kind === 'site') {
        tab.value = 'sites'
        await nextTick()
        await sitesView.value?.importSitePack(cb)
      } else if (cb.kind === 'dir') {
        tab.value = 'settings'
        await nextTick()
        await settingsView.value?.applyDirectory(cb.path)
      }
    } else if (cb.status === 'error') {
      toastError(cb.msg)
    }
  } catch (e) { toastError(e) }
}

onMounted(async () => {
  mounted = true
  window.addEventListener('papaya-down-auth-required', showAuthPrompt)
  window.addEventListener('popstate', onPopState)
  try { await initializeSession() } catch (e) { toastError(e) }
})
onUnmounted(() => {
  mounted = false
  window.removeEventListener('papaya-down-auth-required', showAuthPrompt)
  window.removeEventListener('popstate', onPopState)
  resetSearch()
  cleanupDetail()
})
</script>
