<template>
  <div class="min-w-0 max-w-full space-y-1.5 text-xs" data-testid="workbuddy-usage-cell">
    <div v-if="loading && !data && !failureMessage" class="space-y-1.5">
      <div class="h-3 w-24 animate-pulse rounded bg-gray-200 dark:bg-gray-700"></div>
      <div class="h-3 w-36 animate-pulse rounded bg-gray-200 dark:bg-gray-700"></div>
    </div>

    <div v-if="failureMessage" role="alert" class="text-amber-700 dark:text-amber-300">
      <div>{{ failureMessage }}</div>
      <div v-if="failureDetail" class="break-words text-[10px]">{{ failureDetail }}</div>
    </div>

    <template v-if="data">
      <div v-if="data.plan" class="font-medium text-gray-700 dark:text-gray-200" data-testid="workbuddy-plan">
        {{ data.plan }}
      </div>
      <div
        v-if="data.partial"
        role="status"
        class="text-[10px] text-amber-700 dark:text-amber-300"
        data-testid="workbuddy-partial"
      >
        {{ t('admin.accounts.workbuddyUsage.partial') }}
      </div>

      <div
        v-for="(window, index) in creditWindows"
        :key="`${window.kind}-${index}`"
        class="space-y-0.5 text-gray-600 dark:text-gray-300"
        :data-testid="`workbuddy-window-${window.kind}`"
      >
        <div class="flex flex-wrap items-center gap-x-1.5">
          <span class="font-medium">{{ windowLabels[window.kind] }}</span>
          <span v-if="window.kind === 'prepaid'" class="tabular-nums">
            {{ formatCredits(window.remaining) }}
          </span>
          <span v-else class="tabular-nums">
            {{ t('admin.accounts.workbuddyUsage.usedAndLimit', {
              used: formatCredits(window.used),
              limit: formatCredits(window.limit)
            }) }}
          </span>
        </div>
        <div v-if="window.kind !== 'prepaid'" class="tabular-nums text-[10px]">
          {{ t('admin.accounts.workbuddyUsage.remaining', { credits: formatCredits(window.remaining) }) }}
        </div>
        <div v-else-if="isKnownNumber(window.limit)" class="tabular-nums text-[10px]">
          {{ t('admin.accounts.workbuddyUsage.usedAndLimit', {
            used: formatCredits(window.used),
            limit: formatCredits(window.limit)
          }) }}
        </div>
        <UsageProgressBar
          v-if="isKnownNumber(window.utilization) && (window.kind !== 'prepaid' || isKnownNumber(window.limit))"
          :label="t('admin.accounts.workbuddyUsage.utilization')"
          :utilization="window.utilization"
          :color="window.kind === 'extra' ? 'emerald' : window.kind === 'prepaid' ? 'amber' : 'indigo'"
          :precise-percent="true"
        />
        <div v-if="window.resets_at" class="text-[10px] text-gray-500 dark:text-gray-400" data-testid="workbuddy-reset">
          {{ t('admin.accounts.workbuddyUsage.resetsAt') }}
          <time :datetime="window.resets_at">{{ formatTimestamp(window.resets_at) }}</time>
        </div>
        <div
          v-if="window.expires_at || isKnownNumber(window.expiring_credits)"
          class="text-[10px] text-gray-500 dark:text-gray-400"
          data-testid="workbuddy-expiry"
        >
          {{ t('admin.accounts.workbuddyUsage.expiringCredits', { credits: formatCredits(window.expiring_credits) }) }}
          <time v-if="window.expires_at" :datetime="window.expires_at">{{ formatTimestamp(window.expires_at) }}</time>
          <span v-else>{{ t('admin.accounts.workbuddyUsage.unknown') }}</span>
        </div>
        <div
          v-if="isKnownNumber(window.outlasts)"
          class="tabular-nums text-[10px] text-gray-500 dark:text-gray-400"
          data-testid="workbuddy-outlasts"
        >
          {{ t('admin.accounts.workbuddyUsage.outlasts', { credits: formatCredits(window.outlasts) }) }}
        </div>
      </div>
      <div v-if="usage?.updated_at" class="text-[10px] text-gray-500 dark:text-gray-400" data-testid="workbuddy-updated-at">
        {{ t('admin.accounts.workbuddyUsage.updatedAt') }}
        <time :datetime="usage.updated_at">{{ formatTimestamp(usage.updated_at) }}</time>
      </div>
    </template>
    <div v-else-if="!loading && !failureMessage" class="text-gray-400">-</div>

    <button
      type="button"
      class="inline-flex items-center gap-0.5 rounded px-1.5 py-0.5 text-[10px] font-medium text-blue-600 transition-colors hover:bg-blue-50 disabled:cursor-not-allowed disabled:opacity-50 dark:text-blue-400 dark:hover:bg-blue-900/30"
      :disabled="loading || refreshing"
      data-testid="workbuddy-usage-refresh"
      @click="emit('refresh')"
    >
      <svg
        class="h-2.5 w-2.5"
        :class="{ 'animate-spin': loading || refreshing }"
        fill="none"
        stroke="currentColor"
        viewBox="0 0 24 24"
      >
        <path
          stroke-linecap="round"
          stroke-linejoin="round"
          stroke-width="2"
          d="M4 4v5h.582m15.356 2A8.001 8.001 0 004.582 9m0 0H9m11 11v-5h-.581m0 0a8.003 8.003 0 01-15.357-2m15.357 2H15"
        />
      </svg>
      {{ t('admin.accounts.usageWindow.activeQuery') }}
    </button>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { AccountUsageInfo, WorkBuddyCreditWindow } from '@/types'
import { getLocale } from '@/i18n'
import { formatDateTime } from '@/utils/format'
import UsageProgressBar from './UsageProgressBar.vue'

const props = withDefaults(defineProps<{
  usage?: AccountUsageInfo | null
  error?: string | null
  loading?: boolean
  refreshing?: boolean
}>(), {
  usage: null,
  error: null,
  loading: false,
  refreshing: false
})

const emit = defineEmits<{ refresh: [] }>()
const { t } = useI18n()
const data = computed(() => props.usage?.workbuddy_usage)
const windowOrder: Record<WorkBuddyCreditWindow['kind'], number> = { total: 0, plan: 1, extra: 2, prepaid: 3 }
const creditWindows = computed(() => [...(data.value?.windows ?? [])].sort(
  (left, right) => windowOrder[left.kind] - windowOrder[right.kind]
))
const windowLabels = computed(() => ({
  total: t('admin.accounts.workbuddyUsage.total'),
  plan: t('admin.accounts.workbuddyUsage.plan'),
  extra: t('admin.accounts.workbuddyUsage.extra'),
  prepaid: t('admin.accounts.workbuddyUsage.prepaid')
}))

const failureMessage = computed(() => {
  if (props.usage?.error_code === 'quota_unknown') return t('admin.accounts.workbuddyUsage.quotaUnknown')
  if (props.error || props.usage?.error) return props.error || props.usage?.error
  return props.usage?.error_code ? t('admin.accounts.usageError') : ''
})
const failureDetail = computed(() => props.usage?.error_code === 'quota_unknown'
  ? props.usage.error || props.error
  : null
)

function isKnownNumber(value: unknown): value is number {
  return typeof value === 'number' && Number.isFinite(value)
}

function formatCredits(value: number | undefined): string {
  return isKnownNumber(value)
    ? value.toLocaleString(getLocale(), { maximumFractionDigits: 8 })
    : t('admin.accounts.workbuddyUsage.unknown')
}

function formatTimestamp(value: string): string {
  return formatDateTime(value) || t('admin.accounts.workbuddyUsage.unknown')
}
</script>
