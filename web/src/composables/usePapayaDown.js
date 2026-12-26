import { computed } from 'vue'
import { useMutation, useMutationState, useQuery, useQueryClient } from '@tanstack/vue-query'
import { api } from '../api.js'
import { t } from '../i18n/index.js'

const bootOptions = {
  queryKey: ['boot'],
  queryFn: ({ signal }) => api.boot({ signal }),
  staleTime: 30_000,
}

export function usePapayaDown(authenticated) {
  const client = useQueryClient()
  const { data: boot } = useQuery({ ...bootOptions, enabled: authenticated })
  const collection = key => {
    const { data } = useQuery({
      queryKey: [key],
      queryFn: ({ signal }) => api[key]({ signal }),
      enabled: authenticated,
    })
    return computed(() => data.value?.[key] ?? boot.value?.[key] ?? [])
  }
  const bookmarks = collection('bookmarks')
  const favorites = collection('favorites')
  const history = collection('history')
  const historyQuery = { queryKey: ['history'], exact: true }
  const bookmarksQuery = { queryKey: ['bookmarks'], exact: true }
  const { data: sites } = useQuery({
    queryKey: ['sites'],
    queryFn: ({ signal }) => api.sites({ signal }),
    enabled: authenticated,
  })
  const { data: taskData } = useQuery({
    queryKey: ['tasks'],
    queryFn: ({ signal }) => api.tasks({ signal }),
    enabled: authenticated,
    refetchInterval: 1500,
    refetchIntervalInBackground: false,
  })

  const invalidateTasks = () => client.invalidateQueries({ queryKey: ['tasks'] })
  const taskMutation = mutationFn => useMutation({
    mutationKey: ['task-action'],
    mutationFn,
    onSuccess: invalidateTasks,
  })
  const submissions = new Map()

  function hostnameOf(rawUrl) {
    try {
      return new URL(rawUrl).hostname.toLowerCase()
    } catch {
      return ''
    }
  }

  async function createTaskChunk(body, { signal } = {}) {
    const key = JSON.stringify(body)
    let requestId = submissions.get(key)
    if (!requestId) {
      const bytes = globalThis.crypto.getRandomValues(new Uint8Array(16))
      requestId = Array.from(bytes, byte => byte.toString(16).padStart(2, '0')).join('')
      submissions.set(key, requestId)
    }
    try {
      const result = await api.createTasks({ ...body, client_request_id: requestId }, { signal })
      if (!Array.isArray(result?.created)) throw new Error(t('batch.invalidCreateResponse'))
      if (!result.failed?.length && submissions.get(key) === requestId) submissions.delete(key)
      return result
    } catch (error) {
      if (error?.status >= 400 && error?.status < 500 && ![401, 408, 429, 499].includes(error.status) &&
        submissions.get(key) === requestId) {
        submissions.delete(key)
      }
      throw error
    }
  }

  const createTasks = useMutation({
    mutationKey: ['create-tasks'],
    mutationFn: async payload => {
      const { chunkSize: rawChunkSize, signal, onProgress, ...basePayload } = payload || {}
      const urls = basePayload.urls
      if (!Array.isArray(urls) || urls.length === 0) {
        return createTaskChunk(basePayload, { signal })
      }

      const chunkSize = Math.max(1, Math.min(50, Number(rawChunkSize) || 5))
      const total = urls.length
      const created = []
      const skipped = []
      const failed = []
      const needStreams = []
      const remaining = []
      const trippedHosts = new Set()
      const blockedStreak = new Map()
      let cancelled = false
      let done = 0

      const reportProgress = () => {
        onProgress?.({
          done,
          total,
          created: created.length,
          skipped: skipped.length,
          failed: failed.length,
        })
      }

      reportProgress()

      for (let offset = 0; offset < total; offset += chunkSize) {
        if (signal?.aborted) {
          remaining.push(...urls.slice(offset))
          cancelled = true
          break
        }
        const rawChunk = urls.slice(offset, offset + chunkSize)
        const activeChunk = []
        for (const u of rawChunk) {
          const host = hostnameOf(u)
          if (host && trippedHosts.has(host)) {
            failed.push({ url: u, code: 'rate_limited', message: t('batch.rateLimited') })
          } else {
            activeChunk.push(u)
          }
        }
        if (activeChunk.length === 0) {
          done += rawChunk.length
          reportProgress()
          continue
        }

        try {
          const result = await createTaskChunk({ ...basePayload, urls: activeChunk }, { signal })
          const chunkCreated = result.created || []
          const chunkSkipped = result.skipped || []
          const chunkFailed = result.failed || []
          const chunkNeedStreams = result.need_streams || []
          created.push(...chunkCreated)
          skipped.push(...chunkSkipped)
          failed.push(...chunkFailed)
          needStreams.push(...chunkNeedStreams)

          const failsByUrl = new Map()
          const activeSet = new Set(activeChunk)
          const extraFails = []
          for (const item of chunkFailed) {
            if (item?.url && activeSet.has(item.url)) {
              let list = failsByUrl.get(item.url)
              if (!list) {
                list = []
                failsByUrl.set(item.url, list)
              }
              list.push(item)
            } else {
              extraFails.push(item)
            }
          }

          for (const u of activeChunk) {
            const host = hostnameOf(u)
            if (!host) continue
            const urlFails = failsByUrl.get(u)
            if (!urlFails?.length) {
              blockedStreak.set(host, 0)
              continue
            }
            for (const f of urlFails) {
              if (f.code === 'rate_limited') {
                trippedHosts.add(host)
              } else if (f.code === 'blocked') {
                const next = (blockedStreak.get(host) || 0) + 1
                blockedStreak.set(host, next)
                if (next >= 2) trippedHosts.add(host)
              } else {
                blockedStreak.set(host, 0)
              }
            }
          }

          for (const f of extraFails) {
            const host = hostnameOf(f?.url)
            if (!host) continue
            if (f.code === 'rate_limited') {
              trippedHosts.add(host)
            } else if (f.code === 'blocked') {
              const next = (blockedStreak.get(host) || 0) + 1
              blockedStreak.set(host, next)
              if (next >= 2) trippedHosts.add(host)
            }
          }
        } catch (error) {
          if (signal?.aborted || error?.name === 'AbortError') {
            remaining.push(...activeChunk, ...urls.slice(offset + chunkSize))
            cancelled = true
            break
          }
          if (error?.code === 'auth' || error?.status === 401) {
            throw error
          }
          const isRateLimited = error?.status === 429 || error?.code === 'rate_limited'
          const code = isRateLimited ? 'rate_limited' : (error?.code || 'error')
          const message = error?.message || String(error)
          for (const u of activeChunk) {
            failed.push({ url: u, code, message })
            const host = hostnameOf(u)
            if (!host) continue
            if (isRateLimited) {
              trippedHosts.add(host)
            } else if (code === 'blocked') {
              const next = (blockedStreak.get(host) || 0) + 1
              blockedStreak.set(host, next)
              if (next >= 2) trippedHosts.add(host)
            }
          }
        }

        done += rawChunk.length
        reportProgress()
      }

      const out = { created, skipped, failed, need_streams: needStreams }
      if (cancelled) {
        out.cancelled = true
        out.remaining = remaining
      }
      return out
    },
    onSuccess: invalidateTasks,
  })

  return {
    boot,
    bookmarks,
    favorites,
    history,
    invalidateHistory: async () => {
      await Promise.all([
        client.cancelQueries(historyQuery),
        client.cancelQueries(bookmarksQuery),
      ])
      return Promise.all([
        client.invalidateQueries(historyQuery),
        client.invalidateQueries(bookmarksQuery),
      ])
    },
    sites,
    taskData,
    tasks: computed(() => taskData.value?.tasks || []),
    stats: computed(() => taskData.value?.stats || {}),
    checkSession: () => client.fetchQuery({ ...bootOptions, staleTime: 0 }),
    creating: createTasks.isPending,
    createTasks: createTasks.mutateAsync,
    cancelTask: taskMutation(api.cancelTask).mutateAsync,
    retryTask: taskMutation(api.retryTask).mutateAsync,
    prioritizeTask: taskMutation(api.prioritizeTask).mutateAsync,
    recordTaskPlay: taskMutation(api.recordTaskPlay).mutateAsync,
    deleteTask: taskMutation(({ id, deleteFiles }) => api.deleteTask(id, { deleteFiles })).mutateAsync,
    retryFailedTasks: taskMutation(api.retryFailedTasks),
    pauseAllTasks: taskMutation(api.pauseAllTasks),
    resumeAllTasks: taskMutation(api.resumeAllTasks),
    batchTasks: taskMutation(api.batchTasks).mutateAsync,
  }
}

export function syncCollectionCache(client, key, items) {
  client.setQueryData([key], { [key]: items })
  client.setQueryData(['boot'], data => data && { ...data, [key]: items })
}

function useCollectionMutation(key) {
  const client = useQueryClient()
  const query = { queryKey: [key], exact: true }
  const bootQuery = { queryKey: ['boot'], exact: true }
  const cancelReads = () => Promise.all([client.cancelQueries(query), client.cancelQueries(bootQuery)])
  return mutationFn => useMutation({
    mutationFn,
    scope: { id: key },
    onMutate: cancelReads,
    onSuccess: async result => {
      await cancelReads()
      syncCollectionCache(client, key, result[key])
    },
    onSettled: () => Promise.all([
      client.invalidateQueries(query),
      client.invalidateQueries(bootQuery),
    ]),
  }).mutateAsync
}

export function useBookmarkMutations() {
  const mutation = useCollectionMutation('bookmarks')
  return {
    addBookmark: mutation(api.addBookmark),
    deleteBookmark: mutation(api.deleteBookmark),
  }
}

export function useFavoriteMutations() {
  const mutation = useCollectionMutation('favorites')
  return {
    addFavorite: mutation(api.addFavorite),
    deleteFavorite: mutation(api.deleteFavorite),
  }
}

export function useHistoryMutations() {
  const mutation = useCollectionMutation('history')
  return {
    deleteHistory: mutation(api.deleteHistory),
    clearHistory: mutation(api.clearHistory),
  }
}

export function usePendingActions(key) {
  return useMutationState({
    filters: { mutationKey: [key], exact: true, status: 'pending' },
    select: mutation => mutation.state.variables,
  })
}

export function useSiteSelftest(enabled) {
  const client = useQueryClient()
  const queryKey = ['selftest']
  const query = { queryKey, exact: true }
  const { data: selftest } = useQuery({
    queryKey,
    queryFn: ({ signal }) => api.selftest({ signal }),
    enabled,
    refetchInterval: query => query.state.data?.running === true ? 1500 : false,
  })
  const run = useMutation({
    mutationFn: async () => {
      const result = await api.runSelftest()
      if (!result.started && result.reason !== 'already running') {
        throw new Error(t('sites.selftestShuttingDown'))
      }
      await client.cancelQueries(query)
      client.setQueryData(queryKey, data => ({ ...data, running: true }))
      await client.invalidateQueries(query)
    },
  })
  return {
    selftest,
    selftestRunning: computed(() => run.isPending.value || selftest.value?.running === true),
    runSelftest: run.mutateAsync,
  }
}

export function useSiteMutations() {
  const client = useQueryClient()
  const refreshSites = async updateCache => {
    await client.cancelQueries({ queryKey: ['sites'] })
    if (updateCache) {
      client.setQueryData(['sites'], cached => updateCache(cached ?? client.getQueryData(['boot'])))
    }
    await Promise.all([
      client.invalidateQueries({ queryKey: ['sites'] }),
      client.invalidateQueries({ queryKey: ['boot'] }),
    ])
  }
  const siteMutation = (mutationFn, onSuccess) => useMutation({
    mutationKey: ['site-action'],
    mutationFn,
    onSuccess,
  })
  return {
    updateSite: siteMutation(api.updateSite, (result, { id }) => {
      const updatedSite = result.sites ? result.sites.find(site => site.id === id) : result
      return refreshSites(data => data && ({
        ...data,
        groups: result.groups ?? data.groups,
        sites: data.sites.map(site => site.id === id ? { ...site, ...updatedSite } : site),
      }))
    }).mutateAsync,
    deleteSite: siteMutation(({ id }) => api.deleteSite(id), (result, { id }) =>
      refreshSites(data => data && ({
        ...data,
        groups: result?.groups ?? data.groups,
        sites: data.sites.filter(site => site.id !== id),
      }))).mutateAsync,
    importSites: useMutation({
      mutationFn: api.importSites,
      onSuccess: result => refreshSites(Array.isArray(result?.sites) ? data => ({
        ...data,
        sites: result.sites,
        groups: Array.isArray(result.groups) ? result.groups : data?.groups,
      }) : undefined),
    }),
  }
}

export function useSaveSettings() {
  const client = useQueryClient()
  return useMutation({
    mutationFn: api.saveSettings,
    onSuccess: async ({ settings }) => {
      const query = { queryKey: ['boot'], exact: true }
      await client.cancelQueries(query)
      client.setQueryData(query.queryKey, data => data && { ...data, settings })
      return client.invalidateQueries(query)
    },
  })
}
