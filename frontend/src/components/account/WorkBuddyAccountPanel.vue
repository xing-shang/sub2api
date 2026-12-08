<template>
  <div class="space-y-4 rounded-lg border border-cyan-200 p-4 dark:border-cyan-800">
    <div>
      <h3 class="text-base font-semibold text-gray-900 dark:text-white">WorkBuddy账号</h3>
      <p class="mt-1 text-sm text-gray-500 dark:text-gray-400">
        在WorkBuddy官方页面自行登录，完成后自动创建账号，无需复制回调地址。
      </p>
    </div>
    <div>
      <label class="input-label" for="workbuddy-site">版本</label>
      <select id="workbuddy-site" v-model="site" class="input" :disabled="loading || !!authSession || created">
        <option value="cn">WorkBuddy（国内版）</option>
        <option value="ai">WorkBuddy AI（国际版）</option>
      </select>
    </div>
    <div v-if="!authSession && !created" class="flex flex-wrap gap-3">
      <button type="button" class="btn btn-primary" :disabled="loading" @click="start">
        {{ loading ? '正在生成登录链接…' : '打开登录页并创建账号' }}
      </button>
      <button type="button" class="btn btn-secondary" :disabled="loading" @click="showAPIKey = !showAPIKey">
        {{ showAPIKey ? '收起API Key' : '使用API Key' }}
      </button>
    </div>
    <div v-if="authSession" class="space-y-3">
      <a :href="authSession.auth_url" target="_blank" rel="noopener noreferrer" class="text-sm text-primary-600 underline">
        打开WorkBuddy授权页面
      </a>
      <p class="text-sm text-gray-600 dark:text-gray-300">{{ statusText }}</p>
    </div>
    <form v-if="showAPIKey && !authSession && !created" class="space-y-3" @submit.prevent="createWithAPIKey">
      <label class="input-label" for="workbuddy-api-key">WorkBuddy API Key</label>
      <input id="workbuddy-api-key" v-model="apiKey" class="input" type="password" autocomplete="off" placeholder="WorkBuddy API Key" :disabled="loading" />
      <button type="submit" class="btn btn-primary" :disabled="loading || !apiKey.trim()">创建API Key账号</button>
    </form>
    <p v-if="created" class="text-sm text-green-700 dark:text-green-400">{{ statusText }}</p>
    <p v-if="error" role="alert" class="text-sm text-red-600 dark:text-red-400">{{ error }}</p>
  </div>
</template>

<script setup lang="ts">
import { onBeforeUnmount, ref } from 'vue'
import type { CreateAccountRequest } from '@/types'
import { adminAPI } from '@/api/admin'

const props = withDefaults(defineProps<{
  name?: string
  notes?: string
  proxyId?: number | null
  groupIds?: number[]
  concurrency?: number
  priority?: number
  rateMultiplier?: number
  expiresAt?: number | null
}>(), {
  name: '', notes: '', proxyId: null, groupIds: () => [], concurrency: 1,
  priority: 1, rateMultiplier: 1, expiresAt: null
})

const emit = defineEmits<{ created: [accountId: number] }>()
const site = ref<'cn' | 'ai'>('cn')
const authSession = ref<{ id: string; auth_url: string } | null>(null)
const loading = ref(false)
const created = ref(false)
const error = ref('')
const statusText = ref('')
const showAPIKey = ref(false)
const apiKey = ref('')
let timer: ReturnType<typeof setTimeout> | undefined
let active = true
let controller: AbortController | undefined

function createAccountPayload(type: 'oauth' | 'apikey', credentials: Record<string, unknown> = {}): CreateAccountRequest {
  return {
    name: props.name.trim() || (type === 'apikey' ? (site.value === 'cn' ? 'WorkBuddy' : 'WorkBuddy AI') : ''),
    notes: props.notes,
    platform: 'workbuddy',
    type,
    credentials,
    proxy_id: props.proxyId,
    concurrency: Math.max(1, props.concurrency),
    priority: props.priority,
    rate_multiplier: props.rateMultiplier,
    group_ids: [...props.groupIds],
    expires_at: props.expiresAt
  }
}

async function start() {
  if (!active || loading.value || authSession.value || created.value) return
  loading.value = true
  error.value = ''
  statusText.value = ''
  showAPIKey.value = false
  controller = new AbortController()
  try {
    const session = await adminAPI.workbuddy.startSignIn(site.value, createAccountPayload('oauth'), { signal: controller.signal })
    if (!active) return
    authSession.value = session
    statusText.value = '等待你在浏览器中完成登录并选择账号…'
    window.open(session.auth_url, '_blank', 'noopener,noreferrer')
    poll(session.id)
  } catch (cause: any) {
    if (active) error.value = cause.response?.data?.message || cause.message || '无法生成登录链接'
  } finally {
    if (active) loading.value = false
  }
}

function stopPending(message: string) {
  clearTimeout(timer)
  authSession.value = null
  statusText.value = ''
  error.value = message
}

function complete(accountId?: number) {
  if (!active || created.value) return
  clearTimeout(timer)
  authSession.value = null
  showAPIKey.value = false
  apiKey.value = ''
  created.value = true
  statusText.value = `账号已创建${accountId ? `（ID：${accountId}）` : ''}`
  emit('created', accountId || 0)
}

function poll(id: string) {
  if (!active || authSession.value?.id !== id || created.value) return
  clearTimeout(timer)
  timer = setTimeout(async () => {
    try {
      const result = await adminAPI.workbuddy.signInStatus(id, { signal: controller?.signal })
      if (!active || authSession.value?.id !== id) return
      if (result.status === 'complete') { complete(result.account_id); return }
      if (result.status === 'expired') { stopPending('登录已过期，请重新生成登录链接'); return }
      if (result.status === 'failed') { stopPending(result.message || '登录失败，请重新登录'); return }
      if (result.message) statusText.value = result.message
    } catch (cause: any) {
      if (!active || authSession.value?.id !== id) return
      if (cause.response?.status === 410) { stopPending('登录已过期，请重新生成登录链接'); return }
      if (cause.response?.status === 404) { stopPending('登录会话已失效，请重新生成登录链接'); return }
      if (cause.response?.status === 401 || cause.response?.status === 403) { stopPending('sub2api登录状态已失效，请重新登录sub2api'); return }
      statusText.value = '暂时无法读取登录状态，正在重试…'
    }
    poll(id)
  }, 2000)
}

async function createWithAPIKey() {
  if (!active || loading.value || created.value || authSession.value || !apiKey.value.trim()) return
  loading.value = true
  error.value = ''
  controller = new AbortController()
  try {
    const account = await adminAPI.accounts.create(createAccountPayload('apikey', {
      api_key: apiKey.value.trim(),
      site: site.value,
      base_url: site.value === 'cn' ? 'https://copilot.tencent.com' : 'https://www.workbuddy.ai',
      api_protocol: 'chat_completions'
    }))
    complete(account.id)
  } catch (cause: any) {
    if (active) error.value = cause.response?.data?.message || cause.message || '账号创建失败'
  } finally {
    if (active) loading.value = false
  }
}

onBeforeUnmount(() => {
  active = false
  clearTimeout(timer)
  controller?.abort()
})
</script>
