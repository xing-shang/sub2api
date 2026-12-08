import { apiClient } from '../client'
import type { CreateAccountRequest } from '@/types'

export interface WorkBuddySignInSession {
  id: string
  site: string
  auth_url: string
  status: string
  account_id?: number
  message?: string
  expires_at: string
}

export async function startSignIn(site: 'cn' | 'ai', account?: CreateAccountRequest, options?: { signal?: AbortSignal }): Promise<WorkBuddySignInSession> {
  const { data } = await apiClient.post<WorkBuddySignInSession>('/admin/workbuddy/signin', { site, account }, options)
  return data
}

export async function signInStatus(id: string, options?: { signal?: AbortSignal }): Promise<WorkBuddySignInSession> {
  const { data } = await apiClient.get<WorkBuddySignInSession>(`/admin/workbuddy/signin/${encodeURIComponent(id)}`, options)
  return data
}

export default { startSignIn, signInStatus }
