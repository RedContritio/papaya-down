import { url } from '../api.js'
import { t } from '../i18n/index.js'

export function formatGroupName(group) {
  if (typeof group === 'string') return group
  return group?.name || group?.id || ''
}

export function hideImg(e) { e.target.style.display = 'none' }
export function coverUrl(hit) {
  if (!hit || !hit.cover) return ''
  return url('/api/v1/cover?url=' + encodeURIComponent(hit.cover) + '&page=' + encodeURIComponent(hit.url || ''))
}
export function fmtBytes(n) {
  n = Number(n || 0)
  const units = ['B', 'KiB', 'MiB', 'GiB', 'TiB']
  let i = 0
  while (n >= 1024 && i < units.length - 1) { n /= 1024; i++ }
  return `${n.toFixed(i ? 2 : 0)} ${units[i]}`
}
export function fmtSpeed(n) { return fmtBytes(n) + '/s' }
export function fmtEta(s) {
  s = Number(s || 0)
  if (!s) return '—'
  const h = Math.floor(s / 3600), m = Math.floor((s % 3600) / 60), sec = Math.floor(s % 60)
  return h ? `${h}:${String(m).padStart(2, '0')}:${String(sec).padStart(2, '0')}` : `${m}:${String(sec).padStart(2, '0')}`
}
const STATUS_KEYS = {
  queued: 'status.queued',
  running: 'status.running',
  paused: 'status.paused',
  done: 'status.done',
  error: 'status.error',
}
export const statusText = s => (STATUS_KEYS[s] ? t(STATUS_KEYS[s]) : s)
export function taskPct(t) {
  if (t.status === 'done') return 100
  if (!t.total) return 0
  return Math.min(99, Math.round((t.done / t.total) * 100))
}

export function playableVariant(variant) {
  return variant.probe_ok !== false && !variant.error && (variant.segments === undefined || variant.segments > 0)
}

export function uniqueVariants(variants) {
  const bestByLabel = new Map()
  for (const variant of variants) {
    const label = variant.label.toLowerCase()
    const previous = bestByLabel.get(label)
    if (!previous || (!playableVariant(previous) && playableVariant(variant))) {
      bestByLabel.set(label, variant)
    }
  }
  return variants.filter(variant => bestByLabel.get(variant.label.toLowerCase()) === variant)
}

export function canonicalUrl(value) {
  return (value || '').trim().split('#', 1)[0]
}

const HOUR_MS = 3600_000
const DAY_MS = 24 * HOUR_MS

function pad2(n) {
  return String(n).padStart(2, '0')
}

function localDayStart(d) {
  return new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime()
}

const EN_MONTHS = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec']

function shortMonth(m) {
  return EN_MONTHS[m - 1] || String(m)
}

// 按自然日自适应分桶：今天按小时，1–6天前按天（昨天/前天/M月D日），7–29天按周，30–364天按月，>=365天按年。
export function taskTimeGroup(isoTime, nowMs = Date.now()) {
  const ts = Date.parse(isoTime || '')
  if (Number.isNaN(ts)) return { key: 'unknown', label: t('time.earlier') }
  const now = new Date(nowMs)
  const d = new Date(ts)
  const dayDiff = Math.round((localDayStart(now) - localDayStart(d)) / DAY_MS)
  const y = d.getFullYear()
  const m = d.getMonth() + 1
  const day = d.getDate()
  const h = d.getHours()

  if (dayDiff <= 0) {
    return {
      key: `h:${y}-${pad2(m)}-${pad2(day)}-${pad2(h)}`,
      label: t('time.todayHour', { hour: pad2(h) }),
    }
  }
  if (dayDiff < 7) {
    let label
    if (dayDiff === 1) label = t('time.yesterday')
    else if (dayDiff === 2) label = t('time.dayBeforeYesterday')
    else if (y !== now.getFullYear()) label = t('time.yearMonthDay', { y, m, d: day, month: shortMonth(m) })
    else label = t('time.monthDay', { m, d: day, month: shortMonth(m) })
    return { key: `d:${y}-${pad2(m)}-${pad2(day)}`, label }
  }
  if (dayDiff < 30) {
    const weekday = (d.getDay() + 6) % 7 // 周一=0 .. 周日=6
    const mon = new Date(y, m - 1, day - weekday)
    const sun = new Date(mon.getFullYear(), mon.getMonth(), mon.getDate() + 6)
    const my = mon.getFullYear()
    const mm = mon.getMonth() + 1
    const md = mon.getDate()
    const sm = sun.getMonth() + 1
    const sd = sun.getDate()
    const params = {
      y: my,
      m1: mm,
      d1: md,
      m2: sm,
      d2: sd,
      month1: shortMonth(mm),
      month2: shortMonth(sm),
    }
    return {
      key: `w:${my}-${pad2(mm)}-${pad2(md)}`,
      label: my !== now.getFullYear() ? t('time.weekRangeYear', params) : t('time.weekRange', params),
    }
  }
  if (dayDiff < 365) {
    const params = { y, m, month: shortMonth(m) }
    return {
      key: `m:${y}-${pad2(m)}`,
      label: y === now.getFullYear() ? t('time.month', params) : t('time.yearMonth', params),
    }
  }
  return { key: `y:${y}`, label: t('time.year', { y }) }
}

const taskPriority = ['running', 'queued', 'done', 'paused', 'error']

export function findTaskForMedia(tasks, mediaOrHit, opts = {}) {
  if (!mediaOrHit || !Array.isArray(tasks)) return undefined
  const mediaUrl = canonicalUrl(mediaOrHit.url)
  const { provider, slug } = mediaOrHit
  const wantQuality = opts.quality || ''
  const wantStreamKey = opts.streamKey || ''
  const latestFirst = Boolean(opts.latestFirst)
  let best
  let bestMatch = 0
  let bestBucket = Infinity
  let bestCreated = -Infinity
  for (const task of tasks) {
    if (wantQuality && task.quality && task.quality !== wantQuality) continue
    if (wantStreamKey && task.stream_key && task.stream_key !== wantStreamKey) continue
    let match = 0
    if (mediaUrl && canonicalUrl(task.url) === mediaUrl) {
      match = 2
    } else if (provider && provider !== 'direct' && provider === task.provider && slug && slug === task.slug) {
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
