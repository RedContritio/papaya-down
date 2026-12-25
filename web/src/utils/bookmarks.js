import { t } from '../i18n/index.js'

const BOOKMARK_KIND_KEYS = {
  cast: 'bookmark.kind.cast',
  genre: 'bookmark.kind.genre',
  studio: 'bookmark.kind.studio',
  director: 'bookmark.kind.director',
  series: 'bookmark.kind.series',
  keyword: 'bookmark.kind.keyword',
}

export function bookmarkKindLabel(kind) {
  const key = BOOKMARK_KIND_KEYS[kind]
  return key ? t(key) : (kind || '')
}

export const bookmarkKinds = new Proxy(BOOKMARK_KIND_KEYS, {
  get(target, prop, receiver) {
    if (typeof prop === 'string' && Object.hasOwn(target, prop)) {
      return t(target[prop])
    }
    return Reflect.get(target, prop, receiver)
  },
})

export const searchModes = ['keyword', 'cast', 'genre', 'studio', 'director']

export function normalizeKind(kind) {
  const value = kind?.trim().toLowerCase()
  return Object.hasOwn(bookmarkKinds, value) ? value : 'keyword'
}

export function seriesPrefix(value) {
  return value?.trim().match(/^([A-Za-z]{2,10})[-_ ]?\d{2,6}/)?.[1].toUpperCase() || ''
}

export function inferBookmarkKind(query) {
  return /^[A-Z]{2,10}$/.test(query.trim()) ? 'series' : 'keyword'
}

export function bookmarkKey(query, group = '', kind = 'keyword') {
  return JSON.stringify([query.trim().toLowerCase(), group.trim().toLowerCase(), normalizeKind(kind)])
}

export function findBookmark(bookmarks, query, group = '', kind = 'keyword') {
  const key = bookmarkKey(query, group, kind)
  return bookmarks.find(bookmark => bookmarkKey(bookmark.query, bookmark.group, bookmark.kind) === key)
}

export function bookmarkableQuery(query) {
  const value = query.trim()
  return /(?:^|\s)(?:[a-z][a-z\d+.-]*:\/\/|\/\/|www\.)\S+/i.test(value) ? '' : value
}
