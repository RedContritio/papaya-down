<template>
  <section class="search-view">
    <div class="searchbar">
      <van-popover v-if="modeActions.length > 1" v-model:show="showSearchModes" theme="dark" placement="bottom-start" :actions="modeActions"
        @select="selectSearchMode">
        <template #reference>
          <van-button class="search-mode-trigger" size="small" plain
            aria-haspopup="menu" :aria-expanded="showSearchModes" :aria-label="t('search.modeAria', { mode: kindLabel(searchKind) })">
            {{ kindLabel(searchKind) }} ▾
          </van-button>
        </template>
      </van-popover>
      <input ref="searchInput" v-model="searchQ" enterkeyhint="search"
        :placeholder="searchPlaceholder" :aria-label="searchPlaceholder"
        @keyup.enter="emit('search')" />
      <button v-if="searchQ" type="button" class="search-clear" :aria-label="t('search.clearQuery')" @click="clearQuery">×</button>
      <van-button type="primary" :loading="searching" @click="emit('search')">{{ t('search.submit') }}</van-button>
    </div>
    <div class="search-actions">
      <div class="search-categories" role="group" :aria-label="t('search.categories')">
        <button v-for="g in groupChoices" :key="g.id" type="button" class="chip" :class="{ active: group === g.id }"
          :aria-pressed="group === g.id" @click="selectGroup(g.id)">{{ formatGroupName(g) }}</button>
      </div>
      <button type="button" class="chip batch-trigger" @click="emit('batch')"><span aria-hidden="true">+</span> {{ t('search.batchLinks') }}</button>
    </div>
    <section v-if="visibleBookmarks.length || currentQuery" class="bookmark-strip" :aria-label="t('search.bookmarks.title')">
      <div class="bookmark-head">
        <h2>{{ t('search.bookmarks.title') }}</h2>
        <div class="bookmark-actions">
          <button v-if="bookmarksOverflow || bookmarksExpanded" type="button" class="bookmark-control"
            :aria-expanded="bookmarksExpanded" aria-controls="search-bookmark-list"
            @click="bookmarksExpanded = !bookmarksExpanded">
            {{ bookmarksExpanded ? t('search.collapse') : t('search.expandCount', { n: visibleBookmarks.length }) }}
          </button>
          <button v-if="visibleBookmarks.length" type="button" class="bookmark-control" :aria-pressed="managing"
            @click="managing = !managing">{{ managing ? t('search.done') : t('search.manage') }}</button>
          <button v-if="currentQuery" ref="bookmarkTrigger" type="button" class="bookmark-control bookmark-current"
            :aria-pressed="currentBookmark ? true : undefined"
            :aria-expanded="currentBookmark ? undefined : choosingKind"
            :aria-controls="choosingKind ? 'search-bookmark-kinds' : undefined"
            :aria-label="t(currentBookmark ? 'search.bookmarks.unsaveAria' : 'search.bookmarks.saveAria', { query: currentQuery })"
            :aria-disabled="currentBookmarkPending"
            @click="toggleCurrentBookmark">
            {{ currentBookmark ? t('search.bookmarks.saved') : t('search.bookmarks.save') }}
          </button>
        </div>
      </div>
      <div v-if="choosingKind && !currentBookmark" id="search-bookmark-kinds" class="bookmark-kinds" role="group"
        :aria-label="t('search.bookmarks.kindGroup')" @keydown.esc.stop.prevent="closeKinds">
        <button v-for="value in bookmarkKindKeys" :key="value" type="button"
          class="chip" :class="{ suggested: value === suggestedKind && !savedForKind(value), on: savedForKind(value) }"
          :disabled="savedForKind(value) || pendingBookmarks.has(bookmarkKey(currentQuery, group, value))"
          @click="saveBookmark(value)">{{ savedForKind(value) ? `✓ ${kindLabel(value)}` : kindLabel(value) }}</button>
      </div>
      <div id="search-bookmark-list" ref="bookmarkListRef" class="bookmark-list"
        :class="{ 'is-collapsed': !bookmarksExpanded, 'is-overflowing': bookmarksOverflow, 'is-at-end': bookmarksAtEnd }"
        v-on="bookmarkHandlers" @click.capture="onBookmarkClick">
        <div v-for="bookmark in visibleBookmarks" :key="bookmark.id" class="bookmark-chip">
          <button type="button" class="bookmark-label" :aria-label="t('search.searchItemAria', { query: bookmark.label || bookmark.query })"
            @click="emit('quick-search', bookmark)">
            <span class="bookmark-kind" :data-kind="bookmark.kind">{{ bookmark.kind === 'keyword' ? t('search.kind.keywordShort') : kindLabel(bookmark.kind) }}</span>
            <span>{{ bookmark.label || bookmark.query }}</span>
          </button>
          <button v-if="managing" type="button" class="bookmark-side"
            :aria-label="t('search.bookmarks.unsaveAria', { query: bookmark.label || bookmark.query })"
            :disabled="pendingBookmarks.has(bookmarkKey(bookmark.query, bookmark.group, bookmark.kind))"
            @click="emit('remove-bookmark', bookmark)">×</button>
        </div>
      </div>
    </section>
    <section v-if="visibleHistory.length" class="history-strip" aria-labelledby="search-history-title">
      <div class="bookmark-head">
        <h2 id="search-history-title">{{ t('search.history.title') }}</h2>
        <div class="bookmark-actions">
          <button v-if="historyOverflow || historyExpanded" type="button" class="bookmark-control"
            :aria-expanded="historyExpanded" aria-controls="search-history-list"
            @click="historyExpanded = !historyExpanded">
            {{ historyExpanded ? t('search.collapse') : t('search.expandCount', { n: visibleHistory.length }) }}
          </button>
          <button type="button" class="icon-btn is-danger" :title="t('search.history.clear')" :aria-label="t('search.history.clear')" :disabled="historyPending"
            @click="emit('clear-history')">
            <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false">
              <path d="M4.5 6.5h15M9.5 6.5V4.8c0-.5.4-.8.8-.8h3.4c.4 0 .8.3.8.8v1.7M7 6.5l.8 12.2c.1.7.6 1.3 1.3 1.3h5.8c.7 0 1.2-.6 1.3-1.3L17 6.5" />
            </svg>
          </button>
        </div>
      </div>
      <div id="search-history-list" ref="historyListRef" class="history-list"
        :class="{ 'is-collapsed': !historyExpanded, 'is-overflowing': historyOverflow, 'is-at-end': historyAtEnd }"
        v-on="historyHandlers" @click.capture="onHistoryClick">
        <div v-for="entry in historyEntries" :key="entry.item.id" class="bookmark-chip">
          <button type="button" class="bookmark-label" :aria-label="t('search.searchItemAria', { query: entry.label })"
            @click="emit('quick-search', entry.searchTarget)">
            <span v-if="entry.badgeKind" class="bookmark-kind" :data-kind="entry.badgeKind">{{ entry.badgeKind === 'keyword' ? t('search.kind.keywordShort') : kindLabel(entry.badgeKind) }}</span>
            <span>{{ entry.label }}</span>
          </button>
          <button type="button" class="bookmark-side" :aria-label="t('search.history.removeAria', { query: entry.label })"
            :disabled="historyPending" @click="emit('remove-history', entry.item.id)">×</button>
        </div>
      </div>
    </section>
    <div v-if="boot && (boot.sites?.length ?? 0) === 0" class="empty">
      <p>{{ t('search.noSites') }}</p>
      <van-button type="primary" @click="emit('sites')">{{ t('search.importSites') }}</van-button>
    </div>
    <div v-if="searching" class="empty"><van-loading /> {{ t('search.searching') }}</div>
    <div v-if="activeSection" ref="resultsArea" class="section search-results">
      <div v-if="sections.length > 1" class="chips source-tabs" role="group" :aria-label="t('search.sources')">
        <button v-for="sec in sections" :key="sec.provider" type="button" class="chip"
          :class="{ active: activeSection.provider === sec.provider }" :aria-pressed="activeSection.provider === sec.provider"
          @click="activeProvider = sec.provider">
          {{ sec.name || sec.provider }} <span class="source-count">{{ sec.results.length }}</span>
        </button>
      </div>
      <div class="search-result-tools">
        <div class="chips" role="group" :aria-label="t('search.filterGroup')">
          <button v-for="[id, label] in filters" :key="id" type="button" class="chip"
            :class="{ active: isFilterActive(id) }" :aria-pressed="isFilterActive(id)" @click="emit('filter-change', id)">{{ label }}</button>
        </div>
        <select v-if="activeSection.available_sorts?.length" :value="activeSort" :aria-label="t('search.sort.label')"
          @change="emit('sort-change', $event.target.value)">
          <option v-for="id in sortChoices" :key="id" :value="id">{{ sortLabel(id) }}</option>
        </select>
      </div>
      <div v-if="activeSection.error" class="err" role="alert">{{ translateServerMessage(activeSection.error) }}</div>
      <div v-if="visibleResults.length" :key="`${activeSection.provider}:${activeSection.page}`" class="grid" v-auto-animate>
        <VideoCard v-for="hit in visibleResults" :key="hit.url" :media="hit" :tasks="tasks"
          :favorite="isFavoriteState(favoriteUrls, pendingFavorites, hit)"
          :pending="isFavoritePendingState(pendingFavorites, hit)"
          @detail="emit('detail', hit)" @toggle-favorite="emit('toggle-favorite', hit)" />
      </div>
      <div v-else-if="!activeSection.error" class="hint">{{ t('search.noResults') }}</div>
      <fieldset v-if="activeSection.total_pages > 1" class="section-pagination" :disabled="pagePending" :aria-busy="pagePending">
        <van-pagination :model-value="activeSection.page" :page-count="activeSection.total_pages"
          :show-page-size="5" force-ellipses @change="changePage">
          <template #prev-text>
            <span :title="t('search.page.prev')" :aria-label="t('search.page.prev')">
              <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false">
                <path d="M15 6l-6 6 6 6" />
              </svg>
            </span>
          </template>
          <template #next-text>
            <span :title="t('search.page.next')" :aria-label="t('search.page.next')">
              <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false">
                <path d="M9 6l6 6-6 6" />
              </svg>
            </span>
          </template>
        </van-pagination>
        <form v-if="activeSection.total_pages > 5" class="page-jump" @submit.prevent="jumpToPage">
          <input v-model.number="jumpPage" type="number" min="1" :max="activeSection.total_pages"
            :placeholder="t('search.page.placeholder')" :aria-label="t('search.page.placeholder')" required />
          <van-button plain size="small" native-type="submit">{{ t('search.page.jump') }}</van-button>
        </form>
      </fieldset>
      <div v-else-if="!activeSection.total_pages && (activeSection.page > 1 || activeSection.has_more)"
        class="section-pagination" :aria-busy="pagePending">
        <button type="button" class="icon-btn" :title="t('search.page.prev')" :aria-label="t('search.page.prev')"
          :disabled="pagePending || activeSection.page <= 1" @click="changePage(activeSection.page - 1)">
          <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false">
            <path d="M15 6l-6 6 6 6" />
          </svg>
        </button>
        <span>{{ t('search.page.current', { page: activeSection.page }) }}</span>
        <button type="button" class="icon-btn" :title="t('search.page.next')" :aria-label="t('search.page.next')"
          :disabled="pagePending || !activeSection.has_more" @click="changePage(activeSection.page + 1)">
          <svg viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false">
            <path d="M9 6l6 6-6 6" />
          </svg>
        </button>
      </div>
    </div>
  </section>
</template>

<script setup>
import { computed, nextTick, onBeforeUnmount, onMounted, ref, watch } from 'vue'
import { t, translateServerMessage } from '../i18n/index.js'
import { bookmarkableQuery, bookmarkKey, bookmarkKinds, findBookmark, findHistoryBookmark, inferBookmarkKind, searchModes } from '../utils/bookmarks'
import { formatGroupName, isFavoritePendingState, isFavoriteState } from '../utils/format'
import { matchesSearchFilter } from '../utils/searchFilters'
import VideoCard from './VideoCard.vue'

const bookmarkKindKeys = Object.keys(bookmarkKinds)
const kindLabel = kind => Object.hasOwn(bookmarkKinds, kind) ? t(`search.kind.${kind}`) : kind
const KNOWN_SORTS = new Set(['', 'released_at', 'published_at', 'today_views', 'weekly_views', 'monthly_views', 'views', 'saved'])
const sortLabel = id => KNOWN_SORTS.has(id) ? t(`search.sort.${id || 'default'}`) : id
const MODE_PLACEHOLDER_KEYS = {
  keyword: 'search.placeholder.keyword',
  cast: 'search.placeholder.cast',
  genre: 'search.placeholder.genre',
  studio: 'search.placeholder.studio',
  director: 'search.placeholder.director',
}

const props = defineProps(['active', 'boot', 'groupChoices', 'searching', 'sections', 'tasks', 'pendingPages', 'sort', 'filter', 'undownloadedOnly',
  'bookmarks', 'pendingBookmarks', 'lastQuery', 'favoriteUrls', 'pendingFavorites', 'history', 'historyPending'])
const emit = defineEmits(['batch', 'search', 'sites', 'detail', 'page-change', 'sort-change', 'filter-change', 'quick-search', 'toggle-bookmark', 'remove-bookmark',
  'toggle-favorite', 'remove-history', 'clear-history'])
const searchQ = defineModel('query', { type: String })
const group = defineModel('group', { type: String })
const searchKind = defineModel('searchKind', { type: String })
const activeProvider = defineModel('activeProvider', { type: String, default: '' })
const showSearchModes = ref(false)
const availableModes = computed(() => {
  const sites = (props.boot?.sites || []).filter(s => s.enabled && (!group.value || s.group === group.value))
  const found = new Set(['keyword'])
  for (const site of sites) {
    for (const mode of site.search_modes || []) {
      if (searchModes.includes(mode)) found.add(mode)
    }
  }
  return searchModes.filter(mode => found.has(mode))
})
const modeActions = computed(() => availableModes.value.map(kind => ({
  kind,
  text: kindLabel(kind),
  className: kind === searchKind.value ? 'search-mode-selected' : undefined,
})))
watch(availableModes, modes => {
  if (!modes.includes(searchKind.value)) searchKind.value = 'keyword'
})
const searchPlaceholder = computed(() => t(MODE_PLACEHOLDER_KEYS[searchKind.value] || MODE_PLACEHOLDER_KEYS.keyword))
const managing = ref(false)
const bookmarksExpanded = ref(false)
const historyExpanded = ref(false)
const bookmarkListRef = ref(null)
const historyListRef = ref(null)
const searchInput = ref(null)
const bookmarkTrigger = ref(null)
const choosingKind = ref(false)
const resultsArea = ref(null)
const jumpPage = ref('')
const activeSection = computed(() => props.sections.find(section => section.provider === activeProvider.value) ??
  props.sections.find(section => section.results.length) ?? props.sections[0])
const sectionFilterOptions = computed(() => (activeSection.value?.available_filters || []).map(opt =>
  typeof opt === 'string' ? { id: opt, label: opt } : opt))
const filters = computed(() => [
  ['all', t('search.filter.all')],
  ...sectionFilterOptions.value.map(opt => [opt.id, opt.label || opt.id]),
  ['undownloaded', t('search.filter.undownloaded')],
])
function isFilterActive(id) {
  if (id === 'undownloaded') return Boolean(props.undownloadedOnly)
  if (id === 'all') {
    if (sectionFilterOptions.value.length === 0) return !props.undownloadedOnly
    return props.filter === 'all'
  }
  return props.filter === id
}
const sortChoices = computed(() => ['', ...(activeSection.value?.available_sorts || []).filter(Boolean)])
const activeSort = computed(() => sortChoices.value.includes(props.sort) ? props.sort : '')
const pagePending = computed(() => props.pendingPages.has(activeSection.value?.provider))
const visibleResults = computed(() => {
  const section = activeSection.value
  if (!section) return []
  let list = section.results
  if (props.filter && props.filter !== 'all' && !section.server_filtered) {
    const opt = sectionFilterOptions.value.find(item => item.id === props.filter)
    list = list.filter(hit => matchesSearchFilter(hit, props.filter, props.tasks, opt))
  }
  if (props.undownloadedOnly) {
    list = list.filter(hit => matchesSearchFilter(hit, 'undownloaded', props.tasks))
  }
  return list
})

watch(group, () => { activeProvider.value = '' })
watch(() => activeSection.value?.provider, () => { jumpPage.value = '' })

function changePage(page) {
  if (!pagePending.value) emit('page-change', { provider: activeSection.value.provider, page })
}

function onKeyDown(event) {
  if (!props.active) return
  if (event.key !== 'ArrowLeft' && event.key !== 'ArrowRight') return
  if (event.repeat || event.altKey || event.ctrlKey || event.metaKey || event.shiftKey || event.defaultPrevented) return
  if (event.target?.closest?.('input, textarea, select, [contenteditable]')) return
  const section = activeSection.value
  if (!section || pagePending.value) return
  const overlays = document.querySelectorAll('.detail-page, .player-shell, .van-popup, .van-dialog')
  if (Array.from(overlays).some(el => el.getClientRects().length > 0 && getComputedStyle(el).visibility === 'visible')) return

  const { page, total_pages, has_more } = section
  if (event.key === 'ArrowLeft' && page > 1) {
    event.preventDefault()
    changePage(page - 1)
  } else if (event.key === 'ArrowRight' && (total_pages ? page < total_pages : has_more)) {
    event.preventDefault()
    changePage(page + 1)
  }
}

onMounted(() => window.addEventListener('keydown', onKeyDown))
onBeforeUnmount(() => window.removeEventListener('keydown', onKeyDown))

function jumpToPage() {
  changePage(jumpPage.value)
  jumpPage.value = ''
}

async function scrollToResults(provider) {
  await nextTick()
  if (activeSection.value?.provider === provider) resultsArea.value?.scrollIntoView({ behavior: 'smooth', block: 'start' })
}

defineExpose({ scrollToResults })

const visibleBookmarks = computed(() => {
  const active = (group.value || '').trim().toLowerCase()
  if (!active || (props.groupChoices?.length || 0) <= 1) return props.bookmarks
  return props.bookmarks.filter(b => (b.group || '').trim().toLowerCase() === active)
})
const visibleHistory = computed(() => {
  const active = (group.value || '').trim().toLowerCase()
  if (!active || (props.groupChoices?.length || 0) <= 1) return props.history
  return props.history.filter(item => (item.group || '').trim().toLowerCase() === active)
})
const historyEntries = computed(() => visibleHistory.value.map(item => {
  const matched = findHistoryBookmark(props.bookmarks, item)
  if (matched) {
    return {
      item,
      label: matched.label || item.query,
      badgeKind: matched.kind,
      searchTarget: { query: matched.query, kind: matched.kind, group: matched.group || item.group },
    }
  }
  return {
    item,
    label: item.query,
    badgeKind: item.kind && item.kind !== 'keyword' ? item.kind : '',
    searchTarget: item,
  }
}))
const currentQuery = computed(() => bookmarkableQuery(searchQ.value.trim() || props.lastQuery))
const currentBookmark = computed(() => {
  const q = currentQuery.value
  if (!q) return undefined
  const exact = findBookmark(props.bookmarks, q, group.value, searchKind.value)
  if (exact) return exact
  const normQ = q.trim().toLowerCase()
  const normG = (group.value || '').trim().toLowerCase()
  return props.bookmarks.find(b =>
    (b.query || '').trim().toLowerCase() === normQ &&
    (b.group || '').trim().toLowerCase() === normG,
  )
})
const currentBookmarkPending = computed(() => {
  if (!currentQuery.value) return false
  return bookmarkKindKeys.some(kind => props.pendingBookmarks.has(bookmarkKey(currentQuery.value, group.value, kind)))
})
const suggestedKind = computed(() => searchKind.value === 'keyword' ? inferBookmarkKind(currentQuery.value) : searchKind.value)
watch([currentQuery, group, searchKind], () => { choosingKind.value = false })
watch(() => visibleBookmarks.value.length, count => { if (!count) managing.value = false })

const { overflow: bookmarksOverflow, atEnd: bookmarksAtEnd, handlers: bookmarkHandlers, onClick: onBookmarkClick } =
  observeChipList(bookmarkListRef, bookmarksExpanded, () => visibleBookmarks.value, managing)
const { overflow: historyOverflow, atEnd: historyAtEnd, handlers: historyHandlers, onClick: onHistoryClick } =
  observeChipList(historyListRef, historyExpanded, () => visibleHistory.value)

function observeChipList(list, expanded, items, managingChips = ref(false)) {
  const overflow = ref(false)
  const atEnd = ref(false)
  let endDrag
  let suppressClick = false

  function onWheel(e) {
    if (expanded.value || !overflow.value || !e.deltaY || Math.abs(e.deltaY) < Math.abs(e.deltaX)) return
    e.preventDefault()
    e.currentTarget.scrollLeft += e.deltaY
  }

  function onPointerDown(e) {
    endDrag?.()
    suppressClick = false
    if (e.pointerType !== 'mouse' || e.button !== 0 || expanded.value || !overflow.value) return
    const el = e.currentTarget
    const startX = e.clientX
    const startScrollLeft = el.scrollLeft
    let dragging = false

    function move(event) {
      if (event.pointerId !== e.pointerId) return
      const dx = event.clientX - startX
      if (!dragging && Math.abs(dx) <= 5) return
      if (!dragging) {
        dragging = true
        el.classList.add('is-dragging')
      }
      el.scrollLeft = startScrollLeft - dx
    }

    endDrag = event => {
      if (event && event.pointerId !== e.pointerId) return
      window.removeEventListener('pointermove', move)
      window.removeEventListener('pointerup', endDrag)
      window.removeEventListener('pointercancel', endDrag)
      el.classList.remove('is-dragging')
      suppressClick = dragging
      endDrag = null
    }
    window.addEventListener('pointermove', move)
    window.addEventListener('pointerup', endDrag)
    window.addEventListener('pointercancel', endDrag)
  }

  function onClick(e) {
    if (!suppressClick || !e.detail) return
    suppressClick = false
    e.preventDefault()
    e.stopPropagation()
  }

  function onScroll({ currentTarget: el }) {
    atEnd.value = el.scrollWidth - el.clientWidth - el.scrollLeft <= 2
  }

  function measure() {
    const el = list.value
    if (!el || !items()?.length) {
      overflow.value = false
      expanded.value = false
      atEnd.value = true
      return
    }
    if (el.clientWidth === 0) return
    if (expanded.value) {
      const first = el.firstElementChild
      overflow.value = Boolean(first && Array.from(el.children).some(chip => chip.offsetTop > first.offsetTop + 4))
      if (!overflow.value) expanded.value = false
    } else {
      overflow.value = el.scrollWidth > el.clientWidth + 2
    }
    onScroll({ currentTarget: el })
  }

  const observer = typeof ResizeObserver === 'function' ? new ResizeObserver(measure) : null
  let animation
  watch(list, (el, previous) => {
    if (previous) observer?.unobserve(previous)
    if (el) observer?.observe(el)
  }, { flush: 'post' })
  watch([list, items, expanded, managingChips], async ([el, , isExpanded, isManaging], previous = []) => {
    await nextTick()
    if (el !== list.value || isExpanded !== expanded.value) return
    if (el && isExpanded !== previous[2]) {
      el.scrollLeft = 0
      animation?.cancel()
      if (!window.matchMedia?.('(prefers-reduced-motion: reduce)').matches && previous[2] !== undefined) {
        animation = el.animate?.([{ opacity: 0.8 }, { opacity: 1 }], { duration: 140, easing: 'ease-out' })
      }
    }
    measure()
    if (isManaging && !previous[3] && overflow.value) expanded.value = true
  }, { deep: true, immediate: true })
  onBeforeUnmount(() => {
    endDrag?.()
    observer?.disconnect()
    animation?.cancel()
  })

  return { overflow, atEnd, onClick, handlers: { scroll: onScroll, wheel: onWheel, pointerdown: onPointerDown } }
}

function selectSearchMode(action) {
  searchKind.value = action.kind
  nextTick(() => searchInput.value?.focus())
}

function clearQuery() {
  searchQ.value = ''
  searchInput.value?.focus()
}

function closeKinds() {
  choosingKind.value = false
  bookmarkTrigger.value?.focus()
}

function savedForKind(kind) {
  return Boolean(findBookmark(props.bookmarks, currentQuery.value, group.value, kind))
}

function toggleCurrentBookmark() {
  if (currentBookmarkPending.value) return
  if (currentBookmark.value) emit('remove-bookmark', currentBookmark.value)
  else choosingKind.value = !choosingKind.value
}

function saveBookmark(kind) {
  if (choosingKind.value) closeKinds()
  if (savedForKind(kind)) return
  emit('toggle-bookmark', { query: currentQuery.value, group: group.value, kind, addOnly: true })
}

function selectGroup(id) {
  group.value = id
  emit('search')
}
</script>
