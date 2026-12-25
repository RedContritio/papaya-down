<template>
  <section v-show="active" class="settings-view">
    <div class="settings" v-if="boot" :inert="restoringBackup || undefined">
      <div class="panel">
        <h3>{{ t('settings.sectionDownload') }}</h3>
        <div class="dir-setting">
          <div class="dir-setting-head">
            <label for="download-outdir">{{ t('settings.outdir') }}</label>
            <div role="status" class="dir-status-slot">
              <Transition name="feedback">
                <span v-if="dirChecking" class="dir-status">{{ t('settings.dirChecking') }}</span>
                <span v-else-if="dirOk !== null" class="dir-status" :class="dirOk ? 'ok' : 'err'">{{ dirMsg }}</span>
              </Transition>
            </div>
          </div>
          <div class="dir-field">
            <input id="download-outdir" v-model.trim="form.download.outdir" class="path-input"
              :placeholder="t('settings.outdirPlaceholder')" @input="scheduleDirCheck" @blur="onOutdirBlur" />
            <button type="button" class="icon-btn" :title="t('settings.chooseDir')" :aria-label="t('settings.chooseDir')"
              :disabled="dirChoosing" @click="chooseDir">
              <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                <path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z" />
              </svg>
            </button>
            <button v-if="supportsOpenFolder" type="button" class="icon-btn" :title="t('settings.openDir')" :aria-label="t('settings.openDir')"
              :disabled="dirOpening" @click="openDownloadDir">
              <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                <path d="M14 5h5v5M19 5l-8 8" />
                <path d="M18 13v5a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2V8a2 2 0 0 1 2-2h5" />
              </svg>
            </button>
            <button v-else type="button" class="icon-btn" :title="t('settings.copyPath')" :aria-label="t('settings.copyPath')"
              @click="copyDownloadDir">
              <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                <rect x="9" y="9" width="11" height="11" rx="2" />
                <path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1" />
              </svg>
            </button>
          </div>
        </div>
        <div class="row">
          <label for="download-quality">{{ t('settings.quality') }}</label>
          <select id="download-quality" v-model="form.download.quality">
            <option v-for="q in ['2160p','1080p','720p','480p','360p','auto']" :key="q">{{ q }}</option>
          </select>
        </div>
        <div class="row">
          <label for="ui-language">{{ t('settings.uiLang') }}</label>
          <select id="ui-language" :value="locale" @change="setLocale($event.target.value)">
            <option value="zh-CN">简体中文</option>
            <option value="en">English</option>
          </select>
        </div>
        <div class="row">
          <label for="search-language">{{ t('settings.searchLang') }}</label>
          <select id="search-language" v-model="searchLanguage">
            <option v-for="(label, id) in languageOptions" :key="id" :value="id">{{ label }}</option>
          </select>
        </div>
        <div class="row"><label for="download-max-tasks">{{ t('settings.maxTasks') }}</label><input id="download-max-tasks" v-model.number="form.download.max_tasks" type="number" min="1" max="8" ref="tasksInput" @blur="flushAutoSave" /></div>
        <div class="row"><label for="download-jobs">{{ t('settings.jobs') }}</label><input id="download-jobs" v-model.number="form.download.jobs" type="number" min="1" max="64" ref="jobsInput" @blur="flushAutoSave" /></div>
        <div class="task-actions"><van-button size="small" plain @click="applyRecommend">{{ t('settings.applyRecommend') }}</van-button></div>
        <div class="row"><label for="download-speed">{{ t('settings.speedLimit') }}</label>
          <input id="download-speed" v-model.number="form.download.speed_limit_kb" type="number" min="0" step="any"
            :placeholder="t('settings.zeroUnlimited')" @blur="flushAutoSave" /></div>
        <div class="row"><label for="download-min-free">{{ t('settings.minFree') }}</label>
          <input id="download-min-free" v-model.number="form.download.min_free_gb" type="number" min="0" step="1"
            :placeholder="t('settings.zeroUnlimited')" @blur="flushAutoSave" /></div>
        <div class="dir-setting">
          <div class="dir-setting-head">
            <label for="download-proxy">{{ t('settings.proxy') }}</label>
          </div>
          <div class="dir-field">
            <input id="download-proxy" v-model.trim="form.download.proxy" class="path-input" :placeholder="t('settings.proxyPlaceholder')" @blur="flushAutoSave" />
            <van-button size="small" plain :loading="testingProxy" @click="testProxy">{{ t('settings.testProxy') }}</van-button>
          </div>
        </div>
      </div>

      <div class="panel">
        <h3>{{ t('settings.sectionMedia') }}</h3>
        <div class="row">
          <label for="media-layout">{{ t('settings.layout') }}</label>
          <select id="media-layout" v-model="form.media.layout">
            <option value="flat">{{ t('settings.layoutFlat') }}</option>
            <option value="emby_code">{{ t('settings.layoutEmbyCode') }}</option>
            <option value="emby_cast">{{ t('settings.layoutEmbyCast') }}</option>
          </select>
        </div>
        <div class="row"><label for="media-transcode">{{ t('settings.transcode') }}</label>
          <select id="media-transcode" v-model="form.media.transcode">
            <option value="off">{{ t('settings.transcodeOff') }}</option>
            <option value="hevc_qsv">HEVC QSV</option>
            <option value="h264_qsv">H.264 QSV</option>
            <option value="hevc_sw">{{ t('settings.transcodeHevcSw') }}</option>
            <option value="h264_sw">{{ t('settings.transcodeH264Sw') }}</option>
          </select>
        </div>
        <div class="task-actions">
          <van-button size="small" :loading="hwLoading" @click="runHw">{{ t('settings.hwTest') }}</van-button>
        </div>
        <div v-if="hw" class="hint">
          <div v-for="(v, k) in hw.modes" :key="k">
            {{ k }}{{ t('settings.colon') }}<span :style="{ color: v.ok ? 'var(--ok)' : 'var(--danger)' }">{{ v.ok ? `${v.fps.toFixed(1)} fps / ${v.speed.toFixed(2)}x` : translateServerMessage(v.error) }}</span>
          </div>
        </div>
        <div class="row"><label>{{ t('settings.metadata') }}</label><van-switch v-model="form.media.metadata" size="20" :aria-label="t('settings.metadata')" @keydown.enter.space.prevent="form.media.metadata = !form.media.metadata" /></div>
        <div class="safety-setting">
          <div class="row">
            <label>{{ t('settings.allowDeleteFiles') }}</label>
            <van-switch v-model="form.download.allow_delete_files" size="20"
              :aria-label="t('settings.allowDeleteFiles')"
              @keydown.enter.space.prevent="form.download.allow_delete_files = !form.download.allow_delete_files" />
          </div>
        </div>
      </div>

      <div v-if="lanUrls.length" class="panel panel-wide">
        <h3>
          {{ t('settings.sectionLan') }}
          <van-tag v-if="boot.token_set" plain round>{{ t('settings.tokenRequired') }}</van-tag>
        </h3>
        <div v-for="u in lanUrls" :key="u" class="row lan-url-row">
          <code class="lan-url-text">{{ u }}</code>
          <button type="button" class="icon-btn" :title="t('settings.copyUrl')" :aria-label="t('settings.copyUrl')" @click="copyText(u)">
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
              <rect x="9" y="9" width="11" height="11" rx="2" />
              <path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1" />
            </svg>
          </button>
        </div>
      </div>

      <van-collapse v-model="expandedPanels" class="settings-extras" :border="false">
        <van-collapse-item name="advanced" :title="t('settings.sectionAdvanced')">
          <div class="row">
            <label for="search-prefetch-pages">{{ t('settings.prefetchPages') }}</label>
            <input id="search-prefetch-pages" v-model.number="form.search.prefetch_pages" type="number" min="0" max="3" step="1" @blur="flushAutoSave" />
          </div>
          <div class="row">
            <label for="cache-hls-max-gb">{{ t('settings.hlsCacheMaxGb') }}</label>
            <input id="cache-hls-max-gb" v-model.number="form.cache.hls_max_gb" type="number" min="0" max="200" step="1" @blur="flushAutoSave" />
          </div>
          <div class="row"><label>{{ t('settings.nfo') }}</label><van-switch v-model="form.media.nfo" size="20" :aria-label="t('settings.nfo')" @keydown.enter.space.prevent="form.media.nfo = !form.media.nfo" /></div>
          <div class="row"><label>{{ t('settings.remux') }}</label><van-switch v-model="form.media.remux" size="20" :aria-label="t('settings.remux')" @keydown.enter.space.prevent="form.media.remux = !form.media.remux" /></div>
          <div class="row">
            <label>{{ t('settings.backup') }}</label>
            <span class="cache-row">
              <van-button size="small" plain :loading="exportingBackup" @click="exportBackup">{{ t('settings.export') }}</van-button>
              <van-button size="small" plain :loading="restoringBackup" @click="restoreBackup">{{ t('settings.restore') }}</van-button>
            </span>
          </div>
          <div class="row">
            <label>{{ t('settings.taskRecords') }}</label>
            <van-button size="small" plain :loading="rebuildingTasks" @click="rebuildTasks">{{ t('settings.rebuildTasks') }}</van-button>
          </div>
        </van-collapse-item>
        <van-collapse-item name="diagnostics" :title="t('settings.sectionDiagnostics')">
          <div v-if="appVersionDisplay" class="row"><label>{{ t('settings.diagAppVersion') }}</label><span>{{ appVersionDisplay }}</span></div>
          <div class="row"><label>{{ appVersionDisplay ? t('settings.diagCoreVersion') : t('settings.diagVersion') }}</label><span class="hint">{{ coreVersionDisplay }}</span></div>
          <div class="row"><label>{{ t('settings.diagHost') }}</label><span class="hint">{{ hostMode }}</span></div>
          <div class="row"><label>{{ t('settings.diagLan') }}</label><span class="hint">{{ lanUrls[0] || t('settings.lanOff') }}</span></div>
          <div class="row"><label>{{ t('settings.diagDevice') }}</label><span>{{ t('settings.diagDeviceVal', { cores: boot.system.cpu_cores, mem: boot.system.mem_gb }) }}</span></div>
          <div class="row"><label>{{ t('settings.diagRecommend') }}</label><span>{{ t('settings.diagRecommendVal', { jobs: boot.recommend.jobs, tasks: boot.recommend.max_tasks }) }}</span></div>
          <div class="row">
            <label>FFmpeg</label>
            <span v-if="boot.ffmpeg?.found" class="hint">{{ boot.ffmpeg.path || t('settings.ffmpegReady') }}</span>
            <span v-else class="cache-row">
              <span class="hint">{{ t('settings.ffmpegMissing') }}</span>
              <van-button size="small" plain @click="emit('ffmpeg-help')">{{ supportsInstallFFmpeg ? t('settings.ffmpegInstall') : t('settings.ffmpegGet') }}</van-button>
            </span>
          </div>
          <div class="row"><label>{{ t('settings.diagConfig') }}</label><span class="hint">{{ boot.paths.config }}</span></div>
          <div class="row"><label>{{ t('settings.diagSites') }}</label><span class="hint">{{ boot.paths.sites }}</span></div>
          <div class="row"><label>{{ t('settings.diagCache') }}</label><span class="hint">{{ boot.paths.cache }}</span></div>
          <div class="row">
            <label>{{ t('settings.diagCacheSize') }}</label>
            <span class="cache-row">
              <span class="hint">{{ cacheSummary }}</span>
              <van-button size="small" plain :loading="clearingCache" @click="requestClearCache">{{ t('settings.clearCache') }}</van-button>
            </span>
          </div>
          <div class="row"><label>{{ t('settings.outdir') }}</label><span class="hint">{{ boot.paths.outdir }}</span></div>
        </van-collapse-item>
      </van-collapse>
    </div>

    <div v-if="boot && (saveErrorText || saving || saveState)" class="settings-save-bar">
      <span role="status" :style="saveErrorText ? { color: 'var(--danger)' } : undefined">
        {{ saveErrorText || (saving ? t('settings.saving') : t(saveState)) }}
      </span>
      <div v-if="saveErrorText" class="feature-actions">
        <van-button size="small" plain :disabled="saving" @click="discardSettings">{{ t('settings.revert') }}</van-button>
      </div>
    </div>

    <van-popup v-model:show="dirPickerOpen" round class="host-popup" aria-labelledby="dir-picker-title">
      <div class="dir-picker-head">
        <h3 id="dir-picker-title">{{ dirPickerMode === 'backup' ? t('settings.dirPickerBackupTitle') : t('settings.outdir') }}</h3>
        <button v-if="dirListing && !dirError" type="button" class="icon-btn" :title="t('settings.mkdir')" :aria-label="t('settings.mkdir')"
          @click="toggleMkdir">
          <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
            <path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v8a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z" />
            <path d="M12 10v6M9 13h6" />
          </svg>
        </button>
      </div>
      <nav v-if="dirListing" class="dir-breadcrumbs" :aria-label="t('settings.currentPath')">
        <template v-for="(crumb, idx) in dirBreadcrumbs" :key="crumb.path">
          <span v-if="idx > 0" class="dir-crumb-sep" aria-hidden="true">/</span>
          <button type="button" class="dir-crumb" :class="{ 'is-current': idx === dirBreadcrumbs.length - 1 }"
            @click="browseDir(crumb.path)">{{ crumb.label }}</button>
        </template>
      </nav>
      <form v-if="mkdirOpen" class="dir-mkdir-row" @submit.prevent="submitMkdir">
        <input ref="mkdirInput" v-model.trim="mkdirName" class="token-input" :placeholder="t('settings.mkdirPlaceholder')" />
        <van-button size="small" type="primary" native-type="submit" :loading="mkdirCreating"
          :disabled="!mkdirName">{{ t('settings.create') }}</van-button>
        <van-button size="small" plain native-type="button" @click="mkdirOpen = false">{{ t('settings.cancel') }}</van-button>
      </form>
      <div class="dir-entries" :aria-busy="dirLoading">
        <div v-if="dirLoading" class="loading-hint"><van-loading size="18" /> {{ t('settings.loading') }}</div>
        <div v-else-if="dirError" class="hint" role="alert">{{ translateServerMessage(dirError) }}</div>
        <template v-else-if="dirListing">
          <van-cell v-for="entry in dirListing.entries" :key="entry.path" :title="entry.name"
            is-link @click="browseDir(entry.path)" @keydown.enter.space.prevent="browseDir(entry.path)" />
          <div v-if="!dirListing.entries.length" class="hint">{{ t('settings.noSubdirs') }}</div>
        </template>
      </div>
      <div class="dir-picker-foot">
        <span v-if="dirBrowseStatus" class="dir-status dir-picker-status" :class="dirBrowseCheck?.ok ? 'ok' : 'err'">
          {{ dirBrowseStatus }}
        </span>
        <div class="host-actions">
          <van-button v-if="dirError" size="small" plain @click="browseDir('')">{{ t('settings.homeDir') }}</van-button>
          <van-button size="small" plain @click="dirPickerOpen = false">{{ t('settings.cancel') }}</van-button>
          <van-button size="small" type="primary"
            :disabled="dirLoading || !dirListing || !!dirError || dirBrowseCheck?.ok === false"
            @click="confirmPickedDir(dirListing.path)">{{ t('settings.select') }}</van-button>
        </div>
      </div>
    </van-popup>
    <ConfirmPopup :show="restoreConfirmOpen" :title="t('settings.restoreTitle')"
      :message="t('settings.restoreConfirm')" :confirm-text="t('settings.restore')" danger
      @cancel="restoreConfirmOpen = false" @confirm="confirmRestoreBackup" />
    <ConfirmPopup :show="clearCacheConfirmOpen" :title="t('settings.clearCache')"
      :message="cacheStats?.total_bytes ? t('settings.clearCacheConfirm', { size: fmtBytes(cacheStats.total_bytes) }) : ''"
      :confirm-text="t('settings.clearCache')" danger
      @cancel="clearCacheConfirmOpen = false" @confirm="confirmClearCache" />
  </section>
</template>

<script setup>
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { useQueryClient } from '@tanstack/vue-query'
import { api, url } from '../api'
import { useSaveSettings } from '../composables/usePapayaDown'
import { canInstallFFmpeg, canOpenFolder, copyPath, getHostVersion, openFolder, pickBackupDir, pickBackupFile, pickDownloadDir } from '../host'
import { t, useI18n, translateServerMessage } from '../i18n/index.js'
import { fmtBytes } from '../utils/format'
import { notify, notifyError } from '../utils/notify'
import ConfirmPopup from './ConfirmPopup.vue'

const { locale, setLocale } = useI18n()
const props = defineProps(['active', 'boot', 'hostMode', 'toastError'])
const emit = defineEmits(['ffmpeg-help'])
const languageOptions = { 'zh-Hans': '简体中文', 'zh-Hant': '繁體中文', ja: '日本語', en: 'English' }
const defaultLanguages = Object.keys(languageOptions)
const form = ref({ download: {}, media: {}, search: { prefetch_pages: 1 }, cache: { hls_max_gb: 10 }, languages: [...defaultLanguages] })
const searchLanguage = computed({
  get: () => form.value.languages.find(id => defaultLanguages.includes(id)) ?? defaultLanguages[0],
  set: id => { form.value.languages = [id, ...defaultLanguages.filter(language => language !== id)] },
})
const savedSnapshot = computed(() => props.boot?.settings && settingsSnapshot(props.boot.settings))
const draftSnapshot = computed(() => settingsSnapshot(form.value))
const isDirty = computed(() => Boolean(savedSnapshot.value && draftSnapshot.value !== savedSnapshot.value))
const expandedPanels = ref([])
const queryClient = useQueryClient()
const { isPending: saving, mutateAsync: save } = useSaveSettings()
const exportingBackup = ref(false)
const restoringBackup = ref(false)
const restoreConfirmOpen = ref(false)
const rebuildingTasks = ref(false)
const saveState = ref('')
const saveError = ref(null)
const saveErrorText = computed(() => {
  if (!saveError.value) return ''
  return saveError.value.key ? t(saveError.value.key) : translateServerMessage(saveError.value.text)
})
const dirCheckResult = ref(null)
const dirMsg = computed(() => (dirCheckResult.value ? formatDirStatus(dirCheckResult.value) : ''))
const dirOk = ref(null)
const dirChecking = ref(false)
const dirChoosing = ref(false)
const dirOpening = ref(false)
const jobsInput = ref(null)
const tasksInput = ref(null)
const dirPickerOpen = ref(false)
const dirPickerMode = ref('outdir')
const dirListing = ref(null)
const dirLoading = ref(false)
const dirError = ref('')
const dirBrowseCheck = ref(null)
const mkdirOpen = ref(false)
const mkdirName = ref('')
const mkdirCreating = ref(false)
const mkdirInput = ref(null)
const hw = ref(null)
const hwLoading = ref(false)
const testingProxy = ref(false)
const cacheStats = ref(null)
const clearingCache = ref(false)
const clearCacheConfirmOpen = ref(false)
const cacheSummary = computed(() => {
  const stats = cacheStats.value
  if (!stats) return '—'
  const total = fmtBytes(stats.total_bytes)
  const parts = []
  if (stats.hls_bytes > 0) parts.push(`${t('settings.cacheHls')} ${fmtBytes(stats.hls_bytes)}`)
  if (stats.preview_bytes > 0) parts.push(`${t('settings.cachePreview')} ${fmtBytes(stats.preview_bytes)}`)
  if (stats.cover_bytes > 0) parts.push(`${t('settings.cacheCover')} ${fmtBytes(stats.cover_bytes)}`)
  return parts.length ? `${total} (${parts.join(' · ')})` : total
})
const supportsOpenFolder = computed(() => {
  void props.hostMode
  return canOpenFolder()
})
const supportsInstallFFmpeg = computed(() => {
  void props.hostMode
  return canInstallFFmpeg()
})
function formatSemver(raw) {
  const v = String(raw || '').trim()
  if (!v) return ''
  const describe = v.match(/^v?(\d+\.\d+\.\d+)-\d+-g[0-9a-f]+$/i)
  if (describe) return `v${describe[1]}-dev`
  return /^\d+\.\d+/.test(v) ? `v${v}` : v
}
const appVersionDisplay = computed(() => {
  void props.hostMode
  return formatSemver(getHostVersion())
})
const coreVersionDisplay = computed(() => {
  const ver = formatSemver(props.boot?.build?.version || props.boot?.version || '')
  const commit = String(props.boot?.build?.commit || '').trim()
  if (!ver) return commit || '—'
  if (commit && commit !== 'local' && !ver.includes(commit)) return `${ver} (${commit})`
  return ver
})
const dirBreadcrumbs = computed(() => {
  const raw = dirListing.value?.path || ''
  if (!raw) return []
  const winMatch = raw.match(/^([A-Za-z]:\\)(.*)$/)
  if (winMatch) {
    const [, root, rest] = winMatch
    const crumbs = [{ label: root.slice(0, 2), path: root }]
    let cur = root
    for (const part of rest.split('\\').filter(Boolean)) {
      cur = cur.endsWith('\\') ? `${cur}${part}` : `${cur}\\${part}`
      crumbs.push({ label: part, path: cur })
    }
    return crumbs
  }
  const crumbs = [{ label: '/', path: '/' }]
  let cur = ''
  for (const part of raw.split('/').filter(Boolean)) {
    cur += `/${part}`
    crumbs.push({ label: part, path: cur })
  }
  return crumbs
})
const dirBrowseStatus = computed(() => {
  const r = dirBrowseCheck.value
  if (!r) return ''
  return formatDirStatus(r)
})
const lanUrls = computed(() => props.boot?.lan_urls || [])
let checkingPath
let lastCheckedPath = ''
let saveTimer
let autoSaveTimer
let saveQueued = false
let saveGen = 0
let inFlightSave = null
let dirCheckTimer
let dirRequest = 0
let lastTypedSnapshot = ''

function formatDirStatus(r) {
  if (!r?.ok) return r?.error ? translateServerMessage(r.error) : t('settings.dirNotWritable')
  const prefix = r.will_create ? t('settings.dirWillCreate') : t('settings.dirWritable')
  return r.free >= 0 ? t('settings.dirStatusFree', { status: prefix, free: fmtBytes(r.free) }) : prefix
}

function settingsDraft(settings) {
  return {
    download: { speed_limit_kb: 0, min_free_gb: 0, proxy: '', allow_delete_files: false, ...settings.download },
    languages: [...(settings.languages?.length ? settings.languages : defaultLanguages)],
    media: { layout: 'flat', ...settings.media },
    search: { prefetch_pages: 1, ...settings.search },
    cache: { hls_max_gb: 10, ...settings.cache },
  }
}

function settingsSnapshot(settings) {
  const draft = settingsDraft(settings)
  delete draft.download.limit
  delete draft.media.keep_parts
  return JSON.stringify(draft, (_, value) => {
    if (!value || typeof value !== 'object' || Array.isArray(value)) return value
    return Object.fromEntries(Object.keys(value).sort().map(key => [key, value[key]]))
  })
}

function typedFieldsSnapshot(settings) {
  const d = settings?.download || {}
  const s = settings?.search || {}
  const c = settings?.cache || {}
  return JSON.stringify([d.outdir ?? '', d.proxy ?? '', d.max_tasks ?? '', d.jobs ?? '', d.speed_limit_kb ?? '', d.min_free_gb ?? '', s.prefetch_pages ?? '', c.hls_max_gb ?? ''])
}

watch(savedSnapshot, (snapshot, previous) => {
  if (snapshot && (!previous || (!inFlightSave && draftSnapshot.value === previous) || restoringBackup.value)) {
    form.value = settingsDraft(props.boot.settings)
    lastTypedSnapshot = typedFieldsSnapshot(form.value)
  }
}, { immediate: true })

watch(draftSnapshot, (next, prev) => {
  if (restoringBackup.value) return
  if (!prev || !savedSnapshot.value) return
  if (next === savedSnapshot.value) {
    if (inFlightSave) saveQueued = true
    clearTimeout(autoSaveTimer)
    saveError.value = null
    lastTypedSnapshot = typedFieldsSnapshot(form.value)
    return
  }
  const typed = typedFieldsSnapshot(form.value)
  const delay = typed !== lastTypedSnapshot ? 500 : 120
  lastTypedSnapshot = typed
  scheduleAutoSave(delay)
})

function discardSettings() {
  clearTimeout(autoSaveTimer)
  clearTimeout(saveTimer)
  saveQueued = false
  saveGen++
  form.value = settingsDraft(props.boot.settings)
  lastTypedSnapshot = typedFieldsSnapshot(form.value)
  saveState.value = ''
  saveError.value = null
}

watch(dirPickerOpen, open => {
  if (!open) {
    dirRequest++
    dirLoading.value = false
    mkdirOpen.value = false
    mkdirName.value = ''
    dirBrowseCheck.value = null
  }
}, { flush: 'sync' })

watch(() => form.value.download.outdir, () => {
  clearTimeout(dirCheckTimer)
  checkingPath = undefined
  lastCheckedPath = ''
  dirChecking.value = false
  dirOk.value = null
  dirCheckResult.value = null
}, { flush: 'sync' })

watch([() => props.active, () => props.boot?.settings?.download?.outdir], ([active]) => {
  if (active && form.value.download.outdir && dirOk.value === null) checkDir()
  if (active && expandedPanels.value.includes('diagnostics')) loadCacheStats()
}, { immediate: true })

watch(expandedPanels, panels => {
  if (props.active && panels.includes('diagnostics')) loadCacheStats()
})

async function loadCacheStats() {
  try {
    cacheStats.value = await api('/api/v1/cache')
  } catch (e) {
    if (e?.code !== 'auth') cacheStats.value = null
  }
}

function requestClearCache() {
  if (clearingCache.value) return
  if (!cacheStats.value || cacheStats.value.total_bytes > 0) {
    clearCacheConfirmOpen.value = true
    return
  }
  void clearCache()
}

function confirmClearCache() {
  clearCacheConfirmOpen.value = false
  void clearCache()
}

async function clearCache() {
  if (clearingCache.value) return
  clearingCache.value = true
  try {
    cacheStats.value = await api('/api/v1/cache', undefined, { method: 'DELETE' })
    notify(t('settings.cacheCleared'))
  } catch (e) {
    props.toastError(e)
  } finally {
    clearingCache.value = false
  }
}

onBeforeUnmount(() => {
  clearTimeout(saveTimer)
  clearTimeout(autoSaveTimer)
  clearTimeout(dirCheckTimer)
})

function scheduleDirCheck() {
  clearTimeout(dirCheckTimer)
  if (!form.value.download.outdir) return
  dirCheckTimer = setTimeout(() => checkDir(), 450)
}

async function chooseDir() {
  if (dirChoosing.value) return
  dirChoosing.value = true
  try {
    const r = await pickDownloadDir()
    if (r.status === 'browse') {
      dirPickerMode.value = 'outdir'
      dirListing.value = null
      dirBrowseCheck.value = null
      dirPickerOpen.value = true
      await browseDir(form.value.download.outdir || '')
    } else if (r.status === 'path') {
      await applyDirectory(r.path)
    } else if (r.status === 'error') {
      props.toastError(r.msg)
    }
  } catch (e) { props.toastError(e) } finally { dirChoosing.value = false }
}

async function confirmPickedDir(path) {
  if (dirPickerMode.value === 'backup') {
    dirPickerOpen.value = false
    await saveBackupToDir(path)
    return
  }
  await applyDirectory(path)
}

async function browseDir(path) {
  const request = ++dirRequest
  dirLoading.value = true
  dirError.value = ''
  dirBrowseCheck.value = null
  mkdirOpen.value = false
  mkdirName.value = ''
  try {
    const listing = await api('/api/v1/path/list', { path })
    if (request !== dirRequest) return
    dirListing.value = listing
    api('/api/v1/path/check', { path: listing.path })
      .then(check => { if (request === dirRequest) dirBrowseCheck.value = check })
      .catch(e => {
        if (request === dirRequest && e.code !== 'auth') {
          dirBrowseCheck.value = { ok: false, error: e.message || '' }
        }
      })
  } catch (e) {
    if (request === dirRequest && e.code !== 'auth') dirError.value = e.message
  } finally {
    if (request === dirRequest) dirLoading.value = false
  }
}

async function toggleMkdir() {
  mkdirOpen.value = !mkdirOpen.value
  if (mkdirOpen.value) {
    mkdirName.value = ''
    await nextTick()
    mkdirInput.value?.focus()
  }
}

async function submitMkdir() {
  if (mkdirCreating.value || !dirListing.value || !mkdirName.value) return
  mkdirCreating.value = true
  try {
    const res = await api('/api/v1/path/mkdir', { parent: dirListing.value.path, name: mkdirName.value })
    mkdirOpen.value = false
    mkdirName.value = ''
    await browseDir(res.path)
  } catch (e) {
    props.toastError(e)
  } finally {
    mkdirCreating.value = false
  }
}

async function applyDirectory(path, { autoSave = true } = {}) {
  if (restoringBackup.value) return
  clearTimeout(dirCheckTimer)
  clearTimeout(autoSaveTimer)
  form.value.download.outdir = path
  lastTypedSnapshot = typedFieldsSnapshot(form.value)
  dirPickerOpen.value = false
  const ok = await checkDir()
  if (!autoSave) return
  if (!ok) {
    saveError.value = dirCheckResult.value?.error
      ? { text: dirCheckResult.value.error }
      : { key: 'settings.dirNotWritable' }
    notifyError(saveErrorText.value)
    return
  }
  await flushAutoSave()
}

async function openDownloadDir() {
  if (dirOpening.value) return
  const path = form.value.download.outdir || props.boot?.paths?.outdir
  if (!path) {
    notify(t('settings.errMissingOutdir'))
    return
  }
  dirOpening.value = true
  try {
    const r = await openFolder(path)
    if (r.status === 'copied') notify(t('settings.pathCopied'))
    if (r.status === 'copy-failed') notifyError(t('settings.dirOpenFailed'))
  } catch (e) { props.toastError(e) } finally { dirOpening.value = false }
}

async function copyDownloadDir() {
  const path = form.value.download.outdir || props.boot?.paths?.outdir
  if (!path) {
    notify(t('settings.errMissingOutdir'))
    return
  }
  if (await copyPath(path)) notify(t('settings.copied'))
  else notifyError(t('settings.copyFailed'))
}

function applyRecommend() {
  const { jobs, max_tasks } = props.boot.recommend
  form.value.download.jobs = jobs
  form.value.download.max_tasks = max_tasks
  for (const input of [jobsInput.value, tasksInput.value]) {
    input.classList.remove('value-highlight')
    void input.offsetWidth
    input.classList.add('value-highlight')
  }
}
function parseNumberField(raw) {
  if (raw === '' || raw === null || raw === undefined) return NaN
  return Number(raw)
}

function isValidProxy(value) {
  const proxy = String(value || '').trim()
  if (!proxy) return true
  try {
    const u = new URL(proxy)
    return ['http:', 'https:', 'socks5:', 'socks5h:'].includes(u.protocol) && Boolean(u.hostname)
  } catch {
    return false
  }
}

async function onOutdirBlur() {
  await checkDir()
  await flushAutoSave()
}

function scheduleAutoSave(delay = 450) {
  if (restoringBackup.value) return
  clearTimeout(autoSaveTimer)
  autoSaveTimer = setTimeout(() => { flushAutoSave() }, delay)
}

async function flushAutoSave() {
  clearTimeout(autoSaveTimer)
  if (restoringBackup.value) return
  if (!props.boot?.settings || !isDirty.value) {
    saveError.value = null
    return
  }
  if (saving.value || inFlightSave) {
    saveQueued = true
    return
  }
  const gen = ++saveGen
  const run = Promise.resolve().then(async () => {
    try {
      if (gen !== saveGen || restoringBackup.value) return
      const saved = settingsDraft(props.boot.settings)
      const submitted = settingsDraft(form.value)
      const submittedLanguages = form.value.languages
      const patch = {}
      const errors = []

      if (JSON.stringify(submitted.languages) !== JSON.stringify(saved.languages)) {
        patch.languages = [...submitted.languages]
      }

      if (JSON.stringify(submitted.media) !== JSON.stringify(saved.media)) {
        patch.media = { ...submitted.media }
      }

      if (submitted.search.prefetch_pages !== saved.search.prefetch_pages) {
        const prefetchPages = parseNumberField(submitted.search.prefetch_pages)
        if (Number.isInteger(prefetchPages) && prefetchPages >= 0 && prefetchPages <= 3) {
          patch.search = { ...submitted.search, prefetch_pages: prefetchPages }
        } else {
          errors.push({ key: 'settings.errPrefetchPages' })
        }
      }

      if (submitted.cache.hls_max_gb !== saved.cache.hls_max_gb) {
        const hlsCacheMaxGb = parseNumberField(submitted.cache.hls_max_gb)
        if (Number.isInteger(hlsCacheMaxGb) && hlsCacheMaxGb >= 0 && hlsCacheMaxGb <= 200) {
          patch.cache = { ...submitted.cache, hls_max_gb: hlsCacheMaxGb }
        } else {
          errors.push({ key: 'settings.errHlsCacheMaxGb' })
        }
      }

      const d = submitted.download
      const sd = saved.download
      const nextDownload = {
        ...sd,
        limit: props.boot?.settings?.download?.limit ?? form.value.download.limit ?? 0,
      }
      let downloadChanged = false
      const submittedDownloadFields = new Set()

      for (const field of ['quality', 'allow_delete_files']) {
        if (d[field] !== sd[field]) {
          nextDownload[field] = d[field]
          submittedDownloadFields.add(field)
          downloadChanged = true
        }
      }
      if (d.max_tasks !== sd.max_tasks) {
        const maxTasks = parseNumberField(d.max_tasks)
        if (Number.isInteger(maxTasks) && maxTasks >= 1 && maxTasks <= 8) {
          nextDownload.max_tasks = maxTasks
          submittedDownloadFields.add('max_tasks')
          downloadChanged = true
        } else {
          errors.push({ key: 'settings.errMaxTasks' })
        }
      }
      if (d.jobs !== sd.jobs) {
        const jobs = parseNumberField(d.jobs)
        if (Number.isInteger(jobs) && jobs >= 1 && jobs <= 64) {
          nextDownload.jobs = jobs
          submittedDownloadFields.add('jobs')
          downloadChanged = true
        } else {
          errors.push({ key: 'settings.errJobs' })
        }
      }
      if (d.speed_limit_kb !== sd.speed_limit_kb) {
        const speedLimit = parseNumberField(d.speed_limit_kb)
        if (Number.isFinite(speedLimit) && speedLimit >= 0) {
          nextDownload.speed_limit_kb = speedLimit
          submittedDownloadFields.add('speed_limit_kb')
          downloadChanged = true
        } else {
          errors.push({ key: 'settings.errSpeedLimit' })
        }
      }
      if (d.min_free_gb !== sd.min_free_gb) {
        const minFree = parseNumberField(d.min_free_gb)
        if (Number.isInteger(minFree) && minFree >= 0) {
          nextDownload.min_free_gb = minFree
          submittedDownloadFields.add('min_free_gb')
          downloadChanged = true
        } else {
          errors.push({ key: 'settings.errMinFree' })
        }
      }
      if (d.proxy !== sd.proxy) {
        if (isValidProxy(d.proxy)) {
          nextDownload.proxy = String(d.proxy || '').trim()
          submittedDownloadFields.add('proxy')
          downloadChanged = true
        } else {
          errors.push({ key: 'settings.errProxyFormat' })
        }
      }
      if (d.outdir !== sd.outdir) {
        const targetOutdir = String(d.outdir || '').trim()
        if (!targetOutdir) {
          errors.push({ key: 'settings.errMissingOutdir' })
        } else {
          const ok = (lastCheckedPath === targetOutdir && dirOk.value !== null)
            ? Boolean(dirOk.value)
            : await checkDir()
          if (gen !== saveGen || restoringBackup.value) return
          if (form.value.download.outdir !== d.outdir) {
            scheduleAutoSave(450)
            return
          }
          if (ok) {
            nextDownload.outdir = targetOutdir
            submittedDownloadFields.add('outdir')
            downloadChanged = true
          } else {
            errors.push(dirCheckResult.value?.error
              ? { text: dirCheckResult.value.error }
              : { key: 'settings.dirNotWritable' })
          }
        }
      }

      if (downloadChanged) patch.download = nextDownload

      if (Object.keys(patch).length === 0) {
        saveError.value = errors[0] || null
        return
      }

      clearTimeout(saveTimer)
      saveState.value = ''
      const { settings } = await save(patch)
      if (gen !== saveGen || restoringBackup.value) return
      if (patch.languages && form.value.languages === submittedLanguages) {
        form.value.languages = settingsDraft(settings).languages
      }
      for (const section of ['media', 'search', 'cache']) {
        if (!patch[section]) continue
        const draft = form.value[section]
        for (const [field, value] of Object.entries(settings[section] || {})) {
          if (draft[field] === submitted[section][field]) draft[field] = value
        }
      }
      if (patch.download) {
        const draft = form.value.download
        for (const field of submittedDownloadFields) {
          if (field in (settings.download || {}) && draft[field] === submitted.download[field]) {
            draft[field] = settings.download[field]
          }
        }
      }
      lastTypedSnapshot = typedFieldsSnapshot(form.value)
      saveError.value = errors[0] || null
      if (!errors.length) {
        saveState.value = 'settings.saved'
        saveTimer = setTimeout(() => { saveState.value = '' }, 1800)
      }
    } catch (e) {
      if (gen !== saveGen || restoringBackup.value) return
      saveError.value = e?.message ? { text: e.message } : { key: 'settings.saveFailed' }
      props.toastError(e)
    } finally {
      if (inFlightSave === run) inFlightSave = null
      if (saveQueued) {
        saveQueued = false
        if (!restoringBackup.value && gen === saveGen) flushAutoSave()
      }
    }
  })
  inFlightSave = run
  return run
}
async function checkDir({ notify = false } = {}) {
  const path = form.value.download.outdir
  if (!path) {
    if (notify) notifyError(t('settings.errMissingOutdir'))
    return false
  }
  if (checkingPath?.path === path) {
    checkingPath.notify ||= notify
    return checkingPath.promise
  }
  dirChecking.value = true
  const request = { path, notify, promise: null }
  checkingPath = request
  request.promise = (async () => {
    let ok = false
    try {
      const r = await api('/api/v1/path/check', { path })
      if (checkingPath !== request) return Boolean(r?.ok)
      ok = Boolean(r.ok)
      lastCheckedPath = path
      dirOk.value = ok
      dirCheckResult.value = r
    } catch (e) {
      if (checkingPath !== request || e.code === 'auth') return false
      ok = false
      lastCheckedPath = path
      dirOk.value = false
      dirCheckResult.value = { ok: false, error: e.message || '' }
    } finally {
      if (checkingPath === request) {
        checkingPath = undefined
        dirChecking.value = false
      }
    }
    if (request.notify) {
      if (dirOk.value) notify(dirMsg.value)
      else notifyError(dirMsg.value)
    }
    return ok
  })()
  return request.promise
}
async function testProxy() {
  if (testingProxy.value) return
  testingProxy.value = true
  try {
    const { ok, elapsed_ms, error } = await api.testProxy(form.value.download.proxy || '')
    if (ok) notify(elapsed_ms == null ? t('settings.proxyOk') : t('settings.proxyOkMs', { ms: elapsed_ms }))
    else notifyError(error ? translateServerMessage(error) : t('settings.proxyFailed'))
  } catch (error) {
    props.toastError(error)
  } finally {
    testingProxy.value = false
  }
}

async function copyText(value) {
  if (await copyPath(value)) notify(t('settings.copied'))
  else notifyError(t('settings.copyFailed'))
}

async function runHw() {
  if (hwLoading.value) return
  hwLoading.value = true
  try {
    hw.value = await api('/api/v1/hwtest?force=1', undefined, { timeoutMs: 95000 })
  } catch (e) { props.toastError(e) } finally { hwLoading.value = false }
}

async function saveBackupToDir(dir) {
  if (exportingBackup.value) return
  exportingBackup.value = true
  try {
    const res = await api.saveBackup(dir)
    notify(t('settings.backupSaved', { name: res.name || t('settings.backup') }))
  } catch (e) {
    props.toastError(e)
  } finally {
    exportingBackup.value = false
  }
}

async function exportBackup() {
  if (exportingBackup.value) return
  if (props.hostMode && props.hostMode !== 'Web') {
    const r = await pickBackupDir()
    if (r.status === 'path') {
      await saveBackupToDir(r.path)
      return
    }
    if (r.status === 'browse') {
      dirPickerMode.value = 'backup'
      dirListing.value = null
      dirBrowseCheck.value = null
      dirPickerOpen.value = true
      await browseDir(form.value.download.outdir || '')
      return
    }
    if (r.status === 'error') props.toastError(r.msg)
    return
  }
  const a = document.createElement('a')
  a.href = url('/api/v1/backup')
  a.download = ''
  document.body.appendChild(a)
  a.click()
  a.remove()
}

function restoreBackup() {
  if (restoringBackup.value) return
  restoreConfirmOpen.value = true
}

async function confirmRestoreBackup() {
  restoreConfirmOpen.value = false
  if (restoringBackup.value) return
  const selection = await pickBackupFile()
  if (selection.status === 'error') {
    props.toastError(selection.msg)
    return
  }
  if (selection.status !== 'file' && selection.status !== 'path') return
  restoringBackup.value = true
  clearTimeout(autoSaveTimer)
  clearTimeout(saveTimer)
  saveQueued = false
  saveGen++
  saveState.value = ''
  saveError.value = null
  try {
    if (inFlightSave) await inFlightSave
    await queryClient.cancelQueries({ queryKey: ['boot'] })
    const res = await api.restoreBackup(selection)
    saveGen++
    if (res?.bootstrap?.settings) {
      form.value = settingsDraft(res.bootstrap.settings)
      lastTypedSnapshot = typedFieldsSnapshot(form.value)
      queryClient.setQueryData(['boot'], res.bootstrap)
    }
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: ['boot'] }),
      queryClient.invalidateQueries({ queryKey: ['sites'] }),
      queryClient.invalidateQueries({ queryKey: ['tasks'] }),
      queryClient.invalidateQueries({ queryKey: ['bookmarks'] }),
      queryClient.invalidateQueries({ queryKey: ['favorites'] }),
      queryClient.invalidateQueries({ queryKey: ['history'] }),
    ])
    notify(t('settings.restoreSuccess'))
  } catch (e) {
    props.toastError(e)
  } finally {
    restoringBackup.value = false
  }
}

async function rebuildTasks() {
  if (rebuildingTasks.value) return
  rebuildingTasks.value = true
  try {
    const r = await api.rebuildTasks()
    await queryClient.invalidateQueries({ queryKey: ['tasks'] })
    if (r?.added > 0) notify(t('settings.rebuildAdded', { count: r.added }))
    else notify(t('settings.rebuildNone'))
  } catch (e) {
    props.toastError(e)
  } finally {
    rebuildingTasks.value = false
  }
}

defineExpose({ applyDirectory })
</script>
