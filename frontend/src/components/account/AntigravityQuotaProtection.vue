<template>
  <fieldset class="space-y-3 border-t border-gray-200 pt-4 dark:border-dark-600">
    <legend class="pr-3 text-sm font-medium text-gray-900 dark:text-white">{{ t(key + 'title') }}</legend>
    <div class="flex flex-wrap gap-x-5 gap-y-2 text-sm">
      <label v-for="mode in modes" :key="mode" class="flex cursor-pointer items-center gap-2">
        <input
          name="antigravity-quota-mode" type="radio" :value="mode" :checked="modelValue.mode === mode"
          @change="emit('update:modelValue', { ...modelValue, mode })"
        />
        {{ t(key + mode) }}
      </label>
    </div>
    <template v-if="modelValue.mode !== 'off'">
      <p class="text-xs text-gray-600 dark:text-dark-300">{{ t(key + modelValue.mode + 'Hint') }}</p>
      <div class="grid gap-3 sm:grid-cols-3">
        <label v-for="field in fields" :key="field.name" class="text-sm">
          <span class="input-label">{{ t(key + field.name) }}</span>
          <input
            class="input" type="number" required step="1" :name="field.name"
            :min="field.min" :max="field.max" :value="modelValue[field.name]"
            @input="changeNumber(field.name, $event)"
          />
        </label>
      </div>
      <p v-if="!valid" role="alert" class="text-xs text-red-600 dark:text-red-400">{{ t(key + 'invalid') }}</p>
      <template v-else>
        <p v-if="!preview.fresh || !preview.points.length" class="text-xs text-gray-600 dark:text-dark-300">
          {{ t(key + 'unknownHint') }}
        </p>
        <div v-else class="space-y-2 text-xs">
          <p class="text-gray-600 dark:text-dark-300">
            {{ t(key + 'asOf', { time: new Date(preview.observed).toLocaleString(locale) }) }}
          </p>
          <div class="max-h-48 overflow-auto rounded-lg border border-gray-200 dark:border-dark-600">
            <table class="w-full text-left">
              <thead class="sticky top-0 bg-gray-50 dark:bg-dark-800">
                <tr>
                  <th class="p-2">{{ t(key + 'scope') }}</th>
                  <th class="p-2">{{ t(key + 'remaining') }}</th>
                  <th class="p-2">{{ t(key + 'impact') }}</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="point in preview.points" :key="point.name + ':' + point.window" class="border-t border-gray-100 dark:border-dark-700">
                  <td class="break-all p-2">{{ point.name }} {{ point.window ? t(key + point.window) : '' }}</td>
                  <td class="whitespace-nowrap p-2 tabular-nums">{{ point.remaining === null ? '—' : point.remaining.toLocaleString(locale, { maximumFractionDigits: 2 }) + '%' }}</td>
                  <td class="p-2" :class="{ 'font-medium text-amber-700 dark:text-amber-300': point.held }">{{ t(key + impact(point)) }}</td>
                </tr>
              </tbody>
            </table>
          </div>
        </div>
      </template>
    </template>
  </fieldset>
</template>

<script setup lang="ts">
import { computed, onUnmounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { antigravityQuotaPreview, validAntigravityQuotaPolicy, type AntigravityQuotaPolicy } from './antigravityQuotaProtection'

const props = defineProps<{ modelValue: AntigravityQuotaPolicy; snapshot?: unknown }>()
const emit = defineEmits<{ 'update:modelValue': [policy: AntigravityQuotaPolicy] }>()
const { t, locale } = useI18n()
const key = 'admin.accounts.antigravityProtection.'
const modes = ['off', 'observe', 'enforce'] as const
const fields = [
  { name: 'reserve_percent', min: 0, max: 99 },
  { name: 'resume_percent', min: 1, max: 100 },
  { name: 'max_age_seconds', min: 180, max: 3600 }
] as const
const now = ref(Date.now())
const interval = setInterval(() => { now.value = Date.now() }, 1000)
onUnmounted(() => clearInterval(interval))
const valid = computed(() => validAntigravityQuotaPolicy(props.modelValue))
const preview = computed(() => antigravityQuotaPreview(props.snapshot, props.modelValue, now.value))

function changeNumber(name: typeof fields[number]['name'], event: Event) {
  emit('update:modelValue', { ...props.modelValue, [name]: (event.target as HTMLInputElement).valueAsNumber })
}

function impact(point: { remaining: number | null; held: boolean }) {
  if (point.remaining === null) return 'unknown'
  if (!point.held) return 'available'
  return props.modelValue.mode === 'observe' ? 'wouldHold' : 'hold'
}
</script>
