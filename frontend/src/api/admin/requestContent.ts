import { apiClient } from '../client'

export interface RecordingSettings {
  enabled: boolean
  retention_days: number
  max_body_bytes: number
}

export interface RecordedBody {
  content_type?: string
  content_encoding?: string
  bytes: number
  stored_bytes: number
  truncated: boolean
  complete: boolean
  format?: string
}

export interface ContentRecord {
  id: string
  parent_id?: string
  request_id: string
  billing_request_ids?: string[]
  created_at: string
  finished_at?: string
  method: string
  path: string
  protocol: string
  user_id?: number
  api_key_id?: number
  account_id?: number
  group_id?: number
  platform?: string
  model?: string
  status_code: number
  outcome: string
  capture_state: string
  capture_error?: string
  input: RecordedBody
  output: RecordedBody
}

export interface RecordingHealth {
  settings: RecordingSettings
  active: number
  pending: number
  saved_since_start: number
  capture_failures_since_start: number
  last_error?: string
  last_error_at?: string
  pending_records?: ContentRecord[]
}

export interface ContentPreview {
  record: ContentRecord
  input: string
  output: string
  output_text?: string
  input_preview_truncated: boolean
  output_preview_truncated: boolean
}

export interface ContentQuery {
  page?: number
  page_size?: number
  request_id?: string
  platform?: string
  model?: string
  outcome?: string
  api_key_id?: number
  account_id?: number
  start_time?: string
  end_time?: string
}

export const requestContentAPI = {
  async health(): Promise<RecordingHealth> {
    const { data } = await apiClient.get('/admin/request-content/health')
    return data
  },
  async update(settings: RecordingSettings, confirmRecording: boolean): Promise<RecordingHealth> {
    const { data } = await apiClient.put('/admin/request-content/settings', {
      ...settings, confirm_recording: confirmRecording
    })
    return data
  },
  async list(params: ContentQuery): Promise<{ items: ContentRecord[]; total: number; page: number; page_size: number }> {
    const { data } = await apiClient.get('/admin/request-content', { params })
    return data
  },
  async detail(id: string): Promise<ContentPreview> {
    const { data } = await apiClient.get(`/admin/request-content/${encodeURIComponent(id)}`)
    return data
  },
  async body(id: string, direction: 'input' | 'output'): Promise<Blob> {
    const { data } = await apiClient.get(`/admin/request-content/${encodeURIComponent(id)}/body/${direction}`, { responseType: 'blob' })
    return data
  }
}
