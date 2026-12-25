const TRACKING_PARAMS = new Set([
  'fbclid', 'gclid', 'spm', 'spm_id_from', 'ref', 'igshid', 'mc_cid', 'mc_eid',
])
const TRAILING_PUNCT_RE = /[.,;:!?：；，。！？、"'`“”‘’]+$/
const URL_TOKEN_RE = /(https?:\/\/[^\s<>"'`“”‘’，。；：、！？（）【】《》「」]+)|((?:[a-z0-9](?:[a-z0-9-]*[a-z0-9])?\.)+[a-z]{2,}(?::\d+)?\/[^\s<>"'`“”‘’，。；：、！？（）【】《》「」]+)/gi
const BARE_PRECEDING_RE = /[a-zA-Z0-9@./_-]/
const WWW_HOST_RE = /^www\.[^.]+\.[a-z]{2,}$/i

export function httpUrl(value) {
  const input = value?.trim()
  if (!input || !/^https?:\/\//i.test(input) || /\s/.test(input)) return ''
  try {
    return new URL(input).hostname ? input : ''
  } catch {
    return ''
  }
}

function normalizeHostEntry(value) {
  const raw = String(value || '').trim().toLowerCase()
  if (!raw) return ''
  if (/^https?:\/\//.test(raw)) {
    try {
      return new URL(raw).hostname.toLowerCase()
    } catch {
      return ''
    }
  }
  const stripped = raw.replace(/^\*\./, '').split(/[/?#:]/, 1)[0]
  return stripped
}

function buildHostSet(knownHosts = []) {
  const set = new Set()
  for (const item of knownHosts || []) {
    const h = normalizeHostEntry(item)
    if (!h) continue
    set.add(h)
    if (h.startsWith('www.')) set.add(h.slice(4))
  }
  return set
}

function hostMatchesSet(host, hostSet) {
  if (!host || !hostSet.size) return false
  if (hostSet.has(host)) return true
  const bare = host.startsWith('www.') ? host.slice(4) : host
  if (hostSet.has(bare)) return true
  for (const known of hostSet) {
    if (host.endsWith('.' + known)) return true
  }
  return false
}

function trimUrlCandidate(raw) {
  let candidate = raw
  while (candidate) {
    const prev = candidate
    candidate = candidate.replace(TRAILING_PUNCT_RE, '')
    for (const [opening, closing] of [['(', ')'], ['[', ']'], ['{', '}']]) {
      while (candidate.endsWith(closing) && candidate.split(closing).length > candidate.split(opening).length) {
        candidate = candidate.slice(0, -1)
      }
    }
    if (candidate === prev) break
  }
  return candidate
}

function canonicalDedupKey(rawUrl) {
  try {
    const parsed = new URL(rawUrl)
    parsed.hash = ''
    const kept = []
    for (const [k, v] of parsed.searchParams.entries()) {
      const lower = k.toLowerCase()
      if (lower.startsWith('utm_') || TRACKING_PARAMS.has(lower)) continue
      kept.push([k, v])
    }
    parsed.search = ''
    for (const [k, v] of kept) {
      parsed.searchParams.append(k, v)
    }
    return parsed.toString()
  } catch {
    return rawUrl
  }
}

export function extractUrls(text, knownHosts = []) {
  if (!text) return []
  const input = String(text)
  const hostSet = buildHostSet(knownHosts)
  const seen = new Map()

  for (const match of input.matchAll(URL_TOKEN_RE)) {
    const hasScheme = Boolean(match[1])
    let raw = match[1] || match[2]
    if (!hasScheme) {
      const idx = match.index ?? 0
      const prevChar = idx > 0 ? input[idx - 1] : ''
      if (prevChar && BARE_PRECEDING_RE.test(prevChar)) continue
      if (idx >= 3 && input.slice(idx - 3, idx) === '://') continue
      raw = 'https://' + raw
    }
    const candidate = trimUrlCandidate(raw)
    const url = httpUrl(candidate)
    if (!url) continue
    if (!hasScheme) {
      let host = ''
      try {
        host = new URL(url).hostname.toLowerCase()
      } catch {
        continue
      }
      if (!hostMatchesSet(host, hostSet) && !WWW_HOST_RE.test(host)) continue
    }
    const key = canonicalDedupKey(url)
    if (!seen.has(key)) seen.set(key, url)
  }
  return [...seen.values()]
}

export function isDirectMediaUrl(rawUrl) {
  try {
    const parsed = new URL(rawUrl)
    if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') return false
    return /\.(?:m3u8|mp4|ts)$/i.test(parsed.pathname)
  } catch {
    return false
  }
}

export function collectKnownHosts(sites = []) {
  const hosts = new Set()
  for (const site of sites || []) {
    for (const h of site?.hosts || []) {
      const normalized = normalizeHostEntry(h)
      if (normalized) hosts.add(normalized)
    }
    if (site?.base) {
      const baseHost = normalizeHostEntry(site.base)
      if (baseHost) hosts.add(baseHost)
    }
  }
  return [...hosts]
}

export function classifyBatchUrls(urls, sites = []) {
  const enabledHosts = new Set()
  const disabledHosts = new Set()
  for (const site of sites || []) {
    const target = site?.enabled === false ? disabledHosts : enabledHosts
    for (const h of site?.hosts || []) {
      const normalized = normalizeHostEntry(h)
      if (normalized) target.add(normalized)
    }
    if (site?.base) {
      const baseHost = normalizeHostEntry(site.base)
      if (baseHost) target.add(baseHost)
    }
  }

  const enabledUrls = []
  const disabledUrls = []
  const directUrls = []
  const unmatchedUrls = []

  for (const u of urls || []) {
    if (isDirectMediaUrl(u)) {
      directUrls.push(u)
      continue
    }
    let host = ''
    try {
      host = new URL(u).hostname.toLowerCase()
    } catch {
      unmatchedUrls.push(u)
      continue
    }
    if (hostMatchesSet(host, enabledHosts)) {
      enabledUrls.push(u)
    } else if (hostMatchesSet(host, disabledHosts)) {
      disabledUrls.push(u)
    } else {
      unmatchedUrls.push(u)
    }
  }

  return {
    enabled: enabledUrls.length,
    disabled: disabledUrls.length,
    direct: directUrls.length,
    unmatched: unmatchedUrls.length,
    enabledUrls,
    disabledUrls,
    directUrls,
    unmatchedUrls,
  }
}

export function consumeAddLink(location, history) {
  const page = new URL(location.href)
  const fragment = new URLSearchParams(page.hash.slice(1))
  const queryUrl = httpUrl(page.searchParams.get('add'))
  const hashUrl = httpUrl(fragment.get('add'))
  if (!queryUrl && !hashUrl) return ''
  if (queryUrl) page.searchParams.delete('add')
  if (hashUrl) {
    fragment.delete('add')
    page.hash = fragment.toString()
  }
  history.replaceState(history.state, '', page)
  return queryUrl || hashUrl
}

export function stripTokenParam(location, history) {
  try {
    const page = new URL(location.href)
    if (!page.searchParams.has('token')) return false
    page.searchParams.delete('token')
    history.replaceState(history.state, '', page)
    return true
  } catch {
    return false
  }
}
