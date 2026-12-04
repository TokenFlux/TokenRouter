import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'

import AdvancedSchedulerScoreModal from '../AdvancedSchedulerScoreModal.vue'

// AdvancedSchedulerScoreModal.spec.ts checks scheduler explanation loading,
// peer comparison, exclusion display, and scenario preview requests. Two
// eligible groups distinguish initial detail loading from tab changes, and a
// three-candidate pool with factor breakdowns supplies the comparison matrix.

// Scheduler endpoint spies distinguish current scoring details from scenario
// preview requests so tab loading and recalculation can be asserted
// separately.
const { getAdvancedSchedulerScore, previewAdvancedSchedulerScore } = vi.hoisted(() => ({
  getAdvancedSchedulerScore: vi.fn(),
  previewAdvancedSchedulerScore: vi.fn(),
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    providers: {
      getAdvancedSchedulerScore,
      previewAdvancedSchedulerScore,
    },
  },
}))

vi.mock('@/composables/useClipboard', () => ({
  useClipboard: () => ({ copyToClipboard: vi.fn() }),
}))

vi.mock('@/utils/format', () => ({
  formatDateTime: (value: string) => value,
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string) => key,
    }),
  }
})

// groups supplies two eligible scheduler summaries with different identifiers
// and scores so initial and on-demand detail requests can target distinct
// tabs.
const groups = [
  {
    id: 11,
    name: 'first-group',
    platform: 'gemini',
    eligible: true,
    final_score: 2.5,
    status: 'eligible',
  },
  {
    id: 12,
    name: 'second-group',
    platform: 'gemini',
    eligible: true,
    final_score: 1.5,
    status: 'eligible',
  },
]

// factorList builds the seven server factors for a fixture candidate from its
// priority and TTFT normalized values, keeping the other factors neutral.
function factorList(priority: number, ttft: number) {
  const entries: Array<[string, number, number]> = [
    ['priority', priority, 1],
    ['load', 0.5, 1],
    ['queue', 0.5, 1],
    ['error_rate', 1, 1],
    ['ttft', ttft, 2],
    ['reset', 0.5, 0],
    ['quota_headroom', 0.5, 0],
  ]
  return entries.map(([key, normalized, weight]) => ({
    key,
    raw_value: `${key}=${normalized}`,
    normalized_value: normalized,
    weight,
    weighted_contribution: normalized * weight,
    available: true,
    neutral: false,
  }))
}

// rankedCandidate builds a candidate whose scores follow its fixture factors
// with a full health multiplier and no sticky bonus.
function rankedCandidate(id: number, rank: number, priority: number, ttft: number) {
  const factors = factorList(priority, ttft)
  const score = factors.reduce((sum, factor) => sum + factor.weighted_contribution, 0)
  return {
    id,
    name: `provider-${id}`,
    platform: 'gemini',
    priority: rank,
    final_score: score,
    rank,
    in_top_k: true,
    selection_probability: 1 / 3,
    base_score: score,
    sticky_bonus: 0,
    health_multiplier: 1,
    factors,
  }
}

// detailFor returns scheduler details for a group in the shared overview
// fixture. Provider 7 ranks second behind provider 8, provider 9 ranks third,
// and provider 10 is excluded; eligible=false instead excludes provider 7.
function detailFor(groupID: number, eligible = true) {
  const candidates = [
    rankedCandidate(8, 1, 1, 1),
    rankedCandidate(7, 2, 1, 0.25),
    rankedCandidate(9, 3, 0, 0.5),
  ].filter((candidate) => eligible || candidate.id !== 7)
  const excluded = [
    { id: 10, name: 'provider-10', platform: 'gemini', priority: 1, reason: 'provider_disabled' },
  ]
  if (!eligible) {
    excluded.push({
      id: 7,
      name: 'provider-7',
      platform: 'gemini',
      priority: 1,
      reason: 'provider_inactive',
    })
  }
  return {
    provider: { id: 7, name: 'provider', platform: 'gemini', type: 'oauth', status: 'active' },
    generated_at: '2026-08-11T00:00:00Z',
    calculation_version: 'v2',
    groups,
    detail: {
      group: groups.find((group) => group.id === groupID),
      context: { baseline: true },
      eligible,
      hard_filter_reasons: eligible ? undefined : ['provider_inactive'],
      candidate_pool: {
        total_candidates: candidates.length + excluded.length,
        eligible_candidates: candidates.length,
        excluded_candidates: excluded.length,
        exclusion_reasons: Object.fromEntries(excluded.map((item) => [item.reason, 1])),
        top_k: candidates.length,
        normalization_ranges: { priority_min: 1, priority_max: 3, max_waiting_count: 1 },
        candidates,
        excluded_providers: excluded,
      },
      score: eligible
        ? {
            base_score: 3.5,
            sticky_bonus: 0,
            final_score: 3.5,
            rank: 2,
            in_top_k: true,
            selection_probability: 1 / 3,
            selection_mode: 'top_k_weighted',
            formula: '1.0000×1.0000 + 2.0000×0.2500 = 3.5000',
          }
        : undefined,
      metrics: eligible
        ? factorList(1, 0.25).map((factor) => ({
            ...factor,
            normalization: `norm-${factor.key}`,
            source: factor.key,
          }))
        : [],
      effective_settings: [{ key: 'lb_top_k', value: '3', source: 'group_override' }],
      policy_signals: [],
    },
  }
}

// findButton returns the first button whose text contains the translation key.
function findButton(wrapper: ReturnType<typeof mountModal>, key: string) {
  return wrapper.findAll('button').find((button) => button.text().includes(key))
}

// mountModal opens scheduler details for the fixed Gemini provider fixture.
// Configure overview and group-detail responses before mounting; the dialog
// loads those responses asynchronously before tab or scenario interactions.
function mountModal() {
  return mount(AdvancedSchedulerScoreModal, {
    props: {
      show: true,
      provider: {
        id: 7,
        name: 'provider',
        platform: 'gemini',
        type: 'oauth',
      } as any,
    },
    global: {
      stubs: {
        BaseDialog: { template: '<div><slot /></div>' },
        Select: {
          props: [
            'modelValue', // current controlled input value
          ],
          template: '<button type="button">select</button>',
        },
        Icon: true,
      },
    },
  })
}

describe('AdvancedSchedulerScoreModal', () => {
  beforeEach(() => {
    getAdvancedSchedulerScore.mockReset()
    previewAdvancedSchedulerScore.mockReset()
    getAdvancedSchedulerScore.mockResolvedValueOnce({
      provider: { id: 7, name: 'provider', platform: 'gemini', type: 'oauth', status: 'active' },
      generated_at: '2026-08-11T00:00:00Z',
      calculation_version: 'v2',
      groups,
    })
    getAdvancedSchedulerScore.mockResolvedValueOnce(detailFor(11))
    getAdvancedSchedulerScore.mockResolvedValueOnce(detailFor(12))
    previewAdvancedSchedulerScore.mockResolvedValue(detailFor(11))
  })

  // Opening scheduler details returns an overview with two groups. The modal
  // requests only the initial group detail, renders every ranked candidate in
  // the matrix, and fetches another group only after its tab is selected.
  it('loads only the overview and active group detail, then fetches another tab on demand', async () => {
    const wrapper = mountModal()
    await flushPromises()

    expect(getAdvancedSchedulerScore).toHaveBeenNthCalledWith(1, 7)
    expect(getAdvancedSchedulerScore).toHaveBeenNthCalledWith(2, 7, 11)
    for (const id of [7, 8, 9]) {
      expect(wrapper.find(`[data-testid="advanced-scheduler-matrix-row-${id}"]`).exists()).toBe(
        true,
      )
    }

    await findButton(wrapper, 'second-group')!.trigger('click')
    await flushPromises()

    expect(getAdvancedSchedulerScore).toHaveBeenNthCalledWith(3, 7, 12)
  })

  // The target ranks second, so the leader becomes the default peer and the
  // breakdown shows the TTFT gap first. Clicking another row switches the peer
  // and recomputes the total gap without a new request.
  it('compares against the leader by default and switches peer on row click', async () => {
    const wrapper = mountModal()
    await flushPromises()

    const leaderRow = wrapper.get('[data-testid="advanced-scheduler-matrix-row-8"]')
    expect(leaderRow.attributes('aria-current')).toBe('true')
    const items = wrapper.findAll('[data-testid^="advanced-scheduler-gap-item-"]')
    expect(items[0].attributes('data-testid')).toBe('advanced-scheduler-gap-item-ttft')

    await wrapper.get('[data-testid="advanced-scheduler-matrix-row-9"]').trigger('click')

    expect(
      wrapper.get('[data-testid="advanced-scheduler-matrix-row-9"]').attributes('aria-current'),
    ).toBe('true')
    expect(
      wrapper.get('[data-testid="advanced-scheduler-matrix-row-8"]').attributes('aria-current'),
    ).toBeUndefined()
    expect(getAdvancedSchedulerScore).toHaveBeenCalledTimes(2)
  })

  // An excluded target has no matrix row or gap. The excluded list opens by
  // default and names the target among the excluded providers.
  it('opens the excluded list when the target itself was excluded', async () => {
    getAdvancedSchedulerScore.mockReset()
    getAdvancedSchedulerScore.mockResolvedValueOnce({
      provider: { id: 7, name: 'provider', platform: 'gemini', type: 'oauth', status: 'active' },
      generated_at: '2026-08-11T00:00:00Z',
      calculation_version: 'v2',
      groups,
    })
    getAdvancedSchedulerScore.mockResolvedValueOnce(detailFor(11, false))
    const wrapper = mountModal()
    await flushPromises()

    expect(wrapper.find('[data-testid="advanced-scheduler-matrix-row-7"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid^="advanced-scheduler-gap-item-"]').exists()).toBe(false)
    const excluded = wrapper.get('[data-testid="advanced-scheduler-excluded"]')
    expect(excluded.get('button').attributes('aria-expanded')).toBe('true')
    expect(excluded.text()).toContain('provider-7')
  })

  // A model scenario entered in the advanced panel is recalculated for the
  // active group. The preview endpoint receives the provider ID, group ID, and
  // requested model, and the panel also shows the effective settings.
  it('uses the preview endpoint when a model scenario is recalculated', async () => {
    const wrapper = mountModal()
    await flushPromises()

    await findButton(wrapper, 'admin.providers.advancedSchedulerScore.advanced.title')!.trigger(
      'click',
    )
    await flushPromises()
    expect(
      wrapper.get('[data-testid="advanced-scheduler-effective-settings"]').classes(),
    ).toContain('sm:grid-cols-2')
    await wrapper.get('[data-testid="advanced-scheduler-advanced"] input').setValue('gpt-5')
    await findButton(wrapper, 'admin.providers.advancedSchedulerScore.recalculate')!.trigger(
      'click',
    )
    await flushPromises()

    expect(previewAdvancedSchedulerScore).toHaveBeenCalledWith(7, {
      group_id: 11,
      requested_model: 'gpt-5',
    })
  })
})
