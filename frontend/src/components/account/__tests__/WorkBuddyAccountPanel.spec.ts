import { mount, flushPromises } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import WorkBuddyAccountPanel from '../WorkBuddyAccountPanel.vue'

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
      platform: 'workbuddy', type: 'apikey', concurrency: 5, priority: 2
    }))
    expect(open).toHaveBeenCalledWith('https://login.example/authorize', '_blank', 'noopener,noreferrer')
    expect(wrapper.emitted('created')).toBeUndefined()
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
    open.mockRestore()
  })
})
