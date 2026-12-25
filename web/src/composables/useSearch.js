import { getCurrentScope, onScopeDispose, ref, watch } from 'vue'
import { api } from '../api'
import { t } from '../i18n/index.js'
import { normalizeKind, searchModes } from '../utils/bookmarks'
import { extractUrls, httpUrl } from '../utils/links'
import { notify } from '../utils/notify'
import { clampPrefetchPages, computePrefetchPages } from '../utils/searchPrefetch'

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
  const activeSearchProvider = ref('')
  const pendingSearchPages = ref(new Map())
  const searchView = ref(null)
  const searchSort = ref('')
  const searchFilter = ref('all')
  const undownloadedOnly = ref(false)
  const lastSearchQ = ref('')
  const searchPageCache = new Map()
  const prefetchInFlight = new Map()
  const prefetchFailed = new Set()
  let prefetchTimer = null
  let cancelPrefetchSleep = null
  let prefetchPumping = false
  let serverFilter = ''
  let searchRequest = 0
  let searchController = null
  let lastSearchKind = 'keyword'
  let lastSearchGroup = ''

  const prefetchKey = (provider, page) => `${provider}:${page}`
  const getPrefetchRadius = () => clampPrefetchPages(boot.value?.settings?.search?.prefetch_pages)

  function resolveActiveSection() {
    return sections.value.find(section => section.provider === activeSearchProvider.value)
      ?? sections.value.find(section => section.results.length)
      ?? sections.value[0]
  }

  function cancelPrefetch(predicate) {
    if (!predicate) {
      if (cancelPrefetchSleep) {
        cancelPrefetchSleep()
      } else {
        clearTimeout(prefetchTimer)
        prefetchTimer = null
      }
    }
    for (const [key, entry] of prefetchInFlight.entries()) {
      if (!predicate || predicate(entry)) {
        entry.controller.abort()
        prefetchInFlight.delete(key)
      }
    }
  }

  function schedulePrefetch(delay = 0) {
    if (cancelPrefetchSleep) {
      cancelPrefetchSleep()
    } else {
      clearTimeout(prefetchTimer)
      prefetchTimer = null
    }
    const radius = getPrefetchRadius()
    const section = resolveActiveSection()
    if (!lastSearchQ.value || !section || section.error || radius <= 0) {
      cancelPrefetch()
      return
    }
    cancelPrefetch(entry =>
      entry.request !== searchRequest ||
      entry.provider !== section.provider ||
      Math.abs(entry.page - section.page) > radius,
    )
    if (prefetchPumping) return
    prefetchTimer = setTimeout(() => {
      prefetchTimer = null
      void pumpPrefetch()
    }, delay)
  }

  async function pumpPrefetch() {
    if (prefetchPumping) return
    prefetchPumping = true
    try {
      while (true) {
        if (!lastSearchQ.value || searching.value || pendingSearchPages.value.size > 0) break
        const radius = getPrefetchRadius()
        if (radius <= 0) break
        const section = resolveActiveSection()
        if (!section || section.error) break
        const provider = section.provider
        const providerCache = searchPageCache.get(provider)
        const targets = computePrefetchPages({
          page: section.page,
          totalPages: section.total_pages,
          hasMore: section.has_more,
          radius,
          getCached: p => providerCache?.get(p),
        })
        const targetPage = targets.find(p => {
          const key = prefetchKey(provider, p)
          return !prefetchInFlight.has(key) && !prefetchFailed.has(key)
        })
        if (!targetPage) break

        const request = searchRequest
        const key = prefetchKey(provider, targetPage)
        const controller = new AbortController()
        const entry = { controller, request, provider, page: targetPage, promise: null }
        entry.promise = (async () => {
          try {
            const r = await api.search({
              q: lastSearchQ.value, group: lastSearchGroup, kind: lastSearchKind, provider, page: targetPage,
              sort: searchSort.value, filter: serverFilter, lang: section.lang,
            }, { signal: controller.signal })
            if (controller.signal.aborted || request !== searchRequest) return null
            const incoming = r.sections?.find(item => item.provider === provider)
            if (!incoming) throw new Error(t('search.providerNoResponse'))
            const next = normalizeSearchSection({
              ...incoming,
              available_sorts: incoming.available_sorts ?? section.available_sorts,
              available_filters: incoming.available_filters ?? section.available_filters,
            })
            cacheSearchPage(next)
            if (next.error) prefetchFailed.add(key)
            return next
          } catch (e) {
            if (!controller.signal.aborted && request === searchRequest) prefetchFailed.add(key)
            throw e
          } finally {
            if (prefetchInFlight.get(key) === entry) prefetchInFlight.delete(key)
          }
        })()
        prefetchInFlight.set(key, entry)
        try {
          await entry.promise
        } catch {
          // Background prefetch failures are silent; explicit page clicks still fetch & report errors.
        }
        if (request !== searchRequest || controller.signal.aborted) break
        // Brief polite pause between sequential background prefetches.
        if (targets.length > 1) {
          await new Promise(resolve => {
            cancelPrefetchSleep = () => {
              clearTimeout(prefetchTimer)
              prefetchTimer = null
              cancelPrefetchSleep = null
              resolve()
            }
            prefetchTimer = setTimeout(() => {
              prefetchTimer = null
              cancelPrefetchSleep = null
              resolve()
            }, 120)
          })
        }
      }
    } finally {
      prefetchPumping = false
    }
  }

  watch(groupChoices, choices => {
    if (!choices.some(choice => choice.id === group.value)) group.value = choices[0]?.id || ''
  })

  function resetSearch({ clearModifiers = false } = {}) {
    cancelPrefetch()
    prefetchFailed.clear()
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
    activeSearchProvider.value = ''
    sections.value = []
    if (clearModifiers) {
      searchSort.value = ''
      searchFilter.value = 'all'
      serverFilter = ''
      undownloadedOnly.value = false
    }
  }

  watch(group, () => resetSearch({ clearModifiers: true }), { flush: 'sync' })

  watch(() => boot.value?.settings?.languages?.join(','), (languages, previous) => {
    if (languages !== undefined && previous !== undefined) resetSearch({ clearModifiers: true })
  })

  watch(activeSearchProvider, () => {
    if (searchFilter.value !== 'all') {
      const section = resolveActiveSection()
      const validIds = new Set((section?.available_filters || []).map(opt => (typeof opt === 'string' ? opt : opt.id)))
      if (section && !validIds.has(searchFilter.value)) {
        searchFilter.value = 'all'
        if (serverFilter) {
          serverFilter = ''
          if (section.server_filtered && lastSearchQ.value) {
            void doSearch({ reuseLast: true })
            return
          }
        }
      }
    }
    if (lastSearchQ.value) schedulePrefetch(0)
  })

  watch(() => boot.value?.settings?.search?.prefetch_pages, () => {
    if (lastSearchQ.value) schedulePrefetch(0)
  })

  if (getCurrentScope()) {
    onScopeDispose(() => {
      cancelPrefetch()
      searchController?.abort()
      for (const controller of pendingSearchPages.value.values()) controller.abort()
    })
  }

  function startSearch() {
    searchSort.value = ''
    searchFilter.value = 'all'
    serverFilter = ''
    undownloadedOnly.value = false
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

  async function doSearch({ reuseLast = false } = {}) {
    if (detailLoading.value) return
    const prevQ = lastSearchQ.value
    const prevKind = lastSearchKind
    const prevGroup = lastSearchGroup
    const prevProvider = activeSearchProvider.value
    if (reuseLast) {
      if (!prevQ) return
    } else {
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
        notify(t('search.selectGroup'))
        return
      }
    }
    if (reuseLast) resetSearch()
    const request = searchRequest
    const q = reuseLast ? prevQ : searchQ.value.trim()
    const kind = reuseLast ? prevKind : searchKind.value
    const targetGroup = reuseLast ? prevGroup : group.value
    const controller = new AbortController()
    searchController = controller
    searching.value = true
    lastSearchQ.value = q
    lastSearchKind = kind
    lastSearchGroup = targetGroup
    if (reuseLast && prevProvider) activeSearchProvider.value = prevProvider
    try {
      const r = await api.search({ q, group: lastSearchGroup, kind: lastSearchKind, page: 1,
        sort: searchSort.value, filter: serverFilter }, { signal: controller.signal })
      if (request === searchRequest && !controller.signal.aborted) {
        void invalidateHistory()
        sections.value = (r.sections || []).map(normalizeSearchSection)
        if (activeSearchProvider.value && !sections.value.some(s => s.provider === activeSearchProvider.value)) {
          activeSearchProvider.value = ''
        }
        sections.value.forEach(cacheSearchPage)
        schedulePrefetch(0)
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
    return doSearch({ reuseLast: true })
  }

  function changeSearchFilter(filter) {
    if (filter === 'undownloaded') {
      undownloadedOnly.value = !undownloadedOnly.value
      return
    }
    if (filter === 'all') {
      if (searchFilter.value === 'all') {
        undownloadedOnly.value = false
        return
      }
      searchFilter.value = 'all'
      if (!serverFilter) return
      serverFilter = ''
      return doSearch({ reuseLast: true })
    }
    if (filter === searchFilter.value) return
    searchFilter.value = filter
    const hasFilter = sections.value.some(section =>
      section.available_filters?.some(opt => (typeof opt === 'string' ? opt : opt.id) === filter),
    )
    const nextFilter = hasFilter ? filter : ''
    if (nextFilter === serverFilter) return
    serverFilter = nextFilter
    return doSearch({ reuseLast: true })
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
      schedulePrefetch(0)
      return
    }

    const key = prefetchKey(provider, page)
    const inFlight = prefetchInFlight.get(key)
    const controller = new AbortController()
    const { signal } = controller
    pendingSearchPages.value.set(provider, controller)
    cancelPrefetch(entry => entry !== inFlight)
    try {
      let next = null
      if (inFlight && inFlight.request === searchRequest) {
        next = await inFlight.promise
        if (signal.aborted || !next) return
      } else {
        const r = await api.search({
          q: lastSearchQ.value, group: lastSearchGroup, kind: lastSearchKind, provider, page,
          sort: searchSort.value, filter: serverFilter, lang: section.lang,
        }, { signal })
        if (signal.aborted) return
        const incoming = r.sections?.find(item => item.provider === provider)
        if (!incoming) throw new Error(t('search.providerNoResponse'))
        next = normalizeSearchSection({
          ...incoming,
          available_sorts: incoming.available_sorts ?? section.available_sorts,
          available_filters: incoming.available_filters ?? section.available_filters,
        })
        cacheSearchPage(next)
      }
      prefetchFailed.delete(key)
      showPage(next)
    } catch (e) {
      if (!signal.aborted) toastError(e)
    } finally {
      if (pendingSearchPages.value.get(provider) === controller) pendingSearchPages.value.delete(provider)
      if (!signal.aborted) schedulePrefetch(0)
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
    activeSearchProvider,
    pendingSearchPages,
    searchView,
    searchSort,
    searchFilter,
    undownloadedOnly,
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
