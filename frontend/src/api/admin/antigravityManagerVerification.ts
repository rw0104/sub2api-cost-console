import { apiClient } from '../client'

export interface AntigravityManagerModelQuota {
  remaining_fraction?: number
  reset_time?: string
}

export interface AntigravityManagerVerificationView {
  account_id: number
  state: string
  reason?: string
  verification_id?: string
  verified_at?: string
  verified_email?: string
  quota?: { models: Record<string, AntigravityManagerModelQuota>; observed_at: string }
  /** Opaque server version: never parse/reformat before sending it back. */
  account_updated_at: string
  status: string
  schedulable: boolean
  can_activate: boolean
}

export interface AntigravityManagerVerifyRequest {
  operation_id: string
  expected_updated_at: string
}

export interface AntigravityManagerActivateRequest {
  verification_id: string
  expected_updated_at: string
}

export async function getAntigravityManagerVerification(accountID: number, signal?: AbortSignal): Promise<AntigravityManagerVerificationView> {
  const { data } = await apiClient.get<AntigravityManagerVerificationView>(`/admin/accounts/${accountID}/antigravity/verification`, { signal })
  return data
}

export async function verifyAntigravityManagerAccount(accountID: number, input: AntigravityManagerVerifyRequest, signal?: AbortSignal): Promise<AntigravityManagerVerificationView> {
  const { data } = await apiClient.post<AntigravityManagerVerificationView>(`/admin/accounts/${accountID}/antigravity/verify`, input, { signal, timeout: 70_000 })
  return data
}

export async function activateAntigravityManagerAccount(accountID: number, input: AntigravityManagerActivateRequest, signal?: AbortSignal): Promise<AntigravityManagerVerificationView> {
  const { data } = await apiClient.post<AntigravityManagerVerificationView>(`/admin/accounts/${accountID}/antigravity/activate`, input, { signal, timeout: 70_000 })
  return data
}
