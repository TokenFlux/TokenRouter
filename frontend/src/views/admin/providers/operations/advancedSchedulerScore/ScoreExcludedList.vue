<template>
  <section v-if="pool.excluded_candidates > 0" data-testid="advanced-scheduler-excluded">
    <button
      :id="`${id}-trigger`"
      type="button"
      class="flex w-full items-center gap-1.5 text-left text-sm font-semibold text-gray-900 dark:text-gray-100"
      :aria-expanded="open"
      :aria-controls="`${id}-content`"
      @click="open = !open"
    >
      <Icon
        name="chevronRight"
        size="xs"
        class="shrink-0 transition-transform duration-normal"
        :class="{ 'rotate-90': open }"
        :animate-on-hover="false"
      />
      {{ t(`${prefix}.title`, { count: pool.excluded_candidates }) }}
    </button>
    <Collapse :id="`${id}-content`" :open="open" lazy :aria-labelledby="`${id}-trigger`">
      <div class="mt-2 max-h-72 space-y-3 overflow-auto pl-5">
        <div v-for="group in reasonGroups" :key="group.reason">
          <p class="text-xs font-medium text-gray-700 dark:text-dark-200">
            {{ reasonLabel(group.reason) }}
            <span class="font-mono font-normal text-gray-400 dark:text-dark-500">{{
              group.count
            }}</span>
          </p>
          <ul v-if="group.providers.length" class="mt-1 flex flex-wrap gap-1.5">
            <li
              v-for="provider in group.providers"
              :key="provider.id"
              :class="[
                'rounded-compact border px-1.5 py-0.5 text-xs',
                provider.id === targetId
                  ? 'border-primary-500 bg-primary-50 text-primary-800 dark:border-primary-500/15 dark:bg-primary-500/8 dark:text-primary-500'
                  : 'border-gray-200 text-gray-600 dark:border-dark-600 dark:text-dark-300',
              ]"
            >
              {{ provider.name }}
              <span class="font-mono opacity-60">#{{ provider.id }}</span>
              <span v-if="provider.id === targetId"> · {{ t(`${prefix}.target`) }}</span>
            </li>
          </ul>
        </div>
      </div>
    </Collapse>
  </section>
</template>

<script setup lang="ts">
import { computed, ref, useId } from 'vue'
import { useI18n } from 'vue-i18n'
import Collapse from '@/components/common/Collapse.vue'
import { Icon } from '@/components/icons'
import type {
  AdvancedSchedulerScoreDiagnosticCandidatePool,
  AdvancedSchedulerScoreDiagnosticExcludedProvider,
} from '@/api/admin/providers.types'

/**
 * ScoreExcludedList.vue lists providers removed from the candidate pool before ranking,
 * grouped by exclusion reason. It opens by default when the diagnosed provider is among
 * them, because the reason is then the main answer the administrator needs. Responses
 * without individual providers still show the per-reason counts.
 */

/**
 * props supplies the candidate pool containing exclusion counts and providers, and the
 * target identifier used for highlighting and the initial open state.
 */
const props = defineProps<{
  pool: AdvancedSchedulerScoreDiagnosticCandidatePool // selected group's candidate pool
  targetId: number // diagnosed provider identifier
}>()

/**
 * ExclusionReasonGroup is one reason heading with its count and named providers.
 */
interface ExclusionReasonGroup {
  reason: string // exclusion reason identifier
  count: number // server-reported count for the reason
  providers: AdvancedSchedulerScoreDiagnosticExcludedProvider[] // named providers, possibly empty
}

/**
 * Translation helpers, the message prefix, and the disclosure identifiers. open starts
 * expanded only when the target itself was excluded; the dialog remounts this component
 * per detail response, so the initial state follows the current pool.
 */
const { t } = useI18n()
const prefix = 'admin.providers.advancedSchedulerScore.excluded'
const id = useId()
const open = ref(
  (props.pool.excluded_providers ?? []).some((provider) => provider.id === props.targetId),
)

/**
 * reasonGroups orders reasons by descending count and attaches the named providers for
 * each reason in server order.
 */
const reasonGroups = computed<ExclusionReasonGroup[]>(() => {
  const providers = props.pool.excluded_providers ?? []
  return Object.entries(props.pool.exclusion_reasons)
    .sort(([, left], [, right]) => right - left)
    .map(([reason, count]) => ({
      reason,
      count,
      providers: providers.filter((provider) => provider.reason === reason),
    }))
})

/**
 * reasonLabel translates an exclusion reason identifier.
 */
function reasonLabel(reason: string): string {
  return t(`admin.providers.advancedSchedulerScore.filterReasons.${reason}`)
}
</script>
