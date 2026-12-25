import type { ModelStat, TrendDataPoint } from '@/api/usage.types'
import type { UsageMetric } from './usageChartState'

// topModels.ts ranks model usage for the dashboard and summarizes models outside the visible
// list. Request counts, charged costs, and token volumes each supply an additive ranking
// amount, while the cache-hit metric uses token volume to support meaningful totals.
//
// Positive amounts determine both ranking eligibility and the denominator for shares. Taking
// the visible slice happens after totaling all eligible models, so a leader retains its
// share of overall activity when the display limit changes. The remainder keeps its model
// count, combined amount, and percentage together for the card footer; no remaining models
// produces null.

// The trend and ranking use the same range-wide leaders, even in buckets
// where another model briefly dominates.
export const TOP_MODEL_COUNT = 5

// RankedModel pairs one usage record with its share of the selected total.
export interface RankedModel {
  model: ModelStat // Shared API usage record.
  share: number // Percentage of eligible usage.
}

// ModelRanking separates visible leaders from the combined remainder of eligible models.
export interface ModelRanking {
  top: RankedModel[] // Descending visible model entries.
  // others combines positive models beyond the visible slice; null tells the dashboard that
  // no remainder row is needed.
  others: {
    count: number // Remaining eligible model count.
    amount: number // Combined selected-metric usage amount.
    share: number // Percentage of eligible total.
  } | null
}

// Rank and plot the same additive field. Rates cannot be summed, so their
// companion ranking uses the model's token volume instead.
const modelFields = {
  requests: 'requests',
  tokens: 'total_tokens',
  cost: 'actual_cost',
  cacheHitRate: 'total_tokens',
} as const

// rankModels ranks positive model usage and returns the requested leading slice with
// percentage shares. The selected metric determines the additive total, with cache-hit rate
// ranking by tokens. Shares use all eligible models as their denominator, including models
// beyond the visible limit. Those remaining models are combined into one amount and share,
// while an empty remainder returns null so the card omits its summary row.
export const rankModels = (
  models: ModelStat[],
  metric: UsageMetric,
  limit: number,
): ModelRanking => {
  const field = modelFields[metric]
  const sorted = models.filter((model) => model[field] > 0).sort((a, b) => b[field] - a[field])
  const total = sorted.reduce((sum, model) => sum + model[field], 0)
  // shareOf converts an eligible amount into its percentage of all ranked usage.
  const shareOf = (amount: number) => (total > 0 ? (amount / total) * 100 : 0)
  const top = sorted.slice(0, limit).map((model) => ({ model, share: shareOf(model[field]) }))
  const rest = sorted.slice(limit)
  const restAmount = rest.reduce((sum, model) => sum + model[field], 0)
  return {
    top,
    others:
      rest.length > 0
        ? { count: rest.length, amount: restAmount, share: shareOf(restAmount) }
        : null,
  }
}

// splitModelTrend aligns sparse contributions to the time axis. An older response or
// unavailable ranking can only support total bars, never estimated model shares.
export function splitModelTrend(
  points: TrendDataPoint[],
  ranking: ModelRanking,
  metric: Exclude<UsageMetric, 'cacheHitRate'>,
) {
  if (!ranking.top.length) return []
  const field = modelFields[metric]
  const pending = new Set(ranking.top.map(({ model }) => model.model))
  const series = new Map<string, number[]>()
  const others = new Array<number>(points.length).fill(0)
  for (const [index, point] of points.entries()) {
    const entries = point.by_model ?? []
    if (point[field] > 0 && !entries.length) return []
    // New models enter above existing layers. Break simultaneous debuts
    // by token volume, then name, independently of the selected metric.
    if (pending.size) {
      const arrivals = entries.filter((entry) => entry[field] > 0 && pending.has(entry.model))
      arrivals.sort((a, b) => b.total_tokens - a.total_tokens || a.model.localeCompare(b.model))
      for (const { model } of arrivals) {
        series.set(model, new Array<number>(points.length).fill(0))
        pending.delete(model)
      }
    }
    for (const entry of entries) {
      if (!Number.isFinite(entry[field])) return []
      if (entry[field] === 0) continue
      const values = series.get(entry.model) ?? others
      values[index] += entry[field]
    }
  }
  const result: { model: string | null; values: number[] }[] = Array.from(
    series,
    ([model, values]) => ({ model, values }),
  )
  if (others.some((amount) => amount > 0)) result.push({ model: null, values: others })
  return result
}
