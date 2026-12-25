#!/usr/bin/env node
// 无头 Chrome 多视口 UI 布局与文本溢出检查脚本。
// 用法：cd web && npm run build && cd .. && node tools/ui_audit.mjs
import { execFileSync, spawn } from 'node:child_process'
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { createServer } from 'node:net'
import { tmpdir } from 'node:os'
import { dirname, join, resolve } from 'node:path'
import { fileURLToPath } from 'node:url'

const ROOT = resolve(dirname(fileURLToPath(import.meta.url)), '..')

function findChrome() {
  const candidates = [
    process.env.CHROME_BIN,
    '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome',
    '/Applications/Chromium.app/Contents/MacOS/Chromium',
    '/usr/bin/google-chrome',
    '/usr/bin/chromium',
    '/usr/bin/chromium-browser',
  ].filter(Boolean)
  for (const bin of candidates) {
    if (existsSync(bin)) return bin
  }
  throw new Error('未找到 Chrome/Chromium，可通过 CHROME_BIN 指定路径')
}

async function freePort() {
  return new Promise((res, rej) => {
    const s = createServer()
    s.listen(0, '127.0.0.1', () => {
      const { port } = s.address()
      s.close(() => res(port))
    })
    s.on('error', rej)
  })
}

async function waitHTTP(u) {
  for (let i = 0; i < 60; i++) {
    try { if ((await fetch(u)).ok) return } catch {}
    await new Promise(r => setTimeout(r, 150))
  }
  throw new Error('等待服务就绪超时: ' + u)
}

class CDP {
  constructor(wsUrl) {
    this.ws = new WebSocket(wsUrl)
    this.id = 0
    this.pending = new Map()
    this.ready = new Promise((res, rej) => { this.ws.onopen = res; this.ws.onerror = rej })
    this.ws.onmessage = ev => {
      const m = JSON.parse(ev.data)
      if (m.id && this.pending.has(m.id)) {
        const { res, rej } = this.pending.get(m.id)
        this.pending.delete(m.id)
        m.error ? rej(new Error(m.error.message)) : res(m.result)
      }
    }
  }
  async send(method, params = {}) {
    await this.ready
    const id = ++this.id
    return new Promise((res, rej) => {
      this.pending.set(id, { res, rej })
      this.ws.send(JSON.stringify({ id, method, params }))
    })
  }
  close() { this.ws.close() }
}

const sleep = ms => new Promise(r => setTimeout(r, ms))

// 检查页面横向溢出、卡片重叠、非预期文本裁切
const AUDIT_FN = `(() => {
  const vw = window.innerWidth
  const docOverflow = document.documentElement.scrollWidth - vw
  const unexpected = []
  const intentional = []

  // 检查任务卡片是否有垂直重叠
  const taskRects = Array.from(document.querySelectorAll('.task-card')).map(el => el.getBoundingClientRect())
  let taskOverlaps = 0
  for (let i = 1; i < taskRects.length; i++) {
    if (taskRects[i].top < taskRects[i - 1].bottom - 0.5) taskOverlaps++
  }

  for (const el of document.querySelectorAll('body *')) {
    const cs = getComputedStyle(el)
    if (cs.display === 'none' || cs.visibility === 'hidden' || Number(cs.opacity) === 0) continue
    const r = el.getBoundingClientRect()
    if (r.width === 0 || r.height === 0) continue
    const hasText = Array.from(el.childNodes).some(n => n.nodeType === 3 && n.textContent.trim().length > 0)
    const isControl = el.matches('button, a, input, select, .van-button, .van-tag, .chip, .task-meta, .card-meta, .site-name, .site-health-error, .detail-bar-title')
    if (!hasText && !isControl) continue
    if (el.closest('.is-collapsed')) continue

    const sw = el.scrollWidth
    const cw = el.clientWidth
    const sh = el.scrollHeight
    const ch = el.clientHeight
    const horizClip = cw > 0 && sw > cw + 2 && ['hidden', 'clip'].includes(cs.overflowX)
    const vertClip = ch > 0 && sh > ch + 2 && ['hidden', 'clip'].includes(cs.overflowY)
    const rightOverflow = r.right > vw + 1

    if (!horizClip && !vertClip && !rightOverflow) continue

    const isInput = el.matches('input, select, textarea')
    const isIntentionalClamp = cs.webkitLineClamp && cs.webkitLineClamp !== 'none'
    const isIntentionalEllipsis = cs.textOverflow === 'ellipsis' && el.matches('.card-meta > span, .detail-bar-title, .detail-code .van-button__text, .cover .badge.version, .task-progress-line > .task-msg')
    const text = (el.textContent || el.value || '').trim().replace(/\\s+/g, ' ').slice(0, 50)
    const cls = [el.tagName.toLowerCase(), ...Array.from(el.classList).slice(0, 3)].join('.')
    const item = { cls, text, dx: Math.round(sw - cw), dy: Math.round(sh - ch), rightOverflow }

    if (!rightOverflow && (isInput || (vertClip && !horizClip && isIntentionalClamp) || (horizClip && !vertClip && isIntentionalEllipsis))) {
      intentional.push(item)
    } else {
      unexpected.push(item)
    }
  }
  return { docOverflow, taskOverlaps, unexpected, intentionalCount: intentional.length }
})()`

const work = mkdtempSync(join(tmpdir(), 'papaya-ui-audit-'))
const cfgDir = join(work, 'cfg')
const dlDir = join(work, 'downloads')
mkdirSync(cfgDir, { recursive: true })
mkdirSync(dlDir, { recursive: true })

const mp4Path = join(dlDir, 'demo-101.mp4')
writeFileSync(mp4Path, Buffer.alloc(1024))
const now = new Date().toISOString()

writeFileSync(join(cfgDir, 'tasks.json'), JSON.stringify({
  version: 1,
  tasks: [
    { id: 't1', url: 'https://media.example/cn/demo-101', title: '超长示例标题测试：跨平台流媒体下载与自动封装演示影片 - Alex Chen', slug: 'demo-101', provider: 'example', kind: 'single', quality: '1080p', jobs: 16, status: 'done', phase: 'done', message: '完成', done: 1200, total: 1200, bytes: 2719434778, size: 2719434778, out: mp4Path, outdir: dlDir, created: now, finished: now },
    { id: 't2', url: 'https://media.example/cn/demo-102-hd', title: '示例暂停任务：超长多语言标题断行与进度条展示测试 - Sam Park', slug: 'demo-102-hd', provider: 'example', kind: 'single', quality: '1080p', jobs: 16, status: 'paused', phase: 'paused', message: '已暂停，已保留进度', done: 420, total: 1200, bytes: 640000000, cached: 210, outdir: dlDir, created: now },
    { id: 't3', url: 'https://media.example/ja/demo-103', title: 'サンプル失敗タスクの長いタイトル表示テスト - Mina Lee', slug: 'demo-103', provider: 'example', kind: 'single', quality: '1080p', jobs: 16, status: 'error', phase: 'error', message: '失败: 请求超时', error: '请求超时: context deadline exceeded', done: 12, total: 1000, bytes: 42000000, outdir: dlDir, created: now },
  ],
}))
writeFileSync(join(cfgDir, 'selftest.json'), JSON.stringify({
  checked_at: '2026-12-03 02:35:12',
  sites: {
    example: { ok: true, seconds: 0.412, hits: 12 },
    mirror: { ok: true, seconds: 0.538, hits: 12 },
    shows: { ok: false, seconds: 1.25, error: '请求失败: https://shows.example/search :: HTTP 503 Service Unavailable' },
  },
  failing: ['shows'],
}))

const bin = join(work, 'papaya-down')
execFileSync('go', ['build', '-tags', 'embedweb', '-o', bin, './cmd/papaya-down'], { cwd: ROOT, stdio: 'inherit' })

const appPort = await freePort()
const cdpPort = await freePort()
const srv = spawn(bin, ['serve', '--config', join(cfgDir, 'config.yaml'), '--host', '127.0.0.1', '--port', String(appPort), '--outdir', dlDir, '--no-open', '--no-auth'], { stdio: 'ignore' })
const chrome = spawn(findChrome(), ['--headless=new', '--disable-gpu', '--no-first-run', '--no-default-browser-check', `--remote-debugging-port=${cdpPort}`, `--user-data-dir=${join(work, 'chrome')}`, 'about:blank'], { stdio: 'ignore' })

let failures = 0
try {
  const base = `http://127.0.0.1:${appPort}`
  await waitHTTP(`${base}/api/v1/bootstrap`)

  const packPath = join(ROOT, 'packs/example.yaml')
  if (existsSync(packPath)) {
    const form = new FormData()
    form.append('file', new Blob([readFileSync(packPath)]), 'example.yaml')
    await fetch(`${base}/api/v1/sites/import`, { method: 'POST', body: form })
  }
  for (const bm of [
    { query: 'Alex Chen', kind: 'cast', group: 'video' },
    { query: '超长测试收藏关键词名称ABCDEFGHIJKLMNOPQRSTUVWXYZ', kind: 'keyword', group: 'video' },
    { query: 'Director Sample', kind: 'director', group: 'video' },
    { query: 'Demo Works Studio International', kind: 'studio', group: 'video' },
  ]) {
    await fetch(`${base}/api/v1/bookmarks`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(bm) })
  }
  for (const fav of [
    { url: 'https://media.example/cn/demo-101', title: '超长示例标题测试：跨平台流媒体下载与自动封装演示影片 - Alex Chen', code: 'DEMO-101-HD', slug: 'demo-101-hd', provider: 'example', group: 'video', version: '1080p-hdr-director-cut' },
    { url: 'https://media.example/cn/demo-102-hd', title: '示例暂停任务：超长多语言标题断行与进度条展示测试', code: 'DEMO-102-HD', slug: 'demo-102-hd', provider: 'example', group: 'video' },
    { url: 'https://media.example/ja/demo-103', title: 'DEMO-103 失败示例影片', code: 'DEMO-103', slug: 'demo-103', provider: 'example', group: 'video' },
    { url: 'https://media.example/cn/demo-104', title: 'DEMO-104 未下载示例影片', code: 'DEMO-104', slug: 'demo-104', provider: 'example', group: 'video' },
  ]) {
    await fetch(`${base}/api/v1/favorites`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(fav) })
  }

  await waitHTTP(`http://127.0.0.1:${cdpPort}/json/list`)
  const targets = await (await fetch(`http://127.0.0.1:${cdpPort}/json/list`)).json()
  const cdp = new CDP(targets.find(t => t.type === 'page').webSocketDebuggerUrl)
  await cdp.send('Page.enable')
  await cdp.send('Runtime.enable')
  const evalJS = async e => (await cdp.send('Runtime.evaluate', { expression: e, awaitPromise: true, returnByValue: true })).result?.value

  await cdp.send('Page.navigate', { url: `${base}/` })
  await sleep(900)

  const uiLocale = process.env.UI_LOCALE === 'en' ? 'en' : 'zh-CN'
  if (uiLocale === 'en') {
    await evalJS(`localStorage.setItem('papaya-down:locale', 'en')`)
    await cdp.send('Page.reload', {})
    await sleep(900)
  }

  async function clickTab(name) {
    await evalJS(`Array.from(document.querySelectorAll('.bottom-nav button, .rail button')).find(b => b.offsetParent !== null && b.textContent.includes(${JSON.stringify(name)}))?.click()`)
    await sleep(250)
  }

  const tabNames = uiLocale === 'en' ? ['Search', 'Saved', 'Tasks', 'Sites', 'Settings'] : ['搜索', '收藏', '任务', '站点', '设置']
  const settingsTab = uiLocale === 'en' ? 'Settings' : '设置'

  for (const [vp, w, h, mobile] of [['360', 360, 780, true], ['375', 375, 812, true], ['760', 760, 800, false], ['1280', 1280, 800, false]]) {
    await cdp.send('Emulation.setDeviceMetricsOverride', { width: w, height: h, deviceScaleFactor: 2, mobile })
    await sleep(200)
    for (const tab of tabNames) {
      await clickTab(tab)
      if (tab === settingsTab && vp === '360') {
        await evalJS(`document.querySelectorAll('.settings-extras .van-collapse-item__title').forEach(t => t.click())`)
        await sleep(250)
      }
      const res = await evalJS(AUDIT_FN)
      const ok = res.docOverflow === 0 && res.taskOverlaps === 0 && res.unexpected.length === 0
      if (!ok) failures++
      const tag = ok ? 'PASS' : 'FAIL'
      console.log(`[${tag}] ${vp}px ${tab}  overflow=${res.docOverflow} overlaps=${res.taskOverlaps} unexpected=${res.unexpected.length} intentional=${res.intentionalCount}`)
      for (const u of res.unexpected) {
        console.log(`  ! ${u.cls} (dx=${u.dx}, dy=${u.dy}, rightOverflow=${u.rightOverflow}): ${JSON.stringify(u.text)}`)
      }
    }
  }
  cdp.close()
} finally {
  chrome.kill()
  srv.kill()
  await sleep(150)
  rmSync(work, { recursive: true, force: true })
}

if (failures > 0) {
  console.error(`\nUI 审计失败：${failures} 处异常`)
  process.exit(1)
}
console.log('\nUI 审计全部通过')
