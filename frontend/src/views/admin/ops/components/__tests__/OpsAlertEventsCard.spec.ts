import { beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { ref } from 'vue'
import FilterField from '@/components/common/FilterField.vue'
import OpsAlertEventsCard from '../OpsAlertEventsCard.vue'
import type { AlertEvent } from '@/api/admin/ops.types'

// OpsAlertEventsCard.spec.ts checks initial and appended alert loading in both
// responsive layouts. Deferred API responses keep the skeleton visible long
// enough to inspect table shape, existing rows, and cursor parameters before
// completing each page.

// Hoisted API and viewport controls let each scenario defer responses and select
// desktop or narrow layout before mounting.
const { listAlertEvents, viewport } = vi.hoisted(() => ({
  listAlertEvents: vi.fn(),
  viewport: { desktop: true },
}))

vi.mock('@/api/admin/ops', () => ({ opsAPI: { listAlertEvents } }))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError: vi.fn() }) }))
vi.mock('@vueuse/core', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@vueuse/core')>()),
  useMediaQuery: () => ref(viewport.desktop),
}))
vi.mock('vue-i18n', async (importOriginal) => ({
  ...(await importOriginal<typeof import('vue-i18n')>()),
  useI18n: () => ({ t: (key: string) => key }),
}))

// event builds a firing alert with a distinct identifier and shared timestamps.
// Callers choose IDs to test cursor continuation when multiple events have the
// same recorded time.
function event(id: number): AlertEvent {
  return {
    id,
    rule_id: 1,
    title: `告警 ${id}`,
    severity: 'P1',
    status: 'firing',
    fired_at: '2026-09-30T00:00:00Z',
    created_at: '2026-09-30T00:00:00Z',
    email_sent: false,
  }
}

// mountCard renders the real alert list with selector and dialog chrome stubbed.
function mountCard() {
  return mount(OpsAlertEventsCard, {
    global: {
      stubs: {
        Select: true,
        MotionTransition: { template: '<div><slot /></div>' },
        Icon: true,
        BaseDialog: { props: ['show'], template: '<div v-if="show"><slot /></div>' },
      },
    },
  })
}

describe('告警事件加载骨架', () => {
  beforeEach(() => listAlertEvents.mockReset())

  // A full page may be shorter than the scroll region. The button must use
  // the same cursor as scrolling and disappear when the next page is empty.
  it('loads further alerts without requiring a scroll event', async () => {
    listAlertEvents
      .mockResolvedValueOnce(Array.from({ length: 10 }, (_, index) => event(index + 1)))
      .mockResolvedValueOnce([])
    const wrapper = mountCard()
    await flushPromises()
    const more = wrapper
      .findAll('button')
      .find((button) => button.text() === 'admin.ops.alertEvents.loadMore')!
    await more.trigger('click')
    await flushPromises()
    expect(listAlertEvents).toHaveBeenLastCalledWith(expect.objectContaining({ before_id: 10 }))
    expect(wrapper.text()).not.toContain('admin.ops.alertEvents.loadMore')
    wrapper.unmount()
  })

  // A response from an older filter must not replace the visible selection.
  it('distinguishes all filter fields and keeps false for unsent email', async () => {
    let release!: (events: AlertEvent[]) => void
    listAlertEvents
      .mockReturnValueOnce(
        new Promise((resolve) => {
          release = resolve
        }),
      )
      .mockResolvedValue([event(2)])
    const wrapper = mountCard()
    const trigger = wrapper.get('button[aria-label="common.filter"]')
    expect(wrapper.findComponent(FilterField).exists()).toBe(false)
    await trigger.trigger('click')
    await flushPromises()
    const controls = wrapper.findAllComponents(FilterField)
    expect(controls.map((control) => control.props('label'))).toEqual([
      'admin.ops.alertEvents.triggerTime',
      'admin.ops.alertEvents.table.severity',
      'admin.ops.alertEvents.table.status',
      'admin.ops.alertEvents.table.email',
    ])
    await controls[1].get('[data-value="P1"]').trigger('click')
    await controls[2].get('[data-value="firing"]').trigger('click')
    await controls[3].get('[data-value="false"]').trigger('click')
    expect(trigger.text()).toBe('3')
    await flushPromises()
    expect(listAlertEvents).toHaveBeenLastCalledWith(
      expect.objectContaining({ severity: 'P1', status: 'firing', email_sent: false }),
    )
    release([event(9)])
    await flushPromises()
    expect(wrapper.text()).toContain('告警 2')
    expect(wrapper.text()).not.toContain('告警 9')
    await controls[0].get('[data-value="1h"]').trigger('click')
    expect(trigger.text()).toBe('4')
    listAlertEvents.mockClear()
    await wrapper.get('[data-testid="filter-reset"]').trigger('click')
    await flushPromises()
    expect(trigger.text()).toBe('')
    expect(listAlertEvents).toHaveBeenCalledTimes(1)
    expect(listAlertEvents).toHaveBeenLastCalledWith({ limit: 10, time_range: '24h' })
    wrapper.unmount()
  })

  // Initial loading and cursor append are delayed in desktop and narrow layouts.
  // The component must show the appropriate skeleton structure and keep earlier
  // alert rows visible during append.
  it.each([true, false])('桌面布局为 %s 时，首屏与追加加载保留各自的内容结构', async (desktop) => {
    viewport.desktop = desktop
    let finish!: (rows: AlertEvent[]) => void
    listAlertEvents.mockReturnValueOnce(
      new Promise((resolve) => {
        finish = resolve
      }),
    )
    const wrapper = mountCard()
    await flushPromises()

    expect(wrapper.find('[data-loading-skeleton]').exists()).toBe(true)
    expect(wrapper.text()).not.toContain('admin.ops.alertEvents.empty')
    if (desktop) {
      expect(wrapper.findAll('thead th')).toHaveLength(8)
      expect(wrapper.findAll('tbody tr')[0].findAll('td')).toHaveLength(8)
    } else {
      expect(wrapper.find('table').exists()).toBe(false)
    }

    finish(Array.from({ length: 10 }, (_, index) => event(index + 1)))
    await flushPromises()
    expect(wrapper.find('[data-loading-skeleton]').exists()).toBe(false)
    expect(wrapper.text()).toContain('告警 1')

    // Keep the append request pending so assertions can distinguish retained
    // alert rows from the loading skeleton at the list tail.
    listAlertEvents.mockReturnValueOnce(
      new Promise((resolve) => {
        finish = resolve
      }),
    )
    await wrapper.get('.overflow-y-auto').trigger('scroll')
    expect(listAlertEvents).toHaveBeenLastCalledWith(expect.objectContaining({ before_id: 10 }))
    expect(wrapper.text()).toContain('告警 1')
    expect(wrapper.find('[data-loading-skeleton]').exists()).toBe(true)
    if (desktop) expect(wrapper.findAll('tbody')[0].findAll('tr')).toHaveLength(10)

    finish([event(11)])
    await flushPromises()
    expect(wrapper.text()).toContain('告警 11')
    expect(wrapper.find('[data-loading-skeleton]').exists()).toBe(false)
    wrapper.unmount()
  })
})
