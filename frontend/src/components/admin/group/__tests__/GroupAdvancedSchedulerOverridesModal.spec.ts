import { flushPromises, mount } from '@vue/test-utils'
import { defineComponent, nextTick } from 'vue'
import { beforeEach, describe, expect, it, vi } from 'vitest'

import GroupAdvancedSchedulerOverridesModal from '../GroupAdvancedSchedulerOverridesModal.vue'

// GroupAdvancedSchedulerOverridesModal.spec.ts checks scheduler override hydration, scene
// preset application, live candidate preview loading, and save events through dialog and
// select stubs. Sparse values retain explicit false and numeric overrides without adding
// unsolicited preset keys, while reset restores complete inheritance.

const { listProviders, previewAdvancedSchedulerScore } = vi.hoisted(() => ({
  listProviders: vi.fn(),
  previewAdvancedSchedulerScore: vi.fn(),
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    providers: {
      list: listProviders,
      previewAdvancedSchedulerScore,
    },
  },
}))

vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string) => key,
  }),
}))

// BaseDialogStub and adjacent control stubs expose test-visible slots and events while keeping
// dialog layout outside the tested page behavior.
const BaseDialogStub = defineComponent({
  name: 'BaseDialog',
  props: {
    show: Boolean,
    title: String,
    width: String,
    zIndex: Number,
  },
  emits: ['close'],
  template: '<section v-if="show" :data-z-index="zIndex"><slot /><slot name="footer" /></section>',
})

// SelectStub forwards selection updates through a compact test control so assertions exercise
// the owning component data flow.
const SelectStub = defineComponent({
  name: 'SelectStub',
  props: ['modelValue', 'options'],
  emits: ['update:modelValue'],
  template: '<button type="button" class="select-stub">{{ modelValue }}</button>',
})

// CollapseStub keeps collapsible slot controls mounted so form input assertions stay synchronous.
const CollapseStub = defineComponent({
  name: 'Collapse',
  props: { open: Boolean },
  template: '<div :data-collapse-open="open"><slot /></div>',
})

// mountModal mounts scheduler editing with dialog, collapse, and selector stubs.
function mountModal(modelValue = {}, groupId?: number) {
  return mount(GroupAdvancedSchedulerOverridesModal, {
    props: {
      show: true,
      modelValue,
      groupId,
    },
    global: {
      stubs: {
        BaseDialog: BaseDialogStub,
        Collapse: CollapseStub,
        Select: SelectStub,
        Icon: true,
      },
    },
  })
}

describe('GroupAdvancedSchedulerOverridesModal', () => {
  beforeEach(() => {
    listProviders.mockReset()
    previewAdvancedSchedulerScore.mockReset()
  })

  // A sparse override object contains explicit boolean and numeric values. Hydration displays
  // those values and saving emits configured overrides while leaving inherited fields absent.
  it('hydrates sparse values and emits only explicit overrides', async () => {
    const wrapper = mountModal({
      sticky_weighted_enabled: false,
      lb_top_k: 3,
      weight_queue: 0,
    })
    await nextTick()

    const inputs = wrapper.findAll('input')
    expect(inputs).toHaveLength(14)
    expect((inputs[4].element as HTMLInputElement).value).toBe('3')
    expect((inputs[7].element as HTMLInputElement).value).toBe('0')
    expect(wrapper.get('[data-z-index="60"]').exists()).toBe(true)

    await inputs[4].setValue('4')
    await wrapper.get('form').trigger('submit')

    expect(wrapper.emitted('save')).toEqual([
      [
        {
          sticky_weighted_enabled: false,
          lb_top_k: 4,
          weight_queue: 0,
        },
      ],
    ])
  })

  // Selecting a workload preset populates priority_mode, sticky switches, and tuned weights.
  // Editing a numeric input afterward switches the saved preset tag to custom while clicking
  // custom on an empty draft omits the tag when no runtime parameters are overridden.
  it('applies scene presets and marks manual edits as custom', async () => {
    const wrapper = mountModal({})
    await nextTick()

    await wrapper.get('[data-test="scheduler-preset-custom"]').trigger('click')
    await wrapper.get('form').trigger('submit')
    expect(wrapper.emitted('save')?.[0]?.[0]).toEqual({})

    await wrapper.get('[data-test="scheduler-preset-coding_agent_sticky"]').trigger('click')
    await wrapper.get('form').trigger('submit')

    expect(wrapper.emitted('save')?.[1]?.[0]).toMatchObject({
      preset: 'coding_agent_sticky',
      priority_mode: 'tiered_spillover',
      sticky_weighted_enabled: false,
      sticky_escape_enabled: true,
      lb_top_k: 4,
      weight_error_rate: 1.5,
    })

    const inputs = wrapper.findAll('input')
    await inputs[4].setValue('6')
    await wrapper.get('form').trigger('submit')

    expect(wrapper.emitted('save')?.[2]?.[0]).toMatchObject({
      preset: 'custom',
      priority_mode: 'tiered_spillover',
      lb_top_k: 6,
    })
  })

  // Opening the modal for an existing group simulates live candidate shares from the current
  // draft without firing duplicate hydration timers. Switching presets afterward recalculates
  // shares automatically using the cached sample provider ID.
  it('simulates live candidate traffic shares from unsaved draft edits', async () => {
    vi.useFakeTimers()
    try {
      listProviders.mockResolvedValueOnce({
        items: [{ id: 501, name: 'primary-node' }],
      })
      previewAdvancedSchedulerScore
        .mockResolvedValueOnce({
          detail: {
            candidate_pool: {
              candidates: [
                {
                  id: 501,
                  name: 'primary-node',
                  platform: 'openai',
                  priority: 1,
                  pool_state: 'active',
                  final_score: 4.2,
                  rank: 1,
                  in_top_k: true,
                  selection_probability: 1,
                },
                {
                  id: 502,
                  name: 'standby-node',
                  platform: 'openai',
                  priority: 5,
                  pool_state: 'standby_deferred',
                  final_score: 2.1,
                  rank: 2,
                  in_top_k: false,
                },
              ],
            },
          },
        })
        .mockResolvedValueOnce({
          detail: {
            candidate_pool: {
              candidates: [
                {
                  id: 501,
                  name: 'primary-node',
                  platform: 'openai',
                  priority: 1,
                  pool_state: 'active',
                  final_score: 3.1,
                  rank: 1,
                  in_top_k: true,
                  selection_probability: 0.58,
                },
                {
                  id: 502,
                  name: 'standby-node',
                  platform: 'openai',
                  priority: 5,
                  pool_state: 'active',
                  final_score: 2.6,
                  rank: 2,
                  in_top_k: true,
                  selection_probability: 0.42,
                },
              ],
            },
          },
        })

      const wrapper = mountModal({ priority_mode: 'tiered_spillover' }, 18)
      await flushPromises()
      vi.advanceTimersByTime(250)
      await flushPromises()

      expect(listProviders).toHaveBeenCalledTimes(1)
      expect(listProviders).toHaveBeenCalledWith(1, 1, { group: '18', status: 'active' })
      expect(previewAdvancedSchedulerScore).toHaveBeenCalledTimes(1)
      expect(previewAdvancedSchedulerScore).toHaveBeenCalledWith(501, {
        group_id: 18,
        overrides: { priority_mode: 'tiered_spillover' },
      })
      const preview = wrapper.get('[data-test="advanced-scheduler-live-preview"]')
      expect(preview.text()).toContain('100.0%')
      expect(preview.text()).toContain('standby-node')

      await wrapper.get('[data-test="scheduler-preset-low_latency_lb"]').trigger('click')
      vi.advanceTimersByTime(200)
      await flushPromises()

      expect(listProviders).toHaveBeenCalledTimes(1)
      expect(previewAdvancedSchedulerScore).toHaveBeenCalledTimes(2)
      expect(previewAdvancedSchedulerScore).toHaveBeenLastCalledWith(
        501,
        expect.objectContaining({
          group_id: 18,
          overrides: expect.objectContaining({
            preset: 'low_latency_lb',
            priority_mode: 'weighted',
          }),
        }),
      )
      expect(preview.text()).toContain('58.0%')
      expect(preview.text()).toContain('42.0%')
    } finally {
      vi.useRealTimers()
    }
  })

  // The reset action is used after scheduler overrides were loaded. Saving afterward emits an
  // empty object so the parent can restore inheritance for every setting.
  it('restores complete inheritance from the compact reset action', async () => {
    const wrapper = mountModal({
      preset: 'primary_standby',
      priority_mode: 'tiered_spillover',
      subscription_priority_enabled: true,
      lb_top_k: 3,
      weight_priority: 2,
    })
    await nextTick()

    await wrapper.get('[data-test="advanced-scheduler-overrides-reset"]').trigger('click')
    await wrapper.get('form').trigger('submit')

    expect(wrapper.emitted('save')).toEqual([[{}]])
  })
})
