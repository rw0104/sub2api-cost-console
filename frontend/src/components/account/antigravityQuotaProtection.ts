export interface AntigravityQuotaPolicy {
  mode: 'off' | 'observe' | 'enforce'
  reserve_percent: number
  resume_percent: number
  max_age_seconds: number
}

function record(value: unknown): Record<string, unknown> {
  return value !== null && typeof value === 'object' && !Array.isArray(value)
    ? value as Record<string, unknown>
    : {}
}

export function readAntigravityQuotaPolicy(value?: unknown): AntigravityQuotaPolicy {
  const policy = record(value)
  return {
    mode: policy.mode === 'observe' || policy.mode === 'enforce' ? policy.mode : 'off',
    reserve_percent: typeof policy.reserve_percent === 'number' ? policy.reserve_percent : 10,
    resume_percent: typeof policy.resume_percent === 'number' ? policy.resume_percent : 20,
    max_age_seconds: typeof policy.max_age_seconds === 'number' ? policy.max_age_seconds : 600
  }
}

export function validAntigravityQuotaPolicy(policy: AntigravityQuotaPolicy): boolean {
  if (policy.mode === 'off') return true
  const { reserve_percent: reserve, resume_percent: resume, max_age_seconds: age } = policy
  return Number.isInteger(reserve) && Number.isInteger(resume) && Number.isInteger(age)
    && reserve >= 0 && reserve < resume && resume <= 100 && age >= 180 && age <= 3600
}

export function antigravityQuotaPreview(raw: unknown, policy: AntigravityQuotaPolicy, now: number) {
  const snapshot = record(raw)
  const observed = typeof snapshot.observed_at === 'string' ? Date.parse(snapshot.observed_at) : NaN
  const fresh = Number.isFinite(observed) && observed <= now && now - observed < policy.max_age_seconds * 1000
  const points: Array<{ name: string; window: string; remaining: number | null; held: boolean }> = []
  function append(name: string, window: string, value: unknown) {
    const point = record(value)
    const resetValid = point.reset_at === undefined ||
      (typeof point.reset_at === 'string' && Date.parse(point.reset_at) > now)
    const fraction = point.remaining_percent
    const remaining = fresh && resetValid && typeof fraction === 'number' && fraction >= 0 && fraction <= 100
      ? fraction : null
    const held = remaining !== null && (remaining <= policy.reserve_percent ||
      (point.held === true && remaining < policy.resume_percent))
    points.push({ name, window, remaining, held })
  }
  for (const [group, windows] of Object.entries(record(snapshot.groups))) {
    for (const [window, point] of Object.entries(record(windows))) {
      if (window === '5h' || window === 'weekly') append(group, window, point)
    }
  }
  for (const [model, point] of Object.entries(record(snapshot.models))) append(model, '', point)
  return { fresh, observed, points }
}
