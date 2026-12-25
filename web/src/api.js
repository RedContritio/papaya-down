import { t } from './i18n/index.js'

const BASE = (() => {
  let p = globalThis.location?.pathname || '/'
  if (!p.endsWith('/')) p = p.replace(/\/[^/]*$/, '/')
  return p
})()

export function url(path) {
  return BASE.replace(/\/+$/, '') + path
}

export async function api(path, body, opts = {}) {
  const init = { ...opts }
  if (body !== undefined) {
    init.method = init.method || 'POST'
    init.headers = { 'Content-Type': 'application/json', ...(init.headers || {}) }
    init.body = JSON.stringify(body)
  }
  return request(path, init)
}

const sitePath = id => '/api/v1/sites/' + encodeURIComponent(id)
const bookmarkPath = id => '/api/v1/bookmarks/' + encodeURIComponent(id)
const taskPath = id => '/api/v1/tasks/' + encodeURIComponent(id)

export const taskLiveUrl = id => url(taskPath(id) + '/live.m3u8')
export const taskStreamUrl = id => url(taskPath(id) + '/stream')
export const taskCoverUrl = id => url(taskPath(id) + '/cover')
export const hlsPlaylistUrl = (src, referer = '') => {
  const params = new URLSearchParams({ url: src })
  if (referer) params.set('referer', referer)
  return url('/api/v1/hls/playlist?' + params)
}

api.boot = opts => api('/api/v1/bootstrap', undefined, opts)
api.bookmarks = opts => api('/api/v1/bookmarks', undefined, opts)
api.addBookmark = payload => api('/api/v1/bookmarks', payload)
api.deleteBookmark = id => api(bookmarkPath(id), undefined, { method: 'DELETE' })
api.favorites = opts => api('/api/v1/favorites', undefined, opts)
api.addFavorite = payload => api('/api/v1/favorites', payload)
api.deleteFavorite = id => api('/api/v1/favorites/' + encodeURIComponent(id), undefined, { method: 'DELETE' })
api.history = opts => api('/api/v1/history', undefined, opts)
api.deleteHistory = id => api('/api/v1/history/' + encodeURIComponent(id), undefined, { method: 'DELETE' })
api.clearHistory = () => api('/api/v1/history', undefined, { method: 'DELETE' })
api.sites = opts => api('/api/v1/sites', undefined, opts)
api.selftest = opts => api('/api/v1/selftest', undefined, opts)
api.runSelftest = () => api('/api/v1/selftest', { action: 'run' })
api.updateSite = ({ id, changes }) => api(sitePath(id), changes, { method: 'PUT' })
api.deleteSite = id => api(sitePath(id), undefined, { method: 'DELETE' })
api.importSites = selection => {
  const path = '/api/v1/sites/import'
  if (selection.status !== 'file') return api(path, { path: selection.path })
  const data = new FormData()
  data.append('file', selection.file)
  return upload(path, data)
}
api.tasks = opts => api('/api/v1/tasks', undefined, opts)
api.cancelTask = id => api(taskPath(id) + '/cancel', {})
api.retryTask = id => api(taskPath(id) + '/retry', {})
api.prioritizeTask = id => api(taskPath(id) + '/prioritize', {})
api.recordTaskPlay = id => api(taskPath(id) + '/play', {})
api.deleteTask = (id, { deleteFiles = false } = {}) =>
  api(taskPath(id) + (deleteFiles ? '?delete_files=1' : ''), undefined, { method: 'DELETE' })
api.retryFailedTasks = () => api('/api/v1/tasks/retry-failed', {})
api.pauseAllTasks = () => api('/api/v1/tasks/pause-all', {})
api.resumeAllTasks = () => api('/api/v1/tasks/resume-all', {})
api.rebuildTasks = () => api('/api/v1/tasks/rebuild', {})
api.batchTasks = payload => api('/api/v1/tasks/batch', payload)
api.testProxy = proxy => api('/api/v1/proxy/test', { proxy }, { allowResultError: true })
api.saveSettings = settings => api('/api/v1/settings', settings, { method: 'PUT' })
api.saveBackup = (dir = '') => api('/api/v1/backup/save', { dir })
api.restoreBackup = selection => {
  const path = '/api/v1/backup/restore'
  if (selection.status !== 'file') return api(path, { path: selection.path })
  const data = new FormData()
  data.append('file', selection.file)
  return upload(path, data)
}
api.search = ({ q, group, kind, provider, page, sort, filter, lang }, opts) =>
  api('/api/v1/search', { q, group, kind, provider, page, sort, filter, lang }, opts)
api.resolve = (payload, opts) => api('/api/v1/resolve', payload, opts)
api.probe = (payload, opts) => api('/api/v1/probe', payload, opts)
api.createTasks = (payload, opts) => api('/api/v1/tasks', payload, { ...opts, timeoutMs: 90000 })

export function upload(path, formData, opts = {}) {
  const headers = new Headers(opts.headers)
  headers.delete('Content-Type')
  return request(path, { ...opts, method: 'POST', headers, body: formData })
}

async function request(path, { signal, timeoutMs = 45000, allowResultError = false, ...init }) {
  const ctl = new AbortController()
  let timedOut = false
  const abort = () => ctl.abort()
  if (signal?.aborted) abort()
  else signal?.addEventListener('abort', abort, { once: true })
  const timer = setTimeout(() => {
    if (ctl.signal.aborted) return
    timedOut = true
    ctl.abort()
  }, timeoutMs)
  let r, data
  try {
    r = await fetch(url(path), { ...init, signal: ctl.signal })
    try {
      data = await r.json()
    } catch (e) {
      if (ctl.signal.aborted) throw e
      data = null
    }
    if (ctl.signal.aborted) throw ctl.signal.reason
  } catch (e) {
    if (timedOut) throw new Error(t('err.timeout'))
    throw e
  } finally {
    clearTimeout(timer)
    signal?.removeEventListener('abort', abort)
  }
  const error = data?.error
  if (!r.ok || (error && !(allowResultError && data.ok === false && error?.code !== 'auth'))) {
    const message = typeof error === 'string' ? error : error?.message
    const err = new Error(message || `HTTP ${r.status}`)
    err.code = error?.code ?? 'http'
    err.status = r.status
    if (err.code === 'auth') window.dispatchEvent(new Event('papaya-down-auth-required'))
    throw err
  }
  return data
}

export { BASE }
