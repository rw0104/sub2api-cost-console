<template>
  <section v-if="supported || errorKey" class="space-y-3 rounded-lg border border-gray-200 p-4 dark:border-dark-600" aria-live="polite">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <h4 class="font-medium text-gray-900 dark:text-white">{{ t(`${prefix}.title`) }}</h4>
      <span v-if="view" class="rounded bg-gray-100 px-2 py-1 text-xs text-gray-700 dark:bg-dark-700 dark:text-dark-200">{{ stateLabel(view.state) }}</span>
    </div>
    <p class="text-xs text-gray-500 dark:text-dark-400">{{ t(`${prefix}.contactNotice`) }}</p>
    <p v-if="view?.state === 'active_verified'" class="text-xs text-amber-700 dark:text-amber-300">{{ t(`${prefix}.activeVerifyNotice`) }}</p>
    <p v-if="view?.reason" class="text-sm text-gray-700 dark:text-dark-200">{{ reasonLabel(view.reason) }}</p>
    <p v-if="errorKey" role="alert" class="text-sm text-amber-700 dark:text-amber-300">{{ t(`${prefix}.${errorKey}`) }}</p>
    <dl v-if="view?.verified_email || view?.verified_at" class="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1 text-sm">
      <template v-if="view.verified_email">
        <dt class="text-gray-500 dark:text-dark-400">{{ t(`${prefix}.verifiedEmail`) }}</dt>
        <dd class="break-all text-gray-800 dark:text-dark-100">{{ view.verified_email }}</dd>
      </template>
      <template v-if="view.verified_at">
        <dt class="text-gray-500 dark:text-dark-400">{{ t(`${prefix}.verifiedAt`) }}</dt>
        <dd class="text-gray-800 dark:text-dark-100">{{ displayTime(view.verified_at) }}</dd>
      </template>
    </dl>
    <div v-if="view?.quota" class="space-y-2">
      <p class="text-xs text-gray-500 dark:text-dark-400">{{ t(`${prefix}.quotaObserved`, { time: displayTime(view.quota.observed_at) }) }}</p>
      <div class="max-h-44 overflow-auto rounded border border-gray-200 dark:border-dark-600">
        <table class="w-full text-left text-xs">
          <thead class="bg-gray-50 text-gray-600 dark:bg-dark-800 dark:text-dark-300">
            <tr><th class="px-3 py-2">{{ t(`${prefix}.model`) }}</th><th class="px-3 py-2">{{ t(`${prefix}.remaining`) }}</th><th class="px-3 py-2">{{ t(`${prefix}.resetAt`) }}</th></tr>
          </thead>
          <tbody class="divide-y divide-gray-100 dark:divide-dark-700">
            <tr v-for="[model, quota] in modelQuotas" :key="model">
              <td class="break-all px-3 py-2 text-gray-800 dark:text-dark-100">{{ model }}</td>
              <td class="px-3 py-2 text-gray-700 dark:text-dark-200">{{ remainingLabel(quota.remaining_fraction) }}</td>
              <td class="px-3 py-2 text-gray-500 dark:text-dark-400">{{ displayTime(quota.reset_time) }}</td>
            </tr>
          </tbody>
        </table>
      </div>
      <p class="text-xs text-gray-500 dark:text-dark-400">{{ t(`${prefix}.quotaNotice`) }}</p>
    </div>
    <p v-if="view?.state === 'verified_ready' && view.can_activate" class="text-sm text-emerald-700 dark:text-emerald-300">{{ t(`${prefix}.readyNotice`) }}</p>
    <p v-if="pendingVerify || pendingActivation" class="text-xs text-gray-600 dark:text-dark-300">{{ t(`${prefix}.sameOperationNotice`) }}</p>
    <div class="flex flex-wrap gap-2">
      <button type="button" class="btn btn-secondary" :disabled="busy" @click="loadState()">{{ t(`${prefix}.refresh`) }}</button>
      <button v-if="phase === 'verifying' || phase === 'activating'" type="button" class="btn btn-secondary" @click="cancelMutation">{{ t(`${prefix}.cancel`) }}</button>
      <template v-else-if="view">
        <button v-if="pendingVerify" type="button" class="btn btn-primary" :disabled="busy || disabled" @click="verify(true)">{{ t(`${prefix}.retryOperation`) }}</button>
        <button v-else-if="canVerify" type="button" class="btn btn-secondary" :disabled="busy || disabled" @click="verify(false)">{{ t(`${prefix}.verify`) }}</button>
        <button v-if="canActivate" type="button" class="btn btn-primary" :disabled="busy || disabled" @click="activate">{{ t(pendingActivation ? `${prefix}.retryActivation` : `${prefix}.activate`) }}</button>
      </template>
    </div>
    <p v-if="phase === 'verifying'" class="text-xs text-gray-500 dark:text-dark-400">{{ t(`${prefix}.verifyingNotice`) }}</p>
  </section>
</template>

<script setup lang="ts">
import { computed, onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  activateAntigravityManagerAccount,
  getAntigravityManagerVerification,
  verifyAntigravityManagerAccount,
  type AntigravityManagerActivateRequest,
  type AntigravityManagerVerificationView,
  type AntigravityManagerVerifyRequest
} from '@/api/admin/antigravityManagerVerification'

const props = withDefaults(defineProps<{ accountId: number; accountUpdatedAt?: string; disabled?: boolean }>(), { accountUpdatedAt: '', disabled: false })
const emit = defineEmits<{
  updated: [view: AntigravityManagerVerificationView]
  'mutation-started': []
  'busy-change': [busy: boolean]
}>()
const { t } = useI18n()
const prefix = 'admin.accounts.managerVerification'
const supported = ref(false)
const view = ref<AntigravityManagerVerificationView | null>(null)
const phase = ref<'idle' | 'loading' | 'verifying' | 'activating'>('idle')
const errorKey = ref('')
const pendingVerify = ref<AntigravityManagerVerifyRequest | null>(null)
const pendingActivation = ref<AntigravityManagerActivateRequest | null>(null)
const busy = computed(() => phase.value !== 'idle')
const canVerify = computed(() => !!view.value && !pendingVerify.value && !pendingActivation.value && view.value.state !== 'verification_in_progress')
const canActivate = computed(() => !!view.value && !pendingVerify.value && (!!pendingActivation.value || (view.value.state === 'verified_ready' && view.value.can_activate && !!view.value.verification_id)))
const modelQuotas = computed(() => Object.entries(view.value?.quota?.models ?? {}).sort(([a], [b]) => a.localeCompare(b)))
let readController: AbortController | null = null
let mutationController: AbortController | null = null
let poll: ReturnType<typeof setTimeout> | undefined
let disposed = false
let generation = 0

watch(busy, value => emit('busy-change', value), { flush: 'sync' })
watch(() => props.accountId, () => {
  generation++
  readController?.abort()
  mutationController?.abort()
  clearTimeout(poll)
  view.value = null
  supported.value = false
  pendingVerify.value = null
  pendingActivation.value = null
  phase.value = 'idle'
  errorKey.value = ''
  void loadState()
}, { immediate: true })

function schedulePoll() {
  clearTimeout(poll)
  if (view.value?.state === 'verification_in_progress' && !disposed) {
    poll = setTimeout(() => { void loadState(true) }, 2000)
  }
}

function applyView(next: AntigravityManagerVerificationView, mutated = false) {
  const previousVersion = view.value?.account_updated_at || props.accountUpdatedAt
  view.value = next
  supported.value = true
  if (mutated || (previousVersion && previousVersion !== next.account_updated_at)) emit('updated', next)
}

async function loadState(keepError = false) {
  if (disposed || phase.value === 'verifying' || phase.value === 'activating') return
  const requestGeneration = generation
  readController?.abort()
  const controller = new AbortController()
  readController = controller
  phase.value = 'loading'
  if (!keepError) errorKey.value = ''
  try {
    const next = await getAntigravityManagerVerification(props.accountId, controller.signal)
    if (disposed || requestGeneration !== generation || controller.signal.aborted) return
    applyView(next)
  } catch (error: unknown) {
    if (disposed || requestGeneration !== generation || controller.signal.aborted) return
    if (errorStatus(error) === 404) {
      supported.value = false
      view.value = null
      errorKey.value = ''
      pendingVerify.value = null
      pendingActivation.value = null
    } else {
      errorKey.value = errorStatus(error) === 403 ? 'permissionDenied' : 'loadFailed'
    }
  } finally {
    if (!disposed && requestGeneration === generation && readController === controller) {
      phase.value = 'idle'
      readController = null
      schedulePoll()
    }
  }
}

async function verify(retry: boolean) {
  if (busy.value || disposed || props.disabled || !view.value) return
  if (!retry) {
    if (!canVerify.value) return
    if (typeof crypto.randomUUID !== 'function') {
      errorKey.value = 'secureContextRequired'
      return
    }
    pendingVerify.value = { operation_id: crypto.randomUUID(), expected_updated_at: view.value.account_updated_at }
  }
  if (!pendingVerify.value) return
  await mutate('verifying', signal => verifyAntigravityManagerAccount(props.accountId, pendingVerify.value!, signal))
}

async function activate() {
  if (busy.value || disposed || props.disabled || !view.value || !canActivate.value) return
  if (!pendingActivation.value) {
    pendingActivation.value = { verification_id: view.value.verification_id!, expected_updated_at: view.value.account_updated_at }
  }
  await mutate('activating', signal => activateAntigravityManagerAccount(props.accountId, pendingActivation.value!, signal))
}

async function mutate(action: 'verifying' | 'activating', send: (signal: AbortSignal) => Promise<AntigravityManagerVerificationView>) {
  const requestGeneration = generation
  clearTimeout(poll)
  readController?.abort()
  const controller = new AbortController()
  mutationController = controller
  phase.value = action
  errorKey.value = ''
  emit('mutation-started')
  let readAfter = false
  try {
    const next = await send(controller.signal)
    if (disposed || requestGeneration !== generation) return
    applyView(next, true)
    if (action === 'verifying' && next.state !== 'verification_in_progress') pendingVerify.value = null
    if (action === 'activating') pendingActivation.value = null
  } catch (error: unknown) {
    if (disposed || requestGeneration !== generation) return
    const status = errorStatus(error)
    const reason = errorReason(error)
    if (controller.signal.aborted) {
      errorKey.value = 'cancelRequested'
      readAfter = true
    } else if (status === 409) {
      errorKey.value = 'stateChanged'
      if (reason !== 'ANTIGRAVITY_VERIFICATION_BUSY') {
        pendingVerify.value = null
        pendingActivation.value = null
      }
      readAfter = true
    } else if (status === 400 || status === 403 || status === 404) {
      pendingVerify.value = null
      pendingActivation.value = null
      errorKey.value = status === 403 ? 'permissionDenied' : 'requestRejected'
      readAfter = status !== 403
    } else {
      errorKey.value = 'resultUnknown'
    }
  } finally {
    if (!disposed && requestGeneration === generation && mutationController === controller) {
      mutationController = null
      phase.value = 'idle'
      if (readAfter) await loadState(true)
      else schedulePoll()
    }
  }
}

function cancelMutation() {
  mutationController?.abort()
}

function errorStatus(error: unknown): number | undefined {
  return typeof error === 'object' && error !== null && 'status' in error && typeof error.status === 'number' ? error.status : undefined
}

function errorReason(error: unknown): string {
  return typeof error === 'object' && error !== null && 'reason' in error && typeof error.reason === 'string' ? error.reason : ''
}

function stateLabel(state: string): string {
  const known = ['pending_verification', 'verification_in_progress', 'credential_invalid', 'identity_incomplete', 'identity_conflict', 'project_required', 'verified_quota_unknown', 'verified_no_capacity', 'verified_ready', 'active_verified', 'verification_failed', 'cancelled']
  return t(`${prefix}.states.${known.includes(state) ? state : 'unknown'}`)
}

function reasonLabel(reason: string): string {
  const known = ['verification_required', 'verified_identity_required', 'import_email_mismatch', 'identity_already_bound', 'project_missing', 'quota_missing', 'quota_unknown', 'quota_exhausted', 'quota_reserve', 'quota_reserve_observed', 'account_changed', 'verification_expired', 'credential_expired', 'credential_invalid', 'proxy_unavailable', 'group_required', 'no_eligible_model', 'verification_actor_mismatch', 'verification_lease_expired', 'cancelled', 'deadline_exceeded', 'forbidden', 'rate_limited', 'upstream_unavailable']
  return t(`${prefix}.reasons.${known.includes(reason) ? reason : 'unknown'}`)
}

function displayTime(value?: string): string {
  if (!value) return t(`${prefix}.unknown`)
  const parsed = new Date(value)
  return Number.isNaN(parsed.getTime()) ? t(`${prefix}.unknown`) : parsed.toLocaleString()
}

function remainingLabel(value?: number): string {
  return typeof value === 'number' && Number.isFinite(value) && value >= 0 && value <= 1 ? `${Math.round(value * 1000) / 10}%` : t(`${prefix}.unknown`)
}

onUnmounted(() => {
  disposed = true
  generation++
  clearTimeout(poll)
  readController?.abort()
  mutationController?.abort()
  pendingVerify.value = null
  pendingActivation.value = null
  emit('busy-change', false)
})
</script>
