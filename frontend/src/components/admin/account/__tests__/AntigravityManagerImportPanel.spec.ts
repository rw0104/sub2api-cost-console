import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import AntigravityManagerImportPanel from '../AntigravityManagerImportPanel.vue'
import { confirmAntigravityManagerImport, previewAntigravityManagerImport, replaceAntigravityManagerCredentials } from '@/api/admin/accounts'
import { adminAPI } from '@/api/admin'
import { getAntigravityManagerVerification, activateAntigravityManagerAccount } from '@/api/admin/antigravityManagerVerification'

vi.mock('@/api/admin/accounts', () => ({
  previewAntigravityManagerImport: vi.fn(),
  confirmAntigravityManagerImport: vi.fn(),
  replaceAntigravityManagerCredentials: vi.fn()
}))
vi.mock('@/api/client', () => ({ apiClient: { post: vi.fn() } }))
vi.mock('@/api/admin/antigravityManagerVerification', () => ({
  getAntigravityManagerVerification: vi.fn(),
  verifyAntigravityManagerAccount: vi.fn(),
  activateAntigravityManagerAccount: vi.fn()
}))
vi.mock('@/api/admin', () => ({
  adminAPI: { groups: { getAll: vi.fn() }, proxies: { getAll: vi.fn() } }
}))
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
vi.mock('@/components/common/GroupSelector.vue', () => ({ default: { name: 'GroupSelector', props: ['modelValue', 'groups'], emits: ['update:modelValue'], template: '<div data-test="groups" />' } }))
vi.mock('@/components/common/ProxySelector.vue', () => ({ default: { name: 'ProxySelector', props: ['modelValue', 'proxies'], emits: ['update:modelValue'], template: '<div data-test="proxy" />' } }))

const secret = 'SYNTHETIC_NON_CREDENTIAL_FRONTEND'
const source = `  [{"email":"one@example.invalid", "refresh_token":"${secret}"}]\n`
const makePreview = () => ({
  batch_id: 'batch-one', format: 'antigravity-manager-array',
  expires_at: new Date(Date.now() + 900_000).toISOString(),
  options: { group_ids: [], proxy_id: null, concurrency: 1 },
  rows: [
    { index: 0, email: 'one@example.invalid', state: 'candidate' as const },
    { index: 1, email: 'same@example.invalid', state: 'existing_duplicate' as const, error_code: 'credential_already_imported', existing_account_id: 22 },
    { index: 2, email: 'bad@example.invalid', state: 'invalid' as const, error_code: 'invalid_refresh_token' }
  ]
})
const replacementVersion = '2026-12-11T09:17:21.123456Z'
const replacementID = '10000000-0000-4000-8000-000000000123'
const conflict = {
  index: 3, email: 'conflict@example.invalid', state: 'conflict' as const,
  existing_account_id: 42, existing_updated_at: replacementVersion,
  error_code: 'email_requires_identity_verification'
}
const wrappers: VueWrapper[] = []
const makePanel = async () => {
  const wrapper = mount(AntigravityManagerImportPanel, {
    global: {
      stubs: {
        GroupSelector: { name: 'GroupSelector', props: ['modelValue', 'groups'], emits: ['update:modelValue'], template: '<div data-test="groups" />' },
        ProxySelector: { name: 'ProxySelector', props: ['modelValue', 'proxies'], emits: ['update:modelValue'], template: '<div data-test="proxy" />' }
      }
    }
  })
  wrappers.push(wrapper)
  await flushPromises()
  return wrapper
}
const select = async (wrapper: VueWrapper, content = source, name = 'accounts.json', size?: number) => {
  const file = new File([content], name, { type: 'application/json' })
  Object.defineProperty(file, 'text', { value: () => Promise.resolve(content) })
  if (size !== undefined) Object.defineProperty(file, 'size', { value: size })
  const input = wrapper.get('input[type="file"]')
  Object.defineProperty(input.element, 'files', { configurable: true, value: [file] })
  await input.trigger('change')
}
const button = (wrapper: VueWrapper, key: string) => {
  const match = wrapper.findAll('button').find(candidate => candidate.text() === `admin.accounts.managerImport.${key}`)
  if (!match) throw new Error(`Button not found: ${key}`)
  return match
}
const preview = async (wrapper: VueWrapper) => {
  await select(wrapper)
  await button(wrapper, 'preview').trigger('click')
  await flushPromises()
}

describe('Explicit credential replacement', () => {
  beforeEach(() => {
    vi.mocked(adminAPI.groups.getAll).mockReset().mockResolvedValue([])
    vi.mocked(adminAPI.proxies.getAll).mockReset().mockResolvedValue([])
    vi.mocked(previewAntigravityManagerImport).mockReset().mockResolvedValue({
      ...makePreview(), rows: [...makePreview().rows, conflict]
    })
    vi.mocked(confirmAntigravityManagerImport).mockReset().mockResolvedValue({
      batch_id: 'batch-one', created: 1, skipped: 0, errors: 0, rows: [], replayed: false
    })
    vi.mocked(replaceAntigravityManagerCredentials).mockReset().mockResolvedValue({ account_id: 42, status: 'replaced', replayed: false })
    vi.mocked(getAntigravityManagerVerification).mockReset().mockResolvedValue({
      account_id: 42, state: 'verified_ready', verification_id: 'synthetic-proof', account_updated_at: replacementVersion,
      status: 'inactive', schedulable: false, can_activate: true
    })
    vi.mocked(activateAntigravityManagerAccount).mockReset()
    vi.spyOn(crypto, 'randomUUID').mockReturnValue(replacementID)
  })

  afterEach(() => {
    wrappers.splice(0).forEach(wrapper => wrapper.unmount())
    vi.restoreAllMocks()
    vi.useRealTimers()
  })

  it('leaves conflicts out of ordinary confirmation and requires a separate explicit action', async () => {
    const wrapper = await makePanel()
    await preview(wrapper)
    expect(wrapper.findAll('tbody input[type="checkbox"]').at(-1)?.attributes('disabled')).toBeDefined()
    await button(wrapper, 'replacement.review').trigger('click')
    expect(wrapper.text()).toContain('admin.accounts.managerImport.replacement.notice')
    expect(button(wrapper, 'confirm').attributes('disabled')).toBeDefined()
    expect(replaceAntigravityManagerCredentials).not.toHaveBeenCalled()
    await wrapper.findAll('button').find(item => item.text() === 'common.cancel')!.trigger('click')
    await button(wrapper, 'confirm').trigger('click')
    await flushPromises()
    expect(confirmAntigravityManagerImport).toHaveBeenCalledWith(expect.objectContaining({ selected_indexes: [0] }))
    expect(replaceAntigravityManagerCredentials).not.toHaveBeenCalled()
  })

  it('sends the exact preview version and file only after confirmation, then allows independent candidate creation', async () => {
    const wrapper = await makePanel()
    await preview(wrapper)
    await button(wrapper, 'replacement.review').trigger('click')
    await button(wrapper, 'replacement.confirm').trigger('click')
    await flushPromises()
    expect(replaceAntigravityManagerCredentials).toHaveBeenCalledWith({
      data: source, batch_id: 'batch-one', target_account_id: 42, index: 3,
      expected_updated_at: replacementVersion, operation_id: replacementID
    })
    expect(wrapper.html()).not.toContain(secret)
    expect(wrapper.text()).toContain('admin.accounts.managerImport.replacement.completed')
    expect(wrapper.emitted('imported')).toHaveLength(1)
    const details = wrapper.get('details')
    ;(details.element as HTMLDetailsElement).open = true
    await details.trigger('toggle')
    await vi.dynamicImportSettled()
    await flushPromises()
    await vi.waitFor(() => expect(wrapper.text()).toContain('admin.accounts.managerVerification.activate'))
    expect(getAntigravityManagerVerification).toHaveBeenCalledWith(42, expect.any(AbortSignal))
    expect(activateAntigravityManagerAccount).not.toHaveBeenCalled()
    await button(wrapper, 'confirm').trigger('click')
    await flushPromises()
    expect(confirmAntigravityManagerImport).toHaveBeenCalledWith(expect.objectContaining({ data: source, selected_indexes: [0] }))
    expect(replaceAntigravityManagerCredentials).toHaveBeenCalledTimes(1)
    expect(wrapper.emitted('imported')).toHaveLength(2)
    expect(wrapper.text()).toContain('admin.accounts.managerImport.replacement.completed')
  })

  it('only offers replacement for conflicts with a valid target and precise version', async () => {
    vi.mocked(previewAntigravityManagerImport).mockResolvedValueOnce({
      ...makePreview(),
      rows: [
        { ...conflict, existing_updated_at: undefined },
        { ...conflict, index: 4, existing_updated_at: 'invalid' },
        { ...conflict, index: 5, existing_account_id: 0 },
        { ...conflict, index: 6, state: 'existing_duplicate' }
      ]
    })
    const wrapper = await makePanel()
    await preview(wrapper)
    expect(wrapper.text()).not.toContain('admin.accounts.managerImport.replacement.review')
    expect(replaceAntigravityManagerCredentials).not.toHaveBeenCalled()
  })

  it('refuses to start a replacement after the preview expires', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'Date'] })
    const wrapper = await makePanel()
    await preview(wrapper)
    await button(wrapper, 'replacement.review').trigger('click')
    await vi.advanceTimersByTimeAsync(901_000)
    expect(button(wrapper, 'replacement.confirm').attributes('disabled')).toBeDefined()
    await button(wrapper, 'replacement.confirm').trigger('click')
    expect(replaceAntigravityManagerCredentials).not.toHaveBeenCalled()
  })

  it.each([
    ['TARGET_CHANGED', 409, 'replacement.targetChanged'],
    ['IDENTITY_MISMATCH', 409, 'replacement.identityMismatch'],
    ['IDENTITY_CONFLICT', 409, 'replacement.identityConflict'],
    ['TARGET_REAUTHORIZE', 409, 'replacement.targetReauthorize'],
    ['REPLACEMENT_REAUTHORIZE', 409, 'replacement.sourceReauthorize'],
    ['FULL_ADMIN_REQUIRED', 403, 'permissionDenied'],
    ['PREVIEW_EXPIRED', 410, 'expired']
  ] as const)('handles %s without displaying upstream text or allowing a repeat on a stale row', async (reason, status, message) => {
    vi.mocked(replaceAntigravityManagerCredentials).mockRejectedValueOnce({ status, reason: `ANTIGRAVITY_IMPORT_${reason}`, message: secret })
    const wrapper = await makePanel()
    await preview(wrapper)
    await button(wrapper, 'replacement.review').trigger('click')
    await button(wrapper, 'replacement.confirm').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain(`admin.accounts.managerImport.${message}`)
    expect(wrapper.html()).not.toContain(secret)
    expect(wrapper.text()).not.toContain('admin.accounts.managerImport.replacement.review')
    expect(button(wrapper, 'preview').attributes('disabled')).toBeUndefined()
    expect(wrapper.emitted('imported')).toBeUndefined()
  })

  it('freezes the chosen account and uses the same operation and source across uncertain responses', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'Date'] })
    vi.mocked(replaceAntigravityManagerCredentials)
      .mockRejectedValueOnce({ status: 0, message: secret })
      .mockRejectedValueOnce({ status: 409, reason: 'ANTIGRAVITY_IMPORT_REPLACEMENT_BUSY' })
      .mockResolvedValueOnce({ account_id: 42, status: 'replaced', replayed: true })
    const wrapper = await makePanel()
    await preview(wrapper)
    await button(wrapper, 'replacement.review').trigger('click')
    await button(wrapper, 'replacement.confirm').trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('admin.accounts.managerImport.replacement.uncertain')
    expect(wrapper.html()).not.toContain(secret)
    expect(wrapper.get('fieldset').attributes('disabled')).toBeDefined()
    expect(button(wrapper, 'confirm').attributes('disabled')).toBeDefined()
    wrapper.getComponent({ name: 'GroupSelector' }).vm.$emit('update:modelValue', [88])
    await vi.advanceTimersByTimeAsync(901_000)
    await button(wrapper, 'replacement.retry').trigger('click')
    await flushPromises()
    await button(wrapper, 'replacement.retry').trigger('click')
    await flushPromises()
    const calls = vi.mocked(replaceAntigravityManagerCredentials).mock.calls
    expect(calls).toHaveLength(3)
    expect(calls[1]).toEqual(calls[0])
    expect(calls[2]).toEqual(calls[0])
    expect(crypto.randomUUID).toHaveBeenCalledTimes(1)
    expect(wrapper.text()).toContain('admin.accounts.managerImport.replacement.replayed')
  })

  it('blocks duplicate clicks while replacement is in progress', async () => {
    let finish!: (value: Awaited<ReturnType<typeof replaceAntigravityManagerCredentials>>) => void
    vi.mocked(replaceAntigravityManagerCredentials).mockImplementationOnce(() => new Promise(resolve => { finish = resolve }))
    const wrapper = await makePanel()
    await preview(wrapper)
    await button(wrapper, 'replacement.review').trigger('click')
    const confirm = button(wrapper, 'replacement.confirm')
    await Promise.all([confirm.trigger('click'), confirm.trigger('click')])
    expect(replaceAntigravityManagerCredentials).toHaveBeenCalledTimes(1)
    expect(wrapper.emitted('busy-change')?.at(-1)).toEqual([true])
    finish({ account_id: 42, status: 'replaced', replayed: false })
    await flushPromises()
    expect(wrapper.emitted('busy-change')?.at(-1)).toEqual([false])
  })

  it('exposes the native API with a bounded request timeout', async () => {
    const { apiClient } = await import('@/api/client')
    const api = await vi.importActual<typeof import('@/api/admin/accounts')>('@/api/admin/accounts')
    const input = { batch_id: 'batch-one', data: source, index: 3, target_account_id: 42, expected_updated_at: replacementVersion, operation_id: replacementID }
    const result = { account_id: 42, status: 'replaced', replayed: false }
    vi.mocked(apiClient.post).mockResolvedValueOnce({ data: result })
    await expect(api.replaceAntigravityManagerCredentials(input)).resolves.toEqual(result)
    expect(apiClient.post).toHaveBeenCalledWith('/admin/accounts/import/antigravity-manager/replace', input, { timeout: 80_000 })
  })
})

describe('AntigravityManagerImportPanel', () => {
  beforeEach(() => {
    vi.mocked(adminAPI.groups.getAll).mockReset().mockResolvedValue([])
    vi.mocked(adminAPI.proxies.getAll).mockReset().mockResolvedValue([])
    vi.mocked(previewAntigravityManagerImport).mockReset().mockResolvedValue(makePreview())
    vi.mocked(confirmAntigravityManagerImport).mockReset().mockResolvedValue({
      batch_id: 'batch-one', created: 1, skipped: 0, errors: 0, replayed: false,
      rows: [{ index: 0, email: 'one@example.invalid', status: 'created', error_code: 'verification_required', account_id: 23 }]
    })
  })
  afterEach(() => {
    wrappers.splice(0).forEach(wrapper => wrapper.unmount())
    vi.useRealTimers()
  })

  it('preserves the original file bytes and presents only safe preview data', async () => {
    const wrapper = await makePanel()
    await preview(wrapper)
    expect(previewAntigravityManagerImport).toHaveBeenCalledWith({
      data: source, options: { group_ids: [], proxy_id: null, concurrency: 1 }
    })
    expect(wrapper.text()).toContain('one@example.invalid')
    expect(wrapper.text()).toContain('admin.accounts.managerImport.pendingNotice')
    expect(wrapper.html()).not.toContain(secret)
    expect(confirmAntigravityManagerImport).not.toHaveBeenCalled()
    expect(wrapper.findAll('tbody input[type="checkbox"]').map(input => (input.element as HTMLInputElement).disabled)).toEqual([false, true, true])
  })

  it('confirms only eligible selected rows and clears sensitive source state after completion', async () => {
    const wrapper = await makePanel()
    await preview(wrapper)
    await button(wrapper, 'confirm').trigger('click')
    await flushPromises()
    expect(confirmAntigravityManagerImport).toHaveBeenCalledWith({
      batch_id: 'batch-one', data: source, selected_indexes: [0], options: { group_ids: [], proxy_id: null, concurrency: 1 }
    })
    expect(wrapper.emitted('imported')).toHaveLength(1)
    expect(wrapper.text()).toContain('admin.accounts.managerImport.issues.verification_required')
    expect(wrapper.html()).not.toContain(secret)
    await button(wrapper, 'anotherFile').trigger('click')
    expect(button(wrapper, 'preview').attributes('disabled')).toBeDefined()
  })

  it('invalidates the batch after changing a destination or selecting a new file', async () => {
    const wrapper = await makePanel()
    await preview(wrapper)
    wrapper.getComponent({ name: 'GroupSelector' }).vm.$emit('update:modelValue', [7])
    await flushPromises()
    expect(wrapper.find('table').exists()).toBe(false)
    await button(wrapper, 'preview').trigger('click')
    await flushPromises()
    expect(previewAntigravityManagerImport).toHaveBeenLastCalledWith({
      data: source, options: { group_ids: [7], proxy_id: null, concurrency: 1 }
    })
    await select(wrapper, '[]', 'different.json')
    expect(wrapper.find('table').exists()).toBe(false)
    expect(confirmAntigravityManagerImport).not.toHaveBeenCalled()
  })

  it('prevents a second confirmation while one is pending', async () => {
    let finish!: (value: Awaited<ReturnType<typeof confirmAntigravityManagerImport>>) => void
    vi.mocked(confirmAntigravityManagerImport).mockImplementation(() => new Promise(resolve => { finish = resolve }))
    const wrapper = await makePanel()
    await preview(wrapper)
    await button(wrapper, 'confirm').trigger('click')
    await wrapper.get('button.btn-primary').trigger('click')
    expect(confirmAntigravityManagerImport).toHaveBeenCalledTimes(1)
    expect(wrapper.emitted('busy-change')?.at(-1)).toEqual([true])
    finish({ batch_id: 'batch-one', created: 1, skipped: 0, errors: 0, replayed: false, rows: [] })
    await flushPromises()
    expect(wrapper.emitted('busy-change')?.at(-1)).toEqual([false])
  })

  it('retries an uncertain confirmation with exactly the same batch and selection', async () => {
    vi.mocked(confirmAntigravityManagerImport).mockRejectedValueOnce({ status: 0, message: secret })
    const wrapper = await makePanel()
    await preview(wrapper)
    await button(wrapper, 'confirm').trigger('click')
    await flushPromises()
    expect(wrapper.text()).not.toContain(secret)
    expect(wrapper.get('tbody input').attributes('disabled')).toBeDefined()
    await button(wrapper, 'retryConfirmation').trigger('click')
    await flushPromises()
    expect(vi.mocked(confirmAntigravityManagerImport).mock.calls[1]).toEqual(vi.mocked(confirmAntigravityManagerImport).mock.calls[0])
  })

  it('requires a new preview when the server rejects an expired or changed batch', async () => {
    vi.mocked(confirmAntigravityManagerImport).mockRejectedValueOnce({ status: 410, reason: 'ANTIGRAVITY_IMPORT_PREVIEW_EXPIRED' })
    const wrapper = await makePanel()
    await preview(wrapper)
    await button(wrapper, 'confirm').trigger('click')
    await flushPromises()
    expect(wrapper.find('table').exists()).toBe(false)
    expect(wrapper.text()).toContain('admin.accounts.managerImport.expired')
    expect(button(wrapper, 'preview').attributes('disabled')).toBeUndefined()
  })

  it('can retrieve an uncertain committed result after the preview deadline', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'Date'] })
    vi.mocked(confirmAntigravityManagerImport).mockRejectedValueOnce({ status: 0 })
    const wrapper = await makePanel()
    await preview(wrapper)
    await button(wrapper, 'confirm').trigger('click')
    await flushPromises()
    await vi.advanceTimersByTimeAsync(901_000)
    expect(button(wrapper, 'retryConfirmation').attributes('disabled')).toBeUndefined()
    await button(wrapper, 'retryConfirmation').trigger('click')
    await flushPromises()
    expect(vi.mocked(confirmAntigravityManagerImport).mock.calls[1]).toEqual(vi.mocked(confirmAntigravityManagerImport).mock.calls[0])
    expect(wrapper.emitted('imported')).toHaveLength(1)
  })

  it('does not submit a locally expired preview', async () => {
    vi.mocked(previewAntigravityManagerImport).mockResolvedValue({ ...makePreview(), expires_at: '2000-01-01T00:00:00Z' })
    const wrapper = await makePanel()
    await preview(wrapper)
    expect(button(wrapper, 'confirm').attributes('disabled')).toBeDefined()
    await button(wrapper, 'confirm').trigger('click')
    expect(confirmAntigravityManagerImport).not.toHaveBeenCalled()
  })

  it('rejects oversized files before reading or uploading them', async () => {
    const wrapper = await makePanel()
    await select(wrapper, source, 'large.json', 10 * 1024 * 1024 + 1)
    expect(wrapper.text()).toContain('admin.accounts.managerImport.tooLarge')
    expect(button(wrapper, 'preview').attributes('disabled')).toBeDefined()
    expect(previewAntigravityManagerImport).not.toHaveBeenCalled()
  })

  it('fails closed when destination choices cannot load', async () => {
    vi.mocked(adminAPI.groups.getAll).mockRejectedValueOnce(new Error(secret))
    const wrapper = await makePanel()
    await select(wrapper)
    expect(wrapper.text()).toContain('admin.accounts.managerImport.optionsFailed')
    expect(wrapper.text()).not.toContain(secret)
    expect(button(wrapper, 'preview').attributes('disabled')).toBeDefined()
    await button(wrapper, 'retry').trigger('click')
    await flushPromises()
    expect(button(wrapper, 'preview').attributes('disabled')).toBeUndefined()
  })

  it('clears the busy notification and ignores a late preview after unmount', async () => {
    let finish!: (value: ReturnType<typeof makePreview>) => void
    vi.mocked(previewAntigravityManagerImport).mockImplementation(() => new Promise(resolve => { finish = resolve }))
    const wrapper = await makePanel()
    await select(wrapper)
    await button(wrapper, 'preview').trigger('click')
    await flushPromises()
    wrapper.unmount()
    finish(makePreview())
    await flushPromises()
    expect(confirmAntigravityManagerImport).not.toHaveBeenCalled()
    expect(wrapper.emitted('imported')).toBeUndefined()
  })
})
