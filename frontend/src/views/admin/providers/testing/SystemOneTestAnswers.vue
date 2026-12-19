<template>
  <div class="space-y-4" data-testid="decision-results">
    <template v-if="!result">
      <div class="flex items-start gap-3" data-testid="decision-results-guide">
        <Icon
          v-if="running"
          name="loader"
          size="lg"
          class="shrink-0 animate-spin text-primary-500"
          :animate-on-hover="false"
        />
        <div class="space-y-1">
          <h4 class="text-sm font-semibold text-gray-900 dark:text-dark-50">
            {{
              t(
                running
                  ? 'admin.providers.decisionTest.waitingTitle'
                  : 'admin.providers.decisionTest.guideTitle',
              )
            }}
          </h4>
          <p class="text-xs leading-relaxed text-gray-500 dark:text-dark-400">
            {{
              t(
                running
                  ? 'admin.providers.decisionTest.running'
                  : 'admin.providers.decisionTest.guideHint',
              )
            }}
          </p>
        </div>
      </div>
      <div class="grid gap-4 sm:grid-cols-2">
        <div
          v-for="type in questionTypes"
          :key="type"
          class="space-y-2 rounded-control border border-gray-200 bg-surface-subtle p-3 dark:border-dark-600"
        >
          <div class="text-sm font-semibold text-gray-900 dark:text-dark-50">
            {{ typeNames[type] }}
          </div>
          <p class="text-xs leading-relaxed text-gray-500 dark:text-dark-400">
            {{ t(`admin.providers.decisionTest.guide.${type}`) }}
          </p>
        </div>
      </div>
    </template>
    <template v-else>
      <SettingsNotice v-if="!usageValid" tone="warning">
        {{ t('admin.providers.decisionTest.usageUnknown') }}
      </SettingsNotice>
      <div v-if="rows.length > 1" class="text-xs text-gray-500 dark:text-dark-400">
        {{ t('admin.providers.decisionTest.answerCount', { count: rows.length }) }}
      </div>
      <article
        v-for="(row, index) in rows"
        :key="row.id"
        class="space-y-3 rounded-surface border border-gray-200 p-3 dark:border-dark-600"
        :aria-labelledby="`${labelId}-${index}`"
        :data-testid="`decision-answer-${row.id}`"
      >
        <header class="space-y-2">
          <div class="flex items-center justify-between gap-2">
            <span class="break-all font-mono text-xs text-gray-500 dark:text-dark-400">{{
              row.id
            }}</span>
            <span
              class="shrink-0 rounded-compact bg-surface-badge px-2 py-0.5 text-xs font-medium text-gray-600 dark:text-dark-300"
              >{{ typeNames[row.answer.type] }}</span
            >
          </div>
          <h4
            :id="`${labelId}-${index}`"
            class="whitespace-pre-wrap break-words text-sm font-semibold text-gray-900 dark:text-dark-50"
          >
            {{ row.title }}
          </h4>
        </header>
        <SystemOneBoxAnswer
          v-if="row.answer.type === 'box' && row.answer.box"
          :box="row.answer.box"
          :confidence="row.answer.confidence"
          :image="preview?.images[preview.boxImages[row.id]]"
        />
        <dl v-else class="grid grid-cols-2 gap-4">
          <div class="min-w-0">
            <dt class="text-xs text-gray-500 dark:text-dark-400">{{ row.primaryLabel }}</dt>
            <dd class="mt-1">
              <div class="break-all font-mono text-2xl font-semibold tabular-nums text-ink">
                {{ row.primaryValue }}
              </div>
              <p
                v-if="row.primaryDescription"
                class="mt-1 break-words text-xs text-gray-500 dark:text-dark-400"
              >
                {{ row.primaryDescription }}
              </p>
            </dd>
          </div>
          <div class="min-w-0">
            <dt class="text-xs text-gray-500 dark:text-dark-400">{{ row.secondaryLabel }}</dt>
            <dd class="mt-1">
              <div
                class="font-mono text-lg font-medium tabular-nums text-gray-700 dark:text-dark-200"
              >
                {{ row.secondaryValue }}
              </div>
              <p
                v-if="row.secondaryDescription"
                class="mt-1 break-words text-xs text-gray-500 dark:text-dark-400"
              >
                {{ row.secondaryDescription }}
              </p>
            </dd>
          </div>
        </dl>
        <div v-if="row.answer.type === 'noul'" class="space-y-2">
          <div
            class="h-2 overflow-hidden rounded-full bg-surface-strong"
            role="meter"
            :aria-label="`${row.id}: ${t('admin.providers.decisionTest.probabilityTrue')}`"
            aria-valuemin="0"
            aria-valuemax="1"
            :aria-valuenow="bounded(row.answer.noul)"
          >
            <div
              class="h-full rounded-full bg-primary-500"
              :style="{ width: `${bounded(row.answer.noul) * 100}%` }"
            />
          </div>
        </div>
        <div
          v-else-if="row.answer.type === 'choice' || row.answer.type === 'score'"
          class="space-y-3"
        >
          <div class="text-xs font-medium text-gray-500 dark:text-dark-400">
            {{
              t(
                row.answer.type === 'score'
                  ? 'admin.providers.decisionTest.levelProbabilities'
                  : 'admin.providers.decisionTest.optionProbabilities',
              )
            }}
          </div>
          <div
            v-for="option in row.distribution"
            :key="option.id"
            class="space-y-1.5"
            :data-option="option.id"
          >
            <div class="flex items-center justify-between gap-2 text-xs">
              <div class="flex min-w-0 items-center gap-2">
                <span class="min-w-0 break-words text-gray-700 dark:text-dark-200">
                  <span class="mr-1.5 break-all font-mono text-gray-500 dark:text-dark-400">{{
                    option.id
                  }}</span
                  >{{ option.description }}
                </span>
                <span
                  v-if="option.selected"
                  class="shrink-0 rounded-compact border border-black/15 bg-surface-subtle px-1.5 py-0.5 font-medium text-ink dark:border-dark-500"
                  >{{ t('admin.providers.decisionTest.selectedOption') }}</span
                >
              </div>
              <span class="shrink-0 font-mono tabular-nums text-gray-700 dark:text-dark-200">{{
                percent(option.probability)
              }}</span>
            </div>
            <div class="h-1.5 overflow-hidden rounded-full bg-surface-strong">
              <div
                class="h-full rounded-full"
                :class="
                  option.selected || row.answer.type === 'score'
                    ? 'bg-primary-500'
                    : 'bg-gray-300 dark:bg-dark-500'
                "
                :style="{ width: `${bounded(option.probability) * 100}%` }"
              />
            </div>
          </div>
        </div>
        <p
          v-if="typeof row.answer.legend === 'string'"
          class="whitespace-pre-wrap break-words text-xs text-gray-500 dark:text-dark-400"
        >
          {{ row.answer.legend }}
        </p>
      </article>
    </template>
  </div>
</template>

<script setup lang="ts">
import { computed, useId } from 'vue'
import { useI18n } from 'vue-i18n'
import SettingsNotice from '@/components/common/settings/SettingsNotice.vue'
import Icon from '@/components/icons/Icon.vue'
import type {
  SystemOneTestPayload,
  SystemOneTestPreview,
  SystemOneTestResult,
} from './systemOneTest'
import SystemOneBoxAnswer from './SystemOneBoxAnswer.vue'

/**
 * SystemOneTestAnswers.vue explains decision results using the question definitions captured
 * when a request started. Returned answers retain submission order for known identifiers, with
 * additional response identifiers appended. Noul, choice, score, and box values use separate labels
 * and display rules.
 *
 * Score descriptions prefer a matching response legend entry and then the submitted criteria,
 * while choice and noul descriptions use the question snapshot. Choice distributions sort by
 * probability; score distributions sort by numeric-aware level identifier. Missing values
 * remain placeholders and zero probabilities remain visible. The run's separate usage validity
 * controls its notice independently from whether answers are available.
 */

/**
 * props combines returned answers with their submitted question snapshot and independent
 * running and token-usage validity indicators for presentation.
 */
const props = defineProps<{
  result?: SystemOneTestResult | null // optional decoded decision result
  /**
   * Submitted question definitions establish display order and descriptions; absent snapshots
   * leave returned identifiers as the available labels.
   */
  questions?: SystemOneTestPayload['questions'] | null
  preview?: SystemOneTestPreview | null // submitted image and target snapshot
  usageValid?: boolean // decision token accounting validation flag
  running?: boolean // decision request is connecting
}>()
/**
 * Translation and generated label identity support answer headings, while fixed type names
 * describe the four supported decision result categories.
 */
const { t } = useI18n()
const labelId = useId()
const questionTypes = ['noul', 'choice', 'score', 'box'] as const
const typeNames = { noul: 'Noul', choice: 'Choice', score: 'Score', box: 'Box' }
/**
 * Answer represents one keyed SystemOne response entry rendered by the answer view.
 */
type Answer = SystemOneTestResult['answers'][string]
/**
 * Question represents the submitted definition used to explain one returned answer.
 */
type Question = SystemOneTestPayload['questions'][string]
/**
 * previewInstructions removes the form's generated image suffix from the visible Box title.
 * Only the exact submitted target suffix is removed; ordinary instructions retain their text,
 * while the image caption supplies the human-readable filename beside the rendered result.
 */
function previewInstructions(
  question: Question | undefined,
  reference: string | undefined,
): string {
  const instructions = question?.instructions ?? ''
  const suffix = reference ? `\nImage: ${reference}` : ''
  return suffix && instructions.endsWith(suffix)
    ? instructions.slice(0, -suffix.length)
    : instructions
}
/**
 * percent formats a probability fraction as a percentage with two decimal places. Undefined
 * values use a placeholder, preserving visible zero probabilities and confidence values in
 * decision answers.
 */
const percent = (value: number | null | undefined) =>
  // Probability fractions become percentages; absent observations retain a placeholder.
  value == null ? '-' : `${(value * 100).toFixed(2)}%`
/**
 * bounded clamps an optional probability fraction to the zero-to-one bar range. Missing values
 * use zero for geometry while textual probability rendering retains its separate missing-value
 * placeholder.
 */
const bounded = (value: number | undefined) => Math.max(0, Math.min(1, value ?? 0))

/**
 * description finds a question or response explanation for one answer key. Score answers prefer
 * their response legend before submitted criteria; nonstring values are JSON-encoded and
 * missing entries return empty text.
 */
function description(answer: Answer, question: Question | undefined, key: string): string {
  const sources =
    answer.type === 'score' ? [answer.legend, question?.criteria] : [question?.criteria]
  for (const source of sources) {
    if (source && typeof source === 'object' && Object.prototype.hasOwnProperty.call(source, key)) {
      const value = (source as Record<string, unknown>)[key]
      return typeof value === 'string' ? value : value == null ? '' : JSON.stringify(value)
    }
  }
  return ''
}

/**
 * distribution builds answer options with probabilities, selection flags, and descriptions.
 * Choice options sort by descending probability; score levels sort by numeric-aware identifiers
 * to retain a readable level sequence.
 */
function distribution(answer: Answer, question?: Question) {
  const options = Object.entries(answer.probabilities ?? {}).map(([id, probability]) => ({
    id,
    probability,
    selected: answer.type === 'choice' && id === answer.choice,
    description: description(answer, question, id),
  }))
  if (answer.type === 'choice') options.sort((a, b) => b.probability - a.probability)
  else options.sort((a, b) => a.id.localeCompare(b.id, undefined, { numeric: true }))
  return options
}

/**
 * rows orders known answers by submitted question identifiers, appends unmatched response
 * identifiers, and derives type-specific values and explanations.
 */
const rows = computed(() => {
  const answers = props.result?.answers ?? {}
  const ordered = [
    ...Object.keys(props.questions ?? {}).filter((id) =>
      Object.prototype.hasOwnProperty.call(answers, id),
    ),
  ]
  const seen = new Set(ordered)
  ordered.push(...Object.keys(answers).filter((id) => !seen.has(id)))
  return ordered.map((id) => {
    const answer = answers[id]
    const question =
      props.questions && Object.prototype.hasOwnProperty.call(props.questions, id)
        ? props.questions[id]
        : undefined
    const noul = answer.type === 'noul'
    return {
      id,
      answer,
      title:
        (answer.type === 'box' && previewInstructions(question, props.preview?.boxImages[id])) ||
        question?.instructions ||
        id,
      primaryLabel: t(
        noul
          ? 'admin.providers.decisionTest.trueProbability'
          : answer.type === 'choice'
            ? 'admin.providers.decisionTest.choiceResult'
            : 'admin.providers.decisionTest.scoreResult',
      ),
      primaryValue: noul
        ? percent(answer.noul)
        : answer.type === 'choice'
          ? answer.choice
          : String(answer.score ?? '-'),
      primaryDescription: description(answer, question, noul ? 'true' : (answer.choice ?? '')),
      secondaryLabel: t(
        noul
          ? 'admin.providers.decisionTest.falseProbability'
          : 'admin.providers.decisionTest.confidence',
      ),
      secondaryValue: noul
        ? percent(answer.noul == null ? undefined : 1 - answer.noul)
        : percent(answer.confidence),
      secondaryDescription: noul ? description(answer, question, 'false') : '',
      distribution: distribution(answer, question),
    }
  })
})
</script>
