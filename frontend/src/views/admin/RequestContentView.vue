<template>
  <AppLayout>
    <div class="space-y-5">
      <section class="card space-y-4 p-5" data-testid="recording-settings">
        <p class="text-sm text-gray-600 dark:text-gray-300">{{ t('requestContent.scope') }}</p>
        <p class="text-xs text-gray-500 dark:text-gray-400">{{ t('requestContent.privacy') }}</p>
        <form class="space-y-4" @submit.prevent="saveSettings">
          <label class="flex items-center gap-2 text-sm font-medium">
            <input v-model="settings.enabled" type="checkbox" data-testid="recording-enabled" :disabled="!healthLoaded || saving" />
            {{ t('requestContent.enabled') }}
          </label>
          <div class="grid gap-4 md:grid-cols-2">
            <label class="space-y-1 text-sm">
              <span>{{ t('requestContent.retention') }}</span>
              <input v-model.number="settings.retention_days" type="number" min="0" max="36500" step="1" class="input w-full" data-testid="recording-retention" />
              <span class="block text-xs text-gray-500">{{ t('requestContent.retentionHint') }}</span>
            </label>
            <label class="space-y-1 text-sm">
              <span>{{ t('requestContent.maxBody') }}</span>
              <input v-model.number="maxBodyMiB" type="number" min="0" step="1" class="input w-full" data-testid="recording-max-body" />
              <span class="block text-xs text-gray-500">{{ t('requestContent.maxBodyHint') }}</span>
            </label>
          </div>
          <label v-if="requiresConfirmation" class="flex items-start gap-2 text-xs text-amber-700 dark:text-amber-300">
            <input v-model="confirmed" type="checkbox" data-testid="recording-confirm" />
            {{ t('requestContent.confirmation') }}
          </label>
          <button class="btn btn-primary" type="submit" :disabled="saving || !healthLoaded || (requiresConfirmation && !confirmed)" data-testid="recording-save">
            {{ t('requestContent.save') }}
          </button>
        </form>
        <div v-if="health" class="flex flex-wrap gap-4 text-xs text-gray-500">
          <span v-if="!health.settings.enabled" class="text-amber-600">{{ t('requestContent.disabled') }}</span>
          <span>{{ t('requestContent.active') }}: {{ health.active }}</span>
          <span>{{ t('requestContent.pending') }}: {{ health.pending }}</span>
          <span>{{ t('requestContent.stored') }}: {{ health.saved_since_start }}</span>
          <span>{{ t('requestContent.failures') }}: {{ health.capture_failures_since_start }}</span>
        </div>
        <div v-if="health?.last_error" role="alert" class="rounded-lg bg-amber-50 p-3 text-xs text-amber-800 dark:bg-amber-900/20 dark:text-amber-300">
          {{ t('requestContent.storageError') }}: {{ health.last_error }}
          <span v-if="health.last_error_at"> · {{ formatDateTime(health.last_error_at) }}</span>
        </div>
        <div v-if="health?.pending_records?.length" class="text-xs text-gray-500">
          <p>{{ t('requestContent.pendingHint') }}</p>
          <p v-for="record in health.pending_records" :key="record.id" class="break-all font-mono">{{ record.request_id || record.id }} · {{ record.capture_error || record.capture_state }}</p>
        </div>
      </section>

      <section class="card overflow-hidden">
        <form class="flex flex-wrap gap-2 border-b border-gray-200 p-4 dark:border-dark-700" @submit.prevent="search">
          <input v-model="filters.request_id" class="input min-w-48 flex-1" :placeholder="t('requestContent.requestId')" :aria-label="t('requestContent.requestId')" />
          <input v-model="filters.platform" class="input w-32" :placeholder="t('requestContent.platform')" :aria-label="t('requestContent.platform')" />
          <input v-model="filters.model" class="input min-w-36 flex-1" :placeholder="t('requestContent.model')" :aria-label="t('requestContent.model')" />
          <input v-model="filters.api_key_id" class="input w-32" type="number" min="1" :placeholder="t('requestContent.apiKeyId')" :aria-label="t('requestContent.apiKeyId')" />
          <input v-model="filters.account_id" class="input w-32" type="number" min="1" :placeholder="t('requestContent.accountId')" :aria-label="t('requestContent.accountId')" />
          <select v-model="filters.outcome" class="input w-40" :aria-label="t('requestContent.result')">
            <option value="">{{ t('requestContent.allOutcomes') }}</option>
            <option v-for="outcome in outcomes" :key="outcome" :value="outcome">{{ t(`requestContent.outcome.${outcome}`) }}</option>
          </select>
          <button class="btn btn-primary" type="submit" :disabled="loading">{{ t('requestContent.query') }}</button>
          <button class="btn btn-secondary" type="button" @click="resetFilters">{{ t('requestContent.reset') }}</button>
          <button class="btn btn-secondary" type="button" :disabled="loading" @click="refresh">{{ t('requestContent.refresh') }}</button>
        </form>
        <div class="overflow-x-auto">
          <table class="w-full text-left text-xs">
            <thead class="bg-gray-50 text-gray-500 dark:bg-dark-800"><tr>
              <th v-for="label in ['time', 'requestId', 'platform', 'model', 'endpoint', 'result', 'storage', 'bytes']" :key="label" class="whitespace-nowrap p-3">{{ t(`requestContent.${label}`) }}</th>
              <th class="p-3"></th>
            </tr></thead>
            <tbody>
              <tr v-for="record in records" :key="record.id" class="border-t border-gray-100 dark:border-dark-700" data-testid="content-record">
                <td class="whitespace-nowrap p-3">{{ formatDateTime(record.created_at) }}</td>
                <td class="max-w-56 break-all p-3 font-mono">{{ record.request_id || record.id }}</td>
                <td class="p-3">{{ record.platform || '-' }}</td><td class="p-3">{{ record.model || '-' }}</td>
                <td class="max-w-64 break-all p-3">{{ record.method }} {{ record.path }}<span class="block text-gray-400">{{ record.protocol }}</span></td>
                <td class="p-3">{{ t(`requestContent.outcome.${record.outcome}`) }}<span class="block text-gray-400">{{ record.status_code }}</span></td>
                <td class="p-3" :class="record.capture_state !== 'saved' ? 'text-amber-600' : ''">{{ t(`requestContent.state.${record.capture_state}`) }}</td>
                <td class="whitespace-nowrap p-3 tabular-nums">{{ record.input.bytes.toLocaleString() }}/{{ record.output.bytes.toLocaleString() }}</td>
                <td class="whitespace-nowrap p-3"><button class="btn btn-secondary" type="button" data-testid="content-open" @click="openDetail(record)">{{ t('requestContent.detail') }}</button></td>
              </tr>
              <tr v-if="!records.length"><td colspan="9" class="p-8 text-center text-gray-500">{{ loading ? t('requestContent.loading') : t('requestContent.empty') }}</td></tr>
            </tbody>
          </table>
        </div>
        <div class="flex items-center justify-between border-t border-gray-100 p-4 text-xs dark:border-dark-700">
          <span>{{ page }} · {{ total.toLocaleString() }}</span>
          <div class="flex gap-2"><button class="btn btn-secondary" :disabled="loading || page <= 1" @click="changePage(page - 1)">{{ t('requestContent.previous') }}</button><button class="btn btn-secondary" :disabled="loading || page * pageSize >= total" @click="changePage(page + 1)">{{ t('requestContent.next') }}</button></div>
        </div>
      </section>
    </div>

    <div v-if="detailOpen" class="fixed inset-0 z-50 flex items-center justify-center bg-black/50 p-3" @click.self="closeDetail">
      <section role="dialog" aria-modal="true" :aria-label="t('requestContent.title')" class="flex max-h-[90vh] w-full max-w-6xl flex-col rounded-xl bg-white p-5 shadow-xl dark:bg-dark-800">
        <div class="mb-3 flex items-center justify-between gap-4"><h2 class="break-all text-sm font-semibold">{{ selected?.request_id || selected?.id }}</h2><button class="btn btn-secondary" type="button" @click="closeDetail">{{ t('requestContent.close') }}</button></div>
        <p v-if="detailLoading" class="py-8 text-center">{{ t('requestContent.loading') }}</p>
        <template v-else-if="detail">
          <p v-if="detail.record.capture_state !== 'saved'" role="alert" class="mb-3 text-xs text-amber-600" data-testid="content-partial">{{ t('requestContent.partial') }} {{ detail.record.capture_error }}</p>
          <p v-if="detail.record.input.truncated || detail.record.output.truncated" class="mb-3 text-xs text-amber-600">{{ t('requestContent.truncated') }}</p>
          <p v-if="detail.input_preview_truncated || detail.output_preview_truncated" class="mb-3 text-xs text-gray-500" data-testid="content-preview-cut">{{ t('requestContent.previewCut') }}</p>
          <div class="mb-3 flex flex-wrap gap-2">
            <button v-for="tab in detailTabs" :key="tab" class="btn" :class="activeDetailTab === tab ? 'btn-primary' : 'btn-secondary'" type="button" @click="activeDetailTab = tab">{{ t(`requestContent.${tab}`) }}</button>
            <button class="btn btn-secondary ml-auto" type="button" :disabled="downloading" @click="download('input')">{{ t('requestContent.downloadInput') }}</button>
            <button class="btn btn-secondary" type="button" :disabled="downloading" @click="download('output')">{{ t('requestContent.downloadOutput') }}</button>
          </div>
          <pre class="min-h-32 overflow-auto whitespace-pre-wrap break-words rounded-lg bg-gray-50 p-4 font-mono text-xs text-gray-700 dark:bg-dark-900 dark:text-gray-200" data-testid="content-body">{{ displayedBody }}</pre>
        </template>
      </section>
    </div>
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref } from 'vue'
import { useRoute } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { saveAs } from 'file-saver'
import AppLayout from '@/components/layout/AppLayout.vue'
import { useAppStore } from '@/stores/app'
import { formatDateTime } from '@/utils/format'
import { requestContentAPI, type ContentPreview, type ContentRecord, type RecordingHealth, type RecordingSettings } from '@/api/admin/requestContent'

const { t } = useI18n()
const route = useRoute()
const app = useAppStore()
const health = ref<RecordingHealth | null>(null)
const healthLoaded = ref(false)
const settings = reactive<RecordingSettings>({ enabled: false, retention_days: 0, max_body_bytes: 0 })
const maxBodyMiB = ref(0)
const saving = ref(false)
const confirmed = ref(false)
const records = ref<ContentRecord[]>([])
const loading = ref(false)
const page = ref(1)
const pageSize = 20
const total = ref(0)
const filters = reactive({ request_id: String(route.query.request_id ?? ''), platform: '', model: '', api_key_id: String(route.query.api_key_id ?? ''), account_id: '', outcome: '' })
const outcomes = ['success', 'failed', 'canceled', 'interrupted', 'incomplete', 'closed'] as const
const detailOpen = ref(false)
const detailLoading = ref(false)
const selected = ref<ContentRecord | null>(null)
const detail = ref<ContentPreview | null>(null)
const activeDetailTab = ref<'answer' | 'input' | 'output'>('answer')
const detailTabs = ['answer', 'input', 'output'] as const
const downloading = ref(false)
let listToken = 0
let detailToken = 0

const requiresConfirmation = computed(() => settings.enabled && !health.value?.settings.enabled || settings.retention_days > 0 && (!health.value?.settings.retention_days || settings.retention_days < health.value.settings.retention_days))
const displayedBody = computed(() => {
  if (!detail.value) return ''
  if (activeDetailTab.value === 'answer') return detail.value.output_text || t('requestContent.noText')
  const body = detail.value[activeDetailTab.value]
  try { return JSON.stringify(JSON.parse(body), null, 2) } catch { return body }
})

async function loadHealth() {
  try {
    health.value = await requestContentAPI.health()
    Object.assign(settings, health.value.settings)
    maxBodyMiB.value = settings.max_body_bytes / (1024 * 1024)
    healthLoaded.value = true
  } catch { app.showError(t('requestContent.failed')) }
}

async function loadRecords() {
  const token = ++listToken
  loading.value = true
  try {
    const result = await requestContentAPI.list({ page: page.value, page_size: pageSize, request_id: filters.request_id || undefined, platform: filters.platform || undefined, model: filters.model || undefined, outcome: filters.outcome || undefined, api_key_id: filters.api_key_id ? Number(filters.api_key_id) : undefined, account_id: filters.account_id ? Number(filters.account_id) : undefined })
    if (token === listToken) { records.value = result.items; total.value = result.total }
  } catch { if (token === listToken) app.showError(t('requestContent.failed')) }
  finally { if (token === listToken) loading.value = false }
}

async function saveSettings() {
  if (requiresConfirmation.value && !confirmed.value) return
  if (!Number.isSafeInteger(settings.retention_days) || settings.retention_days < 0 || !Number.isSafeInteger(maxBodyMiB.value) || maxBodyMiB.value < 0 || !Number.isSafeInteger(maxBodyMiB.value * 1024 * 1024)) {
    app.showError(t('requestContent.failed'))
    return
  }
  saving.value = true
  try {
    health.value = await requestContentAPI.update({ ...settings, max_body_bytes: maxBodyMiB.value * 1024 * 1024 }, confirmed.value)
    Object.assign(settings, health.value.settings)
    confirmed.value = false
    app.showSuccess(t('requestContent.saved'))
  } catch { app.showError(t('requestContent.failed')) }
  finally { saving.value = false }
}

function search() { page.value = 1; void loadRecords() }
function resetFilters() { Object.assign(filters, { request_id: '', platform: '', model: '', api_key_id: '', account_id: '', outcome: '' }); search() }
function changePage(value: number) { page.value = value; void loadRecords() }
async function refresh() { await Promise.all([loadHealth(), loadRecords()]) }

async function openDetail(record: ContentRecord) {
  const token = ++detailToken
  selected.value = record; detail.value = null; detailOpen.value = true; detailLoading.value = true; activeDetailTab.value = 'answer'
  try { const result = await requestContentAPI.detail(record.id); if (token === detailToken) detail.value = result }
  catch { if (token === detailToken) app.showError(t('requestContent.failed')) }
  finally { if (token === detailToken) detailLoading.value = false }
}
function closeDetail() { detailToken++; detailOpen.value = false; selected.value = null; detail.value = null }
async function download(direction: 'input' | 'output') {
  if (!detail.value) return
  const record = detail.value.record
  downloading.value = true
  try { const body = await requestContentAPI.body(record.id, direction); saveAs(body, `request-${record.id}-${direction}.txt`) }
  catch { app.showError(t('requestContent.failed')) }
  finally { downloading.value = false }
}
onMounted(refresh)
</script>
