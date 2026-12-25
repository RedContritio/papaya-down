const PROGRESS_KEY = 'papaya_player_progress'
const RATE_KEY = 'papaya_player_rate'
const MAX_PROGRESS_ENTRIES = 200

export const PLAYBACK_RATES = [0.75, 1, 1.25, 1.5, 2, 2.5, 3]

function readProgressMap() {
  try {
    const raw = localStorage.getItem(PROGRESS_KEY)
    const parsed = raw ? JSON.parse(raw) : {}
    return parsed && typeof parsed === 'object' && !Array.isArray(parsed) ? parsed : {}
  } catch {
    return {}
  }
}

function writeProgressMap(map) {
  try {
    const entries = Object.entries(map)
    if (entries.length > MAX_PROGRESS_ENTRIES) {
      entries.sort((a, b) => (b[1]?.at || 0) - (a[1]?.at || 0))
      map = Object.fromEntries(entries.slice(0, MAX_PROGRESS_ENTRIES))
    }
    localStorage.setItem(PROGRESS_KEY, JSON.stringify(map))
  } catch { /* ignore storage quota errors */ }
}

export function loadResumeTime(key) {
  if (!key) return null
  const entry = readProgressMap()[key]
  const t = Number(entry?.t)
  return Number.isFinite(t) && t >= 5 ? t : null
}

export function saveResumeTime(key, currentTime, duration) {
  if (!key || !Number.isFinite(currentTime)) return
  const map = readProgressMap()
  const finished = Number.isFinite(duration) && duration > 0 && duration - currentTime <= 15
  if (finished || currentTime < 5) {
    if (key in map) {
      delete map[key]
      writeProgressMap(map)
    }
    return
  }
  map[key] = { t: Math.floor(currentTime), at: Date.now() }
  writeProgressMap(map)
}

export function clearResumeTime(key) {
  if (!key) return
  const map = readProgressMap()
  if (key in map) {
    delete map[key]
    writeProgressMap(map)
  }
}

export function loadPlayerRate() {
  try {
    const v = Number(localStorage.getItem(RATE_KEY))
    return PLAYBACK_RATES.includes(v) ? v : 1
  } catch {
    return 1
  }
}

export function savePlayerRate(rate) {
  if (!PLAYBACK_RATES.includes(rate)) return
  try {
    localStorage.setItem(RATE_KEY, String(rate))
  } catch { /* ignore */ }
}

export function fmtClock(sec) {
  const s = Math.max(0, Math.floor(Number(sec) || 0))
  const h = Math.floor(s / 3600)
  const m = Math.floor((s % 3600) / 60)
  const r = s % 60
  const pad = n => String(n).padStart(2, '0')
  return h > 0 ? `${h}:${pad(m)}:${pad(r)}` : `${pad(m)}:${pad(r)}`
}
