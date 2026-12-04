import { describe, expect, it } from 'vitest'

import type {
  AdvancedSchedulerScoreDiagnosticCandidate,
  AdvancedSchedulerScoreDiagnosticDetail,
} from '@/api/admin/providers.types'
import {
  buildVerdict,
  decomposeScoreGap,
  pickDefaultPeer,
  uniformFactorKeys,
  visibleFactorKeys,
  visibleRows,
} from '../advancedSchedulerScore/scoreComparison'

// scoreComparison.spec.ts checks the pure comparison rules behind the scheduler
// diagnostic dialog: default peer choice, exact gap decomposition, verdict
// classification, and matrix column and row filtering. Fixtures build candidates
// from factor contributions so scores stay consistent with the server formula.

// FactorInput lists one fixture factor as key, normalized value, weight, and an
// optional neutral flag.
type FactorInput = [key: string, normalized: number, weight: number, neutral?: boolean]

// candidate builds a ranked candidate whose base and final scores follow
// final = sum(weight × normalized) × health + sticky, matching the server.
function candidate(
  id: number,
  rank: number,
  factors: FactorInput[],
  options: { health?: number; sticky?: number; inTopK?: boolean; probability?: number } = {},
): AdvancedSchedulerScoreDiagnosticCandidate {
  const health = options.health ?? 1
  const sticky = options.sticky ?? 0
  const built = factors.map(([key, normalized, weight, neutral]) => ({
    key,
    raw_value: `${key}-${id}`,
    normalized_value: normalized,
    weight,
    weighted_contribution: weight * normalized,
    available: !neutral,
    neutral: neutral ?? false,
  }))
  const base = built.reduce((sum, factor) => sum + factor.weighted_contribution, 0) * health
  return {
    id,
    name: `provider-${id}`,
    platform: 'openai',
    priority: 1,
    final_score: base + sticky,
    rank,
    in_top_k: options.inTopK ?? true,
    selection_probability: options.probability,
    base_score: base,
    sticky_bonus: sticky,
    health_multiplier: health,
    factors: built,
  }
}

// detailWith wraps candidates in an eligible detail with the given Top-K size
// and optional score fields for the target.
function detailWith(
  candidates: AdvancedSchedulerScoreDiagnosticCandidate[],
  topK: number,
  score: Partial<NonNullable<AdvancedSchedulerScoreDiagnosticDetail['score']>> = {},
  eligible = true,
): AdvancedSchedulerScoreDiagnosticDetail {
  return {
    group: { id: 1, name: 'group' },
    context: { baseline: true },
    eligible,
    candidate_pool: {
      total_candidates: candidates.length,
      eligible_candidates: candidates.length,
      excluded_candidates: 0,
      exclusion_reasons: {},
      top_k: topK,
      normalization_ranges: { priority_min: 1, priority_max: 1, max_waiting_count: 0 },
      candidates,
    },
    score: eligible
      ? {
          base_score: 0,
          sticky_bonus: 0,
          final_score: 0,
          rank: 1,
          in_top_k: true,
          selection_mode: 'top_k_weighted',
          formula: '',
          ...score,
        }
      : undefined,
    metrics: [],
    effective_settings: [],
    policy_signals: [],
  }
}

describe('scoreComparison', () => {
  // A target ranked first compares with the runner-up, a target inside Top-K
  // with the leader, and a target outside Top-K with the last Top-K member,
  // while a lone candidate has no peer.
  it('picks the default peer from rank and Top-K membership', () => {
    const pool = [
      candidate(1, 1, [['priority', 1, 5]]),
      candidate(2, 2, [['priority', 0.8, 5]]),
      candidate(3, 3, [['priority', 0.5, 5]]),
      candidate(4, 4, [['priority', 0.2, 5]], { inTopK: false }),
    ]
    expect(pickDefaultPeer(pool, 1)).toBe(2)
    expect(pickDefaultPeer(pool, 3)).toBe(1)
    expect(pickDefaultPeer(pool, 4)).toBe(3)
    expect(pickDefaultPeer(pool, 99)).toBe(1)
    expect(pickDefaultPeer([pool[0]], 1)).toBeNull()
  })

  // Health scaling and an affinity bonus both change final scores. The factor,
  // health, and sticky terms must still add up to the final-score difference,
  // with the largest absolute term listed first.
  it('decomposes a gap into terms that sum to the final-score difference', () => {
    const target = candidate(
      1,
      2,
      [
        ['priority', 1, 5],
        ['ttft', 0.1, 10],
        ['error_rate', 0.8, 5],
      ],
      { health: 0.64 },
    )
    const peer = candidate(
      2,
      1,
      [
        ['priority', 1, 5],
        ['ttft', 0.9, 10],
        ['error_rate', 1, 5],
      ],
      { sticky: 2 },
    )
    const gap = decomposeScoreGap(target, peer)
    expect(gap).not.toBeNull()
    const sum = gap!.items.reduce((total, item) => total + item.delta, 0)
    expect(sum).toBeCloseTo(target.final_score - peer.final_score, 9)
    expect(gap!.total).toBeCloseTo(target.final_score - peer.final_score, 9)
    expect(gap!.items[0].key).toBe('ttft')
    expect(gap!.items[gap!.items.length - 1].key).toBe('priority')
    expect(gap!.items.find((item) => item.key === 'health')?.delta).toBeLessThan(0)
  })

  // Older responses omit factors, so decomposition reports null instead of a
  // partial breakdown, while equal final scores still produce a tie verdict.
  it('returns null when a candidate lacks a factor breakdown', () => {
    const target = candidate(1, 1, [['priority', 1, 5]])
    const legacy = { ...candidate(2, 2, [['priority', 1, 5]]), factors: undefined }
    expect(decomposeScoreGap(target, legacy)).toBeNull()
    const verdict = buildVerdict(detailWith([legacy, { ...target, factors: undefined }], 2), 1, 2)
    expect(verdict.gap).toBeUndefined()
    expect(verdict.tied).toBe(true)
  })

  // Equal candidates tie, a trailing target lists its most negative terms, and
  // a target outside Top-K is classified against the cutoff.
  it('classifies tied, trailing, and outside-Top-K verdicts', () => {
    const equalA = candidate(1, 1, [['priority', 1, 5]], { probability: 0.5 })
    const equalB = candidate(2, 2, [['priority', 1, 5]], { probability: 0.5 })
    const tied = buildVerdict(detailWith([equalA, equalB], 2), 2, 1)
    expect(tied.kind).toBe('in_top_k')
    expect(tied.tied).toBe(true)
    expect(tied.leadingItems).toEqual([])
    expect(tied.averageProbability).toBe(0.5)
    expect(tied.target?.id).toBe(2)
    expect(tied.peer?.id).toBe(1)

    const leader = candidate(1, 1, [
      ['ttft', 1, 10],
      ['load', 1, 5],
    ])
    const trailing = candidate(2, 2, [
      ['ttft', 0.2, 10],
      ['load', 0.9, 5],
    ])
    const outside = candidate(
      3,
      3,
      [
        ['ttft', 0, 10],
        ['load', 0, 5],
      ],
      { inTopK: false },
    )
    const behind = buildVerdict(detailWith([leader, trailing, outside], 2), 2, 1)
    expect(behind.kind).toBe('in_top_k')
    expect(behind.gap!.total).toBeLessThan(0)
    expect(behind.leadingItems.map((item) => item.key)).toEqual(['ttft', 'load'])

    const below = buildVerdict(detailWith([leader, trailing, outside], 2), 3, 2)
    expect(below.kind).toBe('outside_top_k')
  })

  // Ineligibility, deferred pool states, forced affinity, and a lone candidate
  // take precedence over Top-K membership in the verdict.
  it('gives fixed situations precedence over Top-K membership', () => {
    const only = candidate(1, 1, [['priority', 1, 5]])
    const other = candidate(2, 2, [['priority', 1, 5]])
    expect(buildVerdict(detailWith([other], 1, {}, false), 1, 2).kind).toBe('ineligible')
    expect(
      buildVerdict(detailWith([only, other], 2, { pool_state: 'standby_deferred' }), 1, 2).kind,
    ).toBe('standby_deferred')
    expect(
      buildVerdict(detailWith([only, other], 2, { pool_state: 'degraded_probation' }), 1, 2).kind,
    ).toBe('degraded_probation')
    expect(
      buildVerdict(detailWith([only, other], 2, { selection_mode: 'sticky_forced_first' }), 1, 2)
        .kind,
    ).toBe('sticky_forced')
    expect(buildVerdict(detailWith([only], 1), 1, null).kind).toBe('only_candidate')
  })

  // A factor with equal contributions across every candidate cannot change the
  // ranking, so it is reported as uniform while differing factors are not.
  it('reports factors whose contributions are equal across candidates', () => {
    const pool = [
      candidate(1, 1, [
        ['priority', 1, 5],
        ['ttft', 0.9, 10],
      ]),
      candidate(2, 2, [
        ['priority', 1, 5],
        ['ttft', 0.3, 10],
      ]),
    ]
    expect([...uniformFactorKeys(pool)]).toEqual(['priority'])
  })

  // Zero-weight factors are hidden from the matrix until the toggle is on, and
  // the hidden count drives the toggle label.
  it('hides zero-weight factor columns unless requested', () => {
    const pool = [
      candidate(1, 1, [
        ['priority', 1, 5],
        ['reset', 0.5, 0],
        ['quota_headroom', 0.5, 0],
      ]),
    ]
    expect(visibleFactorKeys(pool, false)).toEqual({ keys: ['priority'], hiddenCount: 2 })
    expect(visibleFactorKeys(pool, true).keys).toEqual(['priority', 'reset', 'quota_headroom'])
  })

  // Pools above the compact threshold keep Top-K, target, and peer rows, while
  // small pools and the show-all toggle keep every row.
  it('collapses large pools to Top-K, target, and peer rows', () => {
    const pool = Array.from({ length: 14 }, (_, index) =>
      candidate(index + 1, index + 1, [['priority', 1, 5]], { inTopK: index < 3 }),
    )
    const collapsed = visibleRows(pool, 12, 9, false)
    expect(collapsed.rows.map((row) => row.id)).toEqual([1, 2, 3, 9, 12])
    expect(collapsed.hiddenCount).toBe(9)
    expect(visibleRows(pool, 12, 9, true).rows).toHaveLength(14)
    expect(visibleRows(pool.slice(0, 10), 10, 1, false).hiddenCount).toBe(0)
  })
})
