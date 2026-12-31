<template>
  <AppLayout>
    <template #page-heading-actions>
      <div ref="rulesAnchor" class="relative">
        <button
          type="button"
          class="btn btn-ghost gap-1.5 px-2 font-normal text-ink-secondary"
          aria-controls="affiliate-rules"
          :aria-expanded="rulesOpen"
          :disabled="!detail"
          @click="rulesOpen = !rulesOpen"
          @keydown.tab="closeRules"
        >
          <Icon name="questionCircle" size="sm" />
          {{ t('affiliate.rules.title') }}
          <Icon
            name="chevronDown"
            size="sm"
            class="transition-transform duration-fast"
            :class="{ 'rotate-180': rulesOpen }"
            :animate-on-hover="false"
          />
        </button>
        <MotionTransition name="dropdown-fade">
          <section
            v-if="rulesOpen"
            id="affiliate-rules"
            class="dropdown z-50 mt-2 origin-top-right rounded-surface p-4"
            :style="panelStyle"
          >
            <h2 class="font-semibold text-ink">{{ t('affiliate.rules.title') }}</h2>
            <ol class="mt-2 list-decimal space-y-2 pl-5 text-sm text-ink-secondary">
              <li>{{ t('affiliate.rules.share') }}</li>
              <li>{{
                t('affiliate.rules.earn', { rate: rebateRate, unitName: balanceUnitName })
              }}</li>
              <li>{{ t('affiliate.rules.transfer') }}</li>
            </ol>
          </section>
        </MotionTransition>
      </div>
    </template>

    <div
      v-if="loading || detail"
      class="grid min-w-0 gap-4"
      :role="loading ? 'status' : undefined"
      :aria-label="loading ? t('common.loading') : undefined"
      :aria-busy="loading"
      :data-loading-skeleton="loading || undefined"
    >
      <div class="grid min-w-0 gap-4 sm:grid-cols-[minmax(0,4fr)_minmax(0,5fr)]">
        <section
          class="card rebate-wallet relative isolate flex min-w-0 flex-col overflow-hidden p-4 sm:p-6"
        >
          <div class="flex flex-1 flex-col items-start justify-center pb-4 sm:pb-6">
            <h2 class="text-base font-semibold text-ink">{{
              t('affiliate.stats.availableQuota')
            }}</h2>
            <p
              v-if="detail"
              class="mt-2 max-w-full text-3xl font-semibold tabular-nums tracking-tight text-ink [overflow-wrap:anywhere] sm:mt-3 md:text-4xl"
              >{{ formatBalanceAmount(detail.aff_quota) }}</p
            >
            <Skeleton v-else class="mt-3" :width="120" :height="40" />
            <button
              type="button"
              data-testid="affiliate-transfer"
              class="btn btn-primary mt-3 sm:mt-5"
              :disabled="!detail || transferring || detail.aff_quota <= 0"
              :title="detail && detail.aff_quota <= 0 ? t('affiliate.transfer.empty') : undefined"
              @click="transferQuota"
            >
              <Icon
                v-if="transferring"
                name="refresh"
                size="sm"
                class="animate-spin"
                :animate-on-hover="false"
              />
              <Icon v-else name="swap" size="sm" />
              {{
                transferring ? t('affiliate.transfer.transferring') : t('affiliate.transfer.button')
              }}
            </button>
          </div>
          <dl
            class="grid grid-cols-[minmax(0,1.3fr)_minmax(0,1fr)] border-t border-black/10 pt-4 dark:border-dark-400 sm:pt-5"
          >
            <div class="pr-4">
              <dt class="text-sm text-ink-secondary">{{ t('affiliate.stats.totalQuota') }}</dt>
              <dd class="mt-2 text-xl font-semibold tabular-nums text-ink [overflow-wrap:anywhere]">
                <template v-if="detail">{{
                  formatBalanceAmount(detail.aff_history_quota)
                }}</template>
                <Skeleton v-else width="75%" :height="28" />
              </dd>
            </div>
            <div class="border-l border-black/10 pl-4 dark:border-dark-400 sm:pl-5">
              <dt class="text-sm text-ink-secondary">{{ t('affiliate.stats.invitedUsers') }}</dt>
              <dd class="mt-2 text-sm text-ink-secondary">
                <I18nT v-if="detail" keypath="affiliate.stats.invitedCount" scope="global">
                  <template #count>
                    <span
                      class="text-xl font-semibold tabular-nums text-ink [overflow-wrap:anywhere]"
                      >{{ formatNumberLocaleString(detail.aff_count) }}</span
                    >
                  </template>
                </I18nT>
                <Skeleton v-else width="45%" :height="28" />
              </dd>
            </div>
          </dl>
          <p
            v-if="detail && detail.aff_frozen_quota > 0"
            class="mt-4 text-xs leading-5 text-amber-800 dark:text-amber-300"
          >
            {{
              t('affiliate.stats.frozenQuota', {
                amount: formatBalanceAmount(detail.aff_frozen_quota),
              })
            }}
          </p>
        </section>

        <section class="card flex min-w-0 flex-col gap-4 p-4 sm:p-6">
          <div>
            <h2 class="text-base font-semibold text-ink">{{ t('affiliate.shareTitle') }}</h2>
            <I18nT
              v-if="detail"
              keypath="affiliate.shareHint"
              scope="global"
              tag="p"
              class="mt-1 text-balance text-sm text-ink-secondary"
            >
              <template #rate>
                <strong class="font-semibold text-primary-700 dark:text-primary-500">{{
                  rebateRate
                }}</strong>
              </template>
            </I18nT>
            <Skeleton v-else class="mt-1" width="85%" :height="20" />
          </div>
          <div class="grid min-w-0 flex-1 content-center gap-4">
            <div v-for="item in shareItems" :key="item.id" class="min-w-0">
              <h3 class="mb-2 text-sm font-medium text-ink-ui">{{ item.label }}</h3>
              <Skeleton v-if="loading" :height="40" />
              <button
                v-else
                type="button"
                :data-testid="`affiliate-copy-${item.id}`"
                class="btn btn-secondary group w-full min-w-0 justify-between gap-2 p-2.5 text-left"
                :aria-label="item.copyLabel"
                :aria-describedby="`affiliate-${item.id}`"
                :title="copiedValue === item.value ? item.successMessage : item.copyLabel"
                :disabled="!item.value"
                @click="copyShareValue(item.value, item.successMessage)"
              >
                <code
                  :id="`affiliate-${item.id}`"
                  :data-testid="`affiliate-${item.id}`"
                  class="min-w-0 font-sans text-sm font-normal leading-5 text-ink [overflow-wrap:anywhere]"
                  >{{ item.value }}</code
                >
                <Icon
                  v-if="copiedValue === item.value"
                  name="check"
                  size="sm"
                  :animate-on-hover="false"
                  class="shrink-0 text-emerald-600 dark:text-emerald-400"
                />
                <Icon
                  v-else
                  name="copy"
                  size="sm"
                  class="shrink-0 text-ink-muted transition-colors duration-fast group-hover:text-primary-700 group-focus-visible:text-primary-700 dark:group-hover:text-primary-500 dark:group-focus-visible:text-primary-500"
                />
              </button>
            </div>
          </div>
        </section>
      </div>

      <section class="card min-w-0 overflow-hidden">
        <div
          class="flex flex-wrap items-center gap-2 border-b border-black/6 px-4 py-4 dark:border-dark-700 sm:px-6"
        >
          <h2 class="text-base font-semibold text-ink">{{ t('affiliate.invitees.title') }}</h2>
          <span
            v-if="detail"
            class="rounded-compact bg-surface-badge px-2 py-0.5 text-xs font-medium tabular-nums text-ink-secondary"
          >
            {{ formatNumberLocaleString(invitees.length) }}
          </span>
          <span
            v-if="detail && detail.aff_count > invitees.length"
            class="ml-auto text-xs text-ink-secondary"
          >
            {{ t('affiliate.invitees.recent', { count: invitees.length }) }}
          </span>
        </div>
        <EmptyState
          v-if="detail && !invitees.length"
          compact
          icon-name="users"
          :title="t('affiliate.invitees.empty')"
        />
        <table
          v-else
          class="table table-fixed [&_tr>:last-child]:text-right max-sm:[&_tr>:nth-child(2)]:hidden sm:[&_tr>:first-child]:pl-6 sm:[&_tr>:last-child]:pr-6"
        >
          <thead>
            <tr>
              <th scope="col" class="w-3/5 sm:w-[42%]">{{
                t('affiliate.invitees.columns.user')
              }}</th>
              <th scope="col" class="sm:w-1/3">{{ t('affiliate.invitees.columns.joinedAt') }}</th>
              <th scope="col">{{ t('affiliate.invitees.columns.rebate') }}</th>
            </tr>
          </thead>
          <tbody v-if="detail">
            <tr v-for="(item, index) in invitees" :key="item.user_id">
              <td>
                <div class="flex items-center gap-3">
                  <span
                    aria-hidden="true"
                    class="hidden h-9 w-9 shrink-0 items-center justify-center rounded-full font-semibold sm:flex"
                    :class="avatarColors[index % avatarColors.length]"
                    >{{ item.initial }}</span
                  >
                  <div class="min-w-0 [overflow-wrap:anywhere]">
                    <div class="font-medium">{{ item.username || item.email || '—' }}</div>
                    <div v-if="item.username && item.email" class="text-xs text-ink-secondary">{{
                      item.email
                    }}</div>
                    <div class="text-xs text-ink-secondary sm:hidden">
                      <span class="sr-only">{{ t('affiliate.invitees.columns.joinedAt') }}</span>
                      {{ item.joinedAt }}
                    </div>
                  </div>
                </div>
              </td>
              <td>
                <span class="tabular-nums text-ink-secondary">{{ item.joinedAt }}</span>
              </td>
              <td class="font-semibold tabular-nums [overflow-wrap:anywhere]">
                <span :class="{ 'text-emerald-700 dark:text-emerald-400': item.total_rebate > 0 }">
                  {{ formatBalanceAmount(item.total_rebate) }}
                </span>
              </td>
            </tr>
          </tbody>
          <TableSkeletonBody v-else :columns="3" :rows="3" />
        </table>
      </section>
    </div>

    <EmptyState
      v-else
      icon-name="exclamationCircle"
      :title="t('affiliate.loadFailed')"
      :action-text="t('common.retry')"
      @action="loadAffiliateDetail()"
    />
  </AppLayout>
</template>

<script setup lang="ts">
import { onClickOutside, onKeyStroke, refAutoReset } from '@vueuse/core'
import { computed, onMounted, ref, useTemplateRef } from 'vue'
import { I18nT, useI18n } from 'vue-i18n'
import userAPI from '@/api/user'
import type { UserAffiliateDetail } from '@/api/user.types'
import EmptyState from '@/components/common/EmptyState.vue'
import MotionTransition from '@/components/common/MotionTransition.vue'
import Skeleton from '@/components/common/Skeleton.vue'
import TableSkeletonBody from '@/components/common/TableSkeletonBody.vue'
import Icon from '@/components/icons/Icon.vue'
import AppLayout from '@/components/layout/AppLayout.vue'
import { useAnchoredPanel } from '@/composables/useAnchoredPanel'
import { useBalanceDisplay } from '@/composables/useBalanceDisplay'
import { useClipboard } from '@/composables/useClipboard'
import { COPY_FEEDBACK_MS } from '@/constants/ui'
import { useAppStore } from '@/stores/app'
import { useAuthStore } from '@/stores/auth'
import { extractApiErrorMessage } from '@/utils/apiError'
import { formatDateTimeToMinute, formatNumberLocaleString } from '@/utils/format'

// AffiliateView.vue pairs the transferable rebate balance with invitation tools and
// shows recent referrals. The same effective rate drives the sharing hint and rules.

const { t } = useI18n()
const appStore = useAppStore()
const authStore = useAuthStore()
const { copyToClipboard } = useClipboard()
const { balanceUnitName, formatBalanceAmount } = useBalanceDisplay()

// The last successful detail remains visible during post-transfer refreshes.
const loading = ref(true)
const transferring = ref(false)
const detail = ref<UserAffiliateDetail | null>(null)

// The read-only disclosure stays anchored to the page heading on narrow screens.
const rulesAnchor = useTemplateRef('rulesAnchor')
const rulesOpen = ref(false)
const { panelStyle } = useAnchoredPanel(rulesAnchor, rulesOpen, { widthRem: 22 })

// closeRules dismisses the disclosure without moving focus from the current control.
function closeRules() {
  rulesOpen.value = false
}

onClickOutside(rulesAnchor, closeRules)
onKeyStroke('Escape', closeRules)

// Each row displays the exact value it copies. An empty code cannot produce a
// usable registration URL, so both actions stay disabled until it is available.
const shareItems = computed(() => {
  const code = detail.value?.aff_code ?? ''
  const origin = typeof window === 'undefined' ? '' : window.location.origin
  return [
    {
      id: 'code',
      label: t('affiliate.yourCode'),
      value: code,
      copyLabel: t('affiliate.copyCode'),
      successMessage: t('affiliate.codeCopied'),
    },
    {
      id: 'link',
      label: t('affiliate.inviteLink'),
      value: code ? `${origin}/register?aff=${encodeURIComponent(code)}` : '',
      copyLabel: t('affiliate.copyLink'),
      successMessage: t('affiliate.linkCopied'),
    },
  ]
})

// Keep the checkmark on the exact value copied, even if the code changes on refresh.
const copiedValue = refAutoReset<string | null>(null, COPY_FEEDBACK_MS)

// copyShareValue renews the feedback window only on success.
async function copyShareValue(value: string, successMessage: string) {
  if (await copyToClipboard(value, successMessage)) copiedValue.value = value
}

// Round only the displayed percentage and omit trailing zeros.
const rebateRate = computed(() => {
  const rate = detail.value?.effective_rebate_rate_percent ?? 0
  return `${Math.round(rate * 100) / 100}%`
})

// The profile endpoint supplies masked emails and names without avatar URLs.
const avatarColors = [
  'bg-blue-50 text-blue-700 dark:bg-blue-500/15 dark:text-blue-300',
  'bg-emerald-50 text-emerald-700 dark:bg-emerald-500/15 dark:text-emerald-300',
  'bg-purple-50 text-purple-700 dark:bg-purple-500/15 dark:text-purple-300',
]

// Both column layouts use the same localized time and the server's masked identity.
const invitees = computed(
  () =>
    detail.value?.invitees.map((item) => ({
      ...item,
      initial: Array.from(item.username || item.email || '?')[0].toUpperCase(),
      joinedAt: formatDateTimeToMinute(item.created_at) || '—',
    })) ?? [],
)

// loadAffiliateDetail only shows placeholders until the first successful response.
async function loadAffiliateDetail(): Promise<void> {
  loading.value = !detail.value
  try {
    detail.value = await userAPI.getAffiliateDetail()
  } catch (error) {
    appStore.showError(extractApiErrorMessage(error, t('affiliate.loadFailed')))
  } finally {
    loading.value = false
  }
}

// transferQuota prevents another submission until both balances have refreshed.
// Once funds have moved, refresh errors must not relabel the transfer as failed.
async function transferQuota(): Promise<void> {
  if (!detail.value || detail.value.aff_quota <= 0 || transferring.value) return
  transferring.value = true
  try {
    const resp = await userAPI.transferAffiliateQuota()
    appStore.showSuccess(
      t('affiliate.transfer.success', { amount: formatBalanceAmount(resp.transferred_quota) }),
    )
    await Promise.all([loadAffiliateDetail(), authStore.refreshUser().catch(() => undefined)])
  } catch (error) {
    appStore.showError(extractApiErrorMessage(error, t('affiliate.transferFailed')))
  } finally {
    transferring.value = false
  }
}

onMounted(loadAffiliateDetail)
</script>

<style scoped>
.rebate-wallet {
  background-color: #e0f3ff;
  border-color: #c9e6f7;
}

.dark .rebate-wallet {
  background-color: #0e293f;
  border-color: #1c4159;
}

.rebate-wallet::before,
.rebate-wallet::after {
  content: '';
  position: absolute;
  z-index: -1;
  top: 0;
  right: 0;
  width: min(37%, 9rem);
  aspect-ratio: 1;
  border-radius: var(--radius-dialog);
  pointer-events: none;
}

.rebate-wallet::before {
  background-color: #9de6de;
  transform: translate(-35%, -32%) rotate(-18deg);
}

.rebate-wallet::after {
  background-color: #7fc6ff;
  transform: translate(25%, -7%) rotate(16deg);
  opacity: 0.82;
}

.dark .rebate-wallet::before {
  background-color: #145257;
}

.dark .rebate-wallet::after {
  background-color: #205c96;
}
</style>
