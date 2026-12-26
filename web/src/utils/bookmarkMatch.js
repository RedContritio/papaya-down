export const BOOKMARK_KINDS = ['cast', 'genre', 'studio', 'director', 'series', 'keyword']
const BOOKMARK_KIND_SET = new Set(BOOKMARK_KINDS)

export function normalizeKind(kind) {
  const value = kind?.trim().toLowerCase()
  return BOOKMARK_KIND_SET.has(value) ? value : 'keyword'
}

export function bookmarkKey(query, group = '', kind = 'keyword') {
  return JSON.stringify([query.trim().toLowerCase(), group.trim().toLowerCase(), normalizeKind(kind)])
}

export function findBookmark(bookmarks, query, group = '', kind = 'keyword') {
  const key = bookmarkKey(query, group, kind)
  return bookmarks.find(bookmark => bookmarkKey(bookmark.query, bookmark.group, bookmark.kind) === key)
}

export function findHistoryBookmark(bookmarks, item) {
  if (!Array.isArray(bookmarks) || !bookmarks.length || !item?.query) return null
  const q = item.query.trim().toLowerCase()
  if (!q) return null
  const g = (item.group || '').trim().toLowerCase()
  const rawKind = (item.kind || '').trim().toLowerCase()
  const candidates = bookmarks.filter(b =>
    (b.query || '').trim().toLowerCase() === q &&
    (!g || (b.group || '').trim().toLowerCase() === g),
  )
  if (!candidates.length) return null
  if (rawKind && rawKind !== 'keyword') {
    const exact = candidates.find(b => normalizeKind(b.kind) === rawKind)
    if (exact) return exact
  }
  return candidates.find(b => normalizeKind(b.kind) === 'series')
    ?? candidates.find(b => normalizeKind(b.kind) !== 'keyword')
    ?? candidates[0]
}
