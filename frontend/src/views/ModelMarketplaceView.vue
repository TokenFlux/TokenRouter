<template>
  <component
    :is="isAuthenticated ? AppLayout : 'div'"
    :class="isAuthenticated ? '' : 'ba-theme-shell relative min-h-screen overflow-hidden'"
  >
    <template v-if="isAuthenticated" #page-heading-actions>
      <div
        class="model-marketplace-toolbar flex w-[calc(100vw-2rem)] max-w-full min-w-0 items-center gap-2 sm:w-auto"
      >
        <div class="min-w-0 flex-1 sm:w-80 sm:flex-none lg:w-[min(24rem,32vw)]">
          <SearchInput
            v-model="search"
            :placeholder="t('marketplace.searchPlaceholder')"
            :debounce-ms="120"
          />
        </div>

        <FilterDropdown :active-count="activeFilterCount" keep-mounted @reset="resetPanelFilters">
          <FilterField :label="t('marketplace.filterBrand')" icon="tag">
            <FilterOptions v-model="selectedBrand" :options="brandSelectOptions">
              <template #icon="{ value }">
                <ProviderIcon :brand="String(value)" size="16px" hide-fallback />
              </template>
            </FilterOptions>
          </FilterField>
          <FilterField :label="t('marketplace.filterPricingMode')" icon="dollar">
            <FilterOptions v-model="selectedPricingMode" :options="pricingSelectOptions" />
          </FilterField>
          <FilterField :label="t('marketplace.filterGroup')" icon="folder">
            <FilterOptions v-model="selectedGroupId" :options="groupSelectOptions" searchable>
              <template #icon="{ option }">
                <ProviderIcon
                  v-if="option?.brand"
                  :brand="String(option.brand)"
                  size="16px"
                  hide-fallback
                />
              </template>
            </FilterOptions>
          </FilterField>
        </FilterDropdown>
      </div>
    </template>

    <template v-if="!isAuthenticated">
      <div class="ba-theme-backdrop pointer-events-none fixed inset-0"></div>

      <header class="site-header relative z-20 border-b border-primary-900/10 px-4 sm:px-6">
        <nav class="mx-auto flex h-[var(--header-h)] max-w-7xl items-center justify-between gap-4">
          <router-link to="/home" class="flex min-w-0 items-center gap-2.5">
            <span class="h-8 w-8 shrink-0 overflow-hidden rounded-control shadow-sm">
              <img :src="siteLogo || '/logo.svg'" alt="Logo" class="h-full w-full object-contain" />
            </span>
            <span class="truncate text-base font-semibold text-gray-950 dark:text-white">{{
              siteName
            }}</span>
          </router-link>

          <!--
            The global search entry leads the right-hand controls, matching the shared
            header; the group may shrink so a narrow header narrows the search entry.
          -->
          <div class="flex min-w-0 items-center gap-2 sm:gap-3">
            <GlobalSearchTrigger />
            <div
              class="hidden items-center gap-5 text-sm font-medium text-gray-600 dark:text-dark-300 md:flex"
            >
              <router-link to="/models" class="text-link">
                {{ t('home.nav.models') }}
              </router-link>
              <a
                v-if="docUrl"
                :href="docUrl"
                target="_blank"
                rel="noopener noreferrer"
                class="text-link"
              >
                {{ t('home.docs') }}
              </a>
            </div>

            <LocaleSwitcher />

            <button
              type="button"
              @click="toggleTheme"
              class="flex rounded-control text-primary-900/90 transition-colors hover:bg-primary-100 hover:text-primary-900 dark:text-dark-100/80 dark:hover:bg-dark-800 dark:hover:text-white btn-icon"
              :title="isDark ? t('home.switchToLight') : t('home.switchToDark')"
            >
              <Icon v-if="isDark" name="sun" size="md" />
              <Icon v-else name="moon" size="md" />
            </button>

            <router-link
              to="/login"
              class="inline-flex items-center rounded-full bg-gray-950 px-4 py-2 text-xs font-semibold text-white transition hover:bg-gray-800 dark:bg-white dark:text-dark-950 dark:hover:bg-dark-200"
            >
              {{ t('home.login') }}
            </router-link>
          </div>
        </nav>
      </header>
    </template>

    <section
      v-content-reveal="!isAuthenticated && route?.path"
      :class="isAuthenticated ? 'space-y-4' : 'relative z-10 px-4 pb-12 pt-6 sm:px-6 lg:px-8'"
    >
      <div :class="isAuthenticated ? 'space-y-4' : 'relative mx-auto max-w-[1400px] space-y-5'">
        <div v-if="!isAuthenticated" class="page-heading mb-4">
          <h1 class="page-title">{{ t('marketplace.title') }}</h1>
          <p class="page-description">{{ t('marketplace.subtitle') }}</p>
        </div>
        <div v-if="!isAuthenticated" class="flex min-w-0 items-center gap-2">
          <div class="min-w-0 flex-1 sm:w-80 sm:flex-none xl:w-96">
            <SearchInput
              v-model="search"
              :placeholder="t('marketplace.searchPlaceholder')"
              :debounce-ms="120"
            />
          </div>

          <FilterDropdown :active-count="activeFilterCount" keep-mounted @reset="resetPanelFilters">
            <FilterField :label="t('marketplace.filterBrand')" icon="tag">
              <FilterOptions v-model="selectedBrand" :options="brandSelectOptions">
                <template #icon="{ value }">
                  <ProviderIcon :brand="String(value)" size="16px" hide-fallback />
                </template>
              </FilterOptions>
            </FilterField>
            <FilterField :label="t('marketplace.filterPricingMode')" icon="dollar">
              <FilterOptions v-model="selectedPricingMode" :options="pricingSelectOptions" />
            </FilterField>
            <FilterField :label="t('marketplace.filterGroup')" icon="folder">
              <FilterOptions v-model="selectedGroupId" :options="groupSelectOptions" searchable>
                <template #icon="{ option }">
                  <ProviderIcon
                    v-if="option?.brand"
                    :brand="String(option.brand)"
                    size="16px"
                    hide-fallback
                  />
                </template>
              </FilterOptions>
            </FilterField>
          </FilterDropdown>
        </div>

        <ModelMarketplaceSkeleton v-if="loading" />

        <div v-else-if="errorMessage" class="card border-red-200 p-6 dark:border-red-500/30">
          <div class="flex flex-col gap-4 md:flex-row md:items-end md:justify-between">
            <div>
              <h2 class="text-lg font-semibold text-gray-900 dark:text-white">
                {{ t('common.error') }}
              </h2>
              <p class="mt-2 text-sm leading-6 text-gray-600 dark:text-dark-300">
                {{ errorMessage }}
              </p>
            </div>
            <button class="btn btn-primary" type="button" @click="fetchMarketplace">
              {{ t('common.refresh') }}
            </button>
          </div>
        </div>

        <div v-else-if="!hasMarketplaceResults" class="card px-6 py-14">
          <div
            class="mx-auto flex h-16 w-16 items-center justify-center rounded-surface bg-primary-50 text-primary-600 dark:bg-primary-500/10 dark:text-primary-300"
          >
            <Icon name="inbox" size="xl" />
          </div>
          <h2 class="mt-6 text-center text-2xl font-semibold text-gray-950 dark:text-white">
            {{ t('marketplace.emptyTitle') }}
          </h2>
          <p
            class="mx-auto mt-3 max-w-xl text-center text-sm leading-7 text-gray-600 dark:text-dark-300"
          >
            {{ t('marketplace.emptyDescription') }}
          </p>
          <div class="mt-6 text-center">
            <button class="btn btn-secondary" type="button" @click="resetFilters">
              {{ t('common.reset') }}
            </button>
          </div>
        </div>

        <div v-else ref="groupListRef" class="space-y-4">
          <section
            v-for="entry in filteredGroups"
            :key="entry.group.id"
            class="card overflow-hidden"
            data-testid="marketplace-group-section"
          >
            <div
              class="card-header flex flex-col gap-4 px-4 py-4 md:px-5 xl:flex-row xl:items-center xl:justify-between"
            >
              <div class="min-w-0 flex-1 space-y-3">
                <div class="flex flex-wrap items-center gap-2">
                  <span
                    v-if="entry.group.is_exclusive"
                    data-testid="group-exclusive-tag"
                    class="marketplace-exclusive-tag inline-flex items-center gap-1 rounded-full border px-3 py-1 text-xs font-semibold"
                  >
                    <Icon name="crown" size="sm" :animate-on-hover="false" />
                    {{ t('marketplace.exclusive') }}
                  </span>
                  <span :class="entry.badgeClass">
                    <ProviderIcon :brand="entry.brandSource" size="14px" />
                    {{ entry.brandLabel }}
                  </span>
                  <!-- A group can hide its discount tag; visible discounts require a valid ratio and offer click or hover explanations. -->
                  <HelpTooltip
                    v-if="!entry.group.hide_max_discount && entry.maxDiscountLabel"
                    trigger="both"
                    width-class="w-72"
                    :closable="false"
                    :content="t('marketplace.maxDiscountHint')"
                  >
                    <template #trigger>
                      <span
                        data-testid="group-max-discount-tag"
                        class="rounded-full border border-emerald-200 bg-emerald-50 px-3 py-1 text-xs font-semibold text-emerald-700 dark:border-emerald-500/30 dark:bg-emerald-500/10 dark:text-emerald-200"
                      >
                        {{ entry.maxDiscountLabel }}
                      </span>
                    </template>
                  </HelpTooltip>
                  <HelpTooltip
                    v-if="!entry.group.hide_rate_multiplier"
                    trigger="both"
                    width-class="w-72"
                    :closable="false"
                    :content="t('marketplace.rateMultiplierHint')"
                  >
                    <template #trigger>
                      <!-- The multiplier uses a neutral fill that remains distinct from the surrounding card in dark mode. -->
                      <span
                        data-testid="group-rate-multiplier-tag"
                        class="rounded-full border border-gray-200/80 bg-gray-50 px-3 py-1 text-xs font-semibold text-gray-600 dark:border-dark-600 dark:bg-dark-700/60 dark:text-dark-200"
                      >
                        {{ formatRateMultiplierLabel(entry.group.rate_multiplier) }}
                      </span>
                    </template>
                  </HelpTooltip>
                </div>

                <div class="flex items-start gap-3">
                  <span
                    class="mt-0.5 flex h-12 w-12 shrink-0 items-center justify-center rounded-surface border border-gray-200 bg-white shadow-sm dark:border-dark-700 dark:bg-dark-950"
                  >
                    <ProviderIcon :brand="entry.brandSource" size="28px" />
                  </span>
                  <div class="min-w-0">
                    <h2 class="text-lg font-semibold text-gray-950 dark:text-white">
                      {{ entry.group.name }}
                    </h2>
                    <p
                      v-if="entry.group.description"
                      class="mt-1 text-sm leading-6 text-gray-600 dark:text-dark-300"
                    >
                      {{ entry.group.description }}
                    </p>
                  </div>
                </div>
              </div>
              <div
                v-if="entry.group.availability"
                class="w-full xl:ml-6 xl:w-[560px] xl:shrink-0"
                data-testid="marketplace-group-availability"
              >
                <!-- Public group headers expose availability in the trailing region without adding administrator capacity controls. -->
                <GroupAvailabilityBar :availability="entry.group.availability" class="min-w-0" />
              </div>
            </div>

            <div
              class="grid min-w-0 grid-cols-1 items-start gap-4 p-4 md:grid-cols-2 lg:grid-cols-3 md:p-5"
            >
              <!-- Shrinkable cards wrap long pricing content in one narrow-screen column and expand to the desktop grid. -->
              <article
                v-for="card in entry.cards"
                :key="`${entry.group.id}-${card.model.id}`"
                :data-model-id="card.model.id"
                class="group min-w-0 max-w-full rounded-surface border border-gray-100 bg-gray-50/80 p-4 transition-colors hover:border-black/20 dark:border-dark-700 dark:bg-dark-950/80 dark:hover:border-primary-500/50"
              >
                <div class="flex min-w-0 flex-wrap items-start justify-between gap-2">
                  <div class="flex min-w-0 flex-1 basis-32 items-center gap-0.5">
                    <h3
                      class="min-w-0 truncate text-base font-semibold text-gray-950 dark:text-white"
                    >
                      {{ card.model.display_name }}
                    </h3>
                    <!-- Keep attribute and protocol details beside the title, opening a floating panel without expanding card height. -->
                    <ModelAttributeDetails
                      v-if="card.hasAttributeDetails"
                      :model="card.model"
                      class="shrink-0"
                    />
                    <!-- Show the on-demand runtime metrics trigger only when the group opts into at least one metric. -->
                    <HelpTooltip
                      v-if="entry.group.runtime_metrics?.length"
                      trigger="hover"
                      width-class="w-max"
                      :closable="false"
                      :content="t('marketplace.runtimeMetrics.triggerTitle')"
                      class="shrink-0"
                    >
                      <template #trigger="{ close }">
                        <button
                          type="button"
                          data-testid="model-runtime-metrics-trigger"
                          class="inline-flex h-5 w-5 items-center justify-center rounded-full text-gray-400 transition-colors hover:text-primary-600 focus-visible:outline focus-visible:outline-2 focus-visible:outline-primary-500 dark:text-dark-500 dark:hover:text-primary-400"
                          :aria-label="t('marketplace.runtimeMetrics.triggerTitle')"
                          @click="
                            () => {
                              close()
                              openRuntimeMetrics(entry.group, card.model)
                            }
                          "
                        >
                          <Icon name="chart" size="sm" class="h-4 w-4" />
                        </button>
                      </template>
                    </HelpTooltip>
                  </div>
                  <ModelCapabilityTags :model="card.model" />
                </div>
                <!-- Give the identifier its own row while capability icons remain beside the model title. -->
                <ModelIdLabel :model-id="card.model.id" class="mt-1" />

                <!-- Compact quotes stay visible above the independently expandable full pricing panel. -->
                <div class="mt-4">
                  <template v-if="card.compactRows.length > 0">
                    <dl class="space-y-2">
                      <div
                        v-for="row in card.compactRows"
                        :key="row.key"
                        class="flex items-baseline justify-between gap-3 text-sm"
                      >
                        <dt class="shrink-0 text-gray-500 dark:text-dark-400">{{ row.label }}</dt>
                        <dd
                          class="min-w-0 break-words text-right font-medium tabular-nums [overflow-wrap:anywhere] text-gray-900 dark:text-white"
                        >
                          {{ row.value }}
                        </dd>
                      </div>
                    </dl>
                  </template>
                  <p v-else class="text-sm text-gray-400 dark:text-dark-500">
                    {{ t('marketplace.pricingUnavailable') }}
                  </p>

                  <!-- The child panel owns disclosure and quote selectors while this page supplies the authorized model. -->
                  <ModelPricingPanel :model="card.model" />
                </div>
              </article>
            </div>
          </section>
        </div>
      </div>
    </section>

    <ModelRuntimeMetricsDialog
      :show="runtimeMetricsOpen"
      :is-authenticated="isAuthenticated"
      :group="runtimeMetricsTarget?.group ?? null"
      :model="runtimeMetricsTarget?.model ?? null"
      :sibling-groups="runtimeMetricsSiblingGroups"
      @close="closeRuntimeMetrics"
      @select-group="switchRuntimeMetricsGroup"
    />
  </component>
</template>

<script setup lang="ts">
import { useLocaleRefresh } from '@/composables/useLocaleRefresh'
import { vContentReveal } from '@/directives/contentReveal'
import { useRoute } from 'vue-router'

import { computed, nextTick, onBeforeUnmount, onMounted, ref, shallowRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import AppLayout from '@/components/layout/AppLayout.vue'
import Icon from '@/components/icons/Icon.vue'
import ModelMarketplaceSkeleton from '@/components/marketplace/ModelMarketplaceSkeleton.vue'
import LocaleSwitcher from '@/components/common/LocaleSwitcher.vue'
import GroupAvailabilityBar from '@/components/marketplace/GroupAvailabilityBar.vue'
import ModelCapabilityTags from '@/components/marketplace/ModelCapabilityTags.vue'
import ModelAttributeDetails from '@/components/marketplace/ModelAttributeDetails.vue'
import ModelPricingPanel from '@/components/marketplace/ModelPricingPanel.vue'
import ModelRuntimeMetricsDialog, {
  type RuntimeMetricsGroupChoice,
} from '@/components/marketplace/ModelRuntimeMetricsDialog.vue'
import { clearRuntimeMetricsCache } from '@/components/marketplace/modelRuntimeMetrics'
import ProviderIcon from '@/components/common/ProviderIcon.vue'
import HelpTooltip from '@/components/common/HelpTooltip.vue'
import SearchInput from '@/components/common/SearchInput.vue'
import FilterDropdown from '@/components/common/FilterDropdown.vue'
import FilterField from '@/components/common/FilterField.vue'
import FilterOptions from '@/components/common/FilterOptions.vue'
import { BILLING_MODE_ICONS, withOptionIcons } from '@/components/common/filterOptionIcons'
import ModelIdLabel from '@/components/common/ModelIdLabel.vue'
import GlobalSearchTrigger from '@/components/layout/search/GlobalSearchTrigger.vue'
import { useBalanceDisplay } from '@/composables/useBalanceDisplay'
import { initTheme, useTheme } from '@/composables/useTheme'
import { getAvailableMarketplaceModels, getMarketplaceModels } from '@/api/marketplace'
import {
  providerBrandDisplayName,
  providerBrandFilterKey,
  resolveProviderBrand,
} from '@/utils/providerBrand'
import { formatCompactTokenRange } from '@/utils/formatters'
import {
  defaultNumberLocale,
  formatPriceNumber,
  getCachedNumberFormat,
  pricingKind,
  requestPricingEntries,
  requestUnitRowLabel,
  requestUnitSuffix,
  videoPricingEntries,
} from '@/utils/marketplacePricing'
import { compareMarketplaceGroups, groupBrandSource } from '@/utils/marketplaceCatalog'
import { marketplaceProtocols } from '@/utils/marketplaceProtocols'
import { sanitizeUrl } from '@/utils/url'
import type {
  MarketplaceGroup,
  MarketplaceModelPricing,
  MarketplacePricingInterval,
} from '@/api/marketplace.types'

import { useAppStore, useAuthStore } from '@/stores'

// ModelMarketplaceView.vue displays authorized model groups with searchable pricing
// and capability details. Authenticated visitors use the application layout,
// while guests receive the public header and theme controls. Filtering selects
// matching group headers and visible card rows without mutating or cloning the
// loaded response. Child panels own protocol selection and expanded quote controls.
//
// Compact summaries distinguish token context intervals, per-request and tool unit
// prices, image resolutions, and named video prices using the server's group-scaled quote.
// Initialization restores theme and account state, awaits missing public settings, then loads the catalog.
// Locale and account changes request another catalog load. Request generations
// and captured account identity reject stale responses, including errors and
// loading completion. Account changes clear the previous catalog synchronously,
// and unmounting invalidates outstanding requests. Exclusive groups appear first
// with an inline exclusive tag; all filters operate on that same authorized response.

// route supplies the path for the public page's reveal directive and the `q` query that
// opens the marketplace filtered to one search term.
const route = useRoute()

// PricingFilter selects the public quote category shown in marketplace results.
type PricingFilter = 'all' | 'token' | 'per_request' | 'image' | 'video' | 'unpriced'

// PricingRow pairs a stable summary identity with its translated category and amount.
interface PricingRow {
  key: string // Stable quote-row identity.
  label: string // Displayed price category.
  value: string // Formatted amount and units.
}

// IndexedMarketplaceModel pairs an authorized model record with precomputed
// lowercase search terms, quote kind, and attribute-panel availability so
// keystroke filtering avoids repeated string normalization and protocol parsing.
interface IndexedMarketplaceModel {
  model: MarketplaceGroup['models'][number] // Authorized model record.
  pricingMode: ReturnType<typeof pricingKind> // Classified billing unit kind.
  searchTerms: readonly string[] // Lowercased model identifiers and aliases.
  hasAttributeDetails: boolean // Attribute or protocol disclosure visibility.
}

// IndexedMarketplaceGroup pairs a sorted group record with resolved brand
// presentation, lowercased group search terms, and indexed models so keystroke
// filtering scans normalized strings directly.
interface IndexedMarketplaceGroup {
  group: MarketplaceGroup // Sorted authorized group record.
  brandSource: string // Brand identifier for icons and palette lookup.
  brandLabel: string // Resolved display brand name.
  normalizedBrandKey: string // Normalized brand filter key.
  badgeClass: string // Combined brand badge utility classes.
  maxDiscountLabel: string | null // Formatted group discount badge text or null.
  searchTerms: readonly string[] // Lowercased group names, brand, and aliases.
  models: readonly IndexedMarketplaceModel[] // Indexed models in group order.
}

// MarketplaceCardItem pairs a visible model with its memoized compact summary
// rows so each card renders its summary without duplicate row computation.
interface MarketplaceCardItem {
  model: MarketplaceGroup['models'][number] // Visible model record.
  hasAttributeDetails: boolean // Attribute or protocol disclosure visibility.
  compactRows: readonly PricingRow[] // Memoized compact quote summary rows.
}

// VisibleMarketplaceGroup combines a group's header record and precomputed
// presentation with the card items rendered inside its grid.
interface VisibleMarketplaceGroup {
  group: MarketplaceGroup // Authorized group record for header metadata.
  brandSource: string // Brand identifier for group icons.
  brandLabel: string // Resolved display brand label.
  badgeClass: string // Combined brand badge utility classes.
  maxDiscountLabel: string | null // Formatted group discount badge text or null.
  cards: readonly MarketplaceCardItem[] // Visible model cards and summary rows.
}

// CompactPricingMemo pairs a serialized locale and balance-unit key with per-quote
// cached rows so compact summaries invalidate when UI locale, balance unit, or
// default number locale changes while remaining reusable across search keystrokes.
interface CompactPricingMemo {
  key: string // JSON tuple of UI locale, balance unit, and default number locale.
  rowsByPricing: WeakMap<MarketplaceModelPricing, readonly PricingRow[]> // Per-quote row cache.
}

// Display services provide translations, balance units, cached branding, account
// state, and theme actions for the authenticated and public page variants.
const { t, locale } = useI18n()
const { balanceUnitName } = useBalanceDisplay()

const appStore = useAppStore()
const authStore = useAuthStore()
const { isDark, toggleTheme } = useTheme()

// Loaded catalog state uses shallow reactivity because fetched group and model
// records are replaced whole rather than mutated in place, while filter refs hold
// the active search query and select criteria.
const groups = shallowRef<readonly MarketplaceGroup[]>([])
const loading = ref(true)
const errorMessage = ref('')
const search = ref('')
const selectedBrand = ref<string | 'all'>('all')
const selectedPricingMode = ref<PricingFilter>('all')
const selectedGroupId = ref<number | 'all'>('all')
const runtimeMetricsOpen = ref(false)
const runtimeMetricsTarget = shallowRef<RuntimeMetricsGroupChoice | null>(null)

// runtimeMetricsSiblingGroups collects every visible group with enabled runtime
// metrics that offers the active model ID so users can compare across groups in place.
const runtimeMetricsSiblingGroups = computed<RuntimeMetricsGroupChoice[]>(() => {
  const targetModelId = runtimeMetricsTarget.value?.model.id
  if (!targetModelId) return []
  const choices: RuntimeMetricsGroupChoice[] = []
  for (const group of groups.value) {
    if (!group.runtime_metrics?.length) continue
    const match = group.models.find((m) => m.id === targetModelId)
    if (match) {
      choices.push({ group, model: match })
    }
  }
  return choices
})

// openRuntimeMetrics selects one group model card and opens the shared metrics dialog.
function openRuntimeMetrics(
  group: MarketplaceGroup,
  model: MarketplaceGroup['models'][number],
): void {
  runtimeMetricsTarget.value = { group, model }
  runtimeMetricsOpen.value = true
}

// closeRuntimeMetrics dismisses the shared metrics dialog.
function closeRuntimeMetrics(): void {
  runtimeMetricsOpen.value = false
}

// switchRuntimeMetricsGroup switches the open dialog to another visible group
// offering the same model ID.
function switchRuntimeMetricsGroup(groupId: number): void {
  const next = runtimeMetricsSiblingGroups.value.find((item) => item.group.id === groupId)
  if (next) {
    runtimeMetricsTarget.value = next
  }
}

// Request lifecycle state belongs to this mounted page; generation invalidation
// prevents previous identities or locales from publishing late catalog responses.
let requestGeneration = 0
let catalogReady = false
let disposed = false

// Authentication selects the page shell and catalog; branding derives from injected or cached
// settings with filtered logo and documentation URLs before rendering external links.
const isAuthenticated = computed(() => authStore.isAuthenticated)
const catalogUserID = computed(() => (isAuthenticated.value ? (authStore.user?.id ?? null) : null))

const siteName = computed(() => appStore.siteName || 'TokenRouter')
const siteLogo = computed(() =>
  sanitizeUrl(appStore.cachedPublicSettings?.site_logo || appStore.siteLogo || '', {
    allowRelative: true,
    allowDataUrl: true,
  }),
)
const docUrl = computed(() =>
  sanitizeUrl(appStore.cachedPublicSettings?.doc_url || appStore.docUrl || ''),
)

// Search normalization and the select-only active count feed the shared filter
// controls; the free-text query is intentionally absent from the select badge count.
const normalizedSearch = computed(() => search.value.trim().toLowerCase())
const activeFilterCount = computed(
  () =>
    [
      selectedBrand.value !== 'all' ? selectedBrand.value : '',
      selectedPricingMode.value !== 'all' ? selectedPricingMode.value : '',
      selectedGroupId.value !== 'all' ? selectedGroupId.value : '',
    ].filter(Boolean).length,
)

// sortedGroups orders exclusive groups ahead of public groups using server order and ID ties.
const sortedGroups = computed(() => [...groups.value].sort(compareMarketplaceGroups))

// indexedGroups prebuilds lowercase search terms, brand metadata, and model quote
// kinds once per catalog or locale update so keystrokes scan normalized strings.
const indexedGroups = computed<IndexedMarketplaceGroup[]>(() => {
  void locale.value
  void defaultNumberLocale.value
  return sortedGroups.value.map((group) => {
    const brandSource = groupBrandSource(group)
    const brandLabel = providerBrandDisplayName(brandSource)
    const normalizedBrandKey = brandKey(brandLabel)
    const searchTerms = [
      group.name,
      group.description,
      brandSource,
      brandLabel,
      ...(group.search_terms || []),
    ]
      .filter((value): value is string => Boolean(value))
      .map((value) => value.toLowerCase())

    const models: IndexedMarketplaceModel[] = group.models.map((model) => ({
      model,
      pricingMode: pricingKind(model.pricing),
      searchTerms: [model.id, model.display_name, ...(model.attributes?.search_terms || [])]
        .filter((value): value is string => Boolean(value))
        .map((value) => value.toLowerCase()),
      hasAttributeDetails:
        Boolean(model.attributes) || marketplaceProtocols(model.protocols).length > 0,
    }))

    return {
      group,
      brandSource,
      brandLabel,
      normalizedBrandKey,
      badgeClass: brandBadgeClassFromSource(brandSource),
      maxDiscountLabel: formatMaxDiscountOff(group.official_price_ratio),
      searchTerms,
      models,
    }
  })
})

// availableBrands deduplicates normalized brand labels while preserving sorted group order.
const availableBrands = computed(() => {
  const seen = new Set<string>()
  const brands: string[] = []
  for (const entry of indexedGroups.value) {
    if (seen.has(entry.normalizedBrandKey)) {
      continue
    }
    seen.add(entry.normalizedBrandKey)
    brands.push(entry.brandLabel)
  }
  return brands
})

// Filter choices retain their original values and append translated all-items
// entries; available group choices also preserve the server's additional search terms
// and carry the brand drawn as their filter-row icon, matching the brand on the cards.
const brandSelectOptions = computed(() => [
  { value: 'all', label: t('marketplace.allBrands') },
  ...availableBrands.value.map((brand) => ({
    value: brand,
    label: brand,
  })),
])

// pricingSelectOptions includes explicitly unpriced records alongside the four supported
// billing units so missing quotes remain discoverable through the same filter control.
const pricingSelectOptions = computed(() =>
  withOptionIcons(
    [
      { value: 'all', label: t('marketplace.allTypes') },
      { value: 'token', label: t('marketplace.tokenPricing') },
      { value: 'per_request', label: t('marketplace.perRequestPricing') },
      { value: 'image', label: t('marketplace.imagePricing') },
      { value: 'video', label: t('marketplace.videoPricing') },
      { value: 'unpriced', label: t('marketplace.unpriced') },
    ],
    BILLING_MODE_ICONS,
  ),
)

// groupSelectOptions exposes sorted groups with their server aliases and brand icons.
const groupSelectOptions = computed(() => [
  { value: 'all', label: t('marketplace.allGroups') },
  ...indexedGroups.value.map((entry) => ({
    value: entry.group.id,
    label: entry.group.name,
    search_terms: entry.group.search_terms,
    brand: entry.brandSource,
  })),
])

// compactPricingMemo retains formatted compact rows for the active UI locale,
// balance unit, and runtime default number locale across filter updates.
let compactPricingMemo: CompactPricingMemo | null = null

// resolveCompactPricingCache returns the WeakMap for the active UI locale, balance
// unit, and resolved default number locale. Any change across those three inputs
// replaces the map so stale formatted strings cannot survive.
function resolveCompactPricingCache(
  defaultNumberLocale: string,
): WeakMap<MarketplaceModelPricing, readonly PricingRow[]> {
  const key = JSON.stringify([locale.value, balanceUnitName.value, defaultNumberLocale])
  if (!compactPricingMemo || compactPricingMemo.key !== key) {
    // Replace the WeakMap whenever UI locale, balance unit, or default number locale changes so cards format fresh summaries.
    compactPricingMemo = {
      key,
      rowsByPricing: new WeakMap<MarketplaceModelPricing, readonly PricingRow[]>(),
    }
  }
  return compactPricingMemo.rowsByPricing
}

// getCompactPricingRows returns memoized summary rows for pricing in pricingCache.
// Cache misses compute and store the formatted rows once so repeated search keystrokes
// reuse the same array for unchanged quote objects.
function getCompactPricingRows(
  pricingCache: WeakMap<MarketplaceModelPricing, readonly PricingRow[]>,
  pricing: MarketplaceModelPricing,
): readonly PricingRow[] {
  const cached = pricingCache.get(pricing)
  if (cached) {
    return cached
  }
  const rows = compactPricingRows(pricing)
  pricingCache.set(pricing, rows)
  return rows
}

// filteredGroups applies group restrictions before matching precomputed model
// pricing modes and lowercase search terms. A group-level text match retains every
// model passing the pricing filter; otherwise each model matches its own terms.
// Empty groups disappear, and retained cards attach memoized compact quote rows.
const filteredGroups = computed<VisibleMarketplaceGroup[]>(() => {
  const keyword = normalizedSearch.value
  const targetBrandKey = selectedBrand.value !== 'all' ? brandKey(selectedBrand.value) : null
  const targetGroupId = selectedGroupId.value
  const targetPricingMode = selectedPricingMode.value
  const pricingCache = resolveCompactPricingCache(defaultNumberLocale.value)

  return indexedGroups.value.flatMap((entry) => {
    if (targetBrandKey !== null && entry.normalizedBrandKey !== targetBrandKey) {
      return []
    }

    if (targetGroupId !== 'all' && entry.group.id !== targetGroupId) {
      return []
    }

    const groupMatchesKeyword = !keyword || entry.searchTerms.some((term) => term.includes(keyword))

    const cards: MarketplaceCardItem[] = []
    for (const item of entry.models) {
      if (targetPricingMode !== 'all' && item.pricingMode !== targetPricingMode) {
        continue
      }

      if (
        keyword &&
        !groupMatchesKeyword &&
        !item.searchTerms.some((term) => term.includes(keyword))
      ) {
        continue
      }

      cards.push({
        model: item.model,
        hasAttributeDetails: item.hasAttributeDetails,
        compactRows: getCompactPricingRows(pricingCache, item.model.pricing),
      })
    }

    if (cards.length === 0) {
      return []
    }

    return [
      {
        group: entry.group,
        brandSource: entry.brandSource,
        brandLabel: entry.brandLabel,
        badgeClass: entry.badgeClass,
        maxDiscountLabel: entry.maxDiscountLabel,
        cards,
      },
    ]
  })
})

// hasMarketplaceResults selects the populated versus empty display after loading
// and error presentation have taken precedence in the page template.
const hasMarketplaceResults = computed(() => filteredGroups.value.length > 0)

// hasPositiveValue accepts numeric values greater than zero without a finiteness check.
function hasPositiveValue(value?: number | null): value is number {
  return typeof value === 'number' && value > 0
}

// hasContextIntervalPricing reports whether the quote contains any returned context ranges.
function hasContextIntervalPricing(pricing: MarketplaceModelPricing): boolean {
  // Returned ranges remain visible even when their zero-valued price fields were
  // omitted; this check does not require a positive price within each interval.
  return (pricing.context_intervals?.length ?? 0) > 0
}

// resetPanelFilters clears select filters while retaining the current text query.
function resetPanelFilters() {
  selectedBrand.value = 'all'
  selectedPricingMode.value = 'all'
  selectedGroupId.value = 'all'
}

// resetFilters clears the text query and every select filter for the empty-state action.
function resetFilters() {
  search.value = ''
  resetPanelFilters()
}

// highlightModelId holds a model ID from the `q` query until the catalog has rendered
// and its cards can be scrolled to and highlighted inside groupListRef.
const highlightModelId = ref<string | null>(null)
const groupListRef = ref<HTMLElement | null>(null)

// The global search palette opens `/models?q=<model id>`, including while this page is
// already shown. Each new `q` replaces the text query and clears the select filters,
// which could otherwise hide the requested model. Typing in the search box does not
// write back to the URL, so the query only flows from the route into the page.
watch(
  () => route?.query?.q,
  (value) => {
    if (typeof value !== 'string' || value.trim() === '') return
    search.value = value
    resetPanelFilters()
    highlightModelId.value = value.trim()
  },
  { immediate: true },
)

// clearCardFlash removes the one-shot highlight class once its animation ends so
// subsequent deep-link navigations can replay the pulse on the same card.
function clearCardFlash(event: Event) {
  if (event.currentTarget instanceof HTMLElement) {
    event.currentTarget.classList.remove('marketplace-card-flash')
  }
}

// flashModelCards restarts the one-shot highlight animation across all matching
// cards. Class removals, an optional single forced reflow, and class additions are
// batched in separate passes so multiple group copies never interleave DOM writes
// with per-card layout reads.
function flashModelCards(cards: readonly HTMLElement[]) {
  if (cards.length === 0) return
  let hadActiveFlash = false
  for (const card of cards) {
    card.removeEventListener('animationend', clearCardFlash)
    if (card.classList.contains('marketplace-card-flash')) {
      card.classList.remove('marketplace-card-flash')
      hadActiveFlash = true
    }
  }
  // Flush removed classes once before re-adding when restarting an already running pulse.
  if (hadActiveFlash) {
    void cards[0].offsetWidth
  }
  for (const card of cards) {
    card.classList.add('marketplace-card-flash')
    card.addEventListener('animationend', clearCardFlash, { once: true })
  }
}

// After the catalog finishes loading, scroll the first card whose model ID equals the
// requested term into the middle of the viewport and highlight every group's copy of
// that model. Terms that are not an exact model ID only filter the list. The request is
// consumed either way, so later catalog refreshes do not scroll the page again.
watch(
  [highlightModelId, loading],
  async ([modelId, isLoading]) => {
    if (!modelId || isLoading) return
    await nextTick()
    if (highlightModelId.value !== modelId) return
    highlightModelId.value = null
    const cards = Array.from(
      groupListRef.value?.querySelectorAll<HTMLElement>('[data-model-id]') ?? [],
    ).filter((card) => card.dataset.modelId === modelId)
    if (cards.length === 0) return
    cards[0].scrollIntoView({ block: 'center' })
    flashModelCards(cards)
  },
  { flush: 'post' },
)

// formatMultiplier prefixes the multiplier and uses two decimals only for fractional values.
function formatMultiplier(multiplier: number): string {
  return `x${multiplier.toFixed(multiplier % 1 === 0 ? 0 : 2)}`
}

// formatRateMultiplierLabel lets translation messages position the formatted multiplier text.
function formatRateMultiplierLabel(multiplier: number): string {
  return t('marketplace.rateMultiplierValue', { multiplier: formatMultiplier(multiplier) })
}

// formatMaxDiscountOff formats savings for a finite positive ratio below one.
// Missing, invalid, or undiscounted ratios return null and hide the label. Percentage
// formatting reuses a cached browser-locale formatter before assembling the label.
function formatMaxDiscountOff(ratio?: number): string | null {
  if (typeof ratio !== 'number' || !Number.isFinite(ratio) || ratio <= 0 || ratio >= 1) {
    return null
  }
  const percent = getCachedNumberFormat(undefined, 0, 1).format((1 - ratio) * 100)
  return t('marketplace.maxDiscountOff', { percent })
}

// formatPrice appends the selected internal balance unit to a formatted amount.
function formatPrice(value: number): string {
  return `${formatPriceNumber(value)} ${balanceUnitName.value}`
}

// formatPerMillion converts per-token amounts into the displayed million-token billing unit.
function formatPerMillion(value: number): string {
  return `${formatPrice(value * 1_000_000)} ${t('usage.perMillionTokens')}`
}

// formatCompactPerMillion scales token prices without adding the balance or billing labels.
function formatCompactPerMillion(value: number): string {
  return formatPriceNumber(value * 1_000_000)
}

// formatPerImage appends the translated per-image unit to the formatted balance amount.
function formatPerImage(value: number): string {
  return `${formatPrice(value)} ${t('marketplace.perImage')}`
}

// brandKey delegates brand normalization to the shared marketplace filtering helper.
function brandKey(label: string): string {
  return providerBrandFilterKey(label)
}

// brandBadgeClassFromSource combines the common badge layout with the resolved brand palette.
function brandBadgeClassFromSource(brandSource: string): string {
  const base =
    'inline-flex items-center gap-1.5 rounded-full px-3 py-1 text-xs font-semibold ring-1 ring-inset'
  return `${base} ${resolveProviderBrand(brandSource).badgeClass}`
}

// hasNonNegativeValue recognizes finite numeric prices at or above zero, including explicit free tiers.
function hasNonNegativeValue(value?: number | null): value is number {
  return typeof value === 'number' && Number.isFinite(value) && value >= 0
}

// tokenPricingRowsFromValues collects positive standard and fast token-price categories
// alongside explicit non-negative TTL cache-write tiers. Each row retains its
// category-specific key and the complete million-token unit; callers choose compact
// subsets or zero fallbacks from this ordered result.
function tokenPricingRowsFromValues(
  pricing: MarketplaceModelPricing | MarketplacePricingInterval,
): PricingRow[] {
  const rows: PricingRow[] = []

  if (hasPositiveValue(pricing.input_price_per_token)) {
    rows.push({
      key: 'input',
      label: t('marketplace.input'),
      value: formatPerMillion(pricing.input_price_per_token),
    })
  }
  if (hasPositiveValue(pricing.image_input_price_per_token)) {
    rows.push({
      key: 'image_input',
      label: t('marketplace.imageInput'),
      value: formatPerMillion(pricing.image_input_price_per_token),
    })
  }
  if (hasPositiveValue(pricing.output_price_per_token)) {
    rows.push({
      key: 'output',
      label: t('marketplace.output'),
      value: formatPerMillion(pricing.output_price_per_token),
    })
  }
  if (hasNonNegativeValue(pricing.cache_write_30m_price_per_token)) {
    rows.push({
      key: 'cache_write_30m',
      label: t('marketplace.cacheWriteLifetime', { ttl: '30m' }),
      value: formatPerMillion(pricing.cache_write_30m_price_per_token),
    })
  }
  if (hasNonNegativeValue(pricing.cache_write_12h_price_per_token)) {
    rows.push({
      key: 'cache_write_12h',
      label: t('marketplace.cacheWriteLifetime', { ttl: '12h' }),
      value: formatPerMillion(pricing.cache_write_12h_price_per_token),
    })
  }
  if (
    !hasNonNegativeValue(pricing.cache_write_30m_price_per_token) &&
    !hasNonNegativeValue(pricing.cache_write_12h_price_per_token)
  ) {
    if (hasNonNegativeValue(pricing.cache_write_5m_price_per_token)) {
      rows.push({
        key: 'cache_write_5m',
        label: t('marketplace.cacheWriteLifetime', { ttl: '5m' }),
        value: formatPerMillion(pricing.cache_write_5m_price_per_token),
      })
    } else if (hasPositiveValue(pricing.cache_write_price_per_token)) {
      rows.push({
        key: 'cache_write',
        label: t('marketplace.cacheWrite'),
        value: formatPerMillion(pricing.cache_write_price_per_token),
      })
    }
    if (hasNonNegativeValue(pricing.cache_write_1h_price_per_token)) {
      rows.push({
        key: 'cache_write_1h',
        label: t('marketplace.cacheWrite1h'),
        value: formatPerMillion(pricing.cache_write_1h_price_per_token),
      })
    }
  }
  if (hasPositiveValue(pricing.cache_read_price_per_token)) {
    rows.push({
      key: 'cache_read',
      label: t('marketplace.cacheRead'),
      value: formatPerMillion(pricing.cache_read_price_per_token),
    })
  }
  if (hasPositiveValue(pricing.image_output_price_per_token)) {
    rows.push({
      key: 'image_output',
      label: t('marketplace.imageOutput'),
      value: formatPerMillion(pricing.image_output_price_per_token),
    })
  }
  if (hasPositiveValue(pricing.fast_input_price_per_token)) {
    rows.push({
      key: 'fast_input',
      label: t('marketplace.fastInput'),
      value: formatPerMillion(pricing.fast_input_price_per_token),
    })
  }
  if (hasPositiveValue(pricing.fast_image_input_price_per_token)) {
    rows.push({
      key: 'fast_image_input',
      label: t('marketplace.fastImageInput'),
      value: formatPerMillion(pricing.fast_image_input_price_per_token),
    })
  }
  if (hasPositiveValue(pricing.fast_output_price_per_token)) {
    rows.push({
      key: 'fast_output',
      label: t('marketplace.fastOutput'),
      value: formatPerMillion(pricing.fast_output_price_per_token),
    })
  }
  if (hasNonNegativeValue(pricing.fast_cache_write_30m_price_per_token)) {
    rows.push({
      key: 'fast_cache_write_30m',
      label: t('marketplace.cacheWriteLifetime', { ttl: '30m' }),
      value: formatPerMillion(pricing.fast_cache_write_30m_price_per_token),
    })
  }
  if (hasNonNegativeValue(pricing.fast_cache_write_12h_price_per_token)) {
    rows.push({
      key: 'fast_cache_write_12h',
      label: t('marketplace.cacheWriteLifetime', { ttl: '12h' }),
      value: formatPerMillion(pricing.fast_cache_write_12h_price_per_token),
    })
  }
  if (
    !hasNonNegativeValue(pricing.fast_cache_write_30m_price_per_token) &&
    !hasNonNegativeValue(pricing.fast_cache_write_12h_price_per_token)
  ) {
    if (hasNonNegativeValue(pricing.fast_cache_write_5m_price_per_token)) {
      rows.push({
        key: 'fast_cache_write_5m',
        label: t('marketplace.cacheWriteLifetime', { ttl: '5m' }),
        value: formatPerMillion(pricing.fast_cache_write_5m_price_per_token),
      })
    } else if (hasPositiveValue(pricing.fast_cache_write_price_per_token)) {
      rows.push({
        key: 'fast_cache_write',
        label: t('marketplace.fastCacheWrite'),
        value: formatPerMillion(pricing.fast_cache_write_price_per_token),
      })
    }
    if (hasNonNegativeValue(pricing.fast_cache_write_1h_price_per_token)) {
      rows.push({
        key: 'fast_cache_write_1h',
        label: t('marketplace.fastCacheWrite1h'),
        value: formatPerMillion(pricing.fast_cache_write_1h_price_per_token),
      })
    }
  }
  if (hasPositiveValue(pricing.fast_cache_read_price_per_token)) {
    rows.push({
      key: 'fast_cache_read',
      label: t('marketplace.fastCacheRead'),
      value: formatPerMillion(pricing.fast_cache_read_price_per_token),
    })
  }
  if (hasPositiveValue(pricing.fast_image_output_price_per_token)) {
    rows.push({
      key: 'fast_image_output',
      label: t('marketplace.fastImageOutput'),
      value: formatPerMillion(pricing.fast_image_output_price_per_token),
    })
  }

  return rows
}

// compactTokenPricingRows prefers ordinary input and output prices for card summaries.
// When absent, it uses at most two other standard categories. A completely empty
// price list receives two zero-priced input and output rows; a fast-only list
// has no standard fallback rows.
function compactTokenPricingRows(
  pricing: MarketplaceModelPricing | MarketplacePricingInterval,
): PricingRow[] {
  const primaryRows: PricingRow[] = []
  if (hasPositiveValue(pricing.input_price_per_token)) {
    primaryRows.push({
      key: 'input',
      label: t('marketplace.input'),
      value: formatPerMillion(pricing.input_price_per_token),
    })
  }
  if (hasPositiveValue(pricing.output_price_per_token)) {
    primaryRows.push({
      key: 'output',
      label: t('marketplace.output'),
      value: formatPerMillion(pricing.output_price_per_token),
    })
  }
  if (primaryRows.length > 0) {
    return primaryRows
  }

  // Inspect all price categories after ordinary input/output are absent so a
  // completely empty quote can show free input/output prices while fast-only
  // quotes stay distinct.
  const rows = tokenPricingRowsFromValues(pricing)
  if (rows.length === 0) {
    return zeroTokenPricingRows()
  }

  // Use at most two standard alternatives for the card summary; fast categories
  // belong to the expanded speed selector and cannot replace standard summary prices.
  return rows.filter((row) => !row.key.startsWith('fast_')).slice(0, 2)
}

// zeroTokenPricingRows formats the input and output categories with explicit free amounts.
function zeroTokenPricingRows(): PricingRow[] {
  return [
    { key: 'input', label: t('marketplace.input'), value: formatPerMillion(0) },
    { key: 'output', label: t('marketplace.output'), value: formatPerMillion(0) },
  ]
}

// compactContextIntervalRows retains each returned context range as a summary row.
// Available price categories are joined within that range; an interval without
// standard prices uses the existing zero fallback with its full unit labels.
function compactContextIntervalRows(pricing: MarketplaceModelPricing): PricingRow[] {
  return (
    pricing.context_intervals?.flatMap((interval, index) => {
      const pricedRows = compactIntervalTokenPricingRows(interval)
      // Keep an interval visible when it has no standard summary categories by
      // supplying free input/output rows, including intervals containing only fast prices.
      const rows = pricedRows.length > 0 ? pricedRows : zeroTokenPricingRows()
      return [
        {
          key: `compact-${interval.min_tokens}-${interval.max_tokens ?? 'up'}-${index}`,
          label: formatCompactTokenRange(interval.min_tokens, interval.max_tokens),
          value: rows.map((row) => `${row.label} ${row.value}`).join(' / '),
        },
      ]
    }) ?? []
  )
}

// compactIntervalTokenPricingRows prefers bare input and output amounts for context summaries.
// Otherwise it takes at most two non-fast categories from the complete formatter,
// retaining that fallback's full unit text rather than adding a second label.
function compactIntervalTokenPricingRows(pricing: MarketplacePricingInterval): PricingRow[] {
  const rows: PricingRow[] = []
  if (hasPositiveValue(pricing.input_price_per_token)) {
    rows.push({
      key: 'input',
      label: t('marketplace.input'),
      value: formatCompactPerMillion(pricing.input_price_per_token),
    })
  }
  if (hasPositiveValue(pricing.output_price_per_token)) {
    rows.push({
      key: 'output',
      label: t('marketplace.output'),
      value: formatCompactPerMillion(pricing.output_price_per_token),
    })
  }
  if (rows.length > 0) {
    return rows
  }

  // Without ordinary input/output prices, retain up to two other standard
  // categories with their full unit labels; the interval caller supplies free rows
  // if none remain.
  return tokenPricingRowsFromValues(pricing)
    .filter((row) => !row.key.startsWith('fast_'))
    .slice(0, 2)
}

/**
 * compactPricingRows selects summary rows with units matching the public quote.
 * Unpriced models return no rows. Token context ranges use compact summaries,
 * while per-request, image, and video models expose their available unit prices.
 */
function compactPricingRows(pricing: MarketplaceModelPricing): PricingRow[] {
  const kind = pricingKind(pricing)
  if (kind === 'token' && hasContextIntervalPricing(pricing)) {
    return compactContextIntervalRows(pricing)
  }
  if (kind === 'token') {
    return compactTokenPricingRows(pricing)
  }
  if (kind === 'per_request') {
    return requestPricingRows(pricing)
  }
  if (kind === 'image') {
    return imagePricingRows(pricing)
  }
  if (kind === 'video') {
    return videoPricingRows(pricing)
  }
  return []
}

/**
 * requestPricingRows formats per-request and standalone-tool unit prices using
 * the displayed balance unit and localized scale suffix.
 */
function requestPricingRows(pricing: MarketplaceModelPricing): PricingRow[] {
  return requestPricingEntries(pricing).map((item) => ({
    key: item.key,
    label: requestUnitRowLabel(item, t),
    value: `${formatPrice(item.price)} ${requestUnitSuffix(item, t)}`,
  }))
}

/**
 * videoPricingRows formats video dimensions using the displayed balance unit.
 * Named dimensions use their supplied labels; the explicit default uses a
 * translated label, and every row retains the per-second billing unit.
 */
function videoPricingRows(pricing: MarketplaceModelPricing): PricingRow[] {
  return videoPricingEntries(pricing).map((item) => ({
    key: item.key,
    label: item.resolution ?? t('marketplace.defaultVideoPrice'),
    value: `${formatPrice(item.price)} ${t('marketplace.perSecond')}`,
  }))
}

// imagePricingRows emits the declared finite, nonnegative image-resolution prices.
// Explicit zero values remain visible as free tiers. Missing, negative, and
// nonfinite values are omitted while the standard resolution order remains unchanged.
function imagePricingRows(pricing: MarketplaceModelPricing): PricingRow[] {
  const values = [
    { key: '1k', label: '1K', price: pricing.image_price_1k },
    { key: '2k', label: '2K', price: pricing.image_price_2k },
    { key: '4k', label: '4K', price: pricing.image_price_4k },
  ]

  return values.flatMap((item) => {
    if (typeof item.price !== 'number' || !Number.isFinite(item.price) || item.price < 0) {
      return []
    }

    return [
      {
        key: item.key,
        label: item.label,
        value: formatPerImage(item.price),
      },
    ]
  })
}

// fetchMarketplace loads the catalog for the current authenticated identity.
// Each request captures its generation and user before awaiting the API. A newer
// request, account change, or unmount prevents that completion from publishing
// data, errors, or loading state. Same-account refresh failures retain previous
// data behind the error view; successful refreshes reset unavailable group filters.
//
// Public and personal endpoints remain distinct so homepage behavior stays public.
// Request completion checks identity as well as generation because authentication
// can change while the shared API client refreshes a token or retries a request.
async function fetchMarketplace() {
  if (disposed) return
  const generation = ++requestGeneration
  const userID = catalogUserID.value
  const authenticated = isAuthenticated.value
  loading.value = true
  errorMessage.value = ''

  // isCurrent checks all ownership boundaries before a pending request publishes state.
  const isCurrent = () =>
    !disposed &&
    generation === requestGeneration &&
    userID === catalogUserID.value &&
    authenticated === isAuthenticated.value

  try {
    const result = await (authenticated ? getAvailableMarketplaceModels() : getMarketplaceModels())
    if (!isCurrent()) return
    groups.value = result
    if (
      selectedGroupId.value !== 'all' &&
      !result.some((group) => group.id === selectedGroupId.value)
    ) {
      selectedGroupId.value = 'all'
    }
  } catch (error) {
    if (!isCurrent()) return
    console.error('Failed to load marketplace models:', error)
    errorMessage.value =
      typeof error === 'object' && error !== null && 'message' in error
        ? String(error.message)
        : t('common.unknownError')
  } finally {
    if (isCurrent()) loading.value = false
  }
}

// Clear personal data before the next render when identity changes. Synchronous
// invalidation also prevents an already queued response from restoring the old catalog.
watch(
  [isAuthenticated, catalogUserID],
  () => {
    requestGeneration++
    groups.value = []
    runtimeMetricsOpen.value = false
    runtimeMetricsTarget.value = null
    clearRuntimeMetricsCache()
    errorMessage.value = ''
    loading.value = true
    if (catalogReady) void fetchMarketplace()
  },
  { flush: 'sync' },
)

// Invalidate every pending completion before unmount; queued locale refresh callbacks
// also check disposal and cannot start another request for this retired page instance.
onBeforeUnmount(() => {
  disposed = true
  requestGeneration++
})

// Restore theme and account state before loading missing public settings, then
// request model groups so branding is available for the initial public presentation.
onMounted(async () => {
  initTheme()
  authStore.checkAuth()
  if (!appStore.publicSettingsLoaded) {
    await appStore.fetchPublicSettings()
  }
  if (disposed) return
  catalogReady = true
  await fetchMarketplace()
})

// Language changes reload localized catalog records while reactive locale state
// updates derived filter labels and preserves the current search and select filters.
useLocaleRefresh(fetchMarketplace)
</script>

<style scoped>
/*
 * The exclusive badge uses a muted gold palette distinct from warning amber.
 * Its crown and text inherit one foreground, while theme-specific surfaces keep
 * the label readable beside the existing brand and pricing tags.
 */
.marketplace-exclusive-tag {
  border-color: #dfcea3;
  background-color: #f7f2e5;
  color: #7c6128;
}

/*
 * A card opened from global search pulses a brand-colored ring twice and fades out.
 * Reduced motion skips the pulse; the card is still scrolled into view and filtered.
 */
.marketplace-card-flash {
  animation: marketplace-card-flash 1.6s var(--motion-ease);
  --flash-color: theme('colors.primary.600');
}

.dark .marketplace-card-flash {
  --flash-color: theme('colors.primary.500');
}

@keyframes marketplace-card-flash {
  0%,
  50% {
    box-shadow: 0 0 0 2px var(--flash-color);
  }

  25%,
  100% {
    box-shadow: 0 0 0 2px transparent;
  }
}

@media (prefers-reduced-motion: reduce) {
  .marketplace-card-flash {
    animation-duration: 1ms;
  }
}

.dark .marketplace-exclusive-tag {
  border-color: #594b2c;
  background-color: #29251c;
  color: #d6bd7b;
}
</style>
