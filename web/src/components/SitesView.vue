<template>
  <section class="sites-view">
    <div class="site-actions">
      <van-button type="primary" :loading="importing" @click="pickSitePack">{{ t('sites.import') }}</van-button>
      <van-button plain :loading="selftestRunning" :loading-text="t('sites.checking')" @click="detectSites">{{ t('sites.check') }}</van-button>
      <van-button plain tag="a" :href="url('/api/v1/sites/export')">{{ t('sites.export') }}</van-button>
      <span v-if="selftest?.checked_at" class="hint">{{ t('sites.lastCheck', { time: selftest.checked_at }) }}</span>
    </div>
    <div v-if="importResult?.length" class="hint" style="margin-bottom: 12px">
      {{ t('sites.importResult') }}
      <span v-for="(r, i) in importResult" :key="i">
        {{ r.id || r.file }}<span v-if="r.error" style="color:var(--danger)">{{ t('sites.importResultErr', { error: translateServerMessage(r.error) }) }}</span>{{ t('sites.importResultSep') }}
      </span>
    </div>
    <div v-if="sitesData && sitesData.site_errors && sitesData.site_errors.length" class="site-card" style="border-color: rgba(255,95,86,.4)">
      <div class="site-name" style="color: var(--danger)">{{ t('sites.loadErrorsTitle') }}</div>
      <div v-for="e in sitesData.site_errors" :key="e.file" class="hint">{{ e.file }}{{ t('settings.colon') }}{{ translateServerMessage(e.error) }}</div>
    </div>
    <div v-if="sitesData && sitesData.sites.length === 0" class="empty">{{ t('sites.empty') }}</div>
    <div class="site-list" v-auto-animate>
      <div v-for="s in displayedSites" :key="s.id" class="site-card">
        <div>
          <div class="site-top">
            <van-switch :model-value="s.enabled" size="20" :aria-label="s.name" :loading="pendingSites.has(s.id) && !deleting.has(s.id)"
              :disabled="pendingSites.has(s.id) || deleting.has(s.id)"
              @update:model-value="val => toggleSite(s, val)" />
            <div class="site-info">
              <div class="site-name">{{ s.name }} <span class="site-meta">({{ s.id }})</span></div>
            </div>
            <van-tag v-if="s.health" plain round :type="s.health.ok ? 'success' : 'danger'">
              {{ s.health.ok ? t('sites.statusOk') : t('sites.statusErr') }}<template v-if="s.health.ok && s.health.seconds != null"> · {{ Math.round(s.health.seconds * 1000) }} ms</template>
            </van-tag>
          </div>
          <div class="site-tags">
            <span class="site-meta">{{ formatGroupName(groupsById.get(s.group) ?? s.group) }}</span>
            <van-tag v-for="host in s.hosts" :key="host" plain round class="site-host">{{ host }}</van-tag>
          </div>
          <div v-if="s.health && !s.health.ok" class="site-health-error" :title="s.health.error ? translateServerMessage(s.health.error) : t('sites.checkFailed')">
            {{ s.health.error ? translateServerMessage(s.health.error) : t('sites.checkFailed') }}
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
  </section>
</template>

<script setup>
import { computed, ref } from 'vue'
import { showToast, showSuccessToast, showConfirmDialog } from 'vant'
import { url } from '../api'
import { usePendingActions, useSiteMutations, useSiteSelftest } from '../composables/usePapayaDown'
import { pickSitePackFile } from '../host'
import { t, translateServerMessage } from '../i18n/index.js'
import { formatGroupName } from '../utils/format'

const props = defineProps(['sitesData', 'active', 'toastError'])
const { toastError } = props
const { updateSite, deleteSite: deleteSiteRequest, importSites } = useSiteMutations()
const { selftest, selftestRunning, runSelftest } = useSiteSelftest(() => props.active)
const actions = usePendingActions('site-action')
const pendingSites = computed(() => new Map(actions.value.map(action => [action.id, action.changes])))
const groupsById = computed(() => new Map((props.sitesData?.groups || []).map(group => [group.id, group])))
const displayedSites = computed(() => (props.sitesData?.sites || []).map(site => ({
  ...site,
  ...pendingSites.value.get(site.id),
  health: selftest.value?.sites?.[site.id],
})))
const importing = importSites.isPending
const importResult = ref(null)
const deleting = ref(new Set())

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
      showToast({ type: 'fail', message: t('sites.importNoYaml') })
    } else if (!succeeded) {
      showToast({ type: 'fail', message: translateServerMessage(failed[0].error) })
    } else if (failed.length) {
      showToast(t('sites.importPartial', { ok: succeeded, fail: failed.length }))
    } else {
      showToast({ type: 'success', message: t('sites.importSuccess', { count: succeeded }) })
    }
  } catch (e) { toastError(e) }
}

function toggleSite(site, enabled) {
  return saveSite(site.id, { enabled })
}

async function updatePriority(site, event) {
  const input = event.target
  const priority = Number(input.value) || 50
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

async function deleteSite(site) {
  if (pendingSites.value.has(site.id) || deleting.value.has(site.id)) return
  deleting.value.add(site.id)
  try {
    await showConfirmDialog({ title: t('sites.deleteSite'), message: site.name })
    await deleteSiteRequest({ id: site.id })
    showSuccessToast(t('sites.deleted'))
  } catch (e) { if (e !== 'cancel') toastError(e) } finally { deleting.value.delete(site.id) }
}

defineExpose({ importSitePack })
</script>
