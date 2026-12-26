import { computed, ref } from 'vue'
import { Locale } from 'vant'
import zhCN from 'vant/es/locale/lang/zh-CN'
import enUS from 'vant/es/locale/lang/en-US'
import common from './messages/common.js'
import search from './messages/search.js'
import tasks from './messages/tasks.js'
import settings from './messages/settings.js'

const STORAGE_KEY = 'papaya-down:locale'
export const SUPPORTED_LOCALES = ['zh-CN', 'en']

const catalogs = {
  'zh-CN': {
    ...common['zh-CN'],
    ...search['zh-CN'],
    ...tasks['zh-CN'],
    ...settings['zh-CN'],
  },
  en: {
    ...common.en,
    ...search.en,
    ...tasks.en,
    ...settings.en,
  },
}

const KNOWN_SERVER_MESSAGES_EN = new Map([
  ['排队中', 'Queued'],
  ['已排队', 'Queued'],
  ['已重新排队', 'Queued'],
  ['已让位排队', 'Queued'],
  ['让位排队中…', 'Queued'],
  ['启动自动续传', 'Queued'],
  ['已暂停', 'Paused'],
  ['已暂停，已保留进度', 'Paused, progress saved'],
  ['正在暂停…', 'Pausing…'],
  ['已完成', 'Completed'],
  ['开始下载', 'Starting download'],
  ['正在下载', 'Downloading'],
  ['正在封装…', 'Remuxing…'],
  ['正在转码…', 'Transcoding…'],
  ['已在下载队列中', 'Already queued'],
  ['已下载', 'Already downloaded'],
  ['磁盘已有成品', 'File exists on disk'],
  ['任务已存在，可继续或重试', 'Task exists; resume or retry'],
  ['页面包含多条流，请先选流', 'Multiple streams; select in detail'],
  ['该集包含多条流，请先选流', 'Multiple streams; select in detail'],
  ['这是剧集，请先选集', 'Series page; select episodes first'],
  ['站点限流或触发校验，已跳过同站后续链接', 'Site rate-limited; skipped remaining URLs on this host'],
  ['站点限流，已跳过同站后续链接', 'Site rate-limited; skipped remaining URLs on this host'],
  ['需要 http(s) 链接', 'Requires http(s) URL'],
  ['没有链接', 'No URLs provided'],
  ['请求超时，请重试', 'Request timed out, please retry'],
  ['任务已删除', 'Task removed'],
  ['目录可写', 'Writable'],
  ['目录不存在，将在保存或下载时创建', 'Will be created on save or download'],
])

function readStoredLocale() {
  try {
    const raw = globalThis.localStorage?.getItem(STORAGE_KEY)
    if (raw === 'en' || raw === 'zh-CN') return raw
  } catch {}
  return 'zh-CN'
}

export const locale = ref(readStoredLocale())

export function applyLocaleSideEffects(next) {
  const code = next === 'en' ? 'en' : 'zh-CN'
  if (typeof document !== 'undefined') {
    document.documentElement.lang = code
    document.title = catalogs[code]['app.name'] || (code === 'en' ? 'Papaya Down' : '木瓜下载器')
  }
  if (code === 'en') {
    Locale.use('en-US', enUS)
  } else {
    Locale.use('zh-CN', zhCN)
  }
}

export function setLocale(next) {
  const code = next === 'en' ? 'en' : 'zh-CN'
  locale.value = code
  try {
    globalThis.localStorage?.setItem(STORAGE_KEY, code)
  } catch {}
  applyLocaleSideEffects(code)
}

export function t(key, params) {
  const code = locale.value === 'en' ? 'en' : 'zh-CN'
  let text = catalogs[code]?.[key] ?? catalogs['zh-CN']?.[key] ?? key
  if (params && typeof text === 'string') {
    text = text.replace(/\{(\w+)\}/g, (_, name) => (params[name] ?? ''))
  }
  return text
}

export function translateServerMessage(msg) {
  if (!msg || locale.value !== 'en') return msg || ''
  return KNOWN_SERVER_MESSAGES_EN.get(msg) ?? msg
}

export function useI18n() {
  return {
    locale,
    isEn: computed(() => locale.value === 'en'),
    setLocale,
    t,
    translateServerMessage,
  }
}

applyLocaleSideEffects(locale.value)
