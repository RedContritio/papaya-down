import test from 'node:test'
import assert from 'node:assert/strict'
import { findHistoryBookmark } from './bookmarkMatch.js'

const sampleBookmarks = [
  { id: '1', query: 'CAWB', label: 'CAWB', kind: 'series', group: 'jav' },
  { id: '2', query: 'kawaii', label: 'kawaii*', kind: 'studio', group: 'jav' },
  { id: '3', query: '清野咲', label: '清野咲', kind: 'cast', group: 'jav' },
  { id: '4', query: '4K', label: '4K', kind: 'keyword', group: 'jav' },
  { id: '5', query: 'kawaii', label: 'kawaii 关键词', kind: 'keyword', group: 'jav' },
  { id: '6', query: 'CAWB', label: 'CAWB Anime', kind: 'keyword', group: 'anime' },
]

test('findHistoryBookmark matches series & typed bookmarks from keyword history', () => {
  assert.equal(findHistoryBookmark(sampleBookmarks, { query: 'cawb', group: 'jav', kind: '' })?.id, '1')
  assert.equal(findHistoryBookmark(sampleBookmarks, { query: '清野咲', group: 'jav', kind: '' })?.id, '3')
  assert.equal(findHistoryBookmark(sampleBookmarks, { query: 'kawaii', group: 'jav', kind: '' })?.id, '2')
  assert.equal(findHistoryBookmark(sampleBookmarks, { query: '4k', group: 'jav', kind: '' })?.id, '4')
})

test('findHistoryBookmark prefers exact kind and respects group boundary', () => {
  assert.equal(findHistoryBookmark(sampleBookmarks, { query: 'kawaii', group: 'jav', kind: 'studio' })?.id, '2')
  assert.equal(findHistoryBookmark(sampleBookmarks, { query: 'cawb', group: 'anime', kind: '' })?.id, '6')
  assert.equal(findHistoryBookmark(sampleBookmarks, { query: 'not-found', group: 'jav', kind: '' }), null)
})
