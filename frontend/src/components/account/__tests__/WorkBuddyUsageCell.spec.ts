import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import type { Account, AccountUsageInfo, WorkBuddyCreditWindow } from '@/types'
import enAccounts from '@/i18n/locales/en/admin/accounts'
import zhAccounts from '@/i18n/locales/zh/admin/accounts'
import { i18n } from '@/i18n'
import AccountUsageCell from '../AccountUsageCell.vue'
import WorkBuddyUsageCell from '../WorkBuddyUsageCell.vue'
import UsageProgressBar from '../UsageProgressBar.vue'

const { getUsage } = vi.hoisted(() => ({ getUsage: vi.fn() }))

vi.mock('@/api/admin', () => ({ adminAPI: { accounts: { getUsage } } }))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({ t: (key: string, params?: Record<string, unknown>) => lookup(key, params) })
  }
})

const wrappers: VueWrapper[] = []
const initialLocale = i18n.global.locale.value

function lookup(key: string, params?: Record<string, unknown>): string {
  const accounts = i18n.global.locale.value === 'zh' ? zhAccounts : enAccounts
  let message: unknown = { admin: accounts }
  for (const segment of key.split('.')) {
    if (!message || typeof message !== 'object') return key
    message = (message as Record<string, unknown>)[segment]
  }
  return typeof message === 'string'
    ? message.replace(/\{(\w+)\}/g, (token, name) => String(params?.[name] ?? token))
    : key
}

function makeUsage(windows: WorkBuddyCreditWindow[] = [], overrides: Partial<AccountUsageInfo> = {}): AccountUsageInfo {
  return {
    updated_at: '2026-12-01T00:00:00Z',
    five_hour: null,
    seven_day: null,
    seven_day_sonnet: null,
    workbuddy_usage: { plan: 'Test plan', windows },
    ...overrides
  }
}

function makeAccount(id: number, type: Account['type'] = 'oauth', credentials: Record<string, unknown> = {}): Account {
  return {
    id,
    name: 'WorkBuddy account',
    platform: 'workbuddy',
    type,
    updated_at: '2026-12-01T00:00:00Z',
    credentials: { site: 'cn', uid: 'test-user', enterprise_id: 'test-team', ...credentials }
  } as Account
}

function mountUsage(usage: AccountUsageInfo) {
  const wrapper = mount(WorkBuddyUsageCell, { props: { usage } })
  wrappers.push(wrapper)
  return wrapper
}

beforeEach(() => {
  getUsage.mockReset()
  i18n.global.locale.value = 'en'
})

afterEach(() => {
  for (const wrapper of wrappers.splice(0)) wrapper.unmount()
  i18n.global.locale.value = initialLocale
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

describe('WorkBuddyUsageCell', () => {
  it.each(['en', 'zh'] as const)('renders %s official credits, reset and expiry without rounding away the balance', (locale) => {
    i18n.global.locale.value = locale
    const resetsAt = '2027-01-01T00:00:00+08:00'
    const expiresAt = '2026-12-20T09:00:00+08:00'
    const wrapper = mountUsage(makeUsage([
      { kind: 'extra', used: 2.12500085, limit: 70, remaining: 67.87499915, utilization: 3.0357155, expiring_credits: 4.87499915, expires_at: expiresAt, outlasts: 0 },
      { kind: 'plan', used: 0, limit: 50, remaining: 50, utilization: 0, resets_at: resetsAt },
      { kind: 'total', used: 2.12500085, limit: 120, remaining: 117.87499915, utilization: 1.77083404 }
    ]))

    expect(wrapper.get('[data-testid="workbuddy-plan"]').text()).toBe('Test plan')
    expect(wrapper.get('[data-testid="workbuddy-window-total"]').text()).toContain('2.12500085/120')
    expect(wrapper.get('[data-testid="workbuddy-window-total"]').text()).toContain('117.87499915')
    expect(wrapper.get('[data-testid="workbuddy-window-plan"]').text()).toContain('0/50')
    expect(wrapper.get('[data-testid="workbuddy-window-extra"]').text()).toContain('67.87499915')
    expect(wrapper.get('[data-testid="workbuddy-reset"] time').attributes('datetime')).toBe(resetsAt)
    expect(wrapper.get('[data-testid="workbuddy-expiry"] time').attributes('datetime')).toBe(expiresAt)
    expect(wrapper.get('[data-testid="workbuddy-expiry"]').text()).toContain('4.87499915')
    expect(wrapper.get('[data-testid="workbuddy-outlasts"]').text()).toContain('0')
    expect(wrapper.get('[data-testid="workbuddy-updated-at"] time').attributes('datetime')).toBe('2026-12-01T00:00:00Z')
    expect(wrapper.findAll('[data-testid^="workbuddy-window-"]').map(node => node.attributes('data-testid'))).toEqual([
      'workbuddy-window-total', 'workbuddy-window-plan', 'workbuddy-window-extra'
    ])
  })

  it('keeps prepaid zero separate from unknown without inventing a total or percentage', async () => {
    const wrapper = mountUsage(makeUsage([{ kind: 'prepaid', remaining: 0, utilization: 0 }]))
    expect(wrapper.get('[data-testid="workbuddy-window-prepaid"]').text()).toContain('Prepaid balance')
    expect(wrapper.get('[data-testid="workbuddy-window-prepaid"] .tabular-nums').text()).toBe('0')
    expect(wrapper.findComponent(UsageProgressBar).exists()).toBe(false)
    expect(wrapper.get('[data-testid="workbuddy-window-prepaid"]').text()).not.toContain('/')

    await wrapper.setProps({ usage: makeUsage([{ kind: 'prepaid' }]) })
    expect(wrapper.get('[data-testid="workbuddy-window-prepaid"] .tabular-nums').text()).toBe('Unknown')
    await wrapper.setProps({ usage: makeUsage([{ kind: 'total', used: 0, limit: 0, remaining: 0, utilization: 0, expiring_credits: 0, outlasts: 0 }]) })
    expect(wrapper.get('[data-testid="workbuddy-window-total"]').text()).toContain('Used 0/0')
    expect(wrapper.get('[data-testid="workbuddy-window-total"]').text()).toContain('Remaining 0')
    expect(wrapper.getComponent(UsageProgressBar).props('utilization')).toBe(0)
    expect(wrapper.get('[data-testid="workbuddy-expiry"]').text()).toContain('0 credits')
    expect(wrapper.get('[data-testid="workbuddy-outlasts"]').text()).toContain('0 credits')
  })

  it('does not fill missing credit amounts or utilization with zero', () => {
    const wrapper = mountUsage(makeUsage([{ kind: 'total' }]))
    expect(wrapper.get('[data-testid="workbuddy-window-total"]').text()).toContain('Used Unknown/Unknown')
    expect(wrapper.get('[data-testid="workbuddy-window-total"]').text()).toContain('Remaining Unknown')
    expect(wrapper.findComponent(UsageProgressBar).exists()).toBe(false)
  })

  it('keeps available partial data visible alongside an update warning', async () => {
    const usage = makeUsage([{ kind: 'plan', used: 0, limit: 50, remaining: 50 }], {
      workbuddy_usage: { plan: 'Partial plan', partial: true, windows: [{ kind: 'plan', used: 0, limit: 50, remaining: 50 }] },
      error: 'Extra credits could not be refreshed'
    })
    const wrapper = mountUsage(usage)
    expect(wrapper.get('[data-testid="workbuddy-partial"]').text()).toBe('Some data could not be refreshed')
    expect(wrapper.get('[data-testid="workbuddy-window-plan"]').text()).toContain('Used 0/50')
    expect(wrapper.get('[role="alert"]').text()).toContain(usage.error)
    await wrapper.setProps({ loading: true })
    expect(wrapper.get('[data-testid="workbuddy-window-plan"]').text()).toContain('Remaining 50')
    expect(wrapper.get('[data-testid="workbuddy-usage-refresh"]').attributes('disabled')).toBeDefined()
  })

  it.each([
    [{ error_code: 'quota_unknown', error: 'API Key accounts cannot query official credit quotas' }, 'Quota unknown', 'API Key accounts cannot query official credit quotas'],
    [{ error_code: 'quota_unknown' }, 'Quota unknown', ''],
    [{ error_code: 'network_error' }, 'Fetch Error', ''],
    [{ error: 'Official credits are temporarily unavailable' }, 'Official credits are temporarily unavailable', '']
  ])('shows usage failure without credit data (%o)', (errorFields, label, detail) => {
    const wrapper = mountUsage(makeUsage([], { workbuddy_usage: undefined, ...errorFields }))
    expect(wrapper.get('[role="alert"]').text()).toContain(label)
    if (detail) expect(wrapper.get('[role="alert"]').text()).toContain(detail)
    expect(wrapper.find('[data-testid^="workbuddy-window-"]').exists()).toBe(false)
  })
})

describe('AccountUsageCell WorkBuddy requests', () => {
  it.each(['oauth', 'apikey'] as const)('auto-loads %s usage and forces manual and active refreshes', async (type) => {
    const account = makeAccount(type === 'oauth' ? 98401 : 98402, type)
    getUsage.mockResolvedValue(type === 'apikey'
      ? makeUsage([], { workbuddy_usage: undefined, error_code: 'quota_unknown', error: 'API Key accounts cannot query official credit quotas' })
      : makeUsage([{ kind: 'prepaid', remaining: 0 }])
    )
    const wrapper = mount(AccountUsageCell, { props: { account, manualRefreshToken: 0 } })
    wrappers.push(wrapper)
    await flushPromises()
    expect(getUsage).toHaveBeenCalledTimes(1)
    expect(getUsage).toHaveBeenLastCalledWith(account.id)

    await wrapper.setProps({ manualRefreshToken: 1 })
    await flushPromises()
    expect(getUsage).toHaveBeenCalledTimes(2)
    expect(getUsage).toHaveBeenLastCalledWith(account.id, undefined, true)

    await wrapper.get('[data-testid="workbuddy-usage-refresh"]').trigger('click')
    await flushPromises()
    expect(getUsage).toHaveBeenCalledTimes(3)
    expect(getUsage).toHaveBeenLastCalledWith(account.id, 'active', true)
  })

  it('defers mobile WorkBuddy loading until the usage cell becomes visible', async () => {
    vi.spyOn(window, 'matchMedia').mockImplementation(() => ({
      matches: false, addEventListener: vi.fn(), removeEventListener: vi.fn()
    }) as unknown as MediaQueryList)
    let notifyVisibility!: IntersectionObserverCallback
    vi.stubGlobal('IntersectionObserver', class {
      constructor(callback: IntersectionObserverCallback) { notifyVisibility = callback }
      observe = vi.fn()
      disconnect = vi.fn()
    })
    getUsage.mockResolvedValue(makeUsage([{ kind: 'prepaid', remaining: 0 }]))
    const wrapper = mount(AccountUsageCell, { props: { account: makeAccount(98404) } })
    wrappers.push(wrapper)
    await flushPromises()
    expect(getUsage).not.toHaveBeenCalled()

    notifyVisibility([{ isIntersecting: true } as IntersectionObserverEntry], {} as IntersectionObserver)
    await flushPromises()
    expect(getUsage).toHaveBeenCalledTimes(1)
    expect(getUsage).toHaveBeenCalledWith(98404)
    expect(wrapper.get('[data-testid="workbuddy-window-prepaid"] .tabular-nums').text()).toBe('0')
  })

  it('asks the batch manager to refresh after an account identity changes and ignores old active replies', async () => {
    const account = makeAccount(98403)
    const requestBatchedUsage = vi.fn()
    const wrapper = mount(AccountUsageCell, {
      props: { account, requestBatchedUsage, batchedUsage: makeUsage([{ kind: 'total', used: 0, limit: 120, remaining: 120 }]) }
    })
    wrappers.push(wrapper)
    await flushPromises()
    expect(requestBatchedUsage).toHaveBeenCalledWith(expect.objectContaining({ id: account.id }), undefined)
    expect(getUsage).not.toHaveBeenCalled()
    let finishActive!: (usage: AccountUsageInfo) => void
    getUsage.mockImplementationOnce(() => new Promise(resolve => { finishActive = resolve }))
    await wrapper.get('[data-testid="workbuddy-usage-refresh"]').trigger('click')
    requestBatchedUsage.mockClear()
    await wrapper.setProps({
      account: { ...account, credentials: { ...account.credentials, uid: 'replacement-user' } },
      batchedUsage: null,
      batchedUsageLoading: true
    })
    expect(requestBatchedUsage).toHaveBeenLastCalledWith(expect.objectContaining({ id: account.id }), { force: true })
    finishActive(makeUsage([{ kind: 'total', used: 12, limit: 120, remaining: 108 }]))
    await flushPromises()
    expect(wrapper.find('[data-testid="workbuddy-window-total"]').exists()).toBe(false)
  })
})
