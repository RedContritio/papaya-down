import { api, url } from '../api'
import { t } from '../i18n/index.js'
import { copyPath, pickFileBlob } from './web'

const sitePackTypes = ['.yaml', '.yml', '.zip']
let activeHost = null
let hostLoading = null

async function resolveExternalHost({ hostScript, channel } = {}) {
  if (globalThis.__PAPAYA_HOST__) {
    activeHost = globalThis.__PAPAYA_HOST__
    activeHost.setServerChannel?.(channel || '')
    return activeHost
  }
  if (!hostScript) return activeHost
  hostLoading ||= import(/* @vite-ignore */ url('/host.js'))
    .then(async mod => {
      if (typeof mod?.createHost === 'function') {
        activeHost = await mod.createHost({ url, api, channel: channel || '' })
      } else if (globalThis.__PAPAYA_HOST__) {
        activeHost = globalThis.__PAPAYA_HOST__
      }
      return activeHost
    })
    .catch(() => null)
  return hostLoading
}

export async function detectHost(opts) {
  const host = await resolveExternalHost(opts)
  return host?.name || 'Web'
}

export function getHostVersion() {
  return typeof activeHost?.version === 'string' ? activeHost.version.trim() : ''
}

export function setServerChannel(ch) {
  activeHost?.setServerChannel?.(ch || '')
}

export async function pickSitePackFile() {
  if (activeHost?.pickFile) {
    const r = await activeHost.pickFile(sitePackTypes, t('host.pickSitePack'))
    if (r && r.status !== 'fallback') return r
  }
  return pickFileBlob(sitePackTypes)
}

export async function pickBackupFile() {
  if (activeHost?.pickFile) {
    const r = await activeHost.pickFile(['.zip'], t('host.pickBackupFile'))
    if (r && r.status !== 'fallback') return r
  }
  return pickFileBlob(['.zip'])
}

export function pickBackupDir() {
  if (activeHost?.pickDirectory) return activeHost.pickDirectory(t('settings.dirPickerBackupTitle'), { purpose: 'backup' })
  return { status: 'browse' }
}

export function pickDownloadDir() {
  if (activeHost?.pickDirectory) return activeHost.pickDirectory(t('host.pickDownloadDir'), { purpose: 'download' })
  return { status: 'browse' }
}

export async function handleAuthCallback() {
  if (!activeHost?.handleAuthCallback) return null
  return activeHost.handleAuthCallback()
}

export function canOpenFolder() {
  if (activeHost?.canOpenFolder) return Boolean(activeHost.canOpenFolder())
  const host = typeof location !== 'undefined' ? location.hostname : ''
  return host === 'localhost' || host === '127.0.0.1' || host === '[::1]'
}

export async function openFolder(path) {
  if (activeHost?.openFolder && await activeHost.openFolder(path)) return { status: 'opened' }
  try {
    await api('/api/v1/path/reveal', { path })
    return { status: 'opened' }
  } catch (e) {
    if (e.code === 'auth') throw e
    return { status: await copyPath(path) ? 'copied' : 'copy-failed' }
  }
}

export async function openMediaFile(path) {
  if (!path || typeof activeHost?.openFile !== 'function') return false
  try {
    return Boolean(await activeHost.openFile(path))
  } catch {
    return false
  }
}

export function canInstallFFmpeg() {
  return typeof activeHost?.installFFmpeg === 'function'
}

export async function installFFmpeg(opts = {}) {
  if (typeof activeHost?.installFFmpeg !== 'function') return { status: 'unsupported' }
  return activeHost.installFFmpeg(opts)
}

export { copyPath }
