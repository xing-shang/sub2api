<template>
  <div class="space-y-4 rounded-lg border border-cyan-200 p-4 dark:border-cyan-800">
    <div>
      <h3 class="text-base font-semibold text-gray-900 dark:text-white">WorkBuddy账号</h3>
      <p class="mt-1 text-sm text-gray-500 dark:text-gray-400">
        浏览器登录后自动创建账号，不需要复制回调地址。也可以用API Key接入。
      </p>
    </div>
    <div>
      <label class="input-label" for="workbuddy-site">版本</label>
      <select id="workbuddy-site" v-model="site" class="input">
        <option value="cn">WorkBuddy（国内版）</option>
        <option value="ai">WorkBuddy AI（国际版）</option>
      </select>
    </div>
    <div v-if="!authSession" class="flex flex-wrap gap-3">
      <button type="button" class="btn btn-primary" :disabled="loading" @click="start">
        {{ loading ? '正在生成登录链接…' : '打开登录页并创建账号' }}
      </button>
      <button type="button" class="btn btn-secondary" :disabled="loading" @click="showAPIKey = !showAPIKey">
        使用API Key
      </button>
    </div>
    <div v-if="authSession" class="space-y-3">
      <a :href="authSession.auth_url" target="_blank" rel="noreferrer" class="text-sm text-primary-600 underline">
        打开WorkBuddy授权页面
      </a>
      <p class="text-sm text-gray-600 dark:text-gray-300">{{ statusText }}</p>
    </div>
    <form v-if="showAPIKey" class="space-y-3" @submit.prevent="createWithAPIKey">
      <input v-model="accountName" class="input" placeholder="账号名称" />
      <input v-model="apiKey" class="input" type="password" autocomplete="off" placeholder="WorkBuddy API Key" />
      <button type="submit" class="btn btn-primary" :disabled="loading || !apiKey.trim()">创建API Key账号</button>
    </form>
    <p v-if="error" class="text-sm text-red-600 dark:text-red-400">{{ error }}</p>
  </div>
</template>

<script setup lang="ts">
import { onBeforeUnmount, ref } from 'vue'
import { adminAPI } from '@/api/admin'

const emit = defineEmits<{ created: [] }>()
const site = ref<'cn' | 'ai'>('cn')
const authSession = ref<{ id: string; auth_url: string } | null>(null)
const loading = ref(false)
const error = ref('')
const statusText = ref('')
const showAPIKey = ref(false)
const accountName = ref('')
const apiKey = ref('')
let timer: ReturnType<typeof setTimeout> | undefined

async function start() {
  loading.value = true
  error.value = ''
  try {
    const session = await adminAPI.workbuddy.startSignIn(site.value)
    authSession.value = session
    statusText.value = '等待你在浏览器中完成登录…'
    window.open(session.auth_url, '_blank', 'noopener,noreferrer')
    poll(session.id)
  } catch (cause: any) {
    error.value = cause.response?.data?.message || cause.message || '无法生成登录链接'
  } finally {
    loading.value = false
  }
}

function poll(id: string) {
  clearTimeout(timer)
  timer = setTimeout(async () => {
    try {
      const result = await adminAPI.workbuddy.signInStatus(id)
      if (result.status === 'complete') {
        statusText.value = `账号已创建（ID：${result.account_id}）`
        authSession.value = null
        emit('created')
        return
      }
      if (result.status === 'expired') {
        error.value = '登录已过期，请重新生成登录链接'
        authSession.value = null
        return
      }
      if (result.message) statusText.value = result.message
      poll(id)
    } catch (cause: any) {
      error.value = cause.response?.data?.message || cause.message || '无法读取授权状态'
    }
  }, 2000)
}

async function createWithAPIKey() {
  loading.value = true
  error.value = ''
  try {
    await adminAPI.accounts.create({
      name: accountName.value.trim() || (site.value === 'cn' ? 'WorkBuddy' : 'WorkBuddy AI'),
      platform: 'workbuddy',
      type: 'apikey',
      credentials: {
        api_key: apiKey.value.trim(),
        site: site.value,
        base_url: site.value === 'cn' ? 'https://copilot.tencent.com' : 'https://www.workbuddy.ai',
        api_protocol: 'chat_completions'
      },
      concurrency: 1,
      priority: 1,
      rate_multiplier: 1,
      group_ids: []
    })
    apiKey.value = ''
    emit('created')
  } catch (cause: any) {
    error.value = cause.response?.data?.message || cause.message || '账号创建失败'
  } finally {
    loading.value = false
  }
}

onBeforeUnmount(() => clearTimeout(timer))
</script>
