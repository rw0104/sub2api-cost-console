import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import AntigravityManagerVerificationPanel from '../AntigravityManagerVerificationPanel.vue'
import {
  activateAntigravityManagerAccount,
  getAntigravityManagerVerification,
  verifyAntigravityManagerAccount,
  type AntigravityManagerVerificationView
} from '@/api/admin/antigravityManagerVerification'
import { apiClient } from '@/api/client'

vi.mock('@/api/admin/antigravityManagerVerification', () => ({
  activateAntigravityManagerAccount: vi.fn(), getAntigravityManagerVerification: vi.fn(), verifyAntigravityManagerAccount: vi.fn()
}))
vi.mock('@/api/client', () => ({ apiClient: { get: vi.fn(), post: vi.fn() } }))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))

const version = '2026-12-04T10:20:30.123456Z'
const nextVersion = '2026-12-04T10:20:31.987654Z'
const operationOne = '11111111-1111-4111-8111-111111111111'
const operationTwo = '22222222-2222-4222-8222-222222222222'
const verificationID = '33333333-3333-4333-8333-333333333333'
const prefix = 'admin.accounts.managerVerification'
const baseView = (overrides: Partial<AntigravityManagerVerificationView> = {}): AntigravityManagerVerificationView => ({
  account_id: 42, state: 'pending_verification', account_updated_at: version,
  status: 'inactive', schedulable: false, can_activate: false, ...overrides
})
const readyView = () => baseView({
  state: 'verified_ready', account_updated_at: nextVersion, verification_id: verificationID,
  can_activate: true, verified_email: 'verified@example.invalid', verified_at: '2026-12-04T10:20:31Z',
  quota: { observed_at: '2026-12-04T10:20:31Z', models: { 'model-one': { remaining_fraction: 0.75, reset_time: '2026-12-04T15:00:00Z' }, 'model-two': {} } }
})
const wrappers: VueWrapper[] = []
const mountPanel = async (props: { accountUpdatedAt?: string; disabled?: boolean } = {}) => {
  const wrapper = mount(AntigravityManagerVerificationPanel, { props: { accountId: 42, ...props } })
  wrappers.push(wrapper)
  await flushPromises()
  return wrapper
}
const button = (wrapper: VueWrapper, key: string) => {
  const found = wrapper.findAll('button').find(item => item.text() === `${prefix}.${key}`)
  if (!found) throw new Error(`Missing action ${key}`)
  return found
}
const hasButton = (wrapper: VueWrapper, key: string) => wrapper.findAll('button').some(item => item.text() === `${prefix}.${key}`)

describe('AntigravityManagerVerificationPanel', () => {
  beforeEach(() => {
    vi.mocked(getAntigravityManagerVerification).mockReset().mockResolvedValue(baseView())
    vi.mocked(verifyAntigravityManagerAccount).mockReset().mockResolvedValue(readyView())
    vi.mocked(activateAntigravityManagerAccount).mockReset().mockResolvedValue(baseView({ state: 'active_verified', verification_id: verificationID, status: 'active', schedulable: true, account_updated_at: nextVersion }))
    vi.spyOn(crypto, 'randomUUID').mockReturnValueOnce(operationOne).mockReturnValue(operationTwo)
  })
  afterEach(() => {
    wrappers.splice(0).forEach(wrapper => wrapper.unmount())
    vi.restoreAllMocks()
  })

  it('only reads state on mount and never auto-verifies or auto-activates', async () => {
    vi.mocked(getAntigravityManagerVerification).mockResolvedValue(readyView())
    const wrapper = await mountPanel()
    expect(getAntigravityManagerVerification).toHaveBeenCalledTimes(1)
    expect(verifyAntigravityManagerAccount).not.toHaveBeenCalled()
    expect(activateAntigravityManagerAccount).not.toHaveBeenCalled()
    expect(hasButton(wrapper, 'activate')).toBe(true)
    expect(wrapper.text()).toContain(`${prefix}.contactNotice`)
  })

  it.each([
    { reason: 'quota_reserve_observed', can_activate: true },
    { reason: 'quota_reserve', can_activate: false }
  ])('explains $reason and follows the server activation decision', async ({ reason, can_activate }) => {
    vi.mocked(getAntigravityManagerVerification).mockResolvedValue({ ...readyView(), reason, can_activate })
    const wrapper = await mountPanel()
    expect(wrapper.text()).toContain(`${prefix}.reasons.${reason}`)
    expect(hasButton(wrapper, 'activate')).toBe(can_activate)
    expect(activateAntigravityManagerAccount).not.toHaveBeenCalled()
  })

  it('preserves server microseconds and only activates with a separate explicit action', async () => {
    const wrapper = await mountPanel()
    await button(wrapper, 'verify').trigger('click')
    await flushPromises()
    expect(verifyAntigravityManagerAccount).toHaveBeenCalledWith(42, { operation_id: operationOne, expected_updated_at: version }, expect.any(AbortSignal))
    expect(wrapper.emitted('mutation-started')).toHaveLength(1)
    expect(activateAntigravityManagerAccount).not.toHaveBeenCalled()
    await button(wrapper, 'activate').trigger('click')
    await flushPromises()
    expect(activateAntigravityManagerAccount).toHaveBeenCalledWith(42, { verification_id: verificationID, expected_updated_at: nextVersion }, expect.any(AbortSignal))
    expect(wrapper.text()).toContain(`${prefix}.states.active_verified`)
    expect(wrapper.emitted('updated')).toHaveLength(2)
  })

  it('does not render private fields and displays per-model unknown quota without a total', async () => {
    const view = { ...readyView(), access_token: 'PRIVATE_ACCESS', refresh_token: 'PRIVATE_REFRESH', subject: 'PRIVATE_SUBJECT', project_id: 'PRIVATE_PROJECT' }
    vi.mocked(getAntigravityManagerVerification).mockResolvedValue(view)
    const wrapper = await mountPanel()
    expect(wrapper.text()).toContain('verified@example.invalid')
    expect(wrapper.text()).toContain('75%')
    expect(wrapper.text()).toContain(`${prefix}.unknown`)
    expect(wrapper.html()).not.toMatch(/PRIVATE_ACCESS|PRIVATE_REFRESH|PRIVATE_SUBJECT|PRIVATE_PROJECT/)
    expect(wrapper.text()).toContain(`${prefix}.quotaNotice`)
  })

  it('keeps ordinary unmanaged accounts hidden after a 404', async () => {
    vi.mocked(getAntigravityManagerVerification).mockRejectedValue({ status: 404, reason: 'ANTIGRAVITY_VERIFICATION_NOT_MANAGED' })
    const wrapper = await mountPanel()
    expect(wrapper.find('section').exists()).toBe(false)
    expect(wrapper.emitted('mutation-started')).toBeUndefined()
    expect(wrapper.emitted('updated')).toBeUndefined()
  })

  it('blocks repeated verify clicks while a request is pending', async () => {
    let resolve!: (view: AntigravityManagerVerificationView) => void
    vi.mocked(verifyAntigravityManagerAccount).mockImplementation(() => new Promise(done => { resolve = done }))
    const wrapper = await mountPanel()
    const action = button(wrapper, 'verify')
    await action.trigger('click')
    await action.trigger('click')
    expect(verifyAntigravityManagerAccount).toHaveBeenCalledTimes(1)
    expect(wrapper.emitted('mutation-started')).toHaveLength(1)
    resolve(readyView())
    await flushPromises()
  })

  it('retries an unknown outcome with the same operation and only creates another ID on explicit re-verification', async () => {
    vi.mocked(verifyAntigravityManagerAccount).mockRejectedValueOnce({ status: 0, message: 'PRIVATE_UPSTREAM_BODY' }).mockResolvedValueOnce(baseView({ state: 'verification_failed', account_updated_at: nextVersion }))
    const wrapper = await mountPanel()
    await button(wrapper, 'verify').trigger('click')
    await flushPromises()
    expect(wrapper.text()).not.toContain('PRIVATE_UPSTREAM_BODY')
    expect(hasButton(wrapper, 'verify')).toBe(false)
    await button(wrapper, 'retryOperation').trigger('click')
    await flushPromises()
    expect(vi.mocked(verifyAntigravityManagerAccount).mock.calls[1]?.[1]).toEqual(vi.mocked(verifyAntigravityManagerAccount).mock.calls[0]?.[1])
    expect(crypto.randomUUID).toHaveBeenCalledTimes(1)
    await button(wrapper, 'verify').trigger('click')
    await flushPromises()
    expect(vi.mocked(verifyAntigravityManagerAccount).mock.calls[2]?.[1]).toEqual({ operation_id: operationTwo, expected_updated_at: nextVersion })
  })

  it('reloads a conflicting version before allowing an explicitly new verification', async () => {
    vi.mocked(verifyAntigravityManagerAccount).mockRejectedValueOnce({ status: 409, reason: 'ANTIGRAVITY_VERIFICATION_ACCOUNT_CHANGED' })
    vi.mocked(getAntigravityManagerVerification).mockResolvedValueOnce(baseView()).mockResolvedValue(baseView({ account_updated_at: nextVersion }))
    const wrapper = await mountPanel()
    await button(wrapper, 'verify').trigger('click')
    await flushPromises()
    expect(getAntigravityManagerVerification).toHaveBeenCalledTimes(2)
    expect(verifyAntigravityManagerAccount).toHaveBeenCalledTimes(1)
    await button(wrapper, 'verify').trigger('click')
    await flushPromises()
    expect(vi.mocked(verifyAntigravityManagerAccount).mock.calls[1]?.[1]).toEqual({ operation_id: operationTwo, expected_updated_at: nextVersion })
  })

  it('marks a different editor version as updated without mutating or merging it', async () => {
    const wrapper = await mountPanel({ accountUpdatedAt: '2026-12-04T10:20:30.123455Z' })
    expect(wrapper.emitted('updated')?.[0]).toEqual([baseView()])
    expect(verifyAntigravityManagerAccount).not.toHaveBeenCalled()
  })

  it('does not offer activation for unknown quota even if a bad response sets can_activate', async () => {
    vi.mocked(getAntigravityManagerVerification).mockResolvedValue(baseView({ state: 'verified_quota_unknown', reason: 'quota_missing', can_activate: true, verification_id: verificationID }))
    const wrapper = await mountPanel()
    expect(hasButton(wrapper, 'activate')).toBe(false)
    expect(wrapper.text()).toContain(`${prefix}.reasons.quota_missing`)
    expect(activateAntigravityManagerAccount).not.toHaveBeenCalled()
  })

  it('aborts on cancellation and reads the server cleanup state without automatically starting over', async () => {
    let signal: AbortSignal | undefined
    vi.mocked(verifyAntigravityManagerAccount).mockImplementation((_id, _input, requestSignal) => {
      signal = requestSignal
      return new Promise((_resolve, reject) => requestSignal?.addEventListener('abort', () => reject({ code: 'ERR_CANCELED' })))
    })
    vi.mocked(getAntigravityManagerVerification).mockResolvedValueOnce(baseView()).mockResolvedValue(baseView({ state: 'cancelled', reason: 'cancelled', account_updated_at: nextVersion }))
    const wrapper = await mountPanel()
    await button(wrapper, 'verify').trigger('click')
    await button(wrapper, 'cancel').trigger('click')
    await flushPromises()
    expect(signal?.aborted).toBe(true)
    expect(getAntigravityManagerVerification).toHaveBeenCalledTimes(2)
    expect(wrapper.text()).toContain(`${prefix}.states.cancelled`)
    expect(verifyAntigravityManagerAccount).toHaveBeenCalledTimes(1)
    expect(activateAntigravityManagerAccount).not.toHaveBeenCalled()
  })

  it('retains activation evidence after an unknown result instead of verifying again', async () => {
    vi.mocked(getAntigravityManagerVerification).mockResolvedValue(readyView())
    vi.mocked(activateAntigravityManagerAccount).mockRejectedValueOnce({ status: 0 })
    const wrapper = await mountPanel()
    await button(wrapper, 'activate').trigger('click')
    await flushPromises()
    await button(wrapper, 'retryActivation').trigger('click')
    await flushPromises()
    expect(vi.mocked(activateAntigravityManagerAccount).mock.calls[1]?.[1]).toEqual(vi.mocked(activateAntigravityManagerAccount).mock.calls[0]?.[1])
    expect(verifyAntigravityManagerAccount).not.toHaveBeenCalled()
  })

  it('aborts an in-flight operation on unmount and ignores its late result', async () => {
    let resolve!: (view: AntigravityManagerVerificationView) => void
    let signal: AbortSignal | undefined
    vi.mocked(verifyAntigravityManagerAccount).mockImplementation((_id, _input, requestSignal) => {
      signal = requestSignal
      return new Promise(done => { resolve = done })
    })
    const wrapper = await mountPanel()
    await button(wrapper, 'verify').trigger('click')
    wrapper.unmount()
    resolve(readyView())
    await flushPromises()
    expect(signal?.aborted).toBe(true)
    expect(wrapper.emitted('updated')).toBeUndefined()
  })

  it('uses cancellable 70-second POST requests with no credential fields', async () => {
    const actual = await vi.importActual<typeof import('@/api/admin/antigravityManagerVerification')>('@/api/admin/antigravityManagerVerification')
    vi.mocked(apiClient.post).mockResolvedValue({ data: readyView() })
    const signal = new AbortController().signal
    const verify = { operation_id: operationOne, expected_updated_at: version }
    const activate = { verification_id: verificationID, expected_updated_at: nextVersion }
    await actual.verifyAntigravityManagerAccount(42, verify, signal)
    await actual.activateAntigravityManagerAccount(42, activate, signal)
    expect(apiClient.post).toHaveBeenCalledWith('/admin/accounts/42/antigravity/verify', verify, { signal, timeout: 70_000 })
    expect(apiClient.post).toHaveBeenCalledWith('/admin/accounts/42/antigravity/activate', activate, { signal, timeout: 70_000 })
  })
})
