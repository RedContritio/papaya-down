import { ref, watch } from 'vue'
import { showToast } from 'vant'
import { api } from '../api'
import { t } from '../i18n/index.js'
import { normalizeKind, searchModes } from '../utils/bookmarks'
import { extractUrls, httpUrl } from '../utils/links'

export function useSearch({
  boot,
  groupChoices,
  creating,
  detailLoading,
  createTasks,
  showCreatedTasks,
  invalidateHistory,
  openDetail,
  switchTab,
  pauseDetailPreview,
  closeDetail,
  toastError,
}) {
  const searchQ = ref('')
  const searchKind = ref('keyword')
  const group = ref('')
  const searching = ref(false)
  const sections = ref([])
  const pendingSearchPages = ref(new Map())
  const searchView = ref(null)
  const searchSort = ref('')
  const searchFilter = ref('all')
  const lastSearchQ = ref('')
  const searchPageCache = new Map()
  let serverFilter = ''
  let searchRequest = 0
  let searchController = null
  let lastSearchKind = 'keyword'
  let lastSearchGroup = ''

  watch(groupChoices, choices => {
    if (!choices.some(choice => choice.id === group.value)) group.value = choices[0]?.id || ''
  })

  function resetSearch() {
    searchPageCache.clear()
    searchRequest++
    searchController?.abort()
    searchController = null
    for (const controller of pendingSearchPages.value.values()) controller.abort()
    pendingSearchPages.value.clear()
    searching.value = false
    lastSearchQ.value = ''
    lastSearchKind = 'keyword'
    lastSearchGroup = ''
    sections.value = []
  }

  watch([searchQ, group, searchKind], resetSearch, { flush: 'sync' })

  watch(() => boot.value?.settings?.languages?.join(','), (languages, previous) => {
    if (languages !== undefined && previous !== undefined) resetSearch()
  })

  function startSearch() {
    searchSort.value = ''
    searchFilter.value = 'all'
    serverFilter = ''
    return doSearch()
  }

  function normalizeSearchSection(section) {
    return { ...section, page: section.page || 1, results: section.results || [] }
  }

  function cacheSearchPage(section) {
    if (section.error) return
    if (!searchPageCache.has(section.provider)) searchPageCache.set(section.provider, new Map())
    searchPageCache.get(section.provider).set(section.page, section)
  }

  async function doSearch() {
    if (detailLoading.value) return
    const urls = extractUrls(searchQ.value)
    if (creating.value && urls.length) return
    resetSearch()
    const request = searchRequest
    const q = searchQ.value.trim()
    if (!q) return
    if (urls.length > 1) {
      try {
        const r = await createTasks({ urls })
        if (request !== searchRequest) return
        showCreatedTasks(r)
        switchTab('tasks')
      } catch (e) { if (request === searchRequest) toastError(e) }
      return
    }
    if (httpUrl(q) || urls.length === 1) {
      await openDetail({ url: httpUrl(q) || urls[0] })
      return
    }
    if (!group.value) {
      showToast(t('search.selectGroup'))
      return
    }
    const controller = new AbortController()
    searchController = controller
    searching.value = true
    lastSearchQ.value = q
    lastSearchKind = searchKind.value
    lastSearchGroup = group.value
    try {
      const r = await api.search({ q, group: lastSearchGroup, kind: lastSearchKind, page: 1,
        sort: searchSort.value, filter: serverFilter }, { signal: controller.signal })
      if (request === searchRequest && !controller.signal.aborted) {
        void invalidateHistory()
        sections.value = (r.sections || []).map(normalizeSearchSection)
        sections.value.forEach(cacheSearchPage)
      }
    } catch (e) {
      if (request === searchRequest && !controller.signal.aborted) toastError(e)
    } finally {
      if (request === searchRequest) {
        searchController = null
        searching.value = false
      }
    }
  }

  function changeSearchSort(sort) {
    if (sort === searchSort.value) return
    searchSort.value = sort
    return doSearch()
  }

  function changeSearchFilter(filter) {
    if (filter === searchFilter.value) return
    searchFilter.value = filter
    searchPageCache.clear()
    const nextFilter = filter !== 'all' && filter !== 'undownloaded' &&
      sections.value.some(section => section.available_filters?.some(opt => (typeof opt === 'string' ? opt : opt.id) === filter))
      ? filter
      : ''
    if (nextFilter === serverFilter) {
      sections.value.forEach(cacheSearchPage)
      return
    }
    serverFilter = nextFilter
    return doSearch()
  }

  async function changeSearchPage({ provider, page }) {
    const section = sections.value.find(section => section.provider === provider)
    if (!lastSearchQ.value || !section || pendingSearchPages.value.has(provider)) return
    if (!Number.isInteger(page) || page < 1 || page === section.page ||
        (section.total_pages && page > section.total_pages) ||
        (!section.total_pages && page > section.page && !section.has_more)) return

    function showPage(incoming) {
      sections.value = sections.value.map(item => item.provider === provider ? incoming : item)
      searchView.value?.scrollToResults(provider)
    }

    const cached = searchPageCache.get(provider)?.get(page)
    if (cached) {
      showPage(cached)
      return
    }

    const controller = new AbortController()
    const { signal } = controller
    pendingSearchPages.value.set(provider, controller)
    try {
      const r = await api.search({
        q: lastSearchQ.value, group: lastSearchGroup, kind: lastSearchKind, provider, page,
        sort: searchSort.value, filter: serverFilter, lang: section.lang,
      }, { signal })
      if (signal.aborted) return
      const incoming = r.sections?.find(item => item.provider === provider)
      if (!incoming) throw new Error(t('search.providerNoResponse'))
      const next = normalizeSearchSection({
        ...incoming,
        available_sorts: incoming.available_sorts ?? section.available_sorts,
        available_filters: incoming.available_filters ?? section.available_filters,
      })
      cacheSearchPage(next)
      showPage(next)
    } catch (e) {
      if (!signal.aborted) toastError(e)
    } finally {
      if (pendingSearchPages.value.get(provider) === controller) pendingSearchPages.value.delete(provider)
    }
  }

  function quickSearch({ query, kind = 'keyword', group: savedGroup }) {
    pauseDetailPreview()
    closeDetail()
    switchTab('search')
    if (groupChoices.value.some(choice => choice.id === savedGroup)) group.value = savedGroup
    searchQ.value = query
    const normalizedKind = normalizeKind(kind)
    searchKind.value = searchModes.includes(normalizedKind) ? normalizedKind : 'keyword'
    return startSearch()
  }

  return {
    searchQ,
    searchKind,
    group,
    searching,
    sections,
    pendingSearchPages,
    searchView,
    searchSort,
    searchFilter,
    lastSearchQ,
    getLastSearchGroup: () => lastSearchGroup,
    startSearch,
    doSearch,
    changeSearchSort,
    changeSearchFilter,
    changeSearchPage,
    resetSearch,
    quickSearch,
  }
}
