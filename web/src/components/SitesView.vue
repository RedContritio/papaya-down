<template>
  <section class="sites-view">
    <div class="site-actions">
      <van-button type="primary" :loading="importing" @click="pickSitePack">{{ t('sites.import') }}</van-button>
      <van-button plain :loading="selftestRunning" :loading-text="t('sites.checking')" @click="detectSites">{{ t('sites.check') }}</van-button>
      <van-button plain tag="a" :href="url('/api/v1/sites/export')">{{ t('sites.export') }}</van-button>
      <span v-if="selftest?.checked_at" class="hint">{{ t('sites.lastCheck', { time: selftest.checked_at }) }}</span>
    </div>
    <div v-if="importResult?.length" class="hint import-result-bar">
      <span>
        {{ t('sites.importResult') }}
        <template v-for="(r, i) in importResult" :key="i">
          <template v-if="i > 0">{{ t('sites.importResultSep') }}</template>{{ r.id || r.file }}<span v-if="r.error" style="color:var(--danger)">{{ t('sites.importResultErr', { error: translateServerMessage(r.error) }) }}</span>
        </template>
      </span>
      <button type="button" class="icon-btn import-result-close" :title="t('common.close')" :aria-label="t('common.close')" @click="importResult = null">×</button>
    </div>
    <div v-if="sitesData && sitesData.site_errors && sitesData.site_errors.length" class="site-card" style="border-color: rgba(255,95,86,.4)">
      <div class="site-name" style="color: var(--danger)">{{ t('sites.loadErrorsTitle') }}</div>
      <div v-for="e in sitesData.site_errors" :key="e.file" class="hint">{{ e.file }}{{ t('settings.colon') }}{{ translateServerMessage(e.error) }}</div>
    </div>
    <div v-if="sitesData && sitesData.sites.length === 0" class="empty">{{ t('sites.empty') }}</div>
    <div class="site-list" v-auto-animate>
      <div v-for="s in displayedSites" :key="s.id" class="site-card" :class="{ 'is-disabled': !s.enabled }">
        <div class="site-main">
          <van-switch :model-value="s.enabled" size="20" :aria-label="s.name" :loading="pendingSites.has(s.id) && !deleting.has(s.id)"
            :disabled="pendingSites.has(s.id) || deleting.has(s.id)"
            @update:model-value="val => toggleSite(s, val)" />
          <div class="site-info">
            <div class="site-top">
              <div class="site-title-row">
                <span class="site-name">{{ s.name }}</span>
                <span class="site-group-badge">{{ formatGroupName(groupsById.get(s.group) ?? s.group) }}</span>
                <span class="site-meta">{{ s.id }}</span>
              </div>
              <van-tag v-if="s.health" plain round :type="s.health.ok ? 'success' : 'danger'">
                {{ s.health.ok ? t('sites.statusOk') : t('sites.statusErr') }}<template v-if="s.health.ok && s.health.seconds != null"> · {{ Math.round(s.health.seconds * 1000) }} ms</template>
              </van-tag>
            </div>
            <div v-if="s.displayHosts.length" class="site-hosts">
              <svg class="site-hosts-icon" viewBox="0 0 24 24" width="13" height="13" fill="none" stroke="currentColor"
                stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false">
                <circle cx="12" cy="12" r="9" />
                <path d="M3.6 9h16.8M3.6 15h16.8M12 3a13.5 13.5 0 0 0 0 18M12 3a13.5 13.5 0 0 1 0 18" />
              </svg>
              <div class="site-hosts-list">
                <template v-for="(host, idx) in visibleHosts(s)" :key="host">
                  <span v-if="idx > 0" class="site-host-sep" aria-hidden="true">·</span>
                  <span class="site-host-item" :class="{ 'is-primary': idx === 0 }">{{ host }}</span>
                </template>
                <button v-if="s.displayHosts.length > HOST_COLLAPSE_LIMIT" type="button" class="site-hosts-more"
                  @click="toggleHosts(s.id)">
                  {{ expandedHosts.has(s.id) ? t('sites.hostsCollapse') : `+${s.displayHosts.length - HOST_PREVIEW_COUNT}` }}
                </button>
              </div>
            </div>
            <div v-if="s.health && !s.health.ok" class="site-health-error" :title="s.health.error ? translateServerMessage(s.health.error) : t('sites.checkFailed')">
              {{ s.health.error ? translateServerMessage(s.health.error) : t('sites.checkFailed') }}
            </div>
          </div>
        </div>
        <div class="site-row">
          <span class="site-meta">{{ t('sites.priority') }}</span>
          <input :aria-label="t('sites.priorityAria', { name: s.name })" :value="s.priority" type="number" min="1" max="999" :disabled="pendingSites.has(s.id) || deleting.has(s.id)"
            @change="updatePriority(s, $event)" />
          <button type="button" class="icon-btn is-danger" :title="t('sites.deleteSite')" :aria-label="t('sites.deleteSite')"
            :disabled="pendingSites.has(s.id) || deleting.has(s.id)" @click="deleteSite(s)">
            <van-loading v-if="deleting.has(s.id)" size="16" />
            <svg v-else viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true" focusable="false">
              <path d="M4.5 6.5h15M9.5 6.5V4.8c0-.5.4-.8.8-.8h3.4c.4 0 .8.3.8.8v1.7M7 6.5l.8 12.2c.1.7.6 1.3 1.3 1.3h5.8c.7 0 1.2-.6 1.3-1.3L17 6.5" />
            </svg>
          </button>
        </div>
      </div>
    </div>
    <ConfirmPopup :show="Boolean(pendingDeleteSite)" :title="t('sites.deleteSite')"
      :message="pendingDeleteSite?.name || ''" :confirm-text="t('tasks.delete')" danger
      @cancel="pendingDeleteSite = null" @confirm="confirmDeleteSite" />
  </section>
</template>

<script setup>
import { computed, ref } from 'vue'
import { url } from '../api'
import { usePendingActions, useSiteMutations, useSiteSelftest } from '../composables/usePapayaDown'
import { pickSitePackFile } from '../host'
import { t, translateServerMessage } from '../i18n/index.js'
import { formatGroupName } from '../utils/format'
import { notify, notifyError } from '../utils/notify'
import ConfirmPopup from './ConfirmPopup.vue'

const props = defineProps(['sitesData', 'active', 'toastError'])
const { toastError } = props
const { updateSite, deleteSite: deleteSiteRequest, importSites } = useSiteMutations()
const { selftest, selftestRunning, runSelftest } = useSiteSelftest(() => props.active)
const actions = usePendingActions('site-action')
const pendingSites = computed(() => new Map(actions.value.map(action => [action.id, action.changes])))
const groupsById = computed(() => new Map((props.sitesData?.groups || []).map(group => [group.id, group])))
const HOST_COLLAPSE_LIMIT = 4
const HOST_PREVIEW_COUNT = 3
const expandedHosts = ref(new Set())

function normalizeHost(raw) {
  const value = String(raw || '').trim()
  if (!value) return ''
  try {
    const parsed = new URL(/^[a-z][a-z0-9+.-]*:\/\//i.test(value) ? value : `https://${value}`)
    return parsed.host || value
  } catch {
    return value.replace(/^https?:\/\//i, '').replace(/\/.*$/, '')
  }
}

function siteHosts(site) {
  const seen = new Set()
  const list = []
  const push = raw => {
    const host = normalizeHost(raw)
    if (!host || seen.has(host)) return
    seen.add(host)
    list.push(host)
  }
  for (const h of site.hosts || []) push(h)
  if (!list.length && site.base) push(site.base)
  return list
}

function visibleHosts(site) {
  if (site.displayHosts.length <= HOST_COLLAPSE_LIMIT || expandedHosts.value.has(site.id)) {
    return site.displayHosts
  }
  return site.displayHosts.slice(0, HOST_PREVIEW_COUNT)
}

function toggleHosts(id) {
  const next = new Set(expandedHosts.value)
  if (next.has(id)) next.delete(id)
  else next.add(id)
  expandedHosts.value = next
}

const displayedSites = computed(() => (props.sitesData?.sites || []).map(site => {
  const merged = {
    ...site,
    ...pendingSites.value.get(site.id),
    health: selftest.value?.sites?.[site.id],
  }
  return { ...merged, displayHosts: siteHosts(merged) }
}))
const importing = importSites.isPending
const importResult = ref(null)
const deleting = ref(new Set())
const pendingDeleteSite = ref(null)

async function detectSites() {
  if (selftestRunning.value) return
  try {
    await runSelftest()
  } catch (error) { toastError(error) }
}

async function pickSitePack() {
  if (importing.value) return
  try {
    const r = await pickSitePackFile()
    if (r.status === 'path' || r.status === 'file') await importSitePack(r)
    if (r.status === 'error') toastError(r.msg)
  } catch (e) { toastError(e) }
}

async function importSitePack(selection) {
  if (importing.value) return
  importResult.value = null
  try {
    const r = await importSites.mutateAsync(selection)
    importResult.value = r.results || []
    const results = importResult.value
    const failed = results.filter(result => result.error)
    const succeeded = results.length - failed.length
    if (!results.length) {
      notifyError(t('sites.importNoYaml'))
    } else if (!succeeded) {
      notifyError(translateServerMessage(failed[0].error))
    } else if (failed.length) {
      notify(t('sites.importPartial', { ok: succeeded, fail: failed.length }))
    } else {
      notify(t('sites.importSuccess', { count: succeeded }))
    }
  } catch (e) { toastError(e) }
}

function toggleSite(site, enabled) {
  return saveSite(site.id, { enabled })
}

async function updatePriority(site, event) {
  const input = event.target
  const raw = input.value.trim()
  const parsed = raw === '' ? NaN : Number(raw)
  const priority = Number.isFinite(parsed) ? Math.min(999, Math.max(1, Math.round(parsed))) : site.priority
  if (priority === site.priority) {
    input.value = site.priority
    return
  }
  await saveSite(site.id, { priority })
  input.value = displayedSites.value.find(item => item.id === site.id)?.priority ?? site.priority
}

async function saveSite(id, changes) {
  if (pendingSites.value.has(id) || deleting.value.has(id)) return
  try {
    await updateSite({ id, changes })
  } catch (e) { toastError(e) }
}

function deleteSite(site) {
  if (pendingSites.value.has(site.id) || deleting.value.has(site.id)) return
  pendingDeleteSite.value = site
}

async function confirmDeleteSite() {
  const site = pendingDeleteSite.value
  pendingDeleteSite.value = null
  if (!site || pendingSites.value.has(site.id) || deleting.value.has(site.id)) return
  deleting.value.add(site.id)
  try {
    await deleteSiteRequest({ id: site.id })
  } catch (e) { toastError(e) } finally { deleting.value.delete(site.id) }
}

defineExpose({ importSitePack })
</script>
