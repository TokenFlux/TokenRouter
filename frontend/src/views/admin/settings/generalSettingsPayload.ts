import { useI18n } from 'vue-i18n'
import { resolveEndpointAddress } from '@/utils/apiEndpoints'
import { useAppStore } from '@/stores/app'
import {
  tablePageSizeMin,
  tablePageSizeMax,
  usageRankingLimitMin,
  usageRankingLimitMax,
  marketplaceAvailabilityWindowDaysMin,
  marketplaceAvailabilityWindowDaysMax,
  marketplaceAvailabilityWindowDaysDefault,
  marketplaceAvailabilityBucketMinutesMin,
  marketplaceAvailabilityBucketMinutesMax,
  marketplaceAvailabilityBucketMinutesDefault,
} from './settingsDefaults'
import type { SettingsForm } from './settingsState'
import type { UpdateSettingsRequest } from '@/api/admin/settings.types'
import type { useGeneralSettings } from './useGeneralSettings'

/**
 * generalSettingsPayload.ts validates pagination, ranking, balance display,
 * and optional URL fields on the shared draft and builds the site presentation
 * and navigation portion of the bulk settings request. Pagination and ranking
 * errors stop the display phase before replacing draft values, whereas
 * accepted inputs normalize balance defaults, nonnegative conversion rates,
 * and bounded marketplace availability intervals.
 *
 * The coordinator runs display normalization early and clears malformed
 * optional frontend or documentation URLs later because cross-tab saves
 * disable native browser validation. After validation succeeds, the serializer
 * normalizes footer groups and featured model IDs while preserving other
 * shared draft collections and localized content references.
 */

/**
 * createGeneralSettingsValidation binds pagination, ranking, and optional URL checks to
 * the reactive page draft. Create it during setup, then call its returned operations in
 * coordinator order so accepted normalizations precede their corresponding serializers.
 */
export function createGeneralSettingsValidation(
  form: Pick<
    SettingsForm,
    | 'table_default_page_size'
    | 'usage_ranking_limit'
    | 'table_page_size_options'
    | 'balance_unit_name'
    | 'balance_unit_symbol'
    | 'balance_icon_svg'
    | 'reasoning_point_rmb_unit_price'
    | 'usd_exchange_rate'
    | 'marketplace_availability_window_days'
    | 'marketplace_availability_bucket_minutes'
    | 'marketplace_metrics_min_samples'
    | 'marketplace_metrics_min_input_tokens'
    | 'frontend_url'
    | 'doc_url'
    | 'api_endpoints'
  >,
  actions: Pick<
    ReturnType<typeof useGeneralSettings>,
    | 'tablePageSizeOptionsInput'
    | 'endpointsDirty'
    | 'ensureUsageRankingSortMetricVisible'
    | 'parseTablePageSizeOptionsInput'
  >,
) {
  // Validation feedback uses the page locale and toast store, while controller
  // actions operate on the same draft captured by this factory.
  const { t } = useI18n()
  const appStore = useAppStore()
  const {
    tablePageSizeOptionsInput,
    ensureUsageRankingSortMetricVisible,
    parseTablePageSizeOptionsInput,
  } = actions

  /**
   * normalizeDisplaySettings validates pagination and ranking limits, then updates
   * the display draft and its bounded availability intervals. Invalid page size,
   * page-size options, or ranking count reports the first matching error and returns
   * false before those draft display values are assigned. Accepted values become
   * the shared draft used by domain serializers. The selected ranking metric is
   * made visible, balance text receives defaults, and nonnegative conversion rates
   * and clamped time intervals are retained for the save attempt.
   */
  function normalizeDisplaySettings(): boolean {
    if (actions.endpointsDirty.value) {
      for (const [index, item] of form.api_endpoints.entries()) {
        const params = { n: index + 1 }
        if (!item.name.trim() || [...item.name].length > 50) {
          appStore.showError(t('admin.settings.site.apiEndpoints.invalidName', params))
          return false
        }
        if ([...item.description].length > 200) {
          appStore.showError(t('admin.settings.site.apiEndpoints.invalidDescription', params))
          return false
        }
        if (
          new TextEncoder().encode(item.endpoint).length > 2048 ||
          !resolveEndpointAddress(item.endpoint)
        ) {
          appStore.showError(t('admin.settings.site.apiEndpoints.invalidAddress', params))
          return false
        }
      }
    }

    // Page size and ranking limits use whole counts accepted by their controls.
    // Validate the display inputs before replacing the related draft display values.
    const normalizedTableDefaultPageSize = Math.floor(Number(form.table_default_page_size))

    if (
      !Number.isInteger(normalizedTableDefaultPageSize) ||
      normalizedTableDefaultPageSize < tablePageSizeMin ||
      normalizedTableDefaultPageSize > tablePageSizeMax
    ) {
      appStore.showError(
        t('admin.settings.site.tableDefaultPageSizeRangeError', {
          min: tablePageSizeMin,
          max: tablePageSizeMax,
        }),
      )
      return false
    }

    const normalizedTablePageSizeOptions = parseTablePageSizeOptionsInput(
      tablePageSizeOptionsInput.value,
    )

    if (!normalizedTablePageSizeOptions) {
      appStore.showError(
        t('admin.settings.site.tablePageSizeOptionsFormatError', {
          min: tablePageSizeMin,
          max: tablePageSizeMax,
        }),
      )
      return false
    }

    const normalizedUsageRankingLimit = Math.floor(Number(form.usage_ranking_limit))

    if (
      !Number.isInteger(normalizedUsageRankingLimit) ||
      normalizedUsageRankingLimit < usageRankingLimitMin ||
      normalizedUsageRankingLimit > usageRankingLimitMax
    ) {
      appStore.showError(
        t('admin.settings.site.usageRankingLimitRangeError', {
          min: usageRankingLimitMin,
          max: usageRankingLimitMax,
        }),
      )
      return false
    }

    // A blank number field must not silently become zero and disable a check.
    const thresholds = [
      form.marketplace_metrics_min_samples,
      form.marketplace_metrics_min_input_tokens,
    ]
    if (thresholds.some((value) => !Number.isSafeInteger(value) || value < 0)) {
      appStore.showError(
        t('admin.settings.marketplaceMetrics.invalidThreshold', { max: Number.MAX_SAFE_INTEGER }),
      )
      return false
    }

    form.table_default_page_size = normalizedTableDefaultPageSize

    form.table_page_size_options = normalizedTablePageSizeOptions

    form.usage_ranking_limit = normalizedUsageRankingLimit

    ensureUsageRankingSortMetricVisible()

    // Empty balance labels select the existing USD display defaults before the
    // payload is built, so saved presentation values stay usable for readers.
    form.balance_unit_name = form.balance_unit_name.trim() || 'USD'

    form.balance_unit_symbol = form.balance_unit_symbol.trim() || '$'

    form.balance_icon_svg = form.balance_icon_svg.trim()

    // Display conversion rates remain nonnegative, and availability intervals
    // are clamped to the same documented bounds used by the settings controls.
    form.reasoning_point_rmb_unit_price = Math.max(
      0,
      Number(form.reasoning_point_rmb_unit_price) || 0,
    )

    form.usd_exchange_rate = Math.max(0, Number(form.usd_exchange_rate) || 0)

    form.marketplace_availability_window_days = Math.min(
      marketplaceAvailabilityWindowDaysMax,
      Math.max(
        marketplaceAvailabilityWindowDaysMin,
        Math.floor(
          Number(form.marketplace_availability_window_days) ||
            marketplaceAvailabilityWindowDaysDefault,
        ),
      ),
    )

    form.marketplace_availability_bucket_minutes = Math.min(
      marketplaceAvailabilityBucketMinutesMax,
      Math.max(
        marketplaceAvailabilityBucketMinutesMin,
        Math.floor(
          Number(form.marketplace_availability_bucket_minutes) ||
            marketplaceAvailabilityBucketMinutesDefault,
        ),
      ),
    )
    return true
  }

  /**
   * normalizeOptionalUrls clears malformed optional frontend and documentation URLs.
   * The root form disables native validation for cross-tab saves, so this cleanup
   * lets the bulk request continue with empty links when those optional inputs
   * are invalid.
   */
  function normalizeOptionalUrls(): void {
    /**
     * isValidHttpUrl accepts an empty optional URL or an HTTP(S) address.
     * Malformed input returns false, allowing the caller to clear optional links
     * before submitting the form whose native validation is disabled.
     */
    const isValidHttpUrl = (url: string): boolean => {
      if (!url) return true
      try {
        const u = new URL(url)
        return u.protocol === 'http:' || u.protocol === 'https:'
      } catch {
        // A URL parser failure represents invalid optional input; returning false
        // lets the caller clear the field while continuing validation of other settings.
        return false
      }
    }

    // Native validation is disabled for cross-tab saving. Clear malformed optional
    // links here so those values do not reject the entire bulk request.
    if (!isValidHttpUrl(form.frontend_url)) form.frontend_url = ''

    if (!isValidHttpUrl(form.doc_url)) form.doc_url = ''
  }
  return { normalizeDisplaySettings, normalizeOptionalUrls }
}

/**
 * buildGeneralSettingsPayload returns site, display, and navigation fields after
 * coordinator validation. Pass actions bound to the same form; footer and featured-model
 * arrays are normalized, while other collections retain their existing shared references.
 */
export function buildGeneralSettingsPayload(
  form: Pick<
    SettingsForm,
    | 'balance_unit_symbol'
    | 'balance_icon_svg'
    | 'reasoning_point_rmb_unit_price'
    | 'usd_exchange_rate'
    | 'marketplace_availability_window_days'
    | 'marketplace_availability_bucket_minutes'
    | 'marketplace_metrics_min_samples'
    | 'marketplace_metrics_min_input_tokens'
    | 'localized_settings'
    | 'site_texts'
    | 'default_locale'
    | 'site_logo'
    | 'site_share_image'
    | 'backend_mode_enabled'
    | 'hide_ccs_import_button'
    | 'table_default_page_size'
    | 'table_page_size_options'
    | 'usage_ranking_limit'
    | 'usage_ranking_enabled'
    | 'usage_ranking_sort_by'
    | 'usage_ranking_show_total_tokens'
    | 'usage_ranking_show_requests'
    | 'usage_ranking_show_actual_cost'
    | 'custom_menu_items'
    | 'api_endpoints'
    | 'frontend_url'
  >,
  actions: Pick<
    ReturnType<typeof useGeneralSettings>,
    'normalizeFooterLinksForSave' | 'normalizeHomeFeaturedModelsForSave' | 'endpointsDirty'
  >,
): Pick<
  UpdateSettingsRequest,
  | 'balance_unit_symbol'
  | 'balance_icon_svg'
  | 'reasoning_point_rmb_unit_price'
  | 'usd_exchange_rate'
  | 'marketplace_availability_window_days'
  | 'marketplace_availability_bucket_minutes'
  | 'marketplace_metrics_min_samples'
  | 'marketplace_metrics_min_input_tokens'
  | 'localized_settings'
  | 'site_texts'
  | 'default_locale'
  | 'site_logo'
  | 'site_share_image'
  | 'backend_mode_enabled'
  | 'hide_ccs_import_button'
  | 'table_default_page_size'
  | 'table_page_size_options'
  | 'usage_ranking_limit'
  | 'usage_ranking_enabled'
  | 'usage_ranking_sort_by'
  | 'usage_ranking_show_total_tokens'
  | 'usage_ranking_show_requests'
  | 'usage_ranking_show_actual_cost'
  | 'custom_menu_items'
  | 'api_endpoints'
  | 'footer_links'
  | 'home_featured_models'
  | 'frontend_url'
> {
  const { normalizeFooterLinksForSave, normalizeHomeFeaturedModelsForSave } = actions
  return {
    balance_unit_symbol: form.balance_unit_symbol,

    balance_icon_svg: form.balance_icon_svg,

    reasoning_point_rmb_unit_price: form.reasoning_point_rmb_unit_price,

    usd_exchange_rate: form.usd_exchange_rate,

    marketplace_availability_window_days: form.marketplace_availability_window_days,

    marketplace_availability_bucket_minutes: form.marketplace_availability_bucket_minutes,
    marketplace_metrics_min_samples: form.marketplace_metrics_min_samples,
    marketplace_metrics_min_input_tokens: form.marketplace_metrics_min_input_tokens,

    localized_settings: form.localized_settings,

    site_texts: form.site_texts,

    default_locale: form.default_locale,

    site_logo: form.site_logo,
    site_share_image: form.site_share_image,

    backend_mode_enabled: form.backend_mode_enabled,

    hide_ccs_import_button: form.hide_ccs_import_button,

    table_default_page_size: form.table_default_page_size,

    table_page_size_options: form.table_page_size_options,

    usage_ranking_limit: form.usage_ranking_limit,

    usage_ranking_enabled: form.usage_ranking_enabled,

    usage_ranking_sort_by: form.usage_ranking_sort_by,

    usage_ranking_show_total_tokens: form.usage_ranking_show_total_tokens,

    usage_ranking_show_requests: form.usage_ranking_show_requests,

    usage_ranking_show_actual_cost: form.usage_ranking_show_actual_cost,

    custom_menu_items: form.custom_menu_items,

    ...(actions.endpointsDirty.value ? { api_endpoints: form.api_endpoints } : {}),

    footer_links: normalizeFooterLinksForSave(),

    home_featured_models: normalizeHomeFeaturedModelsForSave(),

    frontend_url: form.frontend_url,
  }
}
