<template>
  <AppLayout>
    <!-- Tabs share the title row and hide while payment or subscription confirmation owns the page. -->
    <template
      v-if="
        !checkoutLoadFailed &&
        tabs.length > 1 &&
        paymentPhase === 'select' &&
        !selectedPlan &&
        !(loading && directPlanCheckout)
      "
      #page-heading-actions
    >
      <div v-segmented role="tablist" class="segmented gap-1" :aria-busy="loading">
        <button
          v-for="tab in tabs"
          :key="tab.key"
          type="button"
          role="tab"
          :aria-selected="(loading ? requestedTab : activeTab) === tab.key"
          :disabled="loading"
          class="segmented-item flex h-8 items-center justify-center gap-1 whitespace-nowrap px-1 text-sm sm:gap-2 sm:px-4"
          :class="{ 'segmented-item-active': (loading ? requestedTab : activeTab) === tab.key }"
          @click="activeTab = tab.key"
        >
          {{ tab.label }}
          <span
            v-if="tab.key === 'subscription' && checkout.plans.length > 0"
            class="badge-success inline-flex items-center gap-1 rounded-compact px-1 py-0.5 text-xs font-medium sm:px-2"
          >
            <!-- Center the gift's visible strokes against the label glyphs. -->
            <Icon name="gift" size="xs" class="translate-y-px" :animate-on-hover="false" />
            {{ t('payment.subscriptionSavingsBadge') }}
          </span>
        </button>
      </div>
    </template>
    <!-- The app-main flex column supplies alignment; automatic side margins would shrink checkout and misalign it with the page heading. -->
    <div
      class="purchase-viewport relative w-full"
      :class="{ 'pb-24 md:pb-0': isEPUSDTSelected && paymentPhase === 'select' }"
      :style="{ '--purchase-direction': activeTab === 'subscription' ? 1 : -1 }"
    >
      <MotionTransition name="purchase-slide" :css="!loading">
        <div :key="activeTab" class="w-full space-y-4">
          <PurchaseSkeleton
            v-if="loading"
            :plans="requestedTab === 'subscription' && !directPlanCheckout"
            :plan-checkout="directPlanCheckout"
          />
          <LoadErrorState
            v-else-if="checkoutLoadFailed"
            class="card"
            :message="t('payment.checkoutUnavailable')"
            @retry="loadCheckout"
          />
          <template v-else>
            <!-- Balance and subscription orders share the waiting panel. -->
            <PaymentStatusPanel
              v-if="paymentPhase === 'paying'"
              :order-id="paymentState.orderId"
              :amount="paymentState.amount"
              :pay-amount="paymentState.payAmount"
              :qr-code="paymentState.qrCode"
              :expires-at="paymentState.expiresAt"
              :payment-type="paymentState.paymentType"
              :out-trade-no="paymentState.outTradeNo"
              :pay-url="paymentState.payUrl"
              :order-type="paymentState.orderType"
              :currency="paymentState.currency || selectedCurrency"
              :mobile-alipay-deep-link="paymentState.alipayMobilePrecreateDeepLink"
              @done="onPaymentDone"
              @success="onPaymentSuccess"
              @settled="onPaymentSettled"
            />

            <!-- Subscription plans available for selection. -->
            <template v-else-if="activeTab === 'subscription' && !selectedPlan">
              <div v-if="checkout.plans.length === 0" class="card empty-state">
                <div
                  class="mb-4 flex h-12 w-12 items-center justify-center rounded-surface bg-gray-100 dark:bg-dark-800"
                >
                  <Icon name="gift" size="lg" class="text-gray-400 dark:text-dark-500" />
                </div>
                <p class="text-sm text-gray-500 dark:text-dark-400">{{ t('payment.noPlans') }}</p>
              </div>
              <section v-else :aria-label="t('payment.selectPlan')">
                <!-- The sidebar still occupies width at lg, so three plan columns begin at xl to retain readable cards. -->
                <div class="grid grid-cols-1 gap-4 sm:grid-cols-2 xl:grid-cols-3">
                  <SubscriptionPlanCard
                    v-for="plan in checkout.plans"
                    :key="plan.id"
                    :plan="plan"
                    :default-currency="defaultPlanCurrency"
                    :active-subscriptions="activeSubscriptions"
                    @select="selectPlan"
                  />
                </div>
              </section>

              <!-- Active subscriptions use the shared usage list to show each quota period and remaining subscription time. -->
              <section
                v-if="activeSubscriptions.length > 0"
                data-testid="purchase-active-subscriptions"
                class="space-y-4"
              >
                <div class="flex items-center justify-between gap-4">
                  <h2 class="text-base font-semibold text-gray-900 dark:text-white">{{
                    t('payment.activeSubscription')
                  }}</h2>
                  <router-link to="/subscriptions" class="shrink-0 text-sm text-link">
                    {{ t('subscriptionProgress.viewAll') }}
                  </router-link>
                </div>
                <SubscriptionUsageList
                  :subscriptions="activeSubscriptions"
                  class="grid grid-cols-1 gap-4 sm:grid-cols-2 xl:grid-cols-3"
                  item-class="card p-4"
                />
              </section>

              <PaymentHelpNote
                v-if="hasHelpContent"
                :image-url="checkout.help_image_url"
                :html="renderedHelpText"
                @preview="previewImage = $event"
              />
            </template>

            <!-- Recharge unavailable state. -->
            <div
              v-else-if="activeTab === 'recharge' && enabledMethods.length === 0"
              class="card empty-state"
            >
              <div
                class="mb-4 flex h-12 w-12 items-center justify-center rounded-surface bg-gray-100 dark:bg-dark-800"
              >
                <Icon name="creditCard" size="lg" class="text-gray-400 dark:text-dark-500" />
              </div>
              <p class="text-sm text-gray-500 dark:text-dark-400">{{
                t('payment.notAvailable')
              }}</p>
            </div>

            <!-- Recharge and subscription confirmation share checkout. Selection and summary stack below xl because the sidebar reduces available width; the summary becomes sticky at xl. -->
            <div v-else class="grid gap-4 xl:grid-cols-[minmax(0,1fr)_21rem] xl:items-start">
              <!-- Amount or plan, payment methods, and billing details form separate checkout cards. -->
              <div class="min-w-0">
                <!-- Keep the price beside the plan details when space permits, and let quota pairs wrap together below. -->
                <section v-if="isSubscriptionCheckout && selectedPlan" class="card p-4 sm:p-6">
                  <div
                    class="flex flex-col gap-3 sm:flex-row sm:items-center sm:justify-between sm:gap-6"
                  >
                    <div class="min-w-0">
                      <p class="text-xs font-medium text-gray-500 dark:text-dark-400">{{
                        t('payment.confirmSubscription')
                      }}</p>
                      <h2
                        class="mt-1 break-words text-2xl font-semibold leading-tight text-gray-900 dark:text-white"
                        >{{ selectedPlan.name }}</h2
                      >
                      <p
                        v-if="selectedPlan.description"
                        class="mt-1 break-words text-sm leading-relaxed text-gray-500 dark:text-dark-400"
                      >
                        {{ selectedPlan.description }}
                      </p>
                    </div>
                    <div
                      class="flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-1 sm:max-w-xs sm:shrink-0 sm:justify-end sm:text-right"
                    >
                      <span
                        class="min-w-0 break-words text-3xl font-semibold leading-tight tracking-tight tabular-nums text-gray-900 dark:text-white"
                      >
                        {{ formatSelectedSubscriptionPaymentAmount(selectedPlan.price) }}
                      </span>
                      <span class="text-sm text-gray-500 dark:text-dark-400"
                        >/ {{ planValiditySuffix }}</span
                      >
                      <span
                        v-if="selectedPlan.original_price"
                        class="min-w-0 break-words text-sm text-gray-400 line-through dark:text-dark-400"
                      >
                        {{ formatSelectedSubscriptionPaymentAmount(selectedPlan.original_price) }}
                      </span>
                    </div>
                  </div>
                  <dl
                    class="mt-4 flex flex-wrap items-baseline gap-x-8 gap-y-2 border-t border-gray-100 pt-3 dark:border-dark-700"
                  >
                    <div
                      v-if="hasPlanQuota(selectedPlan.daily_limit_usd)"
                      class="flex min-w-0 flex-wrap items-baseline gap-x-2"
                    >
                      <dt class="text-xs text-gray-500 dark:text-dark-400">{{
                        t('payment.planCard.dailyLimit')
                      }}</dt>
                      <dd
                        class="min-w-0 break-words text-sm font-semibold tabular-nums text-gray-900 dark:text-dark-100"
                        >{{ formatPlanQuota(selectedPlan.daily_limit_usd) }}</dd
                      >
                    </div>
                    <div
                      v-if="hasPlanQuota(selectedPlan.weekly_limit_usd)"
                      class="flex min-w-0 flex-wrap items-baseline gap-x-2"
                    >
                      <dt class="text-xs text-gray-500 dark:text-dark-400">{{
                        t('payment.planCard.weeklyLimit')
                      }}</dt>
                      <dd
                        class="min-w-0 break-words text-sm font-semibold tabular-nums text-gray-900 dark:text-dark-100"
                        >{{ formatPlanQuota(selectedPlan.weekly_limit_usd) }}</dd
                      >
                    </div>
                    <div
                      v-if="hasPlanQuota(selectedPlan.monthly_limit_usd)"
                      class="flex min-w-0 flex-wrap items-baseline gap-x-2"
                    >
                      <dt class="text-xs text-gray-500 dark:text-dark-400">{{
                        t('payment.planCard.monthlyLimit')
                      }}</dt>
                      <dd
                        class="min-w-0 break-words text-sm font-semibold tabular-nums text-gray-900 dark:text-dark-100"
                        >{{ formatPlanQuota(selectedPlan.monthly_limit_usd) }}</dd
                      >
                    </div>
                    <div
                      v-if="
                        !hasPlanQuota(selectedPlan.daily_limit_usd) &&
                        !hasPlanQuota(selectedPlan.weekly_limit_usd) &&
                        !hasPlanQuota(selectedPlan.monthly_limit_usd)
                      "
                      class="flex min-w-0 flex-wrap items-baseline gap-x-2"
                    >
                      <dt class="text-xs text-gray-500 dark:text-dark-400">{{
                        t('payment.planCard.quota')
                      }}</dt>
                      <dd class="text-sm font-semibold text-gray-900 dark:text-dark-100">{{
                        t('payment.planCard.unlimited')
                      }}</dd>
                    </div>
                  </dl>
                </section>

                <!-- Recharge amount selection. -->
                <section v-else class="card p-4 sm:p-6">
                  <h2 class="mb-4 text-base font-semibold text-gray-900 dark:text-white">{{
                    t('payment.amountLabel')
                  }}</h2>
                  <AmountInput
                    v-model="amount"
                    :amounts="[10, 20, 50, 100, 200, 500, 1000, 2000, 5000]"
                    :min="globalMinAmount"
                    :max="globalMaxAmount"
                    :currency="baseCurrency"
                  />
                  <p v-if="amountError" class="mt-2 text-xs text-amber-600 dark:text-amber-300">{{
                    amountError
                  }}</p>
                </section>

                <section v-if="enabledMethods.length >= 1" class="card mt-4 p-4 sm:p-6">
                  <h2 class="mb-4 text-base font-semibold text-gray-900 dark:text-white">{{
                    t('payment.paymentMethod')
                  }}</h2>
                  <PaymentMethodSelector
                    :methods="checkoutMethodOptions"
                    :selected="selectedMethod"
                    @select="selectedMethod = $event"
                  />
                  <div
                    v-if="isEPUSDTSelected"
                    class="mt-4 rounded-control border border-gray-200 bg-gray-50 p-4 dark:border-dark-600 dark:bg-dark-950"
                  >
                    <div class="flex items-center gap-2">
                      <Icon
                        name="recharge"
                        size="sm"
                        class="text-primary-600"
                        :animate-on-hover="false"
                      />
                      <h3 class="text-sm font-medium text-gray-900 dark:text-white">{{
                        t('payment.crypto.title')
                      }}</h3>
                    </div>
                    <p class="mt-2 text-xs leading-6 text-gray-500 dark:text-dark-300">{{
                      t('payment.crypto.hint')
                    }}</p>
                  </div>
                </section>

                <!-- Include the card's top margin in the collapse so the gap closes with the form. -->
                <Collapse :open="isStripeSelected" unmount-on-hide>
                  <section class="card mt-4 p-4 sm:p-6">
                    <h2 class="mb-4 text-base font-semibold text-gray-900 dark:text-white">{{
                      t('payment.billing.title')
                    }}</h2>
                    <div class="grid gap-4 sm:grid-cols-2">
                      <label class="block">
                        <span class="input-label">{{ t('payment.billing.name') }}</span>
                        <input
                          v-model="billingInfo.name"
                          class="input mt-1 w-full"
                          autocomplete="name"
                        />
                      </label>
                      <label class="block">
                        <span class="input-label">{{ t('payment.billing.email') }}</span>
                        <input
                          v-model="billingInfo.email"
                          class="input mt-1 w-full"
                          autocomplete="email"
                          type="email"
                        />
                      </label>
                    </div>
                    <Disclosure
                      class="mt-4 border-t border-gray-100 pt-2 dark:border-dark-700"
                      summary-class="flex min-h-9 w-full items-center gap-2 rounded-control text-left text-sm font-medium text-gray-600 hover:text-gray-900 dark:text-dark-300 dark:hover:text-white"
                    >
                      <template #summary>{{ t('payment.billing.optionalAddress') }}</template>
                      <div class="grid gap-4 pt-2 sm:grid-cols-2">
                        <label class="block">
                          <span class="input-label">{{ t('payment.billing.country') }}</span>
                          <input
                            v-model="billingInfo.country"
                            class="input mt-1 w-full"
                            autocomplete="country"
                            maxlength="2"
                          />
                        </label>
                        <label class="block">
                          <span class="input-label">{{ t('payment.billing.postalCode') }}</span>
                          <input
                            v-model="billingInfo.postal_code"
                            class="input mt-1 w-full"
                            autocomplete="postal-code"
                          />
                        </label>
                        <label class="block sm:col-span-2">
                          <span class="input-label">{{ t('payment.billing.line1') }}</span>
                          <input
                            v-model="billingInfo.line1"
                            class="input mt-1 w-full"
                            autocomplete="address-line1"
                          />
                        </label>
                        <label class="block">
                          <span class="input-label">{{ t('payment.billing.city') }}</span>
                          <input
                            v-model="billingInfo.city"
                            class="input mt-1 w-full"
                            autocomplete="address-level2"
                          />
                        </label>
                        <label class="block">
                          <span class="input-label">{{ t('payment.billing.state') }}</span>
                          <input
                            v-model="billingInfo.state"
                            class="input mt-1 w-full"
                            autocomplete="address-level1"
                          />
                        </label>
                      </div>
                    </Disclosure>
                  </section>
                </Collapse>
              </div>

              <!-- The sticky offset includes the header height and page padding so the checkout summary stays below the navigation. -->
              <aside class="min-w-0 space-y-4 xl:sticky xl:top-[calc(var(--header-h)+1.5rem)]">
                <section data-testid="checkout-summary" class="card p-4 sm:p-6">
                  <h2 class="text-base font-semibold text-gray-900 dark:text-white">{{
                    t('payment.orderSummary')
                  }}</h2>
                  <div class="mt-3 text-sm">
                    <dl class="flex justify-between gap-4">
                      <dt class="text-gray-500 dark:text-dark-400">{{ checkoutBaseLabel }}</dt>
                      <dd class="tabular-nums text-gray-900 dark:text-dark-100">
                        <span v-if="isRechargeAmountAnimating" class="sr-only">{{
                          checkoutBaseText
                        }}</span>
                        <span :aria-hidden="isRechargeAmountAnimating || undefined">{{
                          isRechargeAmountAnimating
                            ? formatPricingAmount(animatedRechargeAmount)
                            : checkoutBaseText
                        }}</span>
                      </dd>
                    </dl>
                    <Collapse :open="isCrossCurrencyCheckout" unmount-on-hide>
                      <dl
                        data-testid="checkout-converted-base"
                        class="flex justify-between gap-4 pt-2"
                      >
                        <dt class="text-gray-500 dark:text-dark-400">{{ convertedBaseLabel }}</dt>
                        <dd class="tabular-nums text-gray-900 dark:text-dark-100">
                          <span v-if="isRechargeAmountAnimating" class="sr-only">{{
                            formatSelectedPaymentAmount(checkoutSettlementBase)
                          }}</span>
                          <span :aria-hidden="isRechargeAmountAnimating || undefined">{{
                            formatSelectedPaymentAmount(displayedSettlementBase)
                          }}</span>
                        </dd>
                      </dl>
                    </Collapse>
                    <!-- Each fee row collapses with its spacing, so the total follows the visible breakdown. -->
                    <Collapse
                      v-for="fee in checkoutFeeRows"
                      :key="fee.key"
                      :open="fee.amount > 0"
                      unmount-on-hide
                    >
                      <dl class="flex justify-between gap-4 pt-2">
                        <dt class="text-gray-500 dark:text-dark-400">{{ fee.label }}</dt>
                        <dd class="tabular-nums text-gray-900 dark:text-dark-100">
                          <span v-if="fee.displayAmount !== fee.amount" class="sr-only">{{
                            formatSelectedPaymentAmount(fee.amount)
                          }}</span>
                          <span :aria-hidden="fee.displayAmount !== fee.amount || undefined">{{
                            formatSelectedPaymentAmount(fee.displayAmount)
                          }}</span>
                        </dd>
                      </dl>
                    </Collapse>
                    <dl class="mt-2 space-y-2">
                      <div
                        class="flex items-baseline justify-between gap-4 border-t border-gray-100 pt-3 dark:border-dark-700"
                      >
                        <dt class="font-medium text-gray-900 dark:text-white">{{
                          t('payment.actualPay')
                        }}</dt>
                        <dd
                          class="min-w-0 break-words text-right text-2xl font-semibold tabular-nums text-gray-900 dark:text-white"
                        >
                          <span v-if="isRechargeAmountAnimating" class="sr-only">{{
                            formatSelectedPaymentAmount(checkoutTotalAmount)
                          }}</span>
                          <span :aria-hidden="isRechargeAmountAnimating || undefined">{{
                            formatSelectedPaymentAmount(displayedCheckoutFeeBreakdown.payAmount)
                          }}</span>
                        </dd>
                      </div>
                      <div v-if="showRechargeRate" class="flex justify-between gap-4">
                        <dt class="text-gray-500 dark:text-dark-400">{{
                          t('payment.creditedBalance')
                        }}</dt>
                        <dd class="font-medium tabular-nums text-gray-900 dark:text-dark-100">
                          <span v-if="isRechargeAmountAnimating" class="sr-only">{{
                            formatBalanceAmount(creditedAmount, { fractionDigits: 2 })
                          }}</span>
                          <span :aria-hidden="isRechargeAmountAnimating || undefined">{{
                            formatBalanceAmount(displayedCreditedAmount, { fractionDigits: 2 })
                          }}</span>
                        </dd>
                      </div>
                    </dl>
                  </div>
                  <p
                    v-if="showRechargeRate"
                    class="mt-3 text-xs text-gray-500 dark:text-dark-400"
                    data-test="recharge-rate-preview"
                  >
                    <template v-if="hasPersonalRechargeRate">
                      <span class="sr-only">{{
                        t('payment.personalRechargeRateAccessible', {
                          currency: baseCurrency,
                          amount: balanceRechargeMultiplier.toFixed(2),
                          defaultAmount: defaultBalanceRechargeMultiplier.toFixed(2),
                          unitName: balanceUnitName,
                        })
                      }}</span>
                      <I18nT
                        keypath="payment.rechargeRatePreview"
                        tag="span"
                        scope="global"
                        aria-hidden="true"
                      >
                        <template #currency>{{ baseCurrency }}</template>
                        <template #amount>
                          <s
                            v-if="balanceRechargeMultiplier !== defaultBalanceRechargeMultiplier"
                            class="mr-1 tabular-nums"
                            data-test="default-recharge-rate"
                            >{{ defaultBalanceRechargeMultiplier.toFixed(2) }}</s
                          >
                          <span
                            class="font-semibold tabular-nums text-gray-900 dark:text-dark-100"
                            data-test="personal-recharge-rate"
                            >{{ balanceRechargeMultiplier.toFixed(2) }}</span
                          >
                        </template>
                        <template #unitName>{{ balanceUnitName }}</template>
                      </I18nT>
                    </template>
                    <template v-else>{{
                      t('payment.rechargeRatePreview', {
                        currency: baseCurrency,
                        amount: balanceRechargeMultiplier.toFixed(2),
                        unitName: balanceUnitName,
                      })
                    }}</template>
                  </p>

                  <div class="mt-6 space-y-2">
                    <button
                      type="button"
                      :class="['btn min-h-10 w-full', paymentButtonClass]"
                      :disabled="!checkoutCanSubmit || submitting"
                      @click="handleCheckoutSubmit"
                    >
                      <template v-if="submitting">
                        <Icon
                          name="loader"
                          size="sm"
                          :animate-on-hover="false"
                          class="animate-spin"
                        />
                        {{ t('common.processing') }}
                      </template>
                      <template v-else
                        >{{
                          isEPUSDTSelected ? t('payment.crypto.cashier') : t('payment.createOrder')
                        }}
                        {{ formatSelectedPaymentAmount(checkoutTotalAmount) }}</template
                      >
                    </button>
                    <p
                      v-if="isEPUSDTSelected"
                      class="text-center text-xs leading-6 text-gray-500 dark:text-dark-300"
                      >{{ t('payment.crypto.cashierNote') }}</p
                    >
                    <button
                      v-if="isSubscriptionCheckout"
                      type="button"
                      class="btn btn-secondary w-full"
                      @click="selectedPlan = null"
                    >
                      {{ t('common.cancel') }}
                    </button>
                  </div>
                </section>

                <PaymentHelpNote
                  v-if="!isSubscriptionCheckout && hasHelpContent"
                  :image-url="checkout.help_image_url"
                  :html="renderedHelpText"
                  @preview="previewImage = $event"
                />
              </aside>
            </div>
          </template>
        </div>
      </MotionTransition>
    </div>
    <!-- Mobile cryptocurrency checkout keeps its charge and action visible while the buyer reviews the amount and payment instructions. -->
    <div
      v-if="
        isEPUSDTSelected && paymentPhase === 'select' && (activeTab === 'recharge' || selectedPlan)
      "
      class="fixed inset-x-0 bottom-0 z-header flex items-center justify-between gap-4 border-t border-gray-200 bg-white px-4 py-3 pb-[calc(0.75rem+env(safe-area-inset-bottom))] dark:border-dark-600 dark:bg-dark-900 md:hidden"
    >
      <div>
        <p class="text-xs text-gray-500 dark:text-dark-300">{{ t('payment.actualPay') }}</p>
        <p class="text-lg font-semibold tabular-nums text-gray-900 dark:text-white">{{
          formatSelectedPaymentAmount(checkoutTotalAmount)
        }}</p>
      </div>
      <button
        class="btn btn-primary"
        :disabled="!checkoutCanSubmit || submitting"
        @click="handleCheckoutSubmit"
      >
        {{ submitting ? t('common.processing') : t('payment.crypto.cashier') }}
        <Icon name="externalLink" size="sm" :animate-on-hover="false" />
      </button>
    </div>
    <!-- Renewal plan selection dialog. -->
    <BaseDialog
      :show="showRenewalModal"
      :title="t('payment.selectPlan')"
      width="normal"
      close-on-click-outside
      @close="closeRenewalModal"
    >
      <div class="space-y-4">
        <SubscriptionPlanCard
          v-for="plan in renewalPlans"
          :key="plan.id"
          :plan="plan"
          :default-currency="defaultPlanCurrency"
          :active-subscriptions="activeSubscriptions"
          @select="selectPlanFromModal"
        />
      </div>
    </BaseDialog>
    <ConfirmDialog
      :show="duplicatePlanDialogPlan !== null"
      :title="t('payment.duplicatePlan.title')"
      :message="duplicatePlanDialogMessage"
      :confirm-text="t('payment.duplicatePlan.continue')"
      :cancel-text="t('common.cancel')"
      @confirm="confirmDuplicatePlanPurchase"
      @cancel="closeDuplicatePlanDialog"
    />
    <!-- Payment help image preview. -->
    <Teleport to="body">
      <MotionTransition name="modal">
        <div
          v-if="previewImage"
          class="fixed inset-0 z-modal-nested flex items-center justify-center bg-[var(--overlay-bg-strong)] backdrop-blur-sm"
          @click="previewImage = ''"
        >
          <img
            :src="previewImage"
            alt=""
            class="max-h-[85vh] max-w-[90vw] rounded-surface object-contain shadow-2xl"
          />
        </div>
      </MotionTransition>
    </Teleport>
  </AppLayout>
</template>

<script setup lang="ts">
import { useLocaleRefresh } from '@/composables/useLocaleRefresh'
import { vSegmented } from '@/directives/segmented'
import MotionTransition from '@/components/common/MotionTransition.vue'
import Collapse from '@/components/common/Collapse.vue'
import Disclosure from '@/components/common/Disclosure.vue'
import { ref, reactive, computed, onMounted, watch } from 'vue'
import { I18nT, useI18n } from 'vue-i18n'
import { calculateRechargeCredit, isValidRechargeCredit } from '@/utils/payment/rechargeCredit'
import { useRoute } from 'vue-router'
import { marked } from 'marked'
import DOMPurify from 'dompurify'
import { useAuthStore } from '@/stores/auth'
import { useSubscriptionStore } from '@/stores/subscriptions'
import { useAppStore } from '@/stores'
import { paymentAPI } from '@/api/payment'
import { extractI18nErrorMessage } from '@/utils/apiError'
import type { BillingInfo, SubscriptionPlan, CheckoutInfoResponse } from '@/api/payment.types'
import LoadErrorState from '@/components/common/LoadErrorState.vue'
import AppLayout from '@/components/layout/AppLayout.vue'
import AmountInput from '@/components/payment/AmountInput.vue'
import PaymentMethodSelector from '@/components/payment/PaymentMethodSelector.vue'
import {
  METHOD_ORDER,
  isBuiltInAlipayMethod,
  isBuiltInWxpayMethod,
} from '@/utils/payment/paymentMethods'
import { getVisibleMethods, normalizeVisibleMethod } from '@/utils/payment/paymentFlow'
import SubscriptionPlanCard from '@/components/payment/SubscriptionPlanCard.vue'
import PaymentHelpNote from '@/components/payment/PaymentHelpNote.vue'
import SubscriptionUsageList from '@/components/common/SubscriptionUsageList.vue'
import PaymentStatusPanel from '@/components/payment/PaymentStatusPanel.vue'
import ConfirmDialog from '@/components/common/ConfirmDialog.vue'
import BaseDialog from '@/components/common/BaseDialog.vue'
import Icon from '@/components/icons/Icon.vue'
import PurchaseSkeleton from './payment/PurchaseSkeleton.vue'
import { useBalanceDisplay } from '@/composables/useBalanceDisplay'
import { useCountUp } from '@/composables/useCountUp'
import {
  DEFAULT_PAYMENT_CURRENCY,
  canConvertPaymentCurrency,
  convertPaymentCurrency,
  formatExchangeRateRelation,
  formatPaymentAmount,
  isExplicitPaymentCurrency,
  normalizePaymentCurrency,
  paymentCurrencyFractionDigits,
  resolveEffectiveExchangeRates,
  resolvePlanPricingCurrency,
} from '@/utils/payment/currency'
import { planValiditySuffix as validitySuffixOf } from '@/utils/payment/validity'
import type { PaymentMethodOption } from '@/components/payment/PaymentMethodSelector.vue'
import { usePaymentCheckout } from './payment/usePaymentCheckout'
import { usePaymentSelection } from './payment/usePaymentSelection'

/**
 * PaymentView.vue renders recharge and subscription checkout from the current payment
 * configuration. It owns editable amount and billing fields, resolves pricing-to-settlement
 * currency conversions, computes fee previews and method availability, and delegates
 * subscription acknowledgement and order launch to page-private controllers.
 *
 * The purchase page loads checkout configuration before restoring an order or consuming
 * WeChat return parameters. Recovery takes precedence over the ordinary selection display,
 * while subscription route queries can select a plan or open renewal choices after
 * authorization handling. Balance principal and unlabeled plans inherit the configured base
 * currency, cross-currency methods pivot through configured exchange rates, and methods
 * missing a required exchange rate remain disabled with a visible reason so launch
 * operations only receive payable billing values.
 */

// Page dependencies supply account state, localization, route intent, and checkout feedback
// for this component instance.
const i18n = useI18n()
const { t } = i18n
const route = useRoute()
const authStore = useAuthStore()
const subscriptionStore = useSubscriptionStore()
const appStore = useAppStore()
const { balanceUnitName, formatBalanceAmount } = useBalanceDisplay()

marked.setOptions({
  breaks: true,
  gfm: true,
})

const user = computed(() => authStore.user)
const activeSubscriptions = computed(() => subscriptionStore.activeSubscriptions)

// Editable purchase fields stay on the page. An empty selectedMethod represents an
// unselected checkout, and the controller owns submission errors and launch operations.
const loading = ref(true)
const checkoutLoadFailed = ref(false)

// The URL determines the initial tab and whether plan confirmation can own the page header.
const requestedTab = computed(() =>
  route.query.tab === 'subscription' ? 'subscription' : 'recharge',
)
const directPlanCheckout = computed(
  () => requestedTab.value === 'subscription' && Boolean(route.query.plan || route.query.group),
)
const activeTab = ref<'recharge' | 'subscription'>('recharge')
const amount = ref<number | null>(null)
const selectedMethod = ref('')
const selectedPlan = ref<SubscriptionPlan | null>(null)
const previewImage = ref('')
// The last generated name lets account refresh update untouched billing data while retaining a
// name the user entered separately.
const lastAutoBillingName = ref('')
const billingInfo = reactive({
  name: '',
  email: '',
  country: '',
  line1: '',
  city: '',
  state: '',
  postal_code: '',
})

// Checkout configuration initializes method eligibility and plans before recovery or route-
// based selection can consume those values.
const checkout = ref<CheckoutInfoResponse>({
  methods: {},
  global_min: 0,
  global_max: 0,
  min_amount: 0,
  max_amount: 0,
  base_currency: DEFAULT_PAYMENT_CURRENCY,
  exchange_rates: {},
  plans: [],
  balance_disabled: false,
  balance_recharge_multiplier: 1,
  default_balance_recharge_multiplier: 1,
  user_balance_recharge_multiplier: null,
  subscription_usd_to_cny_rate: 0,
  recharge_fee_rate: 0,
  method_fees: {},
  help_text: '',
  help_image_url: '',
  stripe_publishable_key: '',
})

const {
  submitting,
  errorMessage,
  errorHintMessage,
  paymentPhase,
  paymentState,
  onPaymentDone,
  onPaymentSuccess,
  onPaymentSettled,
  createOrder,
  restorePayment,
  resumeWechatPaymentFromQuery,
} = usePaymentCheckout({
  checkout,
  selectedMethod,
  selectedPlan,
  amount,
  buildStripeBillingInfo,
})

const {
  duplicatePlanDialogPlan,
  duplicatePlanAcknowledgedId,
  duplicatePlanDialogMessage,
  showRenewalModal,
  renewGroupId,
  renewalPlans,
  isPlanAvailableForGroup,
  hasActivePlan,
  openDuplicatePlanDialog,
  closeDuplicatePlanDialog,
  confirmDuplicatePlanPurchase,
  selectPlan,
  selectPlanFromModal,
  closeRenewalModal,
} = usePaymentSelection({ checkout, selectedPlan, errorMessage })

// Reactive checkout presentation combines the selected plan, amount, currency, and configured
// fees for the page's existing controls and summary.
const tabs = computed(() => {
  const result: {
    key: 'recharge' | 'subscription' // localized tab or status key

    label: string // localized checkout tab label
  }[] = []
  if (!checkout.value.balance_disabled)
    result.push({ key: 'recharge', label: t('payment.tabTopUp') })
  result.push({ key: 'subscription', label: t('payment.tabSubscribe') })
  return result
})

const visibleMethods = computed(() => getVisibleMethods(checkout.value.methods))
const enabledMethods = computed(() => Object.keys(visibleMethods.value))
const validAmount = computed(() => amount.value ?? 0)
const balanceRechargeMultiplier = computed(() => {
  const multiplier = checkout.value.balance_recharge_multiplier
  return Number.isFinite(multiplier) && multiplier > 0 ? multiplier : 1
})
// Personal-rate presence remains distinct from equality with global terms, so explicit
// one-to-one overrides still display the account's recharge terms and credited amount.
const hasPersonalRechargeRate = computed(
  () => checkout.value.user_balance_recharge_multiplier != null,
)
// Older checkout replies contain only the effective rate, which also supplies their
// ordinary default display without claiming that a personal override exists.
const defaultBalanceRechargeMultiplier = computed(
  () => checkout.value.default_balance_recharge_multiplier ?? balanceRechargeMultiplier.value,
)
const showRechargeRate = computed(
  () =>
    !isSubscriptionCheckout.value &&
    (hasPersonalRechargeRate.value || balanceRechargeMultiplier.value !== 1),
)
// The subscription rate is CNY per USD. Zero disables conversion and charges the stored plan
// price, matching the backend opt-in condition.
const subscriptionUsdToCnyRate = computed(() => {
  const rate = checkout.value.subscription_usd_to_cny_rate
  return Number.isFinite(rate) && rate > 0 ? rate : 0
})
const creditedAmount = computed(() =>
  calculateRechargeCredit(validAmount.value, balanceRechargeMultiplier.value),
)
const hasHelpContent = computed(() =>
  Boolean(checkout.value.help_text || checkout.value.help_image_url),
)
const renderedHelpText = computed(() => {
  const content = checkout.value.help_text.trim()
  if (!content) return ''
  const html = marked.parse(content) as string
  return DOMPurify.sanitize(html)
})

/**
 * formatPlanQuota formats subscription quotas in the account unit with appropriate decimal
 * precision.
 */
function formatPlanQuota(value: number | null | undefined): string {
  const amount = Number(value)
  return formatBalanceAmount(value, { fractionDigits: Number.isInteger(amount) ? 0 : 2 })
}

// Checkout base currency and exchange-rate resolution keep balance principal, unlabeled
// plans, and method settlement charges synchronized with backend checkout rules.
const hasExplicitExchangeRates = computed(() => checkout.value.exchange_rates != null)
const baseCurrency = computed(() => {
  if (isExplicitPaymentCurrency(checkout.value.base_currency)) {
    return normalizePaymentCurrency(checkout.value.base_currency)
  }
  if (hasExplicitExchangeRates.value || subscriptionUsdToCnyRate.value > 0) {
    return DEFAULT_PAYMENT_CURRENCY
  }
  // Older replies without base_currency adopt a unanimous method currency when all visible gateways share one unit.
  const methodCurrencies = Array.from(
    new Set(
      Object.values(visibleMethods.value).map((ml) => normalizePaymentCurrency(ml?.currency)),
    ),
  )
  return methodCurrencies.length === 1 ? methodCurrencies[0] : DEFAULT_PAYMENT_CURRENCY
})
const effectiveExchangeRates = computed(() =>
  resolveEffectiveExchangeRates({
    baseCurrency: baseCurrency.value,
    exchangeRates: checkout.value.exchange_rates,
    subscriptionUsdToCnyRate: subscriptionUsdToCnyRate.value,
  }),
)
const defaultPlanCurrency = computed(() =>
  resolvePlanPricingCurrency('', {
    baseCurrency: baseCurrency.value,
    hasExplicitExchangeRates: hasExplicitExchangeRates.value,
    subscriptionUsdToCnyRate: subscriptionUsdToCnyRate.value,
  }),
)
const selectedPlanPricingCurrency = computed(() =>
  resolvePlanPricingCurrency(selectedPlan.value?.currency, {
    baseCurrency: baseCurrency.value,
    hasExplicitExchangeRates: hasExplicitExchangeRates.value,
    subscriptionUsdToCnyRate: subscriptionUsdToCnyRate.value,
  }),
)

/**
 * amountFitsMethod checks a positive settlement amount against the visible method's limits.
 * Nonpositive amounts are accepted for selection purposes, missing methods reject positive
 * amounts, and zero limits leave their corresponding side unbounded.
 */
function amountFitsMethod(amt: number, methodType: string): boolean {
  if (amt <= 0) return true
  const ml = visibleMethods.value[methodType]
  if (!ml) return false
  if (ml.single_min > 0 && amt < ml.single_min) return false
  if (ml.single_max > 0 && amt > ml.single_max) return false
  return true
}

/**
 * isWithinConfiguredRechargeBounds checks a positive balance principal against the site's
 * configured min_amount and max_amount in baseCurrency.
 */
function isWithinConfiguredRechargeBounds(principal: number): boolean {
  const minAmt = Number(checkout.value.min_amount) || 0
  const maxAmt = Number(checkout.value.max_amount) || 0
  if (minAmt > 0 && principal < minAmt) return false
  if (maxAmt > 0 && principal > maxAmt) return false
  return true
}

// Visible convertible methods and global min/max settings determine the base-currency
// recharge input bounds shown on AmountInput.
const globalMinAmount = computed(() => {
  const configuredMin = Math.max(0, Number(checkout.value.min_amount) || 0)
  const convertibleLimits = Object.values(visibleMethods.value).filter(
    (limit) =>
      limit.available !== false &&
      canConvertPaymentCurrency(
        baseCurrency.value,
        normalizePaymentCurrency(limit.currency || baseCurrency.value),
        baseCurrency.value,
        effectiveExchangeRates.value,
      ),
  )
  if (convertibleLimits.length === 0 || convertibleLimits.some((limit) => limit.single_min <= 0)) {
    return configuredMin
  }
  const convertedMins = convertibleLimits
    .map((limit) => {
      const methodCurrency = normalizePaymentCurrency(limit.currency || baseCurrency.value)
      let converted =
        convertPaymentCurrency(
          limit.single_min,
          methodCurrency,
          baseCurrency.value,
          baseCurrency.value,
          effectiveExchangeRates.value,
        )?.converted ?? 0
      // Step upward by one base-currency minor unit when midpoint rounding converts back below single_min.
      if (converted > 0 && methodCurrency !== baseCurrency.value) {
        const roundTrip =
          convertPaymentCurrency(
            converted,
            baseCurrency.value,
            methodCurrency,
            baseCurrency.value,
            effectiveExchangeRates.value,
          )?.converted ?? 0
        if (roundTrip < limit.single_min) {
          converted = roundMoneyForCurrency(
            converted + 1 / currencyScale(baseCurrency.value),
            baseCurrency.value,
          )
        }
      }
      return converted
    })
    .filter((val) => val > 0)
  const methodsMin = convertedMins.length > 0 ? Math.min(...convertedMins) : 0
  return Math.max(configuredMin, methodsMin)
})
const globalMaxAmount = computed(() => {
  const configuredMax = Math.max(0, Number(checkout.value.max_amount) || 0)
  const convertibleLimits = Object.values(visibleMethods.value).filter(
    (limit) =>
      limit.available !== false &&
      canConvertPaymentCurrency(
        baseCurrency.value,
        normalizePaymentCurrency(limit.currency || baseCurrency.value),
        baseCurrency.value,
        effectiveExchangeRates.value,
      ),
  )
  let methodsMax = 0
  if (convertibleLimits.length > 0 && !convertibleLimits.some((limit) => limit.single_max <= 0)) {
    const convertedMaxs = convertibleLimits
      .map((limit) => {
        const methodCurrency = normalizePaymentCurrency(limit.currency || baseCurrency.value)
        let converted =
          convertPaymentCurrency(
            limit.single_max,
            methodCurrency,
            baseCurrency.value,
            baseCurrency.value,
            effectiveExchangeRates.value,
          )?.converted ?? 0
        // Step downward by one base-currency minor unit when midpoint rounding converts back above single_max.
        if (converted > 0 && methodCurrency !== baseCurrency.value) {
          const roundTrip =
            convertPaymentCurrency(
              converted,
              baseCurrency.value,
              methodCurrency,
              baseCurrency.value,
              effectiveExchangeRates.value,
            )?.converted ?? 0
          if (roundTrip > limit.single_max) {
            converted = Math.max(
              0,
              roundMoneyForCurrency(
                converted - 1 / currencyScale(baseCurrency.value),
                baseCurrency.value,
              ),
            )
          }
        }
        return converted
      })
      .filter((val) => val > 0)
    methodsMax = convertedMaxs.length > 0 ? Math.max(...convertedMaxs) : 0
  }
  if (configuredMax > 0 && methodsMax > 0) return Math.min(configuredMax, methodsMax)
  return configuredMax > 0 ? configuredMax : methodsMax
})

// Selected method's limits (for validation and error messages)
const selectedLimit = computed(() => visibleMethods.value[selectedMethod.value])
// Cryptocurrency checkout uses a hosted cashier and its own explanatory purchase state.
const isEPUSDTSelected = computed(() => selectedMethod.value === 'epusdt')
const isStripeSelected = computed(
  () => (normalizeVisibleMethod(selectedMethod.value) || selectedMethod.value) === 'stripe',
)
const registeredEmail = computed(() => (user.value?.email || '').trim())
const defaultBillingName = computed(
  () => (user.value?.username || '').trim() || registeredEmail.value,
)

/**
 * fillBillingNameFromUser applies the current username or registered email to untouched
 * billing names. An empty name or the previously auto-filled value can change with user
 * data; a separately entered name remains unchanged.
 */
function fillBillingNameFromUser() {
  const nextName = defaultBillingName.value
  if (!nextName) return
  if (billingInfo.name.trim() !== '' && billingInfo.name !== lastAutoBillingName.value) return
  billingInfo.name = nextName
  lastAutoBillingName.value = nextName
}

/**
 * fillBillingEmailFromUser fills an empty billing email with the registered address. Any
 * nonempty form value remains unchanged, allowing the user to choose a different billing
 * address before submission.
 */
function fillBillingEmailFromUser() {
  if (billingInfo.email.trim() !== '') return
  billingInfo.email = registeredEmail.value
}

/**
 * buildStripeBillingInfo normalizes billing fields for a Stripe checkout request. It fills
 * untouched account defaults, trims values, uppercases the country, and omits the address
 * when all address fields are empty. Other payment methods return undefined.
 */
function buildStripeBillingInfo(): BillingInfo | undefined {
  if (!isStripeSelected.value) return undefined
  fillBillingNameFromUser()
  fillBillingEmailFromUser()
  const address = {
    country: billingInfo.country.trim().toUpperCase(),
    line1: billingInfo.line1.trim(),
    city: billingInfo.city.trim(),
    state: billingInfo.state.trim(),
    postal_code: billingInfo.postal_code.trim(),
  }
  const hasAddress = Object.values(address).some(Boolean)
  return {
    name: billingInfo.name.trim(),
    email: billingInfo.email.trim(),
    address: hasAddress ? address : undefined,
  }
}

/**
 * validateStripeBillingInfo checks required name and email fields for Stripe only. Missing
 * values or an invalid email update the page error and toast before order creation; other
 * selected methods bypass these checks.
 */
function validateStripeBillingInfo(): boolean {
  if (!isStripeSelected.value) return true
  const name = billingInfo.name.trim()
  const email = billingInfo.email.trim()
  if (!name || !email) {
    errorMessage.value = t('payment.errors.billingRequired')
    errorHintMessage.value = ''
    appStore.showError(errorMessage.value)
    return false
  }
  if (!/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(email)) {
    errorMessage.value = t('payment.errors.billingEmailInvalid')
    errorHintMessage.value = ''
    appStore.showError(errorMessage.value)
    return false
  }
  return true
}

const isSubscriptionCheckout = computed(
  () => activeTab.value === 'subscription' && selectedPlan.value !== null,
)
const checkoutPricingCurrency = computed(() =>
  isSubscriptionCheckout.value ? selectedPlanPricingCurrency.value : baseCurrency.value,
)
const selectedCurrency = computed(() =>
  selectedLimit.value
    ? normalizePaymentCurrency(selectedLimit.value.currency || baseCurrency.value)
    : checkoutPricingCurrency.value,
)
const localeCode = computed(() => {
  const raw = i18n.locale as unknown
  if (typeof raw === 'string') return raw
  if (raw && typeof raw === 'object' && 'value' in raw) {
    return String(
      (
        raw as {
          value?: string // reactive locale string value
        }
      ).value || '',
    )
  }
  return undefined
})

/**
 * formatPricingAmount formats a purchase principal in the active pricing currency.
 */
function formatPricingAmount(value: number): string {
  return formatPaymentAmount(value, checkoutPricingCurrency.value, localeCode.value)
}

/**
 * formatSelectedPaymentAmount formats a charge in the selected method's settlement currency
 * and locale.
 */
function formatSelectedPaymentAmount(value: number): string {
  return formatPaymentAmount(value, selectedCurrency.value, localeCode.value)
}

/**
 * formatSelectedSubscriptionPaymentAmount formats a plan price in the selected method's
 * settlement currency when convertible, or in the plan's own pricing currency otherwise.
 */
function formatSelectedSubscriptionPaymentAmount(value: number): string {
  if (selectedMethod.value !== '') {
    const conversion = convertPaymentCurrency(
      value,
      selectedPlanPricingCurrency.value,
      selectedCurrency.value,
      baseCurrency.value,
      effectiveExchangeRates.value,
    )
    if (conversion) {
      return formatSelectedPaymentAmount(conversion.converted)
    }
  }
  return formatPaymentAmount(value, selectedPlanPricingCurrency.value, localeCode.value)
}

/**
 * FeeBreakdown exposes rounded charge components for the checkout summary.
 */
interface FeeBreakdown {
  fixedFee: number // fixed fee in payment currency
  feeRate: number // percentage fee rate
  rateFee: number // percentage fee in payment currency
  totalFee: number // combined rounded payment fees
  payAmount: number // final gateway charge amount
}

/**
 * currencyScale returns the decimal scaling factor for the payment currency.
 */
function currencyScale(currency: string): number {
  // Scale by the payment currency precision so rounding also handles zero-decimal JPY and
  // three-decimal KWD amounts.
  return 10 ** paymentCurrencyFractionDigits(currency)
}

/**
 * roundMoneyForCurrency rounds an amount to the currency's supported decimal precision.
 */
function roundMoneyForCurrency(value: number, currency: string): number {
  const scale = currencyScale(currency)
  // The small epsilon keeps decimal values near a representable unit boundary from rounding
  // down due to binary representation.
  return Math.round((value + Number.EPSILON) * scale) / scale
}

/**
 * ceilMoneyForCurrency rounds a fee upward to the smallest currency unit. Its small
 * tolerance removes floating-point residue at an existing unit boundary before applying
 * the upward rounding rule.
 */
function ceilMoneyForCurrency(value: number, currency: string): number {
  const scale = currencyScale(currency)
  // Round proportional fees upward to the smallest currency unit so the preview uses the
  // precision of the charged amount.
  return Math.ceil(value * scale - 1e-9) / scale
}

/**
 * calculateFeeBreakdown combines a settlement base amount with the selected method's fixed
 * and percentage fees. It normalizes the currency, converts fee values to numbers, and
 * clamps negative or NaN results to zero; positive Infinity remains unchanged. The base and
 * fixed fee are rounded before computing the percentage charge. Positive percentage fees
 * round upward to the smallest currency unit. The total fee and final payable amount are
 * rounded again so checkout labels and method eligibility use the same displayed charge
 * precision.
 */
function calculateFeeBreakdown(baseAmount: number, methodType: string): FeeBreakdown {
  const methodLimit = visibleMethods.value[methodType]
  const currency = methodLimit
    ? normalizePaymentCurrency(methodLimit.currency || baseCurrency.value)
    : selectedCurrency.value
  const fixedFee = Math.max(0, Number(methodLimit?.fee_fixed) || 0)
  const feeRate = Math.max(0, Number(methodLimit?.fee_rate) || 0)
  const normalizedAmount = roundMoneyForCurrency(baseAmount, currency)
  const normalizedFixedFee = roundMoneyForCurrency(fixedFee, currency)
  const rateFee =
    normalizedAmount > 0 && feeRate > 0
      ? ceilMoneyForCurrency((normalizedAmount * feeRate) / 100, currency)
      : 0
  const totalFee = roundMoneyForCurrency(normalizedFixedFee + rateFee, currency)
  return {
    fixedFee: normalizedFixedFee,
    feeRate,
    rateFee,
    totalFee,
    payAmount: roundMoneyForCurrency(normalizedAmount + totalFee, currency),
  }
}

/**
 * buildMethodOption evaluates one payment method's settlement currency, FX availability,
 * converted charge, and gateway single-order limits for the given pricing principal.
 * Methods lacking a required foreign exchange rate stay disabled with a localized reason so
 * checkout never falls back to 1:1 cross-currency billing.
 */
function buildMethodOption(
  type: string,
  pricingPrincipal: number,
  pricingCurrency: string,
): PaymentMethodOption {
  const ml = visibleMethods.value[type]
  const methodCurrency = normalizePaymentCurrency(ml?.currency || baseCurrency.value)
  const rateConfigured = canConvertPaymentCurrency(
    pricingCurrency,
    methodCurrency,
    baseCurrency.value,
    effectiveExchangeRates.value,
  )
  if (!rateConfigured) {
    return {
      type,
      currency: methodCurrency,
      fee_fixed: ml?.fee_fixed ?? 0,
      display_name: ml?.display_name,
      fee_rate: ml?.fee_rate ?? 0,
      available: false,
      unavailable_reason: t('payment.exchangeRateMissing', { currency: methodCurrency }),
    }
  }
  const conversion = convertPaymentCurrency(
    pricingPrincipal,
    pricingCurrency,
    methodCurrency,
    baseCurrency.value,
    effectiveExchangeRates.value,
  )
  const convertedBase = conversion?.converted ?? 0
  // Positive purchases that round down to zero in the target currency cannot be charged upstream.
  const hasPositiveSettlement = pricingPrincipal <= 0 || convertedBase > 0
  const payAmount = pricingPrincipal > 0 ? calculateFeeBreakdown(convertedBase, type).payAmount : 0
  return {
    type,
    currency: methodCurrency,
    fee_fixed: ml?.fee_fixed ?? 0,
    display_name: ml?.display_name,
    fee_rate: ml?.fee_rate ?? 0,
    available:
      ml?.available !== false && hasPositiveSettlement && amountFitsMethod(payAmount, type),
  }
}

const methodOptions = computed<PaymentMethodOption[]>(() =>
  enabledMethods.value.map((type) =>
    buildMethodOption(type, validAmount.value, baseCurrency.value),
  ),
)

const rechargeSettlementConversion = computed(() =>
  convertPaymentCurrency(
    validAmount.value,
    baseCurrency.value,
    selectedCurrency.value,
    baseCurrency.value,
    effectiveExchangeRates.value,
  ),
)
const rechargeSettlementBase = computed(() => rechargeSettlementConversion.value?.converted ?? 0)
const rechargeFeeBreakdown = computed(() =>
  calculateFeeBreakdown(rechargeSettlementBase.value, selectedMethod.value),
)
const totalAmount = computed(() => rechargeFeeBreakdown.value.payAmount)

const amountError = computed(() => {
  if (validAmount.value <= 0) return ''
  const minAmt = Number(checkout.value.min_amount) || 0
  const maxAmt = Number(checkout.value.max_amount) || 0
  if (minAmt > 0 && validAmount.value < minAmt) {
    return t('payment.amountTooLow', {
      min: formatPaymentAmount(minAmt, baseCurrency.value, localeCode.value),
    })
  }
  if (maxAmt > 0 && validAmount.value > maxAmt) {
    return t('payment.amountTooHigh', {
      max: formatPaymentAmount(maxAmt, baseCurrency.value, localeCode.value),
    })
  }
  if (!isValidRechargeCredit(creditedAmount.value)) {
    return t('payment.errors.INVALID_CREDITED_AMOUNT')
  }
  if (!methodOptions.value.some((option) => option.available)) {
    return t('payment.amountNoMethod')
  }
  const ml = selectedLimit.value
  if (ml) {
    if (rechargeSettlementConversion.value && rechargeSettlementBase.value <= 0) {
      return t('payment.errors.INVALID_AMOUNT')
    }
    const payAmt = rechargeFeeBreakdown.value.payAmount
    if (ml.single_min > 0 && payAmt < ml.single_min)
      return t('payment.amountTooLow', { min: formatSelectedPaymentAmount(ml.single_min) })
    if (ml.single_max > 0 && payAmt > ml.single_max)
      return t('payment.amountTooHigh', { max: formatSelectedPaymentAmount(ml.single_max) })
  }
  return ''
})

const canSubmit = computed(
  () =>
    validAmount.value > 0 &&
    isWithinConfiguredRechargeBounds(validAmount.value) &&
    isValidRechargeCredit(creditedAmount.value) &&
    methodOptions.value.some(
      (option) => option.type === selectedMethod.value && option.available,
    ) &&
    (!isStripeSelected.value ||
      (billingInfo.name.trim() !== '' && billingInfo.email.trim() !== '')),
)

// Subscription method availability uses the converted gateway charge including fees, since
// limits apply to the amount paid to that gateway.
const subMethodOptions = computed<PaymentMethodOption[]>(() => {
  const planPrice = selectedPlan.value?.price ?? 0
  return enabledMethods.value.map((type) =>
    buildMethodOption(type, planPrice, selectedPlanPricingCurrency.value),
  )
})

const subscriptionSettlementConversion = computed(() =>
  convertPaymentCurrency(
    selectedPlan.value?.price ?? 0,
    selectedPlanPricingCurrency.value,
    selectedCurrency.value,
    baseCurrency.value,
    effectiveExchangeRates.value,
  ),
)
const subscriptionSettlementBase = computed(
  () => subscriptionSettlementConversion.value?.converted ?? 0,
)
const subscriptionFeeBreakdown = computed(() =>
  calculateFeeBreakdown(subscriptionSettlementBase.value, selectedMethod.value),
)
const subTotalAmount = computed(() => subscriptionFeeBreakdown.value.payAmount)

const canSubmitSubscription = computed(
  () =>
    selectedPlan.value !== null &&
    subMethodOptions.value.some(
      (option) => option.type === selectedMethod.value && option.available,
    ) &&
    (!isStripeSelected.value ||
      (billingInfo.name.trim() !== '' && billingInfo.email.trim() !== '')),
)

const checkoutMethodOptions = computed(() =>
  isSubscriptionCheckout.value ? subMethodOptions.value : methodOptions.value,
)
const checkoutFeeBreakdown = computed(() =>
  isSubscriptionCheckout.value ? subscriptionFeeBreakdown.value : rechargeFeeBreakdown.value,
)
const checkoutSettlementConversion = computed(() =>
  isSubscriptionCheckout.value
    ? subscriptionSettlementConversion.value
    : rechargeSettlementConversion.value,
)
const checkoutSettlementBase = computed(() =>
  isSubscriptionCheckout.value ? subscriptionSettlementBase.value : rechargeSettlementBase.value,
)
const isCrossCurrencyCheckout = computed(
  () =>
    selectedMethod.value !== '' &&
    checkoutPricingCurrency.value !== selectedCurrency.value &&
    checkoutSettlementConversion.value !== null,
)
const exchangeRateHintText = computed(() => {
  if (!isCrossCurrencyCheckout.value) return ''
  return formatExchangeRateRelation(
    checkoutPricingCurrency.value,
    selectedCurrency.value,
    baseCurrency.value,
    effectiveExchangeRates.value,
  )
})
const convertedBaseLabel = computed(() =>
  exchangeRateHintText.value
    ? t('payment.exchangeRateApplied', { rate: exchangeRateHintText.value })
    : t('payment.convertedAmount'),
)

// The summary uses a shorter count-up than the landing page so preset changes settle
// quickly. The payment button and submission retain the exact current checkout values.
const RECHARGE_COUNT_UP_MS = 500

// Interpolate the principal once so every visible fee and credit follows the same
// progression. Changes in tab, method, or currency reset the count to avoid showing
// the old amount under a new set of payment terms.
const animatedRechargeAmount = useCountUp(
  validAmount,
  RECHARGE_COUNT_UP_MS,
  () => `${activeTab.value}:${selectedMethod.value}:${selectedCurrency.value}`,
)
const isRechargeAmountAnimating = computed(
  () => activeTab.value === 'recharge' && animatedRechargeAmount.value !== validAmount.value,
)
const displayedSettlementBase = computed(() => {
  if (!isRechargeAmountAnimating.value) return checkoutSettlementBase.value
  return (
    convertPaymentCurrency(
      animatedRechargeAmount.value,
      baseCurrency.value,
      selectedCurrency.value,
      baseCurrency.value,
      effectiveExchangeRates.value,
    )?.converted ?? 0
  )
})
const displayedCheckoutFeeBreakdown = computed(() =>
  isRechargeAmountAnimating.value
    ? calculateFeeBreakdown(displayedSettlementBase.value, selectedMethod.value)
    : checkoutFeeBreakdown.value,
)
const displayedCreditedAmount = computed(() =>
  isRechargeAmountAnimating.value
    ? calculateRechargeCredit(animatedRechargeAmount.value, balanceRechargeMultiplier.value)
    : creditedAmount.value,
)

// Actual fees control row visibility and screen-reader text. Stable keys let each
// row retain its outgoing content when the corresponding actual fee reaches zero.
const checkoutFeeRows = computed(() => {
  const { fixedFee, rateFee, feeRate, totalFee } = checkoutFeeBreakdown.value
  const displayedFees = displayedCheckoutFeeBreakdown.value
  return [
    { key: 'fixed', label: t('payment.fixedFee'), amount: fixedFee, displayAmount: fixedFee },
    {
      key: 'rate',
      label: `${t('payment.rateFee')} (${feeRate}%)`,
      amount: rateFee,
      displayAmount: displayedFees.rateFee,
    },
    {
      key: 'total',
      label: t('payment.feeTotal'),
      amount: totalFee,
      displayAmount: displayedFees.totalFee,
    },
  ]
})
const checkoutTotalAmount = computed(() =>
  isSubscriptionCheckout.value ? subTotalAmount.value : totalAmount.value,
)
const checkoutCanSubmit = computed(
  () =>
    selectedMethod.value !== '' &&
    (isSubscriptionCheckout.value ? canSubmitSubscription.value : canSubmit.value),
)
const checkoutBaseLabel = computed(() =>
  isSubscriptionCheckout.value ? t('payment.orders.amount') : t('payment.paymentAmount'),
)
const checkoutBaseText = computed(() => {
  if (isSubscriptionCheckout.value && selectedPlan.value) {
    return formatPaymentAmount(
      selectedPlan.value.price,
      selectedPlanPricingCurrency.value,
      localeCode.value,
    )
  }
  return formatPricingAmount(validAmount.value)
})

/**
 * sortMethodOptionsByDisplayOrder returns options ordered by METHOD_ORDER so automatic
 * fallback selection matches the visual card order in PaymentMethodSelector.
 */
function sortMethodOptionsByDisplayOrder(options: PaymentMethodOption[]): PaymentMethodOption[] {
  const order: readonly string[] = METHOD_ORDER
  return [...options].sort((a, b) => {
    const ai = order.indexOf(a.type)
    const bi = order.indexOf(b.type)
    return (ai === -1 ? 999 : ai) - (bi === -1 ? 999 : bi)
  })
}

/**
 * handleCheckoutSubmit dispatches the shared checkout action to recharge or subscription
 * submission.
 */
function handleCheckoutSubmit() {
  if (isSubscriptionCheckout.value) {
    void confirmSubscribe()
    return
  }
  void handleSubmitRecharge()
}

// Switch a selected method when FX rules or gateway limits disable it. Leave an explicit
// empty user deselection intact, and retain an amount-blocked selection when no alternative
// method fits so partial keystrokes do not clear the buyer's method choice.
watch(
  () => [checkoutMethodOptions.value, selectedMethod.value] as const,
  ([options, method]) => {
    if (!method) return
    const current = options.find((option) => option.type === method)
    if (current?.available) return
    const fallback = sortMethodOptionsByDisplayOrder(options).find((option) => option.available)
    if (fallback) {
      selectedMethod.value = fallback.type
      return
    }
    if (
      !current ||
      Boolean(current.unavailable_reason) ||
      visibleMethods.value[method]?.available === false
    ) {
      selectedMethod.value = ''
    }
  },
)

watch(defaultBillingName, fillBillingNameFromUser, { immediate: true })
watch(registeredEmail, fillBillingEmailFromUser, { immediate: true })

// Payment button class: follows selected payment method color
const paymentButtonClass = computed(() => {
  const m = selectedMethod.value
  if (!m) return 'btn-primary'
  if (isBuiltInAlipayMethod(m)) return 'btn-alipay'
  if (isBuiltInWxpayMethod(m)) return 'btn-wxpay'
  if (m === 'stripe') return 'btn-stripe'
  if (m === 'airwallex') return 'btn-airwallex'
  return 'btn-primary'
})

const planValiditySuffix = computed(() => {
  if (!selectedPlan.value) return ''
  return validitySuffixOf(selectedPlan.value, t)
})

/**
 * hasPlanQuota reports whether the selected plan has a positive quota limit.
 */
function hasPlanQuota(value: number | null | undefined): boolean {
  return value != null && value > 0
}

/**
 * handleSubmitRecharge starts recharge after amount eligibility and billing validation
 * pass. An existing submission leaves state unchanged; the checkout controller receives
 * the current positive amount and balance order type.
 */
async function handleSubmitRecharge() {
  if (!canSubmit.value || submitting.value) return
  if (!validateStripeBillingInfo()) return
  await createOrder(validAmount.value, 'balance')
}

/**
 * confirmSubscribe validates billing and rechecks duplicate-plan acknowledgement before
 * creating an order. A plan can become active after selection, so an unacknowledged
 * duplicate opens the confirmation dialog again. Its callback records the acknowledged
 * plan ID before requesting the subscription order. If no duplicate prompt is needed,
 * creation proceeds with the selected plan's price and ID; an absent selection or active
 * submission leaves checkout unchanged.
 */
async function confirmSubscribe() {
  if (!selectedPlan.value || submitting.value) return
  if (!validateStripeBillingInfo()) return
  const plan = selectedPlan.value
  // A plan can become active after selection, so check again before creating the order unless
  // this plan was already acknowledged.
  if (duplicatePlanAcknowledgedId.value !== plan.id && (await hasActivePlan(plan.id))) {
    openDuplicatePlanDialog(plan, () => {
      duplicatePlanAcknowledgedId.value = plan.id
      void createOrder(plan.price, 'subscription', plan.id)
    })
    return
  }
  await createOrder(plan.price, 'subscription', plan.id)
}

// loadCheckout reads checkout configuration, then restores any existing payment
// and applies the requested plan selection. A configuration failure keeps the
// page on its retry state; later recovery errors use the existing payment feedback.
async function loadCheckout() {
  loading.value = true
  checkoutLoadFailed.value = false
  let configurationLoaded = false
  try {
    const res = await paymentAPI.getCheckoutInfo()
    checkout.value = res.data
    configurationLoaded = true
    if (enabledMethods.value.length) {
      const sortedOptions = sortMethodOptionsByDisplayOrder(checkoutMethodOptions.value)
      selectedMethod.value = sortedOptions.find((option) => option.available)?.type || ''
    }
    restorePayment()
    await resumeWechatPaymentFromQuery()
    if (checkout.value.balance_disabled) {
      activeTab.value = 'subscription'
    }
    if (route.query.tab === 'subscription') {
      activeTab.value = 'subscription'
      const planId = Number(route.query.plan)
      if (planId > 0) {
        const plan = checkout.value.plans.find((item) => item.id === planId)
        if (plan) {
          await selectPlan(plan)
        }
      } else if (route.query.group) {
        const groupId = Number(route.query.group)
        const groupPlans = checkout.value.plans.filter((plan) =>
          isPlanAvailableForGroup(plan, groupId),
        )
        if (groupPlans.length === 1) {
          await selectPlan(groupPlans[0])
        } else if (groupPlans.length > 1) {
          renewGroupId.value = groupId
          showRenewalModal.value = true
        }
      }
    }
  } catch (err: unknown) {
    if (configurationLoaded) {
      appStore.showError(extractI18nErrorMessage(err, t, 'payment.errors', t('common.error')))
    } else {
      checkoutLoadFailed.value = true
    }
  } finally {
    loading.value = false
  }
  // A background subscription refresh can fail independently of checkout loading; the existing
  // store list remains available to the plan cards.
  subscriptionStore.fetchActiveSubscriptions().catch(() => {})
}
onMounted(() => void loadCheckout())
useLocaleRefresh(async () => {
  if (checkoutLoadFailed.value) {
    await loadCheckout()
    return
  }
  const { data } = await paymentAPI.getCheckoutInfo()
  checkout.value = data
  if (selectedPlan.value)
    selectedPlan.value = data.plans.find((plan) => plan.id === selectedPlan.value?.id) || null
})
</script>

<style scoped>
/* Clip during horizontal page transitions; restore overflow afterward so the sticky summary and overlays can extend normally. */
.purchase-viewport:has(.purchase-slide-enter-active, .purchase-slide-leave-active) {
  overflow: clip;
}

.purchase-slide-enter-active,
.purchase-slide-leave-active {
  transition: transform var(--motion-layout) var(--motion-ease);
}

/* The leaving panel overlaps its replacement inside the same viewport, preventing transition height from doubling while both panels exist. */
.purchase-slide-leave-active {
  position: absolute;
  inset: 0 0 auto;
}

.purchase-slide-enter-from {
  transform: translateX(calc(var(--purchase-direction) * 100%));
}

.purchase-slide-leave-to {
  transform: translateX(calc(var(--purchase-direction) * -100%));
}
</style>
