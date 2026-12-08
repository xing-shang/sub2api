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

export async function startSignIn(site: 'cn' | 'ai', account?: CreateAccountRequest): Promise<WorkBuddySignInSession> {
  const { data } = await apiClient.post<WorkBuddySignInSession>('/admin/workbuddy/signin', { site, account })
  return data
}

export async function signInStatus(id: string): Promise<WorkBuddySignInSession> {
  const { data } = await apiClient.get<WorkBuddySignInSession>(`/admin/workbuddy/signin/${encodeURIComponent(id)}`)
  return data
}

export default { startSignIn, signInStatus }
