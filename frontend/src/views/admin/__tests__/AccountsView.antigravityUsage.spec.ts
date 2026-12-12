import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, shallowMount } from '@vue/test-utils'
import AccountsView from '../AccountsView.vue'
import AccountUsageCell from '@/components/account/AccountUsageCell.vue'

const { list, getBatchUsage, getUsage } = vi.hoisted(() => ({
  list: vi.fn(), getBatchUsage: vi.fn(), getUsage: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      list, getBatchUsage, getUsage,
      getBatchTodayStats: async () => ({ stats: {} }),
      getUpstreamBillingProbeSettings: async () => ({ enabled: true })
    },
    proxies: { getAllWithCount: async () => [] },
    groups: { getAll: async () => [] }
  }
}))
vi.mock('@/stores/app', () => ({
  useAppStore: () => ({ showError: vi.fn(), showWarning: vi.fn(), showSuccess: vi.fn(), showInfo: vi.fn() })
}))
vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({ token: 'test-only', isSimpleMode: false })
}))
vi.mock('vue-i18n', async () => ({
  ...await vi.importActual<typeof import('vue-i18n')>('vue-i18n'),
  useI18n: () => ({ t: (key: string) => key })
}))

const original = {
  id: 408, name: 'sample', platform: 'antigravity', type: 'oauth', status: 'active',
  schedulable: true, concurrency: 1, priority: 1, group_ids: [], updated_at: '2026-12-11T02:10:00Z',
  credentials: { plan_type: 'Ultra' }, extra: { load_code_assist: { currentTier: { id: 'free-tier' } } }
}
const measured = { source: 'active', subscription_tier: 'PRO', updated_at: '2026-12-11T02:14:00Z' }
const replacement = { ...original, updated_at: '2026-12-11T02:15:00Z', status: 'inactive', schedulable: false }

async function settle() {
  await flushPromises()
  await vi.advanceTimersByTimeAsync(1)
  await flushPromises()
}

function mountList() {
  return shallowMount(AccountsView, {
    global: {
      stubs: {
        AppLayout: { template: '<div><slot /></div>' },
        TablePageLayout: { template: '<div><slot name="table" /></div>' },
        DataTable: {
          props: ['data'],
          template: `<div><div v-for="row in data" :key="row.id">
            <div data-test="platform"><slot name="cell-platform_type" :row="row" /></div>
            <slot name="cell-usage" :row="row" />
          </div></div>`
        },
        PlatformTypeBadge: { props: ['planType'], template: '<span>{{ planType }}</span>' },
        AccountUsageCell: false
      }
    }
  })
}

describe('Antigravity OAuth usage in the account list', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    vi.spyOn(window, 'matchMedia').mockImplementation(() => ({
      matches: true, addEventListener: vi.fn(), removeEventListener: vi.fn()
    }) as unknown as MediaQueryList)
    localStorage.clear()
    list.mockReset().mockResolvedValue({ items: [original], total: 1, page: 1, page_size: 20, pages: 1 })
    getBatchUsage.mockReset().mockResolvedValue({ usage: { 408: measured }, errors: {} })
    getUsage.mockReset()
  })
  afterEach(() => {
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('uses one live tier and retains a successful manual query when the batch cache is consulted again', async () => {
    const wrapper = mountList()
    await settle()
    const platform = () => wrapper.get('[data-test="platform"]').text()
    expect(platform()).toBe('Pro')
    expect(wrapper.getComponent(AccountUsageCell).text()).toContain('admin.accounts.tier.pro')
    getUsage.mockResolvedValueOnce({ ...measured, subscription_tier: 'ULTRA', updated_at: '2026-12-11T02:14:30Z' })
    await wrapper.get('[data-testid="antigravity-active-query"]').trigger('click')
    await settle()
    expect(getUsage).toHaveBeenCalledWith(original.id, 'active', true)
    expect(platform()).toBe('Ultra')
    const cell = wrapper.getComponent(AccountUsageCell)
    cell.props('requestBatchedUsage')?.(cell.props('account'))
    await settle()
    expect(getBatchUsage).toHaveBeenCalledTimes(1)
    expect(platform()).toBe('Ultra')
    expect(cell.text()).toContain('admin.accounts.tier.ultra')
    wrapper.unmount()
  })

  it('cannot restore a previous tier or credits from an active query after a same-ID replacement', async () => {
    const wrapper = mountList()
    await settle()
    let finish!: (result: object) => void
    getUsage.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    await wrapper.get('[data-testid="antigravity-active-query"]').trigger('click')
    await flushPromises()
    getBatchUsage.mockResolvedValue({ usage: { 408: { error_code: 'verification_required' } }, errors: {} })
    wrapper.getComponent(AccountUsageCell).vm.$emit('account-updated', replacement)
    await settle()
    expect(getBatchUsage).toHaveBeenCalledTimes(2)
    expect(getBatchUsage).toHaveBeenLastCalledWith([408], false)
    finish({ ...measured, ai_credits: [{ credit_type: 'OLD_CREDIT', amount: 83 }] })
    await settle()
    expect(wrapper.get('[data-test="platform"]').text()).toBe('')
    const cell = wrapper.getComponent(AccountUsageCell)
    expect(cell.text()).toContain('admin.accounts.antigravityUsage.verification_required')
    expect(cell.text()).not.toContain('OLD_CREDIT')
    expect(cell.text()).not.toContain('admin.accounts.tier.pro')
    wrapper.unmount()
  })

  it('discards a slower batch when a manual result has already replaced it', async () => {
    const wrapper = mountList()
    await settle()
    const cell = wrapper.getComponent(AccountUsageCell)
    let finishManual!: (result: object) => void
    let finishBatch!: (result: object) => void
    getUsage.mockReturnValueOnce(new Promise(resolve => { finishManual = resolve }))
    getBatchUsage.mockReturnValueOnce(new Promise(resolve => { finishBatch = resolve }))
    await wrapper.get('[data-testid="antigravity-active-query"]').trigger('click')
    cell.props('requestBatchedUsage')?.(cell.props('account'), { force: true })
    await settle()
    expect(getBatchUsage).toHaveBeenLastCalledWith([408], true)
    finishManual({ ...measured, subscription_tier: 'ULTRA' })
    await settle()
    finishBatch({ usage: { 408: measured }, errors: {} })
    await settle()
    expect(wrapper.get('[data-test="platform"]').text()).toBe('Ultra')
    expect(cell.text()).toContain('admin.accounts.tier.ultra')
    expect(cell.props('batchedUsageLoading')).toBe(false)
    wrapper.unmount()
  })
})
