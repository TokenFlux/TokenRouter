<template>
  <SettingsCard :title="t('admin.settings.payment.title')">
    <template #description>
      <p class="mt-1 text-sm text-ink-secondary">
        {{ t('admin.settings.payment.description') }}
        <a
          :href="paymentGuideHref"
          target="_blank"
          rel="noopener noreferrer"
          class="ml-2 inline-flex items-center text-link"
        >
          <Icon name="externalLink" size="xs" class="mr-0.5 h-3.5 w-3.5" />
          {{ t('admin.settings.payment.configGuide') }}
        </a>
      </p>
    </template>

    <SettingsSection>
      <SettingToggleRow
        id="payment-enabled"
        v-model="form.payment_enabled"
        :label="t('admin.settings.payment.enabled')"
        :hint="t('admin.settings.payment.enabledHint')"
      />
    </SettingsSection>

    <template v-if="form.payment_enabled">
      <SettingsSection>
        <div class="grid gap-4 sm:grid-cols-3">
          <div>
            <LocalizedEditor
              :label="t('admin.settings.payment.productNamePrefix')"
              placeholder="TokenRouter"
              v-model="form.localized_settings.payment_product_name_prefix"
              :default-source-locale="getLocale()"
            />
            <p class="input-hint">{{ t('admin.settings.payment.productNamePrefixHint') }}</p>
          </div>
          <div>
            <LocalizedEditor
              :label="t('admin.settings.payment.productNameSuffix')"
              :placeholder="paymentBaseCurrency"
              v-model="form.localized_settings.payment_product_name_suffix"
              :default-source-locale="getLocale()"
            />
            <p class="input-hint">{{ t('admin.settings.payment.productNameSuffixHint') }}</p>
          </div>
          <div>
            <p class="input-label">{{ t('admin.settings.payment.preview') }}</p>
            <div
              class="flex min-h-9 items-center rounded-control border border-primary-900/10 bg-surface-subtle px-4 text-sm text-gray-600 dark:border-dark-600 dark:text-dark-200"
            >
              {{
                (resolveContent(form.localized_settings.payment_product_name_prefix, locale)
                  .value || 'TokenRouter') +
                ' 100 ' +
                (resolveContent(form.localized_settings.payment_product_name_suffix, locale)
                  .value || paymentBaseCurrency)
              }}
            </div>
          </div>
        </div>
      </SettingsSection>

      <SettingsSection>
        <div class="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
          <div>
            <label for="payment-base-currency" class="input-label">
              {{ t('admin.settings.payment.baseCurrency') }}
            </label>
            <Select
              id="payment-base-currency"
              data-testid="payment-base-currency"
              :model-value="paymentBaseCurrency"
              :options="baseCurrencyOptions"
              :aria-label="t('admin.settings.payment.baseCurrency')"
              @update:model-value="setBaseCurrency(String($event))"
            />
            <p class="input-hint">{{ t('admin.settings.payment.baseCurrencyHint') }}</p>
          </div>
          <div>
            <label for="payment-min-amount" class="input-label">
              {{ t('admin.settings.payment.minAmount') }} ({{ paymentBaseCurrency }})
            </label>
            <input
              id="payment-min-amount"
              aria-describedby="payment-min-amount-hint"
              :value="form.payment_min_amount || ''"
              type="number"
              :step="baseCurrencyAmountStep"
              min="0"
              class="input"
              :placeholder="t('admin.settings.payment.noLimit')"
              @input="
                form.payment_min_amount = parseFloat(($event.target as HTMLInputElement).value) || 0
              "
            />
            <p id="payment-min-amount-hint" class="input-hint">{{
              t('admin.settings.payment.minAmountHint')
            }}</p>
          </div>
          <div>
            <label for="payment-max-amount" class="input-label">
              {{ t('admin.settings.payment.maxAmount') }} ({{ paymentBaseCurrency }})
            </label>
            <input
              id="payment-max-amount"
              aria-describedby="payment-max-amount-hint"
              :value="form.payment_max_amount || ''"
              type="number"
              :step="baseCurrencyAmountStep"
              min="0"
              class="input"
              :placeholder="t('admin.settings.payment.noLimit')"
              @input="
                form.payment_max_amount = parseFloat(($event.target as HTMLInputElement).value) || 0
              "
            />
            <p id="payment-max-amount-hint" class="input-hint">{{
              t('admin.settings.payment.maxAmountHint')
            }}</p>
          </div>
          <div>
            <label for="payment-daily-limit" class="input-label">
              {{ t('admin.settings.payment.dailyLimit') }} ({{ paymentBaseCurrency }})
            </label>
            <input
              id="payment-daily-limit"
              aria-describedby="payment-daily-limit-hint"
              :value="form.payment_daily_limit || ''"
              type="number"
              :step="baseCurrencyAmountStep"
              min="0"
              class="input"
              :placeholder="t('admin.settings.payment.noLimit')"
              @input="
                form.payment_daily_limit =
                  parseFloat(($event.target as HTMLInputElement).value) || 0
              "
            />
            <p id="payment-daily-limit-hint" class="input-hint">{{
              t('admin.settings.payment.dailyLimitHint')
            }}</p>
          </div>
          <div>
            <label for="payment-balance-recharge-multiplier" class="input-label">
              {{ t('admin.settings.payment.balanceRechargeMultiplier') }}
            </label>
            <input
              id="payment-balance-recharge-multiplier"
              :value="form.payment_balance_recharge_multiplier || ''"
              type="number"
              step="0.01"
              min="0.01"
              class="input"
              @input="
                form.payment_balance_recharge_multiplier =
                  parseFloat(($event.target as HTMLInputElement).value) || 1
              "
            />
            <p class="input-hint">
              {{
                t('admin.settings.payment.balanceRechargeMultiplierHint', {
                  unitName: previewBalanceUnitName,
                })
              }}
            </p>
            <p class="mt-1 text-xs font-medium text-gray-600 dark:text-dark-300">
              {{
                t('admin.settings.payment.balanceRechargePreview', {
                  baseCurrency: paymentBaseCurrency,
                  amount: (Number(form.payment_balance_recharge_multiplier) || 1).toFixed(2),
                  unitName: previewBalanceUnitName,
                })
              }}
            </p>
          </div>
          <div>
            <label for="payment-recharge-fee-rate" class="input-label">
              {{ t('admin.settings.payment.rechargeFeeRate') }}
            </label>
            <!-- Percentage input accepts zero through one hundred with two decimal places. -->
            <div class="input-icon-wrap">
              <input
                id="payment-recharge-fee-rate"
                :value="form.payment_recharge_fee_rate ?? ''"
                type="number"
                step="0.01"
                min="0"
                max="100"
                class="input input-has-icon-right"
                @input="
                  form.payment_recharge_fee_rate = Math.min(
                    100,
                    Math.max(
                      0,
                      Math.round(
                        parseFloat(($event.target as HTMLInputElement).value || '0') * 100,
                      ) / 100,
                    ),
                  )
                "
              />
              <span
                class="input-icon-right text-sm text-gray-400 dark:text-dark-400"
                aria-hidden="true"
                >%</span
              >
            </div>
            <p class="input-hint">{{ t('admin.settings.payment.rechargeFeeRateHint') }}</p>
            <p
              v-if="(Number(form.payment_recharge_fee_rate) || 0) > 0"
              class="mt-1 text-xs font-medium text-gray-600 dark:text-dark-300"
            >
              {{
                t('admin.settings.payment.rechargeFeePreview', {
                  base: formatPaymentAmount(100, paymentBaseCurrency),
                  fee: formatPaymentAmount(
                    Number(form.payment_recharge_fee_rate) || 0,
                    paymentBaseCurrency,
                  ),
                })
              }}
            </p>
          </div>
        </div>
      </SettingsSection>

      <SettingsSection
        :title="t('admin.settings.payment.exchangeRatesTitle')"
        :hint="
          t('admin.settings.payment.exchangeRatesHint', {
            baseCurrency: paymentBaseCurrency,
          })
        "
      >
        <template #actions>
          <button
            v-if="hasAutomaticRates"
            type="button"
            class="btn btn-secondary btn-sm"
            data-testid="payment-fx-sync"
            :disabled="ratesDirty || syncingRates"
            :aria-busy="syncingRates"
            @click="syncExchangeRates"
          >
            <Icon name="refresh" size="sm" :class="{ 'animate-spin': syncingRates }" />
            {{
              t(
                syncingRates
                  ? 'admin.settings.payment.exchangeSyncing'
                  : 'admin.settings.payment.exchangeSync',
              )
            }}
          </button>
        </template>
        <p v-if="hasAutomaticRates && ratesDirty" class="input-hint">{{
          t('admin.settings.payment.exchangeSaveFirst')
        }}</p>
        <p v-else-if="lastRateSync" class="input-hint">{{
          t('admin.settings.payment.exchangeLastSuccess', {
            time: formatDateTimeToMinute(new Date(lastRateSync)),
          })
        }}</p>
        <div class="space-y-3">
          <div
            v-if="missingProviderForeignCurrencies.length > 0"
            data-testid="payment-missing-fx-alert"
            class="flex flex-wrap items-center justify-between gap-2 rounded-control border border-amber-300/80 bg-amber-50/70 px-3 py-2.5 text-xs text-amber-800 dark:border-amber-500/30 dark:bg-amber-950/30 dark:text-amber-300"
          >
            <span>{{
              t('admin.settings.payment.missingProviderRatesNotice', {
                currencies: missingProviderForeignCurrencies.join(', '),
              })
            }}</span>
            <div class="flex flex-wrap gap-1.5">
              <button
                v-for="missingCode in missingProviderForeignCurrencies"
                :key="missingCode"
                type="button"
                :data-testid="`quick-add-fx-${missingCode}`"
                class="inline-flex items-center gap-1 rounded-compact border border-amber-400/70 bg-surface px-2.5 py-1 text-xs font-medium text-amber-900 hover:bg-amber-50 dark:border-amber-500/40 dark:text-amber-200 dark:hover:bg-surface-hover"
                @click="addExchangeRate(missingCode)"
              >
                <Icon name="plus" size="xs" :animate-on-hover="false" />
                {{ t('admin.settings.payment.quickAddExchangeRate', { currency: missingCode }) }}
              </button>
            </div>
          </div>

          <RuleListEditor
            :items="exchangeRateEntries"
            :item-key="(entry) => entry.currency"
            :add-label="t('admin.settings.payment.addExchangeRate')"
            :remove-label="t('admin.settings.payment.removeExchangeRate')"
            :empty-text="t('admin.settings.payment.exchangeRatesEmpty')"
            :add-disabled="!canAddExchangeRate"
            add-placement="footer"
            variant="card"
            test-id="payment-fx"
            @add="addExchangeRate()"
            @remove="removeExchangeRate(exchangeRateEntries[$event].currency)"
          >
            <template #row="{ item: entry }">
              <div
                :data-testid="`payment-fx-row-${entry.currency}`"
                class="flex flex-wrap items-center gap-2"
              >
                <span class="text-sm font-medium tabular-nums text-gray-700 dark:text-dark-200"
                  >1</span
                >
                <Select
                  class="w-32"
                  :model-value="entry.currency"
                  :options="foreignCurrencyOptionsForRow(entry.currency)"
                  :aria-label="entry.currency"
                  @update:model-value="changeExchangeRateCurrency(entry.currency, String($event))"
                />
                <span class="text-sm font-medium text-gray-500 dark:text-dark-400">=</span>
                <span
                  v-if="entry.automatic"
                  :data-testid="`payment-fx-quote-${entry.currency}`"
                  class="min-w-24 text-sm font-medium tabular-nums text-ink"
                >
                  {{ entry.rate > 0 ? entry.rate : t('admin.settings.payment.exchangePending') }}
                </span>
                <input
                  v-else
                  :aria-label="
                    t('admin.settings.payment.exchangeManualLabel', { currency: entry.currency })
                  "
                  :data-testid="`payment-fx-input-${entry.currency}`"
                  type="number"
                  step="0.00000001"
                  min="0.00000001"
                  class="input w-36 tabular-nums"
                  :value="entry.rate > 0 ? entry.rate : ''"
                  :placeholder="t('admin.settings.payment.exchangeRatePlaceholder')"
                  @input="
                    setExchangeRateValue(entry.currency, ($event.target as HTMLInputElement).value)
                  "
                />
                <span class="text-sm font-medium text-gray-700 dark:text-dark-200">{{
                  paymentBaseCurrency
                }}</span>
                <SettingsSegmented
                  :model-value="entry.automatic"
                  :ariaLabel="
                    t('admin.settings.payment.exchangeMode', { currency: entry.currency })
                  "
                  :options="[
                    {
                      label: t('admin.settings.payment.exchangeAuto'),
                      value: true,
                      testid: `payment-fx-auto-${entry.currency}`,
                    },
                    {
                      label: t('admin.settings.payment.exchangeManual'),
                      value: false,
                      testid: `payment-fx-manual-${entry.currency}`,
                    },
                  ]"
                  @update:model-value="setAutomaticRate(entry.currency, $event === true)"
                />
                <div
                  v-if="entry.automatic"
                  class="flex w-full flex-wrap items-center gap-x-4 gap-y-1 text-xs text-ink-secondary"
                  aria-live="polite"
                >
                  <span v-if="entry.status?.quote_date">{{
                    t('admin.settings.payment.exchangeQuoteDate', { date: entry.status.quote_date })
                  }}</span>
                  <span v-if="entry.status?.error && entry.status.last_success_at">{{
                    t('admin.settings.payment.exchangeLastSuccess', {
                      time: formatDateTimeToMinute(entry.status.last_success_at),
                    })
                  }}</span>
                  <span v-if="entry.rate > 0 && entry.status?.source !== 'frankfurter'">{{
                    t('admin.settings.payment.exchangeFallback')
                  }}</span>
                  <span v-if="entry.status?.error" class="text-amber-700 dark:text-amber-300">
                    {{ t(`admin.settings.payment.exchangeErrors.${entry.status.error}`) }}
                    {{
                      t(
                        entry.rate > 0
                          ? 'admin.settings.payment.exchangeRetained'
                          : 'admin.settings.payment.exchangeUnavailable',
                      )
                    }}
                  </span>
                  <span v-else-if="!entry.rate" class="text-ink-secondary">{{
                    t('admin.settings.payment.exchangeUnavailable')
                  }}</span>
                  <span v-if="entry.stale" class="text-amber-700 dark:text-amber-300">{{
                    t('admin.settings.payment.exchangeStale')
                  }}</span>
                </div>
              </div>
            </template>
          </RuleListEditor>
        </div>
      </SettingsSection>

      <!-- Disabled method overrides leave the common recharge fee applicable to that payment method. -->
      <SettingsSection
        :title="t('admin.settings.payment.methodFeesTitle')"
        :hint="t('admin.settings.payment.methodFeesHint')"
      >
        <div class="overflow-hidden rounded-surface border border-gray-200 dark:border-dark-600">
          <div
            class="hidden grid-cols-[minmax(120px,1fr)_minmax(140px,180px)_minmax(140px,180px)_minmax(180px,1.2fr)] gap-4 bg-surface px-4 py-2 text-xs font-medium text-gray-500 dark:text-dark-400 md:grid"
          >
            <span>{{ t('admin.settings.payment.paymentMethod') }}</span>
            <span>{{ t('admin.settings.payment.fixedFee') }}</span>
            <span>{{ t('admin.settings.payment.feeRate') }}</span>
            <span>{{ t('admin.settings.payment.methodFeeResult') }}</span>
          </div>
          <div class="divide-y divide-gray-100 dark:divide-dark-700">
            <div
              v-for="method in paymentMethodFeeOptions"
              :key="method.value"
              class="grid gap-3 px-4 py-3 md:grid-cols-[minmax(120px,1fr)_minmax(140px,180px)_minmax(140px,180px)_minmax(180px,1.2fr)] md:items-center md:gap-4"
            >
              <label class="flex items-center gap-2 text-sm font-medium text-ink-ui">
                <input
                  type="checkbox"
                  class="rounded-compact border-gray-300 text-primary-600"
                  :checked="methodFeeEnabled(method.value)"
                  @change="
                    setMethodFeeEnabled(method.value, ($event.target as HTMLInputElement).checked)
                  "
                />
                {{ method.label }}
              </label>
              <div class="min-w-0">
                <p class="mb-1 text-xs text-gray-500 dark:text-dark-400 md:hidden">
                  {{ t('admin.settings.payment.fixedFee') }}
                </p>
                <div class="input-icon-wrap">
                  <span
                    :class="[
                      'input-icon text-sm text-gray-400 dark:text-dark-400',
                      methodCurrencySymbol(method.value).length === 1 ? 'input-icon-text' : '',
                    ]"
                    aria-hidden="true"
                    >{{ methodCurrencySymbol(method.value) }}</span
                  >
                  <input
                    type="number"
                    step="0.01"
                    min="0"
                    :class="[
                      'input input-has-icon',
                      methodCurrencySymbol(method.value).length === 1 ? 'input-icon-text' : '',
                    ]"
                    :aria-label="`${method.label} ${t('admin.settings.payment.fixedFee')}`"
                    :disabled="!methodFeeEnabled(method.value)"
                    :value="methodFeeValue(method.value, 'fixed_fee')"
                    @input="
                      setMethodFeeValue(
                        method.value,
                        'fixed_fee',
                        ($event.target as HTMLInputElement).value,
                      )
                    "
                  />
                </div>
              </div>
              <div class="min-w-0">
                <p class="mb-1 text-xs text-gray-500 dark:text-dark-400 md:hidden">
                  {{ t('admin.settings.payment.feeRate') }}
                </p>
                <div class="input-icon-wrap">
                  <input
                    type="number"
                    step="0.01"
                    min="0"
                    max="100"
                    class="input input-has-icon-right"
                    :aria-label="`${method.label} ${t('admin.settings.payment.feeRate')}`"
                    :disabled="!methodFeeEnabled(method.value)"
                    :value="methodFeeValue(method.value, 'fee_rate')"
                    @input="
                      setMethodFeeValue(
                        method.value,
                        'fee_rate',
                        ($event.target as HTMLInputElement).value,
                      )
                    "
                  />
                  <span
                    class="input-icon-right text-sm text-gray-400 dark:text-dark-400"
                    aria-hidden="true"
                    >%</span
                  >
                </div>
              </div>
              <div class="min-w-0 text-xs">
                <p class="mb-1 text-gray-500 dark:text-dark-400 md:hidden">
                  {{ t('admin.settings.payment.methodFeeResult') }}
                </p>
                <p
                  :class="
                    methodFeeEnabled(method.value)
                      ? 'font-medium text-gray-600 dark:text-dark-300'
                      : 'text-gray-400 dark:text-dark-500'
                  "
                >
                  {{
                    methodFeeEnabled(method.value)
                      ? methodFeePreview(method.value)
                      : t('admin.settings.payment.methodFeeFallback')
                  }}
                </p>
              </div>
            </div>
          </div>
        </div>
      </SettingsSection>

      <SettingsSection>
        <SettingRow
          id="payment-order-timeout"
          field
          label-for="payment-order-timeout"
          :label="t('admin.settings.payment.orderTimeout')"
          :hint="t('admin.settings.payment.orderTimeoutHint')"
        >
          <input
            id="payment-order-timeout"
            v-model.number="form.payment_order_timeout_minutes"
            type="number"
            min="1"
            class="input"
            required
          />
        </SettingRow>
        <SettingRow
          id="payment-max-pending-orders"
          field
          label-for="payment-max-pending-orders"
          :label="t('admin.settings.payment.maxPendingOrders')"
          :hint="t('admin.settings.payment.maxPendingOrdersHint')"
        >
          <input
            id="payment-max-pending-orders"
            v-model.number="form.payment_max_pending_orders"
            type="number"
            aria-describedby="payment-max-pending-orders-hint"
            min="1"
            class="input"
          />
        </SettingRow>
        <SettingRow
          id="payment-load-balance-strategy"
          field
          :label="t('admin.settings.payment.loadBalanceStrategy')"
          :hint="t('admin.settings.payment.loadBalanceStrategyHint')"
        >
          <Select
            v-model="form.payment_load_balance_strategy"
            :options="loadBalanceOptions"
            :aria-label="t('admin.settings.payment.loadBalanceStrategy')"
            aria-describedby="payment-load-balance-strategy-hint"
          />
        </SettingRow>
        <SettingToggleRow
          id="payment-cancel-rate-limit-enabled"
          v-model="form.payment_cancel_rate_limit_enabled"
          :label="t('admin.settings.payment.cancelRateLimit')"
          :hint="t('admin.settings.payment.cancelRateLimitHint')"
        />
        <!-- Cancellation controls follow the displayed rule: at most M cancellations per N selected time units. -->
        <Collapse :open="form.payment_cancel_rate_limit_enabled">
          <SettingsSubpanel>
            <div class="flex flex-wrap items-center gap-2 text-sm text-ink-ui">
              <Select
                v-model="form.payment_cancel_rate_limit_window_mode"
                :options="cancelRateLimitModeOptions"
                class="w-28"
              />
              <span class="whitespace-nowrap">{{
                t('admin.settings.payment.cancelRateLimitEvery')
              }}</span>
              <input
                v-model.number="form.payment_cancel_rate_limit_window"
                type="number"
                min="1"
                required
                class="input w-20 text-center"
              />
              <Select
                v-model="form.payment_cancel_rate_limit_unit"
                :options="cancelRateLimitUnitOptions"
                class="w-28"
              />
              <span class="whitespace-nowrap">{{
                t('admin.settings.payment.cancelRateLimitAllowMax')
              }}</span>
              <input
                v-model.number="form.payment_cancel_rate_limit_max"
                type="number"
                min="1"
                required
                class="input w-20 text-center"
              />
              <span class="whitespace-nowrap">{{
                t('admin.settings.payment.cancelRateLimitTimes')
              }}</span>
            </div>
          </SettingsSubpanel>
        </Collapse>
        <SettingToggleRow
          id="payment-alipay-force-qrcode"
          :model-value="!!form.payment_alipay_force_qrcode"
          :label="t('admin.settings.payment.alipayForceQRCode')"
          :hint="t('admin.settings.payment.alipayForceQRCodeHint')"
          @update:model-value="form.payment_alipay_force_qrcode = $event"
        />
        <SettingToggleRow
          id="payment-alipay-mobile-precreate-deep-link"
          :model-value="!!form.payment_alipay_mobile_precreate_deep_link"
          :label="t('admin.settings.payment.alipayMobilePrecreateDeepLink')"
          :hint="t('admin.settings.payment.alipayMobilePrecreateDeepLinkHint')"
          @update:model-value="form.payment_alipay_mobile_precreate_deep_link = $event"
        />
      </SettingsSection>

      <SettingsSection>
        <div>
          <p class="input-label">{{ t('admin.settings.payment.enabledPaymentTypes') }}</p>
          <div class="flex flex-wrap gap-2">
            <button
              v-for="pt in allPaymentTypes"
              :key="pt.value"
              type="button"
              class="inline-flex items-center gap-1.5 rounded-full border px-3 py-1.5 text-sm font-medium transition-colors"
              :class="
                isPaymentTypeEnabled(pt.value)
                  ? 'border-black/30 bg-surface text-gray-900 dark:border-dark-400 dark:bg-surface-subtle dark:text-white'
                  : 'control-surface text-gray-600 hover:text-gray-900 dark:text-dark-300 dark:hover:text-dark-100'
              "
              :aria-pressed="isPaymentTypeEnabled(pt.value)"
              @click="togglePaymentType(pt.value)"
            >
              <Icon
                v-if="isPaymentTypeEnabled(pt.value)"
                name="check"
                size="xs"
                :animate-on-hover="false"
              />
              {{ pt.label }}
            </button>
          </div>
          <p class="input-hint">
            {{ t('admin.settings.payment.enabledPaymentTypesHint') }}
          </p>
        </div>
      </SettingsSection>

      <SettingsSection>
        <div class="grid gap-4 sm:grid-cols-2">
          <div>
            <LocalizedEditor
              :label="t('admin.settings.payment.helpImage')"
              v-model="form.localized_settings.payment_help_image_url"
              :default-source-locale="getLocale()"
            >
              <template #default="{ value, update }">
                <ImageUpload
                  :model-value="value"
                  @update:model-value="update"
                  :upload-label="t('admin.settings.site.uploadImage')"
                  :remove-label="t('admin.settings.site.remove')"
                  :placeholder="t('admin.settings.payment.helpImagePlaceholder')"
                />
              </template>
            </LocalizedEditor>
            <p class="input-hint">{{ t('admin.settings.payment.helpImageHint') }}</p>
          </div>
          <div>
            <LocalizedEditor
              :label="t('admin.settings.payment.helpText')"
              :placeholder="t('admin.settings.payment.helpTextPlaceholder')"
              v-model="form.localized_settings.payment_help_text"
              :default-source-locale="getLocale()"
              :rows="3"
            />
            <p class="input-hint">{{ t('admin.settings.payment.helpTextHint') }}</p>
          </div>
        </div>
      </SettingsSection>
    </template>
  </SettingsCard>

  <!-- Provider cards invoke immediate persisted actions through the shared page controller. -->
  <PaymentProviderList
    v-if="form.payment_enabled"
    :providers="providers"
    :loading="providersLoading"
    :can-create="hasAnyPaymentTypeEnabled"
    :enabled-payment-types="form.payment_enabled_types"
    :all-payment-types="allPaymentTypes"
    :redirect-label="t('admin.settings.payment.easypayRedirect')"
    :updating-provider-ids="updatingProviderIds"
    @refresh="loadProviders"
    @create="openCreateProvider"
    @edit="openEditProvider"
    @delete="confirmDeleteProvider"
    @toggle-field="handleToggleField"
    @toggle-type="handleToggleType"
    @reorder="handleReorderProviders"
  />
</template>

<script setup lang="ts">
import { computed, toRef } from 'vue'
import Collapse from '@/components/common/Collapse.vue'
import SettingRow from '@/components/common/settings/SettingRow.vue'
import SettingToggleRow from '@/components/common/settings/SettingToggleRow.vue'
import SettingsCard from '@/components/common/settings/SettingsCard.vue'
import SettingsSegmented from '@/components/common/settings/SettingsSegmented.vue'
import { formatDateTimeToMinute } from '@/utils/format'
import SettingsSection from '@/components/common/settings/SettingsSection.vue'
import SettingsSubpanel from '@/components/common/settings/SettingsSubpanel.vue'
import LocalizedEditor from '@/components/common/LocalizedEditor.vue'
import { resolveContent } from '@/i18n/content'
import { getLocale } from '@/i18n'
import { useI18n } from 'vue-i18n'
import Icon from '@/components/icons/Icon.vue'
import Select from '@/components/common/Select.vue'
import RuleListEditor from '@/components/common/RuleListEditor.vue'
import PaymentProviderList from '@/components/admin/payment/PaymentProviderList.vue'
import ImageUpload from '@/components/common/ImageUpload.vue'
import { formatPaymentAmount, paymentCurrencyFractionDigits } from '@/utils/payment/currency'
import type { usePaymentSettings, PaymentSettingsForm } from './usePaymentSettings'

/**
 * PaymentSettings.vue renders bulk payment controls and the persisted provider
 * list using the page controller. Provider card actions execute immediately,
 * while payment fields remain in the shared settings draft and provider
 * dialogs are rendered by the parent outside its settings form.
 */

// props supply the page-owned controller and draft used by every editable
// control in this panel.
const props = defineProps<{
  // controller retains action state across tab visibility changes and also
  // serves the parent settings page.
  controller: ReturnType<typeof usePaymentSettings>
  // form is the parent-owned mutable draft; nested field edits participate in
  // the page save and discard actions.
  form: PaymentSettingsForm
  previewBalanceUnitName: string // Localized balance unit name.
}>()
// Controller bindings expose shared reactive action state and handlers
// directly to the template controls in this panel.
const {
  paymentGuideHref,
  paymentBaseCurrency,
  baseCurrencyOptions,
  setBaseCurrency,
  methodCurrencySymbol,
  exchangeRateEntries,
  setAutomaticRate,
  hasAutomaticRates,
  ratesDirty,
  syncingRates,
  lastRateSync,
  syncExchangeRates,
  missingProviderForeignCurrencies,
  foreignCurrencyOptionsForRow,
  canAddExchangeRate,
  addExchangeRate,
  changeExchangeRateCurrency,
  setExchangeRateValue,
  removeExchangeRate,
  paymentMethodFeeOptions,
  methodFeeEnabled,
  setMethodFeeEnabled,
  methodFeeValue,
  setMethodFeeValue,
  methodFeePreview,
  allPaymentTypes,
  isPaymentTypeEnabled,
  hasAnyPaymentTypeEnabled,
  togglePaymentType,
  providersLoading,
  providers,
  updatingProviderIds,
  loadBalanceOptions,
  cancelRateLimitUnitOptions,
  cancelRateLimitModeOptions,
  loadProviders,
  openCreateProvider,
  openEditProvider,
  handleToggleField,
  handleToggleType,
  confirmDeleteProvider,
  handleReorderProviders,
} = props.controller
// Draft and display bindings keep parent updates visible while this mounted
// panel is hidden by the tab container.
const { form } = props
const previewBalanceUnitName = toRef(props, 'previewBalanceUnitName')
const { t, locale } = useI18n()
// baseCurrencyAmountStep aligns min/max/daily-limit number steps with zero-, two-, and three-decimal base currencies.
const baseCurrencyAmountStep = computed(() => {
  const digits = paymentCurrencyFractionDigits(paymentBaseCurrency.value)
  return digits <= 0 ? '1' : `0.${'0'.repeat(digits - 1)}1`
})
</script>
