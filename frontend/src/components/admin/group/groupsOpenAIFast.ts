import type {
  GroupOpenAIFastDisallowedAction,
  GroupOpenAIFastPolicy,
  GroupOpenAIFastTier,
} from '@/api/groups.types'

// groupsOpenAIFast.ts normalizes group-level OpenAI acceleration settings before form
// hydration and submission. Supported policies, accelerated tier lists, and disallowed actions
// resolve to canonical values (defaulting to priority-only with downgrade), while forced
// policies keep their required accelerated tier enabled so the form cannot submit
// contradictory group configurations.

// defaultGroupOpenAIFastAllowedTiers returns a fresh canonical array permitting Fast
// (priority) only as the default accelerated tier set for new groups.
export function defaultGroupOpenAIFastAllowedTiers(): GroupOpenAIFastTier[] {
  return ['priority']
}

// normalizeGroupOpenAIFastPolicy returns a recognized group-level Fast policy. Unsupported or
// empty strings select follow_request; applicable provider and protocol execution paths
// determine how that stored policy affects requests.
export function normalizeGroupOpenAIFastPolicy(policy: string): GroupOpenAIFastPolicy {
  if (['follow_request', 'force_priority', 'force_ultrafast', 'force_off'].includes(policy)) {
    return policy as GroupOpenAIFastPolicy
  }
  return 'follow_request'
}

// normalizeGroupOpenAIFastAllowedTiers canonicalizes a group's permitted accelerated tier
// list. Nullish input selects the default priority-only list, while an explicit empty array
// remains empty to disallow both accelerated tiers; the fast alias maps to priority.
export function normalizeGroupOpenAIFastAllowedTiers(
  tiers?: readonly string[] | null,
): GroupOpenAIFastTier[] {
  if (tiers == null) {
    return defaultGroupOpenAIFastAllowedTiers()
  }
  let allowPriority = false
  let allowUltrafast = false
  for (const raw of tiers) {
    const normalized = raw.trim().toLowerCase()
    if (normalized === 'priority' || normalized === 'fast') {
      allowPriority = true
    } else if (normalized === 'ultrafast') {
      allowUltrafast = true
    }
  }
  const result: GroupOpenAIFastTier[] = []
  if (allowPriority) result.push('priority')
  if (allowUltrafast) result.push('ultrafast')
  return result
}

// normalizeGroupOpenAIFastDisallowedAction returns a supported action for disallowed
// accelerated tiers after trimming and lowercasing input. Missing or unrecognized values fall
// back to downgrade so disallowed tiers lower to Fast or standard mode by default.
export function normalizeGroupOpenAIFastDisallowedAction(
  action?: string | null,
): GroupOpenAIFastDisallowedAction {
  const normalized = (action ?? '').trim().toLowerCase()
  if (normalized === 'block' || normalized === 'downgrade' || normalized === 'filter') {
    return normalized
  }
  return 'downgrade'
}

// reconcileGroupOpenAIFastAllowedTiers guarantees that a forced group policy includes its
// required accelerated tier in canonical order without dropping other enabled tiers. Non-forced
// policies preserve the normalized selection as supplied, including an explicit empty list.
export function reconcileGroupOpenAIFastAllowedTiers(
  policy: GroupOpenAIFastPolicy,
  tiers: readonly GroupOpenAIFastTier[],
): GroupOpenAIFastTier[] {
  const normalized = normalizeGroupOpenAIFastAllowedTiers(tiers)
  if (policy === 'force_priority' && !normalized.includes('priority')) {
    return ['priority', ...normalized]
  }
  if (policy === 'force_ultrafast' && !normalized.includes('ultrafast')) {
    return [...normalized, 'ultrafast']
  }
  return normalized
}
