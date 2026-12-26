import test from 'node:test'
import assert from 'node:assert/strict'
import { clampPrefetchPages, computePrefetchPages } from './searchPrefetch.js'

test('clampPrefetchPages handles defaults and bounds [0, 3]', () => {
  assert.equal(clampPrefetchPages(undefined), 1)
  assert.equal(clampPrefetchPages(null), 1)
  assert.equal(clampPrefetchPages(''), 1)
  assert.equal(clampPrefetchPages(NaN), 1)
  assert.equal(clampPrefetchPages(0), 0)
  assert.equal(clampPrefetchPages(1), 1)
  assert.equal(clampPrefetchPages(3), 3)
  assert.equal(clampPrefetchPages(-5), 0)
  assert.equal(clampPrefetchPages(9), 3)
  assert.equal(clampPrefetchPages(2.8), 2)
})

test('computePrefetchPages returns +1/-1/+2/-2 priority order within totalPages', () => {
  assert.deepEqual(
    computePrefetchPages({ page: 5, totalPages: 10, hasMore: true, radius: 1 }),
    [6, 4],
  )
  assert.deepEqual(
    computePrefetchPages({ page: 5, totalPages: 10, hasMore: true, radius: 3 }),
    [6, 4, 7, 3, 8, 2],
  )
  assert.deepEqual(
    computePrefetchPages({ page: 1, totalPages: 10, hasMore: true, radius: 2 }),
    [2, 3],
  )
  assert.deepEqual(
    computePrefetchPages({ page: 10, totalPages: 10, hasMore: false, radius: 2 }),
    [9, 8],
  )
  assert.deepEqual(
    computePrefetchPages({ page: 5, totalPages: 10, hasMore: true, radius: 0 }),
    [],
  )
})

test('computePrefetchPages skips cached pages and chains when totalPages is unknown', () => {
  const cache = new Map([
    [2, { page: 2, has_more: true }],
    [3, { page: 3, has_more: false }],
  ])
  assert.deepEqual(
    computePrefetchPages({ page: 1, totalPages: 0, hasMore: true, radius: 3, getCached: p => cache.get(p) }),
    [],
  )

  const cacheMore = new Map([
    [2, { page: 2, has_more: true }],
  ])
  assert.deepEqual(
    computePrefetchPages({ page: 1, totalPages: 0, hasMore: true, radius: 3, getCached: p => cacheMore.get(p) }),
    [3],
  )
  assert.deepEqual(
    computePrefetchPages({ page: 1, totalPages: 0, hasMore: true, radius: 2 }),
    [2],
  )
  assert.deepEqual(
    computePrefetchPages({ page: 3, totalPages: 0, hasMore: false, radius: 2 }),
    [2, 1],
  )
})
