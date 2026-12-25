import { describe, expect, it } from 'vitest'

import type { ModelStat } from '@/api/usage.types'
import { rankModels, splitModelTrend } from '../topModels'

// topModels.spec.ts checks model ranking and remainder arithmetic using fixed request,
// token, and cost totals. Each metric selects its eligible positive models, while shares
// retain the full eligible total even when the visible list is limited.

// model creates a usage record with independent request, token, and charged-cost totals.
// Input-side categories stay zero because these cases inspect ranking amounts rather than
// model-specific cache percentages.
const model = (name: string, requests: number, tokens: number, cost: number): ModelStat => ({
  model: name,
  requests,
  input_tokens: 0,
  output_tokens: 0,
  cache_creation_tokens: 0,
  cache_read_tokens: 0,
  total_tokens: tokens,
  cost,
  actual_cost: cost,
})

describe('rankModels', () => {
  const models = [
    model('a', 1, 600, 3),
    model('b', 3, 300, 1),
    model('c', 0, 100, 0),
    model('d', 2, 0, 0),
  ]

  // The visible token ranking is limited below the eligible model count. The test protects
  // descending leaders, shares of the full total, and the combined remainder amount.
  it('按指标降序排列并计算占全部模型的比例', () => {
    const ranking = rankModels(models, 'tokens', 2)
    expect(ranking.top.map((item) => item.model.model)).toEqual(['a', 'b'])
    expect(ranking.top.map((item) => item.share)).toEqual([60, 30])
    expect(ranking.others).toEqual({ count: 1, amount: 100, share: 10 })
  })

  // Different models have zero usage under different ranking metrics. The test protects
  // positive-only eligibility and token-volume ordering when the selected metric is cache-
  // hit rate.
  it('跳过该指标为 0 的模型，命中率按 Token 排序', () => {
    expect(rankModels(models, 'requests', 5).top.map((item) => item.model.model)).toEqual([
      'b',
      'd',
      'a',
    ])
    expect(rankModels(models, 'cacheHitRate', 5).top.map((item) => item.model.model)).toEqual([
      'a',
      'b',
      'c',
    ])
  })

  // Every positive-cost model fits the visible ranking and the input can also be empty. The
  // test protects the absence of an unnecessary remainder row.
  it('全部模型都在排行内时没有其他行', () => {
    expect(rankModels(models, 'cost', 5).others).toBeNull()
    expect(rankModels([], 'cost', 5)).toEqual({ top: [], others: null })
  })

  it('keeps the same leaders across buckets and combines only the local remainder', () => {
    const ranking = rankModels(models, 'requests', 2)
    const points = [
      { ...model('', 3, 0, 0), date: '2026-01-01', by_model: [models[3], models[0]] },
      { ...model('', 0, 0, 0), date: '2026-01-02' },
      { ...model('', 3, 0, 0), date: '2026-01-03', by_model: [models[1]] },
    ]
    expect(splitModelTrend(points, ranking, 'requests')).toEqual([
      { model: 'd', values: [2, 0, 0] },
      { model: 'b', values: [0, 0, 3] },
      { model: null, values: [1, 0, 0] },
    ])
    expect(splitModelTrend(points, rankModels([], 'requests', 2), 'requests')).toEqual([])
    expect(splitModelTrend([{ ...points[0], by_model: undefined }], ranking, 'requests')).toEqual(
      [],
    )
  })

  it('keeps the first nonzero stack order when the daily leader changes', () => {
    const leaders = [model('a', 12, 200, 8), model('b', 4, 160, 2), model('c', 2, 180, 3)]
    const points = [
      {
        ...model('', 4, 220, 2),
        date: '2026-01-01',
        by_model: [model('c', 1, 60, 0), model('a', 1, 0, 1), model('b', 2, 160, 1)],
      },
      {
        ...model('', 14, 320, 11),
        date: '2026-01-02',
        by_model: [model('a', 11, 200, 7), model('c', 1, 120, 3), model('b', 2, 0, 1)],
      },
    ]
    expect(splitModelTrend(points, rankModels(leaders, 'tokens', 3), 'tokens')).toEqual([
      { model: 'b', values: [160, 0] },
      { model: 'c', values: [60, 120] },
      { model: 'a', values: [0, 200] },
    ])
  })

  it('does not derive token shares from request counts on older servers', () => {
    const ranking = rankModels(models, 'tokens', 2)
    const point = {
      ...model('', 4, 900, 4),
      date: '2026-01-01',
      by_model: [
        { model: 'a', requests: 1, actual_cost: 3 },
        { model: 'b', requests: 3, actual_cost: 1 },
      ],
    }
    expect(splitModelTrend([point], ranking, 'tokens')).toEqual([])
  })
})
