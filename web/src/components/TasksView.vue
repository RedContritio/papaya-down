<template>
  <section class="tasks-view">
    <div v-if="!selecting" class="feature-toolbar task-toolbar">
      <div class="task-tabs" role="tablist" :aria-label="t('tasks.tabsAria')">
        <button v-for="[id, label] in filters" :key="id" type="button" role="tab" class="task-tab"
          :class="{ active: filter === id }" :aria-selected="filter === id" @click="filter = id">
          <span>{{ label }}</span>
          <span class="task-tab-count">{{ taskGroups[id].length }}</span>
        </button>
      </div>
      <div class="feature-actions">
        <van-button v-if="pausableTasks.length || pausingAll" size="small" plain :loading="pausingAll"
          :disabled="resumingAll" @click="emit('pause-all')">{{ t('tasks.pauseAll') }}</van-button>
        <van-button v-if="pausedTasks.length || resumingAll" size="small" plain :loading="resumingAll"
          :disabled="pausingAll" @click="emit('resume-all')">{{ t('tasks.resumeAll') }}</van-button>
        <van-button v-if="errorTasks.length || retrying" size="small" plain :loading="retrying"
          @click="emit('retry-failed')">{{ t('tasks.retryFailed') }}</van-button>
        <van-button v-if="visibleTasks.length" size="small" plain @click="enterSelect">{{ t('tasks.select') }}</van-button>
      </div>
    </div>
    <div v-else class="feature-toolbar">
      <div class="task-select-summary">{{ t('tasks.selectedCount', { n: selectedIds.size }) }}</div>
      <div class="feature-actions">
        <van-button size="small" plain @click="toggleSelectAll">{{ allSelected ? t('tasks.deselectAll') : t('tasks.selectAll') }}</van-button>
        <van-button size="small" type="primary" @click="exitSelect">{{ t('tasks.done') }}</van-button>
      </div>
    </div>
    <div v-if="filter !== 'active' && tasks.length" class="task-search">
      <input v-model.trim="query" class="token-input" type="search" :aria-label="t('tasks.filterAria')" :placeholder="t('tasks.searchPlaceholder')" />
    </div>
    <div v-if="!visibleTasks.length" class="empty">{{ tasks.length ? t('tasks.emptyMatch') : t('tasks.empty') }}</div>
    <div v-else class="task-groups">
      <section v-for="section in renderedSections" :key="section.key" class="task-group">
        <div v-if="section.label" class="task-group-head">
          <button type="button" class="task-group-toggle"
            :aria-expanded="section.state !== 'collapsed'" @click="toggleGroupCollapse(section)">
            <svg class="task-group-chevron" :class="{ collapsed: section.state === 'collapsed' }"
              viewBox="0 0 24 24" width="14" height="14" fill="none" stroke="currentColor" stroke-width="2.2"
              stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false">
              <path d="m6 9 6 6 6-6" />
            </svg>
            <span>{{ section.label }}</span>
            <span class="task-group-count">{{ section.total }}</span>
          </button>
        </div>

        <!-- 进行中任务：专属下载队列卡（左 3:2 满高封面 + 右三层 + 底部独立操作栏） -->
        <div v-if="section.kind === 'active' && section.items.length" class="task-list">
          <article v-for="task in section.items" :key="task.id" class="task-card task-active-card"
            :class="{ 'is-selecting': selecting, 'is-selected': selectedIds.has(task.id) }"
            @click="selecting ? toggleSelect(task.id) : null">
            <div class="task-active-main">
              <button v-if="selecting" type="button" class="task-check task-active-check"
                :class="{ checked: selectedIds.has(task.id) }"
                :aria-label="t('tasks.selectItemAria', { name: task.title || task.slug || task.url })" :aria-pressed="selectedIds.has(task.id)"
                @click.stop="toggleSelect(task.id)">
                <svg v-if="selectedIds.has(task.id)" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="3" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">
                  <path d="M5 12.5 10 17.5 19 7" />
                </svg>
              </button>
              <button type="button" class="task-active-cover"
                :aria-label="t('tasks.detailItemAria', { name: task.title || task.slug || task.url })"
                @click="selecting ? null : openTaskDetail(task)">
                <img v-if="taskCover(task)" :key="taskCover(task)" :src="taskCover(task)" alt="" @error="onTaskCoverError(task, $event)" />
              </button>
              <div class="task-active-body">
                <div class="task-head">
                  <div class="task-head-info">
                    <span v-if="task.code" class="task-code-tag">{{ task.code }}</span>
                    <span v-if="task.quality">{{ task.quality }}</span>
                    <span v-if="(task.size || task.bytes) > 0">{{ fmtBytes(task.size || task.bytes) }}</span>
                  </div>
                  <div v-if="!selecting" class="task-head-actions">
                    <button v-if="task.url" type="button" class="task-fav-btn"
                      :class="{ active: isFavorite(task) }"
                      :aria-label="t(isFavorite(task) ? 'tasks.unfavoriteItemAria' : 'tasks.favoriteItemAria', { name: task.title || task.slug || task.url })"
                      :aria-pressed="isFavorite(task)" :disabled="isFavoritePending(task)"
                      @click.stop="emit('toggle-favorite', task)">
                      <svg viewBox="0 0 24 24" width="15" height="15" :fill="isFavorite(task) ? 'currentColor' : 'none'"
                        stroke="currentColor" stroke-width="1.8" stroke-linejoin="round" aria-hidden="true" focusable="false">
                        <path d="m12 3 2.8 5.7 6.2.9-4.5 4.4 1.1 6.2-5.6-3-5.6 3 1.1-6.2L3 9.6l6.2-.9L12 3Z" />
                      </svg>
                    </button>
                    <button type="button" class="task-fav-btn task-more-btn"
                      :class="{ open: menuTask?.id === task.id }"
                      :aria-label="t('tasks.more')" :aria-expanded="menuTask?.id === task.id"
                      aria-haspopup="menu" :disabled="pendingTasks.has(task.id)"
                      @click.stop="toggleTaskMenu(task, $event)">
                      <svg viewBox="0 0 24 24" width="15" height="15" fill="currentColor" aria-hidden="true" focusable="false">
                        <circle cx="5" cy="12" r="1.8" />
                        <circle cx="12" cy="12" r="1.8" />
                        <circle cx="19" cy="12" r="1.8" />
                      </svg>
                    </button>
                  </div>
                </div>
                <h3 class="task-active-title">
                  <button type="button" class="task-title-link" @click="selecting ? null : openTaskDetail(task)">
                    <span>{{ task.title || task.slug || task.url }}</span>
                  </button>
                </h3>
                <div class="task-progress-block">
                  <div class="task-progress-line">
                    <template v-if="task.status === 'running' && task.phase === 'download'">
                      <span>{{ taskPct(task) }}%</span>
                      <span>{{ fmtSpeed(task.speed) }}</span>
                      <span v-if="task.eta > 0">{{ fmtEta(task.eta) }}</span>
                    </template>
                    <template v-else-if="task.status === 'running'">
                      <span class="task-msg">{{ translateServerMessage(task.message) || taskStatusText(task.status) }}</span>
                    </template>
                    <template v-else>
                      <span v-if="task.total > 0 && task.done > 0">{{ taskPct(task) }}%</span>
                      <span class="task-msg" :class="{ 'task-error': task.error || task.status === 'error' }" :title="translateServerMessage(task.error) || translateServerMessage(task.message)">{{ translateServerMessage(task.error) || translateServerMessage(task.message) || taskStatusText(task.status) }}</span>
                    </template>
                  </div>
                  <van-progress :percentage="taskPct(task)" :show-pivot="false"
                    :class="['task-progress', `is-${task.status}`]" />
                </div>
              </div>
            </div>
            <div v-if="!selecting && hasCardActions(task)" class="task-active-footer">
              <van-button v-if="canPrioritize(task)" size="small" plain
                :loading="pendingTasks.get(task.id) === 'prioritize'" :disabled="pendingTasks.has(task.id)"
                @click="emit('prioritize', task)">{{ t('tasks.pin') }}</van-button>
              <van-button v-if="resumableStatuses.includes(task.status)" size="small" type="primary" plain
                :loading="pendingTasks.get(task.id) === 'retry'" :disabled="pendingTasks.has(task.id)"
                @click="emit('retry', task)">{{ task.status === 'error' ? t('tasks.retry') : t('tasks.resume') }}</van-button>
              <van-button v-if="task.status === 'running' || task.status === 'queued'" size="small" plain
                :loading="pendingTasks.get(task.id) === 'cancel'" :disabled="pendingTasks.has(task.id)"
                @click="emit('cancel', task)">{{ t('tasks.pause') }}</van-button>
            </div>
          </article>
        </div>

        <!-- 已完成任务：与搜索/收藏统一的大封面网格 -->
        <template v-else-if="section.items.length">
          <div class="grid">
            <article v-for="task in section.items" :key="task.id" class="video-card task-done-card"
              :class="{ 'is-selecting': selecting, 'is-selected': selectedIds.has(task.id) }"
              @click="selecting ? toggleSelect(task.id) : null">
              <button type="button" class="card"
                :aria-label="t(selecting ? 'tasks.selectCardAria' : 'tasks.playCardAria', { name: task.title || task.slug || task.url })"
                @click="selecting ? null : emit('play', task)">
                <span class="cover">
                  <img v-if="taskCover(task)" :key="taskCover(task)" :src="taskCover(task)" alt="" loading="lazy" decoding="async" @error="onTaskCoverError(task, $event)" />
                  <span v-if="!selecting" class="task-cover-play" aria-hidden="true">
                    <svg viewBox="0 0 24 24" fill="currentColor" aria-hidden="true" focusable="false">
                      <path d="M7 5.2v13.6c0 .8.9 1.3 1.6.9l10.8-6.8c.6-.4.6-1.4 0-1.8L8.6 4.3C7.9 3.9 7 4.4 7 5.2Z" />
                    </svg>
                  </span>
                  <span v-if="selecting" class="task-done-check" :class="{ checked: selectedIds.has(task.id) }" aria-hidden="true">
                    <svg v-if="selectedIds.has(task.id)" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="3" stroke-linecap="round" stroke-linejoin="round">
                      <path d="M5 12.5 10 17.5 19 7" />
                    </svg>
                  </span>
                  <span v-if="task.quality" class="badge version">{{ task.quality }}</span>
                  <span v-if="(task.size || task.bytes) > 0" class="badge">{{ fmtBytes(task.size || task.bytes) }}</span>
                </span>
                <span class="card-body">
                  <span class="card-title" @click.stop="selecting ? toggleSelect(task.id) : openTaskDetail(task)">{{ task.title || task.slug || task.url }}</span>
                </span>
              </button>
              <div class="card-meta" @click="selecting ? null : openTaskDetail(task)">
                <span class="card-code">{{ task.code || '' }}</span>
                <div v-if="!selecting" class="card-meta-actions">
                  <button v-if="task.url" type="button" class="favorite-toggle card-favorite"
                    :aria-label="t(isFavorite(task) ? 'tasks.unfavoriteItemAria' : 'tasks.favoriteItemAria', { name: task.title || task.slug || task.url })"
                    :aria-pressed="isFavorite(task)" :disabled="isFavoritePending(task)"
                    @click.stop="emit('toggle-favorite', task)">
                    <svg viewBox="0 0 24 24" width="15" height="15" :fill="isFavorite(task) ? 'currentColor' : 'none'"
                      stroke="currentColor" stroke-width="1.8" stroke-linejoin="round" aria-hidden="true" focusable="false">
                      <path d="m12 3 2.8 5.7 6.2.9-4.5 4.4 1.1 6.2-5.6-3-5.6 3 1.1-6.2L3 9.6l6.2-.9L12 3Z" />
                    </svg>
                  </button>
                  <button type="button" class="card-more-btn"
                    :class="{ open: menuTask?.id === task.id }"
                    :aria-label="t('tasks.more')" :aria-expanded="menuTask?.id === task.id"
                    aria-haspopup="menu" :disabled="pendingTasks.has(task.id)"
                    @click.stop="toggleTaskMenu(task, $event)">
                    <svg viewBox="0 0 24 24" width="15" height="15" fill="currentColor" aria-hidden="true" focusable="false">
                      <circle cx="5" cy="12" r="1.8" />
                      <circle cx="12" cy="12" r="1.8" />
                      <circle cx="19" cy="12" r="1.8" />
                    </svg>
                  </button>
                </div>
              </div>
            </article>
          </div>
          <div v-if="section.canTogglePreview" class="task-group-footer">
            <button type="button" class="task-group-more-btn"
              :aria-expanded="section.state === 'expanded'" @click="toggleGroupPreview(section)">
              {{ section.state === 'expanded' ? t('tasks.collapse') : t('tasks.expandMore', { n: section.total - section.items.length }) }}
            </button>
          </div>
        </template>
      </section>
    </div>
    <div v-if="selecting" class="task-batch-bar">
      <span role="status">{{ t('tasks.selectedCount', { n: selectedIds.size }) }}</span>
      <div class="feature-actions">
        <van-button v-if="selectedPausable.length" size="small" plain
          @click="runBatchPause">{{ t('tasks.pauseCount', { n: selectedPausable.length }) }}</van-button>
        <van-button v-if="selectedResumable.length" size="small" plain
          @click="runBatchResume">{{ t('tasks.resumeCount', { n: selectedResumable.length }) }}</van-button>
        <van-button size="small" type="danger" :disabled="!selectedTasks.length"
          @click="runBatchDelete">{{ t('tasks.delete') }}</van-button>
      </div>
    </div>
    <Teleport to="body">
      <div v-if="menuTask" ref="menuEl" class="task-action-menu" role="menu" :style="menuStyle" @click.stop>
        <button v-if="canPlayMenuTask(menuTask)" type="button" class="task-action-menu-item" role="menuitem" @click="runMenuPlay">
          {{ t('tasks.play') }}
        </button>
        <button v-if="menuTask.url" type="button" class="task-action-menu-item" role="menuitem" @click="runMenuDetail">
          {{ t('tasks.detail') }}
        </button>
        <button type="button" class="task-action-menu-item is-danger" role="menuitem" @click="runMenuDelete">
          {{ t('tasks.delete') }}
        </button>
      </div>
    </Teleport>
  </section>
</template>

<script setup>
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { taskCoverUrl } from '../api'
import { t, useI18n, translateServerMessage } from '../i18n/index.js'
import { canonicalUrl, coverUrl, fmtBytes, fmtEta, fmtSpeed, hideImg, taskPct, taskTimeGroup } from '../utils/format'
import { compareDoneByFrecency } from '../utils/taskFrecency'

const { isEn } = useI18n()
const props = defineProps(['tasks', 'pendingTasks', 'retrying', 'pausingAll', 'resumingAll', 'favoriteUrls', 'pendingFavorites'])
const emit = defineEmits(['detail', 'play', 'cancel', 'retry', 'prioritize', 'delete', 'toggle-favorite', 'retry-failed',
  'pause-all', 'resume-all', 'batch-cancel', 'batch-retry', 'batch-delete'])
const filters = computed(() => [['all', t('tasks.tabAll')], ['active', t('tasks.tabActive')], ['done', t('tasks.tabDone')]])
const resumableStatuses = ['paused', 'error']
const statusKeys = {
  queued: 'tasks.statusQueued',
  running: 'tasks.statusRunning',
  paused: 'tasks.statusPaused',
  done: 'tasks.statusDone',
  error: 'tasks.statusError',
}
function taskStatusText(status) {
  const key = statusKeys[status]
  return key ? t(key) : status
}
const EN_MONTHS = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec']
const DAY_MS = 24 * 3600_000
function pad2(n) {
  return String(n).padStart(2, '0')
}
function localDayStart(d) {
  return new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime()
}
function localizedTaskTimeGroup(isoTime, nowMs) {
  if (!isEn.value) return taskTimeGroup(isoTime, nowMs)
  const ts = Date.parse(isoTime || '')
  if (Number.isNaN(ts)) return { key: 'unknown', label: t('tasks.timeEarlier') }
  const now = new Date(nowMs)
  const d = new Date(ts)
  const dayDiff = Math.round((localDayStart(now) - localDayStart(d)) / DAY_MS)
  const y = d.getFullYear()
  const m = d.getMonth() + 1
  const day = d.getDate()
  const h = d.getHours()
  if (dayDiff <= 0) {
    return {
      key: `h:${y}-${pad2(m)}-${pad2(day)}-${pad2(h)}`,
      label: t('tasks.timeToday', { hour: pad2(h) }),
    }
  }
  if (dayDiff < 7) {
    let label = y === now.getFullYear() ? `${EN_MONTHS[m - 1]} ${day}` : `${EN_MONTHS[m - 1]} ${day}, ${y}`
    if (dayDiff === 1) label = t('tasks.timeYesterday')
    return { key: `d:${y}-${pad2(m)}-${pad2(day)}`, label }
  }
  if (dayDiff < 30) {
    const weekday = (d.getDay() + 6) % 7
    const mon = new Date(y, m - 1, day - weekday)
    const sun = new Date(mon.getFullYear(), mon.getMonth(), mon.getDate() + 6)
    const my = mon.getFullYear()
    const mm = mon.getMonth() + 1
    const md = mon.getDate()
    const sm = sun.getMonth() + 1
    const sd = sun.getDate()
    const prefix = my !== now.getFullYear() ? `${my} ` : ''
    return {
      key: `w:${my}-${pad2(mm)}-${pad2(md)}`,
      label: `${prefix}${EN_MONTHS[mm - 1]} ${md} – ${EN_MONTHS[sm - 1]} ${sd}`,
    }
  }
  if (dayDiff < 365) {
    return {
      key: `m:${y}-${pad2(m)}`,
      label: y === now.getFullYear() ? EN_MONTHS[m - 1] : `${EN_MONTHS[m - 1]} ${y}`,
    }
  }
  return { key: `y:${y}`, label: `${y}` }
}
const filter = ref('all')
const query = ref('')
const selecting = ref(false)
const selectedIds = ref(new Set())
const groupStates = ref(new Map())
const coverFallback = ref(new Map())
const rowSize = ref(4)
const menuTask = ref(null)
const menuStyle = ref({})
const menuEl = ref(null)
const statusPriority = { running: 0, queued: 1, done: 3 }

function closeTaskMenu() {
  menuTask.value = null
}

function canPlayMenuTask(task) {
  return Boolean(task?.id && ['running', 'queued', 'paused'].includes(task.status))
}

function toggleTaskMenu(task, event) {
  if (menuTask.value?.id === task.id) {
    closeTaskMenu()
    return
  }
  const rect = event.currentTarget.getBoundingClientRect()
  const itemCount = 1 + (task.url ? 1 : 0) + (canPlayMenuTask(task) ? 1 : 0)
  const menuHeight = itemCount * 40 + 8
  const openUp = rect.bottom + menuHeight + 12 > window.innerHeight && rect.top - menuHeight - 8 > 0
  const right = Math.max(8, window.innerWidth - rect.right)
  menuStyle.value = openUp
    ? { bottom: `${window.innerHeight - rect.top + 4}px`, right: `${right}px` }
    : { top: `${rect.bottom + 4}px`, right: `${right}px` }
  menuTask.value = task
}

function runMenuPlay() {
  const target = menuTask.value
  closeTaskMenu()
  if (target) emit('play', target)
}

function runMenuDetail() {
  const target = menuTask.value
  closeTaskMenu()
  if (target) openTaskDetail(target)
}

function runMenuDelete() {
  const target = menuTask.value
  closeTaskMenu()
  if (target) emit('delete', target)
}

function onGlobalPointerDown(event) {
  if (!menuTask.value) return
  if (menuEl.value?.contains(event.target) || event.target?.closest?.('.task-more-btn, .card-more-btn')) return
  closeTaskMenu()
}

function onGlobalKeyDown(event) {
  if (event.key === 'Escape' && menuTask.value) {
    closeTaskMenu()
  }
}

const wideGridQuery = '(min-width: 640px), (orientation: landscape) and (min-width: 540px)'
let wideMql = null
function syncRowSize() {
  rowSize.value = wideMql?.matches ? 4 : 2
}
onMounted(() => {
  if (typeof window !== 'undefined' && typeof window.matchMedia === 'function') {
    wideMql = window.matchMedia(wideGridQuery)
    syncRowSize()
    wideMql.addEventListener?.('change', syncRowSize)
  }
  window.addEventListener('pointerdown', onGlobalPointerDown)
  window.addEventListener('scroll', closeTaskMenu, true)
  window.addEventListener('resize', closeTaskMenu)
  window.addEventListener('keydown', onGlobalKeyDown)
})
onBeforeUnmount(() => {
  wideMql?.removeEventListener?.('change', syncRowSize)
  window.removeEventListener('pointerdown', onGlobalPointerDown)
  window.removeEventListener('scroll', closeTaskMenu, true)
  window.removeEventListener('resize', closeTaskMenu)
  window.removeEventListener('keydown', onGlobalKeyDown)
})

function taskTimeMs(value) {
  const ms = Date.parse(value || '')
  return Number.isNaN(ms) ? 0 : ms
}
function compareTasks(a, b) {
  const pa = statusPriority[a.status] ?? 2
  const pb = statusPriority[b.status] ?? 2
  if (pa !== pb) return pa - pb
  if (pa < 3) {
    const prioDiff = (b.priority || 0) - (a.priority || 0)
    if (prioDiff !== 0) return prioDiff
    const ta = taskTimeMs(a.created)
    const tb = taskTimeMs(b.created)
    if (ta !== tb) return ta - tb
  } else {
    const ta = taskTimeMs(a.created || a.finished)
    const tb = taskTimeMs(b.created || b.finished)
    if (ta !== tb) return tb - ta
  }
  return String(a.id || '').localeCompare(String(b.id || ''))
}
const sortedTasks = computed(() => [...props.tasks].sort(compareTasks))
const pausableTasks = computed(() => sortedTasks.value.filter(task => task.status === 'running' || task.status === 'queued'))
const pausedTasks = computed(() => sortedTasks.value.filter(task => task.status === 'paused'))
const errorTasks = computed(() => sortedTasks.value.filter(task => task.status === 'error'))
const taskGroups = computed(() => ({
  active: sortedTasks.value.filter(task => task.status !== 'done'),
  done: sortedTasks.value.filter(task => task.status === 'done'),
  all: sortedTasks.value,
}))
function canPrioritize(task) {
  return task.status === 'queued' || resumableStatuses.includes(task.status)
}
function hasCardActions(task) {
  return resumableStatuses.includes(task.status) || canPrioritize(task) || task.status === 'running' || task.status === 'queued'
}
const visibleTasks = computed(() => {
  const list = taskGroups.value[filter.value]
  if (filter.value === 'active') return list
  const term = query.value.toLowerCase()
  if (!term) return list
  return list.filter(t => [t.title, t.code, t.slug, t.url, t.provider].some(v => v?.toLowerCase().includes(term)))
})

const groupedSections = computed(() => {
  const list = visibleTasks.value
  if (!list.length) return []
  if (filter.value === 'active') {
    return [{ key: 'active-only', kind: 'active', label: '', items: list }]
  }
  const sections = []
  const activeItems = list.filter(item => item.status !== 'done')
  if (activeItems.length) {
    sections.push({ key: 'active', kind: 'active', label: t('tasks.groupActive'), items: activeItems })
  }
  const doneItems = list.filter(item => item.status === 'done')
  if (doneItems.length) {
    const nowMs = Date.now()
    const bucketMap = new Map()
    for (const item of doneItems) {
      const bucket = localizedTaskTimeGroup(item.created || item.finished, nowMs)
      let group = bucketMap.get(bucket.key)
      if (!group) {
        group = { key: bucket.key, kind: 'done', label: bucket.label, items: [] }
        bucketMap.set(bucket.key, group)
        sections.push(group)
      }
      group.items.push(item)
    }
    for (const group of bucketMap.values()) {
      group.items.sort((a, b) => compareDoneByFrecency(a, b, nowMs, compareTasks))
    }
  }
  return sections
})

const renderedSections = computed(() => {
  const searching = query.value.length > 0
  const cols = rowSize.value
  const previewThreshold = cols + (cols === 2 ? 2 : 1)
  let doneIdx = 0
  return groupedSections.value.map(section => {
    const total = section.items.length
    if (section.kind !== 'done') {
      if (!section.label || searching) {
        return { ...section, total, state: 'expanded', expandable: false, canTogglePreview: false }
      }
      const state = groupStates.value.get(section.key) ?? 'expanded'
      const items = state === 'collapsed' ? [] : section.items
      return { ...section, items, total, state, expandable: false, canTogglePreview: false }
    }
    const isFirstDone = doneIdx === 0
    doneIdx++
    if (searching) {
      return { ...section, total, state: 'expanded', canTogglePreview: false }
    }
    const expandable = total > previewThreshold
    const defaultState = (!isFirstDone && expandable) ? 'preview' : 'expanded'
    let state = groupStates.value.get(section.key) ?? defaultState
    if (state === 'preview' && !expandable) state = 'expanded'
    const items = state === 'collapsed'
      ? []
      : (state === 'preview' ? section.items.slice(0, cols) : section.items)
    return {
      ...section,
      items,
      total,
      state,
      expandable,
      canTogglePreview: state !== 'collapsed' && expandable,
    }
  })
})

function setGroupState(key, nextState) {
  const next = new Map(groupStates.value)
  next.set(key, nextState)
  groupStates.value = next
}

function toggleGroupCollapse(section) {
  if (section.state === 'collapsed') {
    setGroupState(section.key, section.expandable ? 'preview' : 'expanded')
  } else {
    setGroupState(section.key, 'collapsed')
  }
}

function toggleGroupPreview(section) {
  setGroupState(section.key, section.state === 'expanded' ? 'preview' : 'expanded')
}

const renderedTasks = computed(() => renderedSections.value.flatMap(section => section.items))
const selectedTasks = computed(() => renderedTasks.value.filter(t => selectedIds.value.has(t.id)))
const selectedPausable = computed(() => selectedTasks.value.filter(t => t.status === 'running' || t.status === 'queued'))
const selectedResumable = computed(() => selectedTasks.value.filter(t => resumableStatuses.includes(t.status)))
const allSelected = computed(() => renderedTasks.value.length > 0 && selectedTasks.value.length === renderedTasks.value.length)

watch(renderedTasks, list => {
  const valid = new Set(list.map(t => t.id))
  const next = new Set([...selectedIds.value].filter(id => valid.has(id)))
  if (next.size !== selectedIds.value.size) selectedIds.value = next
})
watch(() => props.tasks.length, len => {
  if (!len) exitSelect()
})
watch(filter, () => {
  if (selecting.value) selectedIds.value = new Set()
})

function enterSelect() {
  closeTaskMenu()
  selecting.value = true
  selectedIds.value = new Set()
}
function exitSelect() {
  selecting.value = false
  selectedIds.value = new Set()
}
function toggleSelect(id) {
  const next = new Set(selectedIds.value)
  if (next.has(id)) next.delete(id)
  else next.add(id)
  selectedIds.value = next
}
function toggleSelectAll() {
  selectedIds.value = allSelected.value ? new Set() : new Set(renderedTasks.value.map(t => t.id))
}
function runBatchPause() {
  emit('batch-cancel', selectedPausable.value.map(t => t.id))
  exitSelect()
}
function runBatchResume() {
  emit('batch-retry', selectedResumable.value.map(t => t.id))
  exitSelect()
}
function runBatchDelete() {
  emit('batch-delete', [...selectedTasks.value])
  exitSelect()
}
function isFavorite(t) {
  const key = canonicalUrl(t?.url)
  if (!key) return false
  if (props.pendingFavorites?.has(key)) return Boolean(props.pendingFavorites.get(key))
  return Boolean(props.favoriteUrls?.has(key))
}
function isFavoritePending(t) {
  const key = canonicalUrl(t?.url)
  return Boolean(key && props.pendingFavorites?.has(key))
}
watch(() => props.tasks, list => {
  if (!coverFallback.value.size) return
  const valid = new Set(list.map(coverKey))
  let changed = false
  const next = new Map()
  for (const [k, v] of coverFallback.value) {
    if (valid.has(k)) next.set(k, v)
    else changed = true
  }
  if (changed) coverFallback.value = next
})
function coverKey(t) {
  return `${t.id}:${t.status}:${t.cover || ''}`
}
function hasLocalCover(t) {
  return t?.status === 'done' && Boolean(t.id) && Boolean(t.folder || t.out)
}
function taskCover(t) {
  const state = coverFallback.value.get(coverKey(t))
  if (state === 'hidden') return ''
  if (hasLocalCover(t) && state !== 'remote') return taskCoverUrl(t.id)
  if (t.cover) return coverUrl(t)
  return ''
}
function onTaskCoverError(t, e) {
  const key = coverKey(t)
  const current = coverFallback.value.get(key)
  const next = new Map(coverFallback.value)
  if (hasLocalCover(t) && current !== 'remote' && t.cover) {
    next.set(key, 'remote')
  } else {
    next.set(key, 'hidden')
    hideImg(e)
  }
  coverFallback.value = next
}
function openTaskDetail(t) {
  if (!t?.url) {
    if (t?.status === 'done') emit('play', t)
    return
  }
  const { url, title, slug, provider, cover } = t
  emit('detail', { url, title, slug, provider, cover })
}
</script>
