<template>
  <section class="favorites-view">
    <div v-if="categoryTabs.length > 1" class="feature-toolbar task-toolbar">
      <div class="task-tabs" role="tablist" :aria-label="t('favorites.categoriesAria')">
        <button v-for="cat in categoryTabs" :key="cat.id" type="button" role="tab" class="task-tab"
          :class="{ active: activeCategory === cat.id }" :aria-selected="activeCategory === cat.id"
          @click="activeCategory = cat.id">
          <span>{{ cat.name }}</span>
          <span class="task-tab-count">{{ cat.count }}</span>
        </button>
      </div>
    </div>
    <section class="section" aria-labelledby="favorite-videos-title">
      <div class="feature-toolbar">
        <h2 id="favorite-videos-title">{{ activeCategoryName }} <span v-if="categoryFavorites.length" class="section-count">{{ categoryFavorites.length }}</span></h2>
        <van-button v-if="pendingDownload.length" size="small" type="primary" :loading="downloading"
          :disabled="creating" :aria-label="t('favorites.downloadUndownloadedAria')" @click="downloadAll">
          {{ t('favorites.downloadCount', { n: pendingDownload.length }) }}
        </van-button>
      </div>
      <div v-if="categoryFavorites.length" class="feature-toolbar favorite-filters">
        <div class="chips" role="group" :aria-label="t('favorites.filterAria')">
          <button v-for="[id, label] in filters" :key="id" type="button" class="chip"
            :class="{ active: filter === id }" :aria-pressed="filter === id" @click="filter = id">{{ label }}</button>
        </div>
        <input v-model.trim="query" class="token-input" type="search" :aria-label="t('favorites.filterAria')" :placeholder="t('favorites.searchPlaceholder')">
      </div>
      <div v-if="visibleFavorites.length" class="grid" v-auto-animate>
        <VideoCard v-for="favorite in visibleFavorites" :key="favorite.id" :media="favorite" :tasks="tasks"
          favorite :pending="pendingFavorites.has(canonicalUrl(favorite.url))"
          @detail="emit('detail', favorite)" @toggle-favorite="emit('toggle-favorite', favorite)" />
      </div>
      <div v-else-if="categoryFavorites.length" class="empty">{{ t('favorites.emptyMatch') }}</div>
      <div v-else class="empty">
        <p>{{ t('favorites.empty') }}</p>
        <button type="button" class="bookmark-control bookmark-current" @click="emit('search')">{{ t('favorites.goSearch') }}</button>
      </div>
    </section>
    <section class="section" aria-labelledby="favorite-bookmarks-title">
      <div class="feature-toolbar">
        <h2 id="favorite-bookmarks-title">{{ t('favorites.bookmarks') }} <span v-if="categoryBookmarks.length" class="section-count">{{ categoryBookmarks.length }}</span></h2>
      </div>
      <div v-if="categoryBookmarks.length" class="bookmark-list" v-auto-animate>
        <div v-for="bookmark in categoryBookmarks" :key="bookmark.id" class="bookmark-chip">
          <button type="button" class="bookmark-label" :aria-label="t('favorites.searchBookmarkAria', { name: bookmark.label || bookmark.query })"
            @click="emit('quick-search', bookmark)">
            <span class="bookmark-kind" :data-kind="bookmark.kind">{{ bookmarkKindLabel(bookmark.kind) }}</span>
            <span>{{ bookmark.label || bookmark.query }}</span>
          </button>
          <button type="button" class="bookmark-side"
            :aria-label="t('favorites.removeBookmarkAria', { name: bookmark.label || bookmark.query })"
            :disabled="pendingBookmarks.has(bookmarkKey(bookmark.query, bookmark.group, bookmark.kind))"
            @click="emit('remove-bookmark', bookmark)">×</button>
        </div>
      </div>
      <p v-else class="hint">{{ t('favorites.emptyBookmarks') }}</p>
    </section>
  </section>
</template>

<script setup>
import { computed, ref, watch } from 'vue'
import VideoCard from './VideoCard.vue'
import { t } from '../i18n/index.js'
import { bookmarkKey, bookmarkKinds } from '../utils/bookmarks'
import { canonicalUrl, findTaskForMedia, formatGroupName } from '../utils/format'

const props = defineProps(['favorites', 'tasks', 'pendingFavorites', 'bookmarks', 'pendingBookmarks', 'creating',
  'submitBatch', 'groupChoices', 'siteGroups'])
const emit = defineEmits(['detail', 'toggle-favorite', 'search', 'quick-search', 'remove-bookmark'])
const filters = computed(() => [
  ['all', t('favorites.filterAll')],
  ['undownloaded', t('favorites.filterUndownloaded')],
  ['downloaded', t('favorites.filterDownloaded')],
])
const bookmarkKindKeys = {
  cast: 'favorites.kindCast',
  genre: 'favorites.kindGenre',
  studio: 'favorites.kindStudio',
  director: 'favorites.kindDirector',
  series: 'favorites.kindSeries',
  keyword: 'favorites.kindKeyword',
}
function bookmarkKindLabel(kind) {
  const key = bookmarkKindKeys[kind]
  return key ? t(key) : (bookmarkKinds[kind] || kind)
}
const filter = ref('all')
const query = ref('')
const downloading = ref(false)
const activeCategory = ref('')

function resolveFavoriteGroup(fav) {
  const direct = (fav?.group || '').trim().toLowerCase()
  if (direct) return direct
  const mapped = props.siteGroups?.get?.(fav?.provider) || ''
  return mapped.trim().toLowerCase()
}

function resolveBookmarkGroup(bm) {
  return (bm?.group || '').trim().toLowerCase()
}

const categoryTabs = computed(() => {
  const known = (props.groupChoices || []).map(g => ({
    id: (g.id || '').trim().toLowerCase(),
    name: formatGroupName(g),
  })).filter(g => g.id)
  const knownIds = new Set(known.map(g => g.id))

  const hasOther = props.favorites.some(f => !knownIds.has(resolveFavoriteGroup(f))) ||
    props.bookmarks.some(b => !knownIds.has(resolveBookmarkGroup(b)))

  const tabs = known.map(g => ({
    id: g.id,
    name: g.name,
    count: props.favorites.filter(f => resolveFavoriteGroup(f) === g.id).length +
      props.bookmarks.filter(b => resolveBookmarkGroup(b) === g.id).length,
  }))
  if (hasOther && known.length > 0) {
    tabs.push({
      id: '__other__',
      name: t('favorites.other'),
      count: props.favorites.filter(f => !knownIds.has(resolveFavoriteGroup(f))).length +
        props.bookmarks.filter(b => !knownIds.has(resolveBookmarkGroup(b))).length,
    })
  }
  return tabs
})

watch(categoryTabs, tabs => {
  if (!tabs.length) {
    activeCategory.value = ''
    return
  }
  if (!tabs.some(t => t.id === activeCategory.value)) {
    activeCategory.value = tabs[0].id
  }
}, { immediate: true })

const knownCategoryIds = computed(() => new Set((props.groupChoices || []).map(g => (g.id || '').trim().toLowerCase()).filter(Boolean)))

function matchesCategory(groupId) {
  if (!activeCategory.value || categoryTabs.value.length <= 1) return true
  if (activeCategory.value === '__other__') return !knownCategoryIds.value.has(groupId)
  return groupId === activeCategory.value
}

const activeCategoryName = computed(() => {
  const current = categoryTabs.value.find(tab => tab.id === activeCategory.value)
  return current?.name || t('favorites.works')
})
const categoryFavorites = computed(() => props.favorites.filter(f => matchesCategory(resolveFavoriteGroup(f))))
const categoryBookmarks = computed(() => props.bookmarks.filter(b => matchesCategory(resolveBookmarkGroup(b))))
const completedTasks = computed(() => props.tasks.filter(task => task.status === 'done'))
const downloaded = computed(() => new Set(categoryFavorites.value
  .filter(favorite => findTaskForMedia(completedTasks.value, favorite)).map(favorite => favorite.id)))
const visibleFavorites = computed(() => {
  const term = query.value.toLowerCase()
  return categoryFavorites.value.filter(favorite => {
    if (filter.value !== 'all' && downloaded.value.has(favorite.id) !== (filter.value === 'downloaded')) return false
    return [favorite.title, favorite.code, favorite.slug].some(value => value?.toLowerCase().includes(term)) || !term
  })
})
const pendingDownload = computed(() => visibleFavorites.value.filter(favorite => !downloaded.value.has(favorite.id)))

async function downloadAll() {
  if (downloading.value || props.creating || !pendingDownload.value.length) return
  downloading.value = true
  try {
    await props.submitBatch({ urls: pendingDownload.value.map(favorite => favorite.url) })
  } finally {
    downloading.value = false
  }
}
</script>
