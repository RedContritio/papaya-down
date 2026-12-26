import test from 'node:test'
import assert from 'node:assert/strict'
import { compareDoneByFrecency, TASK_PLAY_HALF_LIFE_MS, taskPlayFrecency } from './taskFrecency.js'

const byCreatedDesc = (a, b) => (b.createdMs || 0) - (a.createdMs || 0)

test('taskPlayFrecency returns 0 for unplayed and halves every 7 days', () => {
  const now = 1_800_000_000_000
  assert.equal(taskPlayFrecency({ id: 'u' }, now), 0)
  assert.equal(taskPlayFrecency({ id: 'p', play_score: 2, last_played_at: now }, now), 2)
  const half = taskPlayFrecency({ id: 'p', play_score: 2, last_played_at: now - TASK_PLAY_HALF_LIFE_MS }, now)
  assert.ok(Math.abs(half - 1) < 1e-9)
})

test('compareDoneByFrecency floats played items above unplayed and respects decay', () => {
  const now = 1_800_000_000_000
  const day = 24 * 3600 * 1000
  const items = [
    { id: 'newest-unplayed', createdMs: now - 1000 },
    { id: 'old-heavy', createdMs: now - 2000, play_score: 4, last_played_at: now - 21 * day }, // ~0.5
    { id: 'recent-watched', createdMs: now - 3000, play_score: 1.5, last_played_at: now - 1 * day }, // ~1.36
    { id: 'older-unplayed', createdMs: now - 4000 },
  ]
  const sorted = [...items].sort((a, b) => compareDoneByFrecency(a, b, now, byCreatedDesc))
  assert.deepEqual(sorted.map(x => x.id), ['recent-watched', 'old-heavy', 'newest-unplayed', 'older-unplayed'])
})
