import test from 'node:test'
import assert from 'node:assert/strict'
import {
  findFavorite,
  findTaskForMedia,
  isFavoritePendingState,
  isFavoriteState,
  mediaIdentityKey,
  mediaSlugKey,
  resolveBasePath,
} from './mediaMatch.js'

test('mediaIdentityKey produces mirror-tolerant canonical key shared across online and task playback', () => {
  const onlineDetail = { provider: 'MissAV', slug: 'ABC-123', url: 'https://mirror1.example/abc-123' }
  const liveTask = { id: 't1', provider: 'missav', slug: 'abc-123', url: 'https://mirror2.example/abc-123', stream_key: 'sk1' }
  const redownloadTask = { id: 't2', provider: 'missav', slug: 'abc-123', url: 'https://mirror3.example/abc-123', stream_key: 'sk1' }

  assert.equal(mediaIdentityKey(onlineDetail, 'sk1'), 'media:missav:abc-123#sk1')
  assert.equal(mediaIdentityKey(liveTask), 'media:missav:abc-123#sk1')
  assert.equal(mediaIdentityKey(redownloadTask), 'media:missav:abc-123#sk1')
  assert.equal(mediaIdentityKey({ provider: 'direct', slug: 'foo', url: 'https://cdn.example/a.m3u8#frag' }), 'https://cdn.example/a.m3u8')
  assert.equal(mediaIdentityKey({ id: 't99' }), 'task:t99')
})

test('findFavorite and isFavoriteState match across mirror domain rotations', () => {
  const fav = { id: 'f1', provider: 'missav', slug: 'xyz-001', url: 'https://mirror1.example/xyz-001' }
  const map = new Map([
    [fav.url, fav],
    [mediaSlugKey(fav), fav],
  ])
  const mirrorHit = { provider: 'missav', slug: 'XYZ-001', url: 'https://mirror2.example/xyz-001' }
  const pending = new Map()

  assert.equal(findFavorite(map, mirrorHit)?.id, 'f1')
  assert.equal(isFavoriteState(map, pending, mirrorHit), true)

  pending.set('media:missav:xyz-001', false)
  assert.equal(isFavoritePendingState(pending, mirrorHit), true)
  assert.equal(isFavoriteState(map, pending, mirrorHit), false)
})

test('findTaskForMedia treats auto quality on either side as compatible and matches mirrors', () => {
  const autoTask = { id: 't1', provider: 'missav', slug: 'abc-1', url: 'https://mirror1.example/abc-1', quality: 'auto', status: 'done', stream_key: 's1' }
  const hdTask = { id: 't2', provider: 'missav', slug: 'abc-2', url: 'https://mirror1.example/abc-2', quality: '1080p', status: 'done', stream_key: 's2' }

  assert.equal(findTaskForMedia([autoTask], { provider: 'MissAV', slug: 'ABC-1', url: 'https://mirror2.example/abc-1' }, { quality: '1080p', streamKey: 's1' })?.id, 't1')
  assert.equal(findTaskForMedia([hdTask], { provider: 'missav', slug: 'abc-2', url: 'https://mirror2.example/abc-2' }, { quality: 'auto', streamKey: 's2' })?.id, 't2')
  assert.equal(findTaskForMedia([hdTask], { provider: 'missav', slug: 'abc-2', url: 'https://mirror2.example/abc-2' }, { quality: '720p', streamKey: 's2' }), undefined)
})

test('resolveBasePath strips SPA tab suffixes with or without trailing slash or subpath', () => {
  assert.equal(resolveBasePath('/'), '/')
  assert.equal(resolveBasePath('/tasks'), '/')
  assert.equal(resolveBasePath('/tasks/'), '/')
  assert.equal(resolveBasePath('/tasks/123'), '/')
  assert.equal(resolveBasePath('/app/papaya-down/'), '/app/papaya-down/')
  assert.equal(resolveBasePath('/app/papaya-down/index.html'), '/app/papaya-down/')
  assert.equal(resolveBasePath('/app/papaya-down/settings/'), '/app/papaya-down/')
  assert.equal(resolveBasePath('/app/papaya-down/favorites/sub'), '/app/papaya-down/')
})
