import { apiClient } from './client'
import type {
  MarketplaceGroup,
  MarketplaceModelRuntimeMetrics,
  MarketplaceModelRuntimeMetricsParams,
  MarketplaceStats,
} from '@/api/marketplace.types'

/**
 * marketplace.ts retrieves public and authenticated model groups, on-demand
 * model runtime metrics, and homepage statistics. The model query disables
 * capacity aggregation because the marketplace display uses prices and
 * availability. Personal queries use separate authenticated endpoints so
 * homepage callers cannot accidentally include exclusive groups.
 */

/**
 * getMarketplaceModels retrieves marketplace models and returns the server
 * response data.
 */
export async function getMarketplaceModels(): Promise<MarketplaceGroup[]> {
  /**
   * The marketplace needs prices and availability for display; skipping capacity
   * aggregation reduces the server work needed for this request.
   */
  const { data } = await apiClient.get<MarketplaceGroup[]>('/marketplace/models', {
    params: { include_capacity: false },
  })
  return data
}

/**
 * getAvailableMarketplaceModels retrieves public and authorized exclusive groups.
 * The shared client supplies authentication; permission or session failures reject
 * the request rather than silently returning an incomplete public catalog.
 */
export async function getAvailableMarketplaceModels(): Promise<MarketplaceGroup[]> {
  const { data } = await apiClient.get<MarketplaceGroup[]>('/marketplace/models/available', {
    params: { include_capacity: false },
  })
  return data
}

/**
 * getMarketplaceModelMetrics fetches on-demand runtime performance trends for
 * one publicly visible group and model. Callers pass an optional AbortSignal to
 * cancel stale requests when the user changes group, time range, or closes the dialog.
 */
export async function getMarketplaceModelMetrics(
  groupId: number,
  params: MarketplaceModelRuntimeMetricsParams,
  signal?: AbortSignal,
): Promise<MarketplaceModelRuntimeMetrics> {
  const { data } = await apiClient.get<MarketplaceModelRuntimeMetrics>(
    `/marketplace/groups/${groupId}/models/metrics`,
    { params, signal },
  )
  return data
}

/**
 * getAvailableMarketplaceModelMetrics fetches on-demand runtime performance
 * trends for one public or authorized exclusive group visible to the logged-in
 * user. Callers pass an optional AbortSignal to cancel superseded requests.
 */
export async function getAvailableMarketplaceModelMetrics(
  groupId: number,
  params: MarketplaceModelRuntimeMetricsParams,
  signal?: AbortSignal,
): Promise<MarketplaceModelRuntimeMetrics> {
  const { data } = await apiClient.get<MarketplaceModelRuntimeMetrics>(
    `/marketplace/available/groups/${groupId}/models/metrics`,
    { params, signal },
  )
  return data
}

/**
 * getMarketplaceStats retrieves marketplace stats and returns the server
 * response data.
 */
export async function getMarketplaceStats(): Promise<MarketplaceStats> {
  const { data } = await apiClient.get<MarketplaceStats>('/marketplace/stats')
  return data
}

/**
 * marketplaceAPI exposes public and personal model catalogs, on-demand runtime
 * metrics, and statistics for callers using the module's named or default API object.
 */
export const marketplaceAPI = {
  getMarketplaceModels,
  getAvailableMarketplaceModels,
  getMarketplaceModelMetrics,
  getAvailableMarketplaceModelMetrics,
  getMarketplaceStats,
}

export default marketplaceAPI
