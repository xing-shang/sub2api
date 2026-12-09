import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { defineComponent } from 'vue'
import type { ContentPreview, ContentRecord, RecordingHealth } from '@/api/admin/requestContent'
import RequestContentView from '../RequestContentView.vue'

const { health, list, update, detail, body, showError, showSuccess, saveAs } = vi.hoisted(() => ({
  health: vi.fn(), list: vi.fn(), update: vi.fn(), detail: vi.fn(), body: vi.fn(), showError: vi.fn(), showSuccess: vi.fn(), saveAs: vi.fn()
}))
vi.mock('@/api/admin/requestContent', () => ({ requestContentAPI: { health, list, update, detail, body } }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError, showSuccess }) }))
vi.mock('file-saver', () => ({ saveAs }))
vi.mock('vue-router', () => ({ useRoute: () => ({ query: {} }) }))
vi.mock('vue-i18n', async (importOriginal) => ({
  ...await importOriginal<typeof import('vue-i18n')>(),
  useI18n: () => ({ t: (key: string) => key })
}))

let wrapper: VueWrapper | null = null
const initialHealth: RecordingHealth = { settings: { enabled: false, retention_days: 0, max_body_bytes: 0 }, active: 0, pending: 0, saved_since_start: 3, capture_failures_since_start: 0 }
function record(provider: string, id: string): ContentRecord {
  return { id, request_id: `client:${id}`, created_at: '2026-12-09T00:00:00Z', method: 'POST', path: '/v1/responses', protocol: 'http', platform: provider, model: `${provider}-model`, status_code: 200, outcome: 'success', capture_state: 'saved', input: { bytes: 123, stored_bytes: 123, truncated: false, complete: true }, output: { bytes: 42, stored_bytes: 42, truncated: false, complete: true } }
}
const records = [record('openai', 'first'), record('workbuddy', 'second'), record('gemini', 'third')]
function preview(value = records[0]): ContentPreview { return { record: value, input: '{"input":"synthetic prompt"}', output: '{"output":"synthetic response"}', output_text: 'synthetic response', input_preview_truncated: false, output_preview_truncated: false } }
async function render() {
  wrapper = mount(RequestContentView, { global: { stubs: { AppLayout: defineComponent({ template: '<main><slot /></main>' }) } } })
  await flushPromises()
  return wrapper
}
beforeEach(() => {
  vi.clearAllMocks()
  health.mockResolvedValue(structuredClone(initialHealth))
  list.mockResolvedValue({ items: records, total: 3, page: 1, page_size: 20 })
  update.mockResolvedValue({ ...initialHealth, settings: { enabled: true, retention_days: 0, max_body_bytes: 0 } })
  detail.mockResolvedValue(preview())
  body.mockResolvedValue(new Blob(['complete stored body']))
})
afterEach(() => { wrapper?.unmount(); wrapper = null })

describe('global request content', () => {
  it('lists every provider without fetching request bodies eagerly', async () => {
    const view = await render()
    expect(view.findAll('[data-testid="content-record"]')).toHaveLength(3)
    expect(view.text()).toContain('openai')
    expect(view.text()).toContain('workbuddy')
    expect(view.text()).toContain('gemini')
    expect(list).toHaveBeenCalledWith(expect.objectContaining({ platform: undefined }))
    expect(detail).not.toHaveBeenCalled()
    expect(body).not.toHaveBeenCalled()
    expect(update).not.toHaveBeenCalled()
  })

  it('requires confirmation before enabling all-user recording and leaves retention unlimited by default', async () => {
    const view = await render()
    await view.get('[data-testid="recording-enabled"]').setValue(true)
    expect(view.get('[data-testid="recording-save"]').attributes('disabled')).toBeDefined()
    expect(view.get('[data-testid="recording-retention"]').element).toHaveProperty('value', '0')
    expect(view.get('[data-testid="recording-max-body"]').element).toHaveProperty('value', '0')
    await view.get('[data-testid="recording-confirm"]').setValue(true)
    await view.get('form').trigger('submit')
    await flushPromises()
    expect(update).toHaveBeenCalledWith({ enabled: true, retention_days: 0, max_body_bytes: 0 }, true)
    expect(showSuccess).toHaveBeenCalled()
  })

  it('loads a selected body on demand and shows separate preview and archive truncation warnings', async () => {
    detail.mockResolvedValue({ ...preview({ ...records[0], capture_state: 'partial', input: { ...records[0].input, truncated: true, complete: false } }), input_preview_truncated: true })
    const view = await render()
    await view.findAll('[data-testid="content-open"]')[0].trigger('click')
    await flushPromises()
    expect(detail).toHaveBeenCalledWith('first')
    expect(view.get('[data-testid="content-partial"]').exists()).toBe(true)
    expect(view.get('[data-testid="content-preview-cut"]').exists()).toBe(true)
    expect(view.get('[data-testid="content-body"]').text()).toBe('synthetic response')
    const downloadButton = view.findAll('button').find(button => button.text() === 'requestContent.downloadInput')!
    await downloadButton.trigger('click')
    await flushPromises()
    expect(body).toHaveBeenCalledWith('first', 'input')
    expect(saveAs).toHaveBeenCalledWith(expect.any(Blob), 'request-first-input.txt')
  })

  it('does not render a stale detail reply after the dialog closes', async () => {
    let finish!: (value: ContentPreview) => void
    detail.mockImplementationOnce(() => new Promise(resolve => { finish = resolve }))
    const view = await render()
    await view.findAll('[data-testid="content-open"]')[0].trigger('click')
    await view.get('[role="dialog"] button').trigger('click')
    finish(preview())
    await flushPromises()
    expect(view.find('[role="dialog"]').exists()).toBe(false)
    expect(view.text()).not.toContain('synthetic response')
  })

  it('keeps settings unavailable when full-admin health access is rejected', async () => {
    health.mockRejectedValue(new Error('forbidden'))
    const view = await render()
    expect(view.get('[data-testid="recording-save"]').attributes('disabled')).toBeDefined()
    expect(showError).toHaveBeenCalled()
    expect(update).not.toHaveBeenCalled()
  })
})
