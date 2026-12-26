const SPA_TAB_RE = /\/(?:search|favorites|tasks|sites|settings)(?:\/.*)?$/

export function resolveBasePath(pathname) {
  let p = pathname || '/'
  if (!p.startsWith('/')) p = '/' + p
  p = p.replace(SPA_TAB_RE, '/')
  if (!p.endsWith('/')) p = p.replace(/\/[^/]*$/, '/')
  return p || '/'
}

export function canonicalUrl(value) {
  return (value || '').trim().split('#', 1)[0]
}

export function mediaSlugKey(item) {
  if (!item) return ''
  const provider = String(item.provider || '').trim().toLowerCase()
  const slug = String(item.slug || '').trim().toLowerCase()
  return provider && provider !== 'direct' && slug ? `media:${provider}:${slug}` : ''
}

export function mediaIdentityKey(item, streamKey = '') {
  if (!item) return ''
  const base = mediaSlugKey(item) || canonicalUrl(item.url)
  const sk = String(streamKey || item.stream_key || '').trim()
  if (base) return sk ? `${base}#${sk}` : base
  return item.id ? `task:${item.id}` : ''
}

export function favoriteLookupKey(item) {
  return mediaSlugKey(item) || canonicalUrl(item?.url)
}

export function findFavorite(favoriteMap, item) {
  if (!favoriteMap || !item) return undefined
  const urlKey = canonicalUrl(item.url)
  if (urlKey && favoriteMap.has(urlKey)) return favoriteMap.get(urlKey)
  const slugKey = mediaSlugKey(item)
  if (slugKey && favoriteMap.has(slugKey)) return favoriteMap.get(slugKey)
  return undefined
}

export function isFavoriteState(favoriteMap, pendingMap, item) {
  if (!item) return false
  const slugKey = mediaSlugKey(item)
  const urlKey = canonicalUrl(item.url)
  if (slugKey && pendingMap?.has(slugKey)) return Boolean(pendingMap.get(slugKey))
  if (urlKey && pendingMap?.has(urlKey)) return Boolean(pendingMap.get(urlKey))
  return Boolean(findFavorite(favoriteMap, item))
}

export function isFavoritePendingState(pendingMap, item) {
  if (!item || !pendingMap) return false
  const slugKey = mediaSlugKey(item)
  const urlKey = canonicalUrl(item.url)
  return Boolean((slugKey && pendingMap.has(slugKey)) || (urlKey && pendingMap.has(urlKey)))
}

const taskPriority = ['running', 'queued', 'done', 'paused', 'error']

export function findTaskForMedia(tasks, mediaOrHit, opts = {}) {
  if (!mediaOrHit || !Array.isArray(tasks)) return undefined
  const mediaUrl = canonicalUrl(mediaOrHit.url)
  const provider = String(mediaOrHit.provider || '').trim().toLowerCase()
  const slug = String(mediaOrHit.slug || '').trim().toLowerCase()
  const wantQuality = String(opts.quality || '').trim().toLowerCase()
  const wantStreamKey = opts.streamKey || ''
  const latestFirst = Boolean(opts.latestFirst)
  let best
  let bestMatch = 0
  let bestBucket = Infinity
  let bestCreated = -Infinity
  for (const task of tasks) {
    const taskQuality = String(task.quality || '').trim().toLowerCase()
    if (wantQuality && wantQuality !== 'auto' && taskQuality && taskQuality !== 'auto' && taskQuality !== wantQuality) continue
    if (wantStreamKey && task.stream_key && task.stream_key !== wantStreamKey) continue
    let match = 0
    if (mediaUrl && canonicalUrl(task.url) === mediaUrl) {
      match = 2
    } else if (
      provider && provider !== 'direct' &&
      provider === String(task.provider || '').trim().toLowerCase() &&
      slug && slug === String(task.slug || '').trim().toLowerCase()
    ) {
      match = 1
    }
    if (!match || match < bestMatch) continue
    const priority = taskPriority.indexOf(task.status)
    const rank = priority === -1 ? Infinity : priority
    // 详情底栏（latestFirst）优先展示进行中任务，其余按最新尝试时间排序，避免旧完成遮挡最新失败重试。
    const bucket = latestFirst ? (rank <= 1 ? rank : 2) : rank
    const created = Date.parse(task.created) || 0
    if (match === bestMatch && (bucket > bestBucket || (bucket === bestBucket && created <= bestCreated))) continue
    best = task
    bestMatch = match
    bestBucket = bucket
    bestCreated = created
  }
  return best
}
