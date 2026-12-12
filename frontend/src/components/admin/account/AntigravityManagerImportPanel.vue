<template>
  <div class="space-y-4">
    <p v-if="!result" class="text-sm text-gray-600 dark:text-dark-300">{{ t(`${prefix}.description`) }}</p>
    <div v-if="!result" class="rounded-lg border border-amber-200 bg-amber-50 p-3 text-sm text-amber-800 dark:border-amber-800 dark:bg-amber-900/20 dark:text-amber-200">
      {{ t(`${prefix}.pendingNotice`) }}
    </div>

    <fieldset v-if="!result" :disabled="busy || confirmationStarted || !!replacement" class="space-y-4 disabled:opacity-70">
      <div>
        <label for="antigravity-manager-file" class="input-label">{{ t(`${prefix}.file`) }}</label>
        <input
          id="antigravity-manager-file" ref="fileInput" type="file" accept="application/json,.json"
          class="input block w-full" @change="selectFile"
        />
        <p class="mt-1 text-xs text-gray-500 dark:text-dark-400">{{ t(`${prefix}.limits`) }}</p>
      </div>
      <GroupSelector :model-value="groupIDs" :groups="groups" platform="antigravity" @update:model-value="!replacement && !busy && !confirmationStarted && (groupIDs = $event)" />
      <p class="text-xs text-gray-500 dark:text-dark-400">{{ t(`${prefix}.groupsHint`) }}</p>
      <div class="grid grid-cols-1 gap-4 sm:grid-cols-2">
        <div>
          <label class="input-label">{{ t('admin.accounts.proxy') }}</label>
          <ProxySelector :model-value="proxyID" :proxies="proxies" :disabled="busy || confirmationStarted || !!replacement" @update:model-value="!replacement && !busy && !confirmationStarted && (proxyID = $event)" />
        </div>
        <div>
          <label for="antigravity-manager-concurrency" class="input-label">{{ t(`${prefix}.concurrency`) }}</label>
          <input id="antigravity-manager-concurrency" v-model.number="concurrency" type="number" min="1" max="256" class="input w-full" />
        </div>
      </div>
    </fieldset>

    <div v-if="optionsError" role="alert" class="text-sm text-red-600 dark:text-red-400">
      {{ t(`${prefix}.optionsFailed`) }}
      <button type="button" class="ml-2 underline" :disabled="busy" @click="loadOptions">{{ t(`${prefix}.retry`) }}</button>
    </div>
    <p v-if="errorKey" role="alert" class="text-sm text-red-600 dark:text-red-400">{{ t(`${prefix}.${errorKey}`) }}</p>

    <section v-if="preview && !result" class="space-y-3" aria-live="polite">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <h4 class="font-medium text-gray-900 dark:text-white">{{ t(`${prefix}.previewTitle`) }}</h4>
        <span class="text-xs text-gray-500 dark:text-dark-400">{{ t(`${prefix}.selection`, { selected: selectedIndexes.length, total: preview.rows.length }) }}</span>
      </div>
      <p class="text-xs text-gray-500 dark:text-dark-400">{{ t(`${prefix}.unverifiedEmail`) }}</p>
      <p v-if="expired && !confirmationStarted && !replacement?.operationId" role="alert" class="text-sm text-amber-700 dark:text-amber-300">{{ t(`${prefix}.expired`) }}</p>
      <div class="max-h-72 overflow-auto rounded-lg border border-gray-200 dark:border-dark-600">
        <table class="w-full text-left text-sm">
          <thead class="sticky top-0 bg-gray-50 text-gray-600 dark:bg-dark-800 dark:text-dark-300">
            <tr>
              <th class="w-10 p-3">
                <input type="checkbox" :checked="allSelected" :disabled="busy || confirmationStarted || !!replacement || expired || candidateIndexes.length === 0" :aria-label="t(`${prefix}.selectAll`)" @change="toggleAll" />
              </th>
              <th class="p-3">{{ t(`${prefix}.account`) }}</th>
              <th class="p-3">{{ t(`${prefix}.status`) }}</th>
            </tr>
          </thead>
          <tbody class="divide-y divide-gray-100 dark:divide-dark-700">
            <tr v-for="row in preview.rows" :key="row.index">
              <td class="p-3 align-top">
                <input v-model="selectedIndexes" type="checkbox" :value="row.index" :disabled="row.state !== 'candidate' || busy || confirmationStarted || !!replacement || expired" :aria-label="t(`${prefix}.selectRow`, { index: row.index + 1 })" />
              </td>
              <td class="max-w-56 break-all p-3 align-top text-gray-900 dark:text-dark-100">
                <span class="mr-1 text-xs text-gray-400">{{ row.index + 1 }}.</span>{{ row.email || t(`${prefix}.unavailableEmail`) }}
                <span v-if="row.existing_account_id" class="mt-1 block text-xs text-gray-500">{{ t(`${prefix}.existingAccount`, { id: row.existing_account_id }) }}</span>
              </td>
              <td v-if="replacedRows[row.index]" class="p-3 align-top text-emerald-700 dark:text-emerald-300">
                {{ t(`${prefix}.replacement.success`) }}
              </td>
              <td v-else class="p-3 align-top">
                <span :class="row.state === 'candidate' ? 'text-emerald-700 dark:text-emerald-300' : 'text-gray-600 dark:text-dark-300'">{{ stateLabel(row.state) }}</span>
                <p v-if="row.error_code" class="mt-1 text-xs text-gray-500 dark:text-dark-400">{{ issueLabel(row.error_code) }}</p>
                <button
                  v-if="canOfferReplacement(row)" type="button"
                  class="mt-2 text-xs font-medium text-primary-700 underline dark:text-primary-300"
                  :disabled="busy || confirmationStarted || !!replacement || expired"
                  @click="chooseReplacement(row)"
                >{{ t(`${prefix}.replacement.review`) }}</button>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
      <section v-if="replacement" class="space-y-3 rounded-lg border border-amber-300 p-3 dark:border-amber-700">
        <h5 class="break-all text-sm font-medium">{{ t(`${prefix}.replacement.target`, { id: replacement.accountId, email: replacement.email }) }}</h5>
        <p class="text-xs text-gray-700 dark:text-dark-200">{{ t(`${prefix}.replacement.notice`) }}</p>
        <p v-if="replacement.operationId && !busy" role="alert" class="text-xs text-amber-700 dark:text-amber-300">
          {{ t(`${prefix}.replacement.uncertain`) }}
        </p>
        <div class="flex flex-wrap justify-end gap-2">
          <button v-if="!replacement.operationId" type="button" class="btn btn-secondary" :disabled="busy" @click="replacement = null">{{ t('common.cancel') }}</button>
          <button type="button" class="btn btn-primary" :disabled="busy || (expired && !replacement.operationId)" @click="confirmReplacement">
            {{ t(busy ? `${prefix}.working` : replacement.operationId ? `${prefix}.replacement.retry` : `${prefix}.replacement.confirm`) }}
          </button>
        </div>
      </section>
      <p v-if="confirmationStarted" class="text-xs text-gray-600 dark:text-dark-300">{{ t(`${prefix}.retryConfirmationHint`) }}</p>
    </section>

    <section v-if="Object.keys(replacedRows).length" class="space-y-2" aria-live="polite">
      <div v-for="row in replacedRows" :key="row.accountId" class="rounded-lg border border-gray-200 p-3 dark:border-dark-600">
        <p class="break-all text-sm">{{ t(`${prefix}.replacement.completed`, { id: row.accountId, email: row.email }) }}</p>
        <p v-if="row.replayed" class="mt-1 text-xs text-gray-500">{{ t(`${prefix}.replacement.replayed`) }}</p>
        <details class="mt-2" @toggle="expandedReplacements[row.accountId] = ($event.target as HTMLDetailsElement).open">
          <summary class="cursor-pointer text-sm text-primary-600 dark:text-primary-400">{{ t('admin.accounts.managerVerification.open') }}</summary>
          <AntigravityManagerVerificationPanel
            v-if="expandedReplacements[row.accountId]"
            :account-id="row.accountId" :disabled="!!replacement || busy || (confirmationStarted && !result)"
            class="mt-2" @updated="emit('imported')"
          />
        </details>
      </div>
    </section>

    <section v-if="result" class="space-y-3 rounded-lg border border-gray-200 p-4 dark:border-dark-600" aria-live="polite">
      <h4 class="font-medium text-gray-900 dark:text-white">{{ t(`${prefix}.resultTitle`) }}</h4>
      <p class="text-sm text-gray-700 dark:text-dark-200">{{ t(`${prefix}.resultSummary`, { created: result.created, skipped: result.skipped, errors: result.errors }) }}</p>
      <p v-if="result.replayed" class="text-xs text-gray-500 dark:text-dark-400">{{ t(`${prefix}.replayed`) }}</p>
      <ul class="space-y-2 text-sm">
        <li v-for="row in result.rows" :key="row.index">
          <span class="break-all text-gray-700 dark:text-dark-200">{{ row.email || t(`${prefix}.unavailableEmail`) }}</span>
          <span class="ml-2 text-gray-500 dark:text-dark-400">{{ resultLabel(row.status) }}{{ row.account_id ? ` #${row.account_id}` : '' }}</span>
          <p v-if="row.error_code && (!row.account_id || !expandedVerificationIDs[row.account_id])" class="text-xs text-gray-500 dark:text-dark-400">{{ issueLabel(row.error_code) }}</p>
          <details
            v-if="row.status === 'created' && row.account_id"
            class="mt-2"
            @toggle="expandedVerificationIDs[row.account_id] = ($event.target as HTMLDetailsElement).open"
          >
            <summary class="cursor-pointer text-primary-600 dark:text-primary-400">{{ t('admin.accounts.managerVerification.open') }}</summary>
            <AntigravityManagerVerificationPanel
              v-if="expandedVerificationIDs[row.account_id]"
              :account-id="row.account_id"
              class="mt-2"
              @updated="emit('imported')"
            />
          </details>
        </li>
      </ul>
    </section>

    <div class="flex flex-wrap justify-end gap-3 border-t border-gray-100 pt-4 dark:border-dark-700">
      <button v-if="result" type="button" class="btn btn-secondary" @click="reset">{{ t(`${prefix}.anotherFile`) }}</button>
      <button v-else-if="!confirmationStarted" type="button" class="btn btn-secondary" :disabled="!!replacement || busy || optionsLoading || optionsError || !sourceFile || !validConcurrency" @click="requestPreview">
        {{ busy ? t(`${prefix}.working`) : t(`${prefix}.preview`) }}
      </button>
      <button v-if="preview && !result" type="button" class="btn btn-primary" :disabled="!!replacement || busy || (expired && !confirmationStarted) || selectedIndexes.length === 0" @click="confirmImport">
        {{ busy ? t(`${prefix}.working`) : t(confirmationStarted ? `${prefix}.retryConfirmation` : `${prefix}.confirm`, { count: selectedIndexes.length }) }}
      </button>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, defineAsyncComponent, onMounted, onUnmounted, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import GroupSelector from '@/components/common/GroupSelector.vue'
import ProxySelector from '@/components/common/ProxySelector.vue'
import { adminAPI } from '@/api/admin'
import {
  previewAntigravityManagerImport,
  confirmAntigravityManagerImport,
  replaceAntigravityManagerCredentials,
  type AntigravityManagerImportPreviewRow,
  type AntigravityManagerImportOptions,
  type AntigravityManagerImportPreview,
  type AntigravityManagerImportResult
} from '@/api/admin/accounts'
import type { AdminGroup, Proxy } from '@/types'

const emit = defineEmits<{ imported: []; 'busy-change': [busy: boolean] }>()
const AntigravityManagerVerificationPanel = defineAsyncComponent(() => import('./AntigravityManagerVerificationPanel.vue'))
const expandedVerificationIDs = ref<Record<number, boolean>>({})
const { t } = useI18n()
const prefix = 'admin.accounts.managerImport'
const maxBytes = 10 * 1024 * 1024
const fileInput = ref<HTMLInputElement | null>(null)
const sourceFile = ref<File | null>(null)
let sourceText = ''
let frozenOptions: AntigravityManagerImportOptions | null = null
let mounted = true
const groups = ref<AdminGroup[]>([])
const proxies = ref<Proxy[]>([])
const groupIDs = ref<number[]>([])
const proxyID = ref<number | null>(null)
const concurrency = ref(1)
const optionsLoading = ref(false)
const optionsError = ref(false)
const busy = ref(false)
const errorKey = ref('')
const preview = ref<AntigravityManagerImportPreview | null>(null)
const result = ref<AntigravityManagerImportResult | null>(null)
const selectedIndexes = ref<number[]>([])
const confirmationStarted = ref(false)
interface ReplacementTarget {
  index: number
  email: string
  accountId: number
  version: string
  operationId?: string
}
const replacement = ref<ReplacementTarget | null>(null)
const replacedRows = ref<Record<number, { accountId: number; email: string; replayed: boolean }>>({})
const expandedReplacements = ref<Record<number, boolean>>({})
const closedTargets = ref(new Set<number>())
const now = ref(Date.now())
const clock = setInterval(() => { now.value = Date.now() }, 1000)
const expired = computed(() => !!preview.value && (!Number.isFinite(Date.parse(preview.value.expires_at)) || now.value >= Date.parse(preview.value.expires_at)))
const validConcurrency = computed(() => Number.isInteger(concurrency.value) && concurrency.value >= 1 && concurrency.value <= 256)
const candidateIndexes = computed(() => preview.value?.rows.filter(row => row.state === 'candidate').map(row => row.index) ?? [])
const allSelected = computed(() => candidateIndexes.value.length > 0 && candidateIndexes.value.every(index => selectedIndexes.value.includes(index)))

watch(busy, value => emit('busy-change', value), { flush: 'sync' })
watch([groupIDs, proxyID, concurrency], invalidatePreview, { deep: true, flush: 'sync' })
watch(result, () => { expandedVerificationIDs.value = {} })

function invalidatePreview() {
  replacement.value = null
  replacedRows.value = {}
  closedTargets.value.clear()
  expandedReplacements.value = {}
  expandedVerificationIDs.value = {}
  preview.value = null
  result.value = null
  selectedIndexes.value = []
  sourceText = ''
  frozenOptions = null
  confirmationStarted.value = false
  errorKey.value = ''
}

function selectFile(event: Event) {
  if (busy.value || confirmationStarted.value || replacement.value) return
  invalidatePreview()
  const files = (event.target as HTMLInputElement).files
  sourceFile.value = null
  if (!files || files.length !== 1) {
    errorKey.value = 'selectFile'
    return
  }
  const file = files[0]
  if (!file.name.toLowerCase().endsWith('.json') && file.type !== 'application/json') {
    errorKey.value = 'invalidFile'
  } else if (file.size > maxBytes) {
    errorKey.value = 'tooLarge'
  } else {
    sourceFile.value = file
  }
}

async function loadOptions() {
  optionsLoading.value = true
  optionsError.value = false
  try {
    const [loadedGroups, loadedProxies] = await Promise.all([adminAPI.groups.getAll(), adminAPI.proxies.getAll()])
    if (!mounted) return
    groups.value = loadedGroups
    proxies.value = loadedProxies
  } catch {
    if (mounted) optionsError.value = true
  } finally {
    if (mounted) optionsLoading.value = false
  }
}

async function requestPreview() {
  if (busy.value || confirmationStarted.value || replacement.value || !sourceFile.value || !validConcurrency.value || optionsLoading.value || optionsError.value) return
  const file = sourceFile.value
  invalidatePreview()
  busy.value = true
  try {
    const raw = await readFile(file)
    if (!mounted) return
    const options: AntigravityManagerImportOptions = { group_ids: [...groupIDs.value], proxy_id: proxyID.value, concurrency: concurrency.value }
    const response = await previewAntigravityManagerImport({ data: raw, options })
    if (!mounted) return
    sourceText = raw
    frozenOptions = options
    now.value = Date.now()
    preview.value = response
    selectedIndexes.value = response.rows.filter(row => row.state === 'candidate').map(row => row.index)
  } catch (error: unknown) {
    if (mounted) handleError(error)
  } finally {
    if (mounted) busy.value = false
  }
}

type ConflictRow = AntigravityManagerImportPreviewRow & {
  email: string
  existing_account_id: number
  existing_updated_at: string
}

function canOfferReplacement(row: AntigravityManagerImportPreviewRow): row is ConflictRow {
  return row.state === 'conflict' && !!row.email &&
    typeof row.existing_account_id === 'number' && Number.isSafeInteger(row.existing_account_id) &&
    row.existing_account_id > 0 && !closedTargets.value.has(row.existing_account_id) &&
    !!row.existing_updated_at && Number.isFinite(Date.parse(row.existing_updated_at))
}

function chooseReplacement(row: AntigravityManagerImportPreviewRow) {
  if (busy.value || replacement.value || confirmationStarted.value || expired.value || !canOfferReplacement(row)) return
  errorKey.value = ''
  replacement.value = {
    index: row.index,
    accountId: row.existing_account_id,
    version: row.existing_updated_at,
    email: row.email
  }
}

async function confirmReplacement() {
  const target = replacement.value
  if (!target || !preview.value || !sourceText || busy.value || confirmationStarted.value) return
  if (!target.operationId) {
    if (expired.value || Date.now() >= Date.parse(preview.value.expires_at)) return
    if (typeof crypto.randomUUID !== 'function') {
      errorKey.value = 'replacement.secureContext'
      return
    }
    target.operationId = crypto.randomUUID()
  }
  busy.value = true
  errorKey.value = ''
  try {
    const response = await replaceAntigravityManagerCredentials({
      batch_id: preview.value.batch_id,
      data: sourceText,
      index: target.index,
      target_account_id: target.accountId,
      expected_updated_at: target.version,
      operation_id: target.operationId
    })
    if (!mounted || replacement.value !== target || response.status !== 'replaced' || response.account_id !== target.accountId) return
    replacedRows.value[target.index] = { accountId: target.accountId, email: target.email, replayed: response.replayed }
    closedTargets.value.add(target.accountId)
    replacement.value = null
    emit('imported')
  } catch (error: unknown) {
    if (!mounted || replacement.value !== target) return
    const status = typeof error === 'object' && error !== null && 'status' in error ? error.status : undefined
    const reason = typeof error === 'object' && error !== null && 'reason' in error && typeof error.reason === 'string' ? error.reason : ''
    // A timeout or a lost response may follow a successful change. Preserve
    // this operation and its version so the server can return the receipt.
    if (reason === 'ANTIGRAVITY_IMPORT_REPLACEMENT_BUSY' || typeof status !== 'number' ||
        !status || status >= 500 || status === 408 || status === 429) return
    const known: Record<string, string> = {
      ANTIGRAVITY_IMPORT_REPLACEMENT_REAUTHORIZE: 'replacement.sourceReauthorize',
      ANTIGRAVITY_IMPORT_TARGET_REAUTHORIZE: 'replacement.targetReauthorize',
      ANTIGRAVITY_IMPORT_IDENTITY_MISMATCH: 'replacement.identityMismatch',
      ANTIGRAVITY_IMPORT_IDENTITY_CONFLICT: 'replacement.identityConflict',
      ANTIGRAVITY_IMPORT_PROXY_UNAVAILABLE: 'replacement.proxyUnavailable',
      ANTIGRAVITY_IMPORT_BATCH_NOT_FOUND: 'expired',
      ANTIGRAVITY_IMPORT_PREVIEW_EXPIRED: 'expired',
      ANTIGRAVITY_IMPORT_PREVIEW_MISMATCH: 'expired',
      ANTIGRAVITY_IMPORT_TARGET_CHANGED: 'replacement.targetChanged',
      ANTIGRAVITY_IMPORT_REPLACEMENT_MISMATCH: 'replacement.targetChanged'
    }
    errorKey.value = status === 403 ? 'permissionDenied' : (known[reason] ?? 'replacement.rejected')
    closedTargets.value.add(target.accountId)
    replacement.value = null
  } finally {
    if (mounted) busy.value = false
  }
}

async function confirmImport() {
  if (busy.value || replacement.value || !preview.value || !frozenOptions || (expired.value && !confirmationStarted.value) || selectedIndexes.value.length === 0) return
  busy.value = true
  confirmationStarted.value = true
  errorKey.value = ''
  try {
    const response = await confirmAntigravityManagerImport({
      batch_id: preview.value.batch_id,
      data: sourceText,
      options: frozenOptions,
      selected_indexes: [...selectedIndexes.value]
    })
    if (!mounted) return
    result.value = response
    sourceText = ''
    sourceFile.value = null
    frozenOptions = null
    if (fileInput.value) fileInput.value.value = ''
    emit('imported')
  } catch (error: unknown) {
    if (mounted) handleError(error)
  } finally {
    if (mounted) busy.value = false
  }
}

function readFile(file: File): Promise<string> {
  if (typeof file.text === 'function') return file.text()
  return new Promise((resolve, reject) => {
    const reader = new FileReader()
    reader.onload = () => resolve(typeof reader.result === 'string' ? reader.result : '')
    reader.onerror = () => reject(new Error('file_read_failed'))
    reader.readAsText(file)
  })
}

function handleError(error: unknown) {
  const reason = typeof error === 'object' && error !== null && 'reason' in error && typeof error.reason === 'string' ? error.reason : ''
  const status = typeof error === 'object' && error !== null && 'status' in error ? error.status : undefined
  const resetReasons = ['PREVIEW_EXPIRED', 'PREVIEW_MISMATCH', 'CONFIRMATION_MISMATCH', 'BATCH_NOT_FOUND', 'INVALID_BATCH']
  if (resetReasons.some(code => reason === `ANTIGRAVITY_IMPORT_${code}`)) {
    invalidatePreview()
    errorKey.value = 'expired'
  } else if (status === 403 || reason === 'ANTIGRAVITY_IMPORT_FULL_ADMIN_REQUIRED') {
    errorKey.value = 'permissionDenied'
  } else if (reason === 'ANTIGRAVITY_IMPORT_INVALID_DOCUMENT') {
    errorKey.value = 'invalidFile'
  } else if (['GROUP_UNAVAILABLE', 'GROUP_CONFLICT', 'PROXY_UNAVAILABLE', 'INVALID_OPTIONS'].some(code => reason === `ANTIGRAVITY_IMPORT_${code}`)) {
    invalidatePreview()
    errorKey.value = 'destinationsChanged'
  } else if (reason === 'ANTIGRAVITY_IMPORT_PREVIEW_LIMIT') {
    errorKey.value = 'previewLimit'
  } else {
    errorKey.value = 'requestFailed'
  }
}

function toggleAll() {
  if (busy.value || confirmationStarted.value || replacement.value || expired.value) return
  selectedIndexes.value = allSelected.value ? [] : [...candidateIndexes.value]
}

function stateLabel(state: string): string {
  const known = ['candidate', 'invalid', 'duplicate', 'existing_duplicate', 'conflict']
  return t(`${prefix}.states.${known.includes(state) ? state : 'unknown'}`)
}

function issueLabel(code: string): string {
  const known = ['verification_required', 'duplicate_credential', 'credential_already_imported', 'email_requires_identity_verification', 'invalid_email', 'invalid_refresh_token', 'invalid_account', 'unsupported_fields', 'ambiguous_fields']
  return t(`${prefix}.issues.${known.includes(code) ? code : 'unknown'}`)
}

function resultLabel(status: string): string {
  return t(`${prefix}.results.${['created', 'skipped', 'error'].includes(status) ? status : 'unknown'}`)
}

function reset() {
  invalidatePreview()
  sourceFile.value = null
  if (fileInput.value) fileInput.value.value = ''
}

onMounted(loadOptions)
onUnmounted(() => {
  mounted = false
  clearInterval(clock)
  sourceText = ''
  sourceFile.value = null
  frozenOptions = null
  emit('busy-change', false)
})
</script>
