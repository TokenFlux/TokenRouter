import type {
  AdvancedSchedulerScoreDiagnosticCandidate,
  AdvancedSchedulerScoreDiagnosticCandidateFactor,
  AdvancedSchedulerScoreDiagnosticDetail,
} from '@/api/admin/providers.types'

// scoreComparison.ts compares advanced scheduler candidates so the diagnostic
// dialog can explain why one provider ranks below another. It chooses the
// default comparison peer, splits the final-score difference between two
// candidates into additive terms, derives the one-line verdict, and decides which
// factor columns and candidate rows the comparison matrix shows.
//
// A final score is S × h + b: S is the unscaled weighted factor sum, h is the
// quadratic health multiplier, and b is the affinity bonus already scaled by h.
// Comparing factor contributions alone would leave the health penalty unexplained,
// because an unhealthy provider loses points through its error-rate factor and
// again through h. The gap therefore reports one term per factor, one health term,
// and one affinity term, and their sum always equals the final-score difference.

// ScoreGapKind distinguishes per-factor gap terms from the health multiplier and
// affinity bonus terms that complete the final-score difference.
export type ScoreGapKind = 'factor' | 'health' | 'sticky'

// ScoreGapItem is one additive term of the difference between two candidates.
export interface ScoreGapItem {
  key: string // factor key, or 'health' / 'sticky' for the non-factor terms
  kind: ScoreGapKind // term category for labeling and value formatting
  targetValue: string // target's raw observation or formatted term input
  peerValue: string // peer's raw observation or formatted term input
  delta: number // target contribution minus peer contribution, in score points
}

// ScoreGap lists the additive terms of a target-minus-peer score difference.
export interface ScoreGap {
  total: number // target final score minus peer final score
  // items holds every term with a nonzero delta first, ordered by absolute delta
  // descending, followed by zero terms in factor order.
  items: ScoreGapItem[]
}

// ScoreVerdictKind names the situation the verdict strip explains, checked in
// eligibility, pool-state, forced-affinity, then Top-K order.
export type ScoreVerdictKind =
  | 'ineligible' // target was removed before ranking
  | 'standby_deferred' // target waits in a standby priority tier
  | 'degraded_probation' // target is isolated for poor health
  | 'sticky_forced' // hard affinity decides the provider regardless of score
  | 'only_candidate' // target is the only ranked candidate
  | 'in_top_k' // target takes part in weighted sampling
  | 'outside_top_k' // target ranks below the sampling cutoff

// ScoreVerdict summarizes where the target stands and what separates it from the
// comparison peer.
export interface ScoreVerdict {
  kind: ScoreVerdictKind // situation explained by the verdict strip
  target?: AdvancedSchedulerScoreDiagnosticCandidate // ranked target row, absent when excluded
  peer?: AdvancedSchedulerScoreDiagnosticCandidate // ranked comparison row, absent without a peer
  rank?: number // one-based target rank when it was ranked
  poolSize: number // ranked candidate count
  topK: number // actual weighted sampling pool size
  probability?: number // target first-draw selection probability
  averageProbability?: number // 1 / topK reference probability when topK > 0
  gap?: ScoreGap // target-minus-peer breakdown when both have factors
  // tied is true when a peer exists and the two final scores differ by less than
  // SCORE_EPSILON, which means the weighted draw alone separates them. It uses
  // final scores so ties are reported even without factor breakdowns.
  tied: boolean
  // leadingItems holds up to two terms explaining the gap: the most negative
  // terms when the target trails the peer, the most positive when it leads.
  leadingItems: ScoreGapItem[]
}

// Display tolerances shared by gap ordering, tie detection, and row collapsing.
// Diagnostic values carry four fractional digits, so smaller differences are noise.
export const SCORE_EPSILON = 0.0001
// COMPACT_ROW_THRESHOLD keeps every row visible for pools up to this size.
export const COMPACT_ROW_THRESHOLD = 10
// MAX_LEADING_ITEMS limits the verdict to the two largest explaining terms.
const MAX_LEADING_ITEMS = 2

/**
 * hasFactorBreakdown reports whether a candidate carries the per-factor fields that
 * comparison requires. Responses from older servers omit them.
 */
export function hasFactorBreakdown(
  candidate: AdvancedSchedulerScoreDiagnosticCandidate | undefined,
): candidate is AdvancedSchedulerScoreDiagnosticCandidate & {
  factors: AdvancedSchedulerScoreDiagnosticCandidateFactor[]
  base_score: number
  sticky_bonus: number
  health_multiplier: number
} {
  return (
    candidate !== undefined &&
    Array.isArray(candidate.factors) &&
    candidate.factors.length > 0 &&
    candidate.base_score !== undefined &&
    candidate.sticky_bonus !== undefined &&
    candidate.health_multiplier !== undefined
  )
}

/**
 * pickDefaultPeer chooses the candidate the target is compared against first. A
 * target ranked first is compared with the runner-up, a target inside Top-K with the
 * leader, and a target outside Top-K with the last Top-K member, whose score is the
 * cutoff it must beat. Without a ranked target the leader is returned, and null means
 * no other candidate exists.
 */
export function pickDefaultPeer(
  candidates: AdvancedSchedulerScoreDiagnosticCandidate[],
  targetID: number,
): number | null {
  const ranked = [...candidates].sort((left, right) => left.rank - right.rank)
  const target = ranked.find((candidate) => candidate.id === targetID)
  const others = ranked.filter((candidate) => candidate.id !== targetID)
  if (others.length === 0) return null
  // others keeps rank order without the target, so its first entry is the leader,
  // or the runner-up when the target itself leads.
  if (!target || target.in_top_k) return others[0].id
  const topKOthers = others.filter((candidate) => candidate.in_top_k)
  const cutoff = topKOthers[topKOthers.length - 1]
  return (cutoff ?? others[0]).id
}

/**
 * decomposeScoreGap splits target.final_score - peer.final_score into one term per
 * scoring factor, one health multiplier term, and one affinity term. It returns null
 * when either candidate lacks a factor breakdown, so callers show an explanation
 * instead of a partial gap.
 *
 * Factor terms compare unscaled weighted contributions. The health term equals
 * (1 - h_peer) × S_peer - (1 - h_target) × S_target, which is the score each side
 * loses to its multiplier, and the affinity term compares the scaled bonuses. These
 * three parts add up to the final-score difference within floating-point rounding,
 * so the breakdown never leaves an unexplained remainder.
 *
 * Items with a nonzero delta come first in descending absolute order; zero items
 * follow in the server's factor order so the UI can collapse them together.
 */
export function decomposeScoreGap(
  target: AdvancedSchedulerScoreDiagnosticCandidate,
  peer: AdvancedSchedulerScoreDiagnosticCandidate,
): ScoreGap | null {
  if (!hasFactorBreakdown(target) || !hasFactorBreakdown(peer)) return null
  const peerFactors = new Map(peer.factors.map((factor) => [factor.key, factor]))
  const items: ScoreGapItem[] = target.factors.map((factor) => {
    const peerFactor = peerFactors.get(factor.key)
    return {
      key: factor.key,
      kind: 'factor',
      targetValue: factor.raw_value,
      peerValue: peerFactor?.raw_value ?? '',
      delta: factor.weighted_contribution - (peerFactor?.weighted_contribution ?? 0),
    }
  })
  const targetSum = unscaledFactorSum(target.factors)
  const peerSum = unscaledFactorSum(peer.factors)
  items.push({
    key: 'health',
    kind: 'health',
    targetValue: formatScoreValue(target.health_multiplier),
    peerValue: formatScoreValue(peer.health_multiplier),
    delta: (1 - peer.health_multiplier) * peerSum - (1 - target.health_multiplier) * targetSum,
  })
  items.push({
    key: 'sticky',
    kind: 'sticky',
    targetValue: formatScoreValue(target.sticky_bonus),
    peerValue: formatScoreValue(peer.sticky_bonus),
    delta: target.sticky_bonus - peer.sticky_bonus,
  })
  return {
    total: target.final_score - peer.final_score,
    items: orderGapItems(items),
  }
}

/**
 * buildVerdict derives the verdict strip from the selected group's detail, the
 * target provider ID, and the chosen peer ID. Situations that make the score
 * irrelevant (ineligible, deferred pools, forced affinity) take precedence over
 * Top-K membership, matching the order the scheduler applies them.
 *
 * The gap is attached whenever both candidates carry factor breakdowns, even for
 * deferred or forced situations, so the matrix and breakdown can still explain
 * the numbers. leadingItems follow the sign of the gap total: trailing targets
 * list their most negative terms and leading targets their most positive terms.
 */
export function buildVerdict(
  detail: AdvancedSchedulerScoreDiagnosticDetail,
  targetID: number,
  peerID: number | null,
): ScoreVerdict {
  const pool = detail.candidate_pool
  const target = pool.candidates.find((candidate) => candidate.id === targetID)
  const peer =
    peerID === null ? undefined : pool.candidates.find((candidate) => candidate.id === peerID)
  const gap = target && peer ? (decomposeScoreGap(target, peer) ?? undefined) : undefined
  const tied =
    target !== undefined &&
    peer !== undefined &&
    Math.abs(target.final_score - peer.final_score) < SCORE_EPSILON
  return {
    kind: verdictKind(detail, target),
    target,
    peer,
    rank: target?.rank,
    poolSize: pool.candidates.length,
    topK: pool.top_k,
    probability: detail.score?.selection_probability ?? target?.selection_probability,
    averageProbability: pool.top_k > 0 ? 1 / pool.top_k : undefined,
    gap,
    tied,
    leadingItems: gap && !tied ? leadingGapItems(gap) : [],
  }
}

/**
 * visibleFactorKeys returns the factor keys shown as matrix columns, in server order.
 * Zero-weight factors contribute nothing to any score, so they are hidden unless
 * showZeroWeight is set; hiddenCount reports how many were hidden for the toggle.
 */
export function visibleFactorKeys(
  candidates: AdvancedSchedulerScoreDiagnosticCandidate[],
  showZeroWeight: boolean,
): { keys: string[]; hiddenCount: number } {
  const sample = candidates.find(hasFactorBreakdown)
  if (!sample) return { keys: [], hiddenCount: 0 }
  const keys = sample.factors
    .filter((factor) => showZeroWeight || factor.weight > 0)
    .map((factor) => factor.key)
  return { keys, hiddenCount: sample.factors.length - keys.length }
}

/**
 * visibleRows returns the candidates shown in the matrix and how many were hidden.
 * Pools up to COMPACT_ROW_THRESHOLD, or showAll, keep every row. Larger pools keep
 * Top-K members plus the target and peer, so the rows relevant to the comparison
 * stay visible without rendering hundreds of candidates.
 */
export function visibleRows(
  candidates: AdvancedSchedulerScoreDiagnosticCandidate[],
  targetID: number,
  peerID: number | null,
  showAll: boolean,
): { rows: AdvancedSchedulerScoreDiagnosticCandidate[]; hiddenCount: number } {
  if (showAll || candidates.length <= COMPACT_ROW_THRESHOLD) {
    return { rows: candidates, hiddenCount: 0 }
  }
  const rows = candidates.filter(
    (candidate) => candidate.in_top_k || candidate.id === targetID || candidate.id === peerID,
  )
  return { rows, hiddenCount: candidates.length - rows.length }
}

/**
 * uniformFactorKeys returns the factor keys whose weighted contribution is the same,
 * within SCORE_EPSILON, for every candidate with a breakdown. Such a factor cannot
 * change the ranking, so the matrix dims its column to steer attention elsewhere.
 */
export function uniformFactorKeys(
  candidates: AdvancedSchedulerScoreDiagnosticCandidate[],
): Set<string> {
  const ranges = new Map<string, { min: number; max: number }>()
  for (const candidate of candidates) {
    for (const factor of candidate.factors ?? []) {
      const range = ranges.get(factor.key)
      const value = factor.weighted_contribution
      if (!range) {
        ranges.set(factor.key, { min: value, max: value })
        continue
      }
      range.min = Math.min(range.min, value)
      range.max = Math.max(range.max, value)
    }
  }
  const uniform = new Set<string>()
  for (const [key, range] of ranges) {
    if (range.max - range.min < SCORE_EPSILON) uniform.add(key)
  }
  return uniform
}

/**
 * formatScoreValue displays a finite score value with up to four fractional digits
 * and no trailing zeros. Undefined or nonfinite values use an em dash so missing
 * observations stay distinct from a measured zero.
 */
export function formatScoreValue(value: number | undefined): string {
  if (value === undefined || !Number.isFinite(value)) return '—'
  return value.toFixed(4).replace(/\.?0+$/, '')
}

/**
 * formatSignedScore prefixes positive deltas with a plus sign and treats deltas
 * within SCORE_EPSILON as zero, so rounding noise is not shown as a gain or loss.
 */
export function formatSignedScore(value: number): string {
  if (Math.abs(value) < SCORE_EPSILON) return '0'
  const text = formatScoreValue(Math.abs(value))
  return value > 0 ? `+${text}` : `−${text}`
}

/**
 * formatProbability converts a probability fraction to a percentage label. Two
 * fractional digits keep small Top-K differences visible without long fractions.
 */
export function formatProbability(value: number): string {
  return `${(value * 100).toFixed(2).replace(/\.?0+$/, '')}%`
}

/**
 * unscaledFactorSum adds weighted factor contributions before health scaling.
 */
function unscaledFactorSum(factors: AdvancedSchedulerScoreDiagnosticCandidateFactor[]): number {
  return factors.reduce((sum, factor) => sum + factor.weighted_contribution, 0)
}

/**
 * orderGapItems moves nonzero terms ahead of zero terms and sorts them by absolute
 * delta. Array.prototype.sort is stable, so equal deltas keep server factor order.
 */
function orderGapItems(items: ScoreGapItem[]): ScoreGapItem[] {
  const nonzero = items.filter((item) => Math.abs(item.delta) >= SCORE_EPSILON)
  const zero = items.filter((item) => Math.abs(item.delta) < SCORE_EPSILON)
  nonzero.sort((left, right) => Math.abs(right.delta) - Math.abs(left.delta))
  return [...nonzero, ...zero]
}

/**
 * leadingGapItems returns up to MAX_LEADING_ITEMS terms whose sign matches the gap
 * total, which are the terms that explain why the target trails or leads.
 */
function leadingGapItems(gap: ScoreGap): ScoreGapItem[] {
  const direction = Math.sign(gap.total)
  return gap.items
    .filter((item) => Math.abs(item.delta) >= SCORE_EPSILON && Math.sign(item.delta) === direction)
    .slice(0, MAX_LEADING_ITEMS)
}

/**
 * verdictKind classifies the target's situation in scheduler precedence order.
 * Ineligibility comes first, then deferred pool states, forced affinity, a pool with
 * no other candidate, and finally Top-K membership.
 */
function verdictKind(
  detail: AdvancedSchedulerScoreDiagnosticDetail,
  target: AdvancedSchedulerScoreDiagnosticCandidate | undefined,
): ScoreVerdictKind {
  if (!detail.eligible || !target) return 'ineligible'
  const poolState = detail.score?.pool_state ?? target.pool_state
  if (poolState === 'standby_deferred') return 'standby_deferred'
  if (poolState === 'degraded_probation') return 'degraded_probation'
  if (detail.score?.selection_mode === 'sticky_forced_first') return 'sticky_forced'
  if (detail.candidate_pool.candidates.length === 1) return 'only_candidate'
  return target.in_top_k ? 'in_top_k' : 'outside_top_k'
}
