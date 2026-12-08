import { mount, flushPromises } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import WorkBuddyAccountPanel from '../WorkBuddyAccountPanel.vue'
import { getPlatformSpec, supportsUpstreamModelSync } from '@/constants/platformCatalog'

const { startSignIn, signInStatus, create } = vi.hoisted(() => ({
  startSignIn: vi.fn(),
  signInStatus: vi.fn(),
  create: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    workbuddy: { startSignIn, signInStatus },
    accounts: { create }
  }
}))

describe('WorkBuddyAccountPanel', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    vi.useRealTimers()
  })

  it('starts browser login with the surrounding account form settings', async () => {
    startSignIn.mockResolvedValue({ id: 'session-1', auth_url: 'https://login.example/authorize', status: 'pending' })
    const open = vi.spyOn(window, 'open').mockImplementation(() => null)
    const wrapper = mount(WorkBuddyAccountPanel, {
      props: { name: 'My WorkBuddy', notes: 'team', groupIds: [3], proxyId: 4, concurrency: 5, priority: 2 }
    })
    await wrapper.get('button.btn-primary').trigger('click')
    await flushPromises()
    expect(startSignIn).toHaveBeenCalledWith('cn', expect.objectContaining({
      name: 'My WorkBuddy', notes: 'team', group_ids: [3], proxy_id: 4,
      platform: 'workbuddy', type: 'oauth', concurrency: 5, priority: 2
    }), expect.objectContaining({ signal: expect.any(AbortSignal) }))
    expect(open).toHaveBeenCalledWith('https://login.example/authorize', '_blank', 'noopener,noreferrer')
    expect(wrapper.emitted('created')).toBeUndefined()
    wrapper.unmount()
    open.mockRestore()
  })

  it('creates an API Key account with the official site and surrounding settings', async () => {
    create.mockResolvedValue({ id: 8 })
    const wrapper = mount(WorkBuddyAccountPanel, { props: { groupIds: [2], concurrency: 3 } })
    await wrapper.get('button.btn-secondary').trigger('click')
    await wrapper.get('input[type="password"]').setValue('ck-test')
    await wrapper.get('form').trigger('submit.prevent')
    await flushPromises()
    expect(create).toHaveBeenCalledWith(expect.objectContaining({
      platform: 'workbuddy', type: 'apikey', group_ids: [2], concurrency: 3,
      credentials: expect.objectContaining({ api_key: 'ck-test', base_url: 'https://copilot.tencent.com' })
    }))
    expect(wrapper.emitted('created')).toHaveLength(1)
    wrapper.unmount()
  })

  it('completes once and retries a transient status error', async () => {
    vi.useFakeTimers()
    startSignIn.mockResolvedValue({ id: 'session-2', auth_url: 'https://login.example/authorize', status: 'pending' })
    signInStatus
      .mockRejectedValueOnce(new Error('temporary network error'))
      .mockResolvedValueOnce({ id: 'session-2', status: 'complete', account_id: 23 })
    const open = vi.spyOn(window, 'open').mockImplementation(() => null)
    const wrapper = mount(WorkBuddyAccountPanel)
    await wrapper.get('button.btn-primary').trigger('click')
    await flushPromises()
    await vi.advanceTimersByTimeAsync(2000)
    await flushPromises()
    expect(wrapper.emitted('created')).toBeUndefined()
    await vi.advanceTimersByTimeAsync(2000)
    await flushPromises()
    expect(wrapper.emitted('created')).toHaveLength(1)
    expect(wrapper.text()).toContain('ID：23')
    expect(signInStatus).toHaveBeenCalledTimes(2)
    wrapper.unmount()
    open.mockRestore()
  })
})

describe('WorkBuddy login lifecycle regression', () => {
  let wrapper: ReturnType<typeof mount> | undefined

  beforeEach(() => {
    vi.resetAllMocks()
    vi.useFakeTimers()
    vi.spyOn(window, 'open').mockImplementation(() => null)
    startSignIn.mockResolvedValue({ id: 'review-session', site: 'cn', auth_url: 'https://login.example/authorize', status: 'pending' })
  })

  afterEach(() => {
    wrapper?.unmount()
    wrapper = undefined
    vi.clearAllTimers()
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it.each([
    ['expired response', { status: 'expired' }, null],
    ['HTTP 410', null, { response: { status: 410 } }],
    ['lost session', null, { response: { status: 404 } }]
  ])('offers a new login after %s', async (_label, result, error) => {
    if (error) signInStatus.mockRejectedValueOnce(error)
    else signInStatus.mockResolvedValueOnce(result)
    wrapper = mount(WorkBuddyAccountPanel)
    await wrapper.get('button.btn-primary').trigger('click')
    await vi.advanceTimersByTimeAsync(2000)
    await flushPromises()
    expect(wrapper.text()).toMatch(/过期|失效/)
    expect(wrapper.find('button.btn-primary').exists()).toBe(true)
    expect(wrapper.emitted('created')).toBeUndefined()
  })

  it('does not open a login or schedule polling after the panel closes', async () => {
    let resolve!: (value: unknown) => void
    startSignIn.mockReturnValueOnce(new Promise(done => { resolve = done }))
    wrapper = mount(WorkBuddyAccountPanel)
    await wrapper.get('button.btn-primary').trigger('click')
    wrapper.unmount()
    wrapper = undefined
    resolve({ id: 'review-session', auth_url: 'https://login.example/authorize' })
    await flushPromises()
    expect(window.open).not.toHaveBeenCalled()
    expect(vi.getTimerCount()).toBe(0)
  })

  it('ignores an in-flight polling result after the panel closes', async () => {
    let resolve!: (value: unknown) => void
    signInStatus.mockReturnValueOnce(new Promise(done => { resolve = done }))
    wrapper = mount(WorkBuddyAccountPanel)
    await wrapper.get('button.btn-primary').trigger('click')
    await vi.advanceTimersByTimeAsync(2000)
    const closed = wrapper
    wrapper.unmount()
    wrapper = undefined
    resolve({ status: 'complete', account_id: 23 })
    await flushPromises()
    expect(closed.emitted('created')).toBeUndefined()
    expect(vi.getTimerCount()).toBe(0)
  })

  it('locks the selected site while login is pending', async () => {
    wrapper = mount(WorkBuddyAccountPanel)
    await wrapper.get('button.btn-primary').trigger('click')
    expect(wrapper.get('select').attributes('disabled')).toBeDefined()
  })

  it('does not create the same API key account twice after success', async () => {
    create.mockResolvedValue({ id: 23 })
    wrapper = mount(WorkBuddyAccountPanel)
    await wrapper.get('button.btn-secondary').trigger('click')
    await wrapper.get('input[type="password"]').setValue('ck-test-review')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(wrapper.emitted('created')).toHaveLength(1)
    expect(wrapper.find('form').exists()).toBe(false)
  })
})


it('advertises WorkBuddy model sync in the fallback catalog', () => {
  expect(getPlatformSpec('workbuddy')?.gateway).toBe('openai')
  expect(supportsUpstreamModelSync('workbuddy')).toBe(true)
})
