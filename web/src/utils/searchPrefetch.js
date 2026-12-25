export const DEFAULT_SEARCH_PREFETCH_PAGES = 1
export const MIN_SEARCH_PREFETCH_PAGES = 0
export const MAX_SEARCH_PREFETCH_PAGES = 3

export function clampPrefetchPages(value) {
  if (value === null || value === undefined || value === '') return DEFAULT_SEARCH_PREFETCH_PAGES
  const n = Number(value)
  if (!Number.isFinite(n)) return DEFAULT_SEARCH_PREFETCH_PAGES
  return Math.max(MIN_SEARCH_PREFETCH_PAGES, Math.min(MAX_SEARCH_PREFETCH_PAGES, Math.trunc(n)))
}

/**
 * Compute neighboring search pages to prefetch around `page`, ordered by distance
 * (+1, -1, +2, -2, ...). Skips pages already cached.
 */
export function computePrefetchPages({ page, totalPages = 0, hasMore = false, radius = DEFAULT_SEARCH_PREFETCH_PAGES, getCached }) {
  const cur = Number.isInteger(page) && page >= 1 ? page : 1
  const r = clampPrefetchPages(radius)
  if (r <= 0) return []

  const cachedOf = typeof getCached === 'function' ? getCached : () => undefined
  const targets = []
  let forwardChainHasMore = Boolean(hasMore)

  for (let offset = 1; offset <= r; offset++) {
    const next = cur + offset
    if (totalPages > 0) {
      if (next <= totalPages && !cachedOf(next)) {
        targets.push(next)
      }
    } else if (forwardChainHasMore) {
      const nextCached = cachedOf(next)
      if (!nextCached) {
        targets.push(next)
        forwardChainHasMore = false
      } else {
        forwardChainHasMore = Boolean(nextCached.has_more)
      }
    }

    const prev = cur - offset
    if (prev >= 1 && !cachedOf(prev)) {
      targets.push(prev)
    }
  }

  return targets
}
