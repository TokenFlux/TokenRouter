import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import { finishMotion, mockMotionEnvironment } from '@/__tests__/helpers/motion'
import RequestTimingDetails from '../RequestTimingDetails.vue'

// RequestTimingDetails.spec.ts tests actual teleported inspection, compact clock
// selection, payload grouping, stream filtering and keyboard dismissal.
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))
enableAutoUnmount(afterEach)
afterEach(() => vi.restoreAllMocks())

describe('usage timing inspector', () => {
  it('mounts the chart on demand and groups equal measured sizes and transport flags', async () => {
    const wrapper = mount(RequestTimingDetails, {
      props: {
        timing: {
          upstream_started_ms: 54,
          upstream_finished_ms: 5311,
          request_raw_bytes: 2048,
          request_decoded_bytes: 2048,
          upstream_request_bytes: 2048,
          request_compressed: 0,
          upstream_attempt_count: 2,
          upstream_connection_reused: true,
          upstream_wrote_request_error: true,
        },
      },
      global: { stubs: { Teleport: true } },
    })
    expect(wrapper.find('[data-testid="timing-detail-tooltip"]').exists()).toBe(false)
    await wrapper.get('[data-icon-trigger]').trigger('mouseenter')
    expect(wrapper.find('[data-testid="timing-detail-tooltip"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('requests.timing.upstreamEnd')
    expect(wrapper.text()).toContain('5.31s')
    expect(wrapper.text().match(/2\.0KB/g)).toHaveLength(1)
    expect(wrapper.text()).toContain('requests.timing.sameSize')
    expect(wrapper.text()).toContain('requests.timing.compressedNo')
    expect(wrapper.text()).toContain('requests.timing.phases.beforeRetry')
    expect(wrapper.text()).toContain('usage.timingReused')
    expect(wrapper.text()).toContain('usage.timingWriteError')
  })

  it('centers the trigger and keeps the chart intact until hover dismissal finishes', async () => {
    mockMotionEnvironment()
    const wrapper = mount(RequestTimingDetails, {
      attachTo: document.body,
      props: { timing: { upstream_started_ms: 10, upstream_finished_ms: 500 } },
      global: { stubs: { transition: false } },
    })
    const trigger = wrapper.get('[data-icon-trigger]')
    expect(trigger.classes()).toContain('self-center')
    await trigger.trigger('mouseenter')
    const button = wrapper.get('button[aria-haspopup="dialog"]')
    const panel = document.getElementById(button.attributes('aria-controls'))!
    const chart = panel.querySelector('[data-testid="timing-detail-tooltip"]')!
    await finishMotion(panel)
    await trigger.trigger('mouseleave')
    expect(button.attributes('aria-expanded')).toBe('false')
    expect(panel.contains(chart)).toBe(true)
    expect(panel.hasAttribute('inert')).toBe(true)
    await trigger.trigger('mouseenter')
    await finishMotion(panel)
    expect(panel.contains(chart)).toBe(true)
    await trigger.trigger('mouseleave')
    await finishMotion(panel)
    expect(panel.contains(chart)).toBe(false)
  })

  it('supports keyboard entry and dismissal and clears selection after closing', async () => {
    const wrapper = mount(RequestTimingDetails, {
      attachTo: document.body,
      props: { timing: { upstream_started_ms: 10, upstream_finished_ms: 500 } },
      global: { stubs: { transition: false } },
    })
    const button = wrapper.get('button[aria-haspopup="dialog"]')
    await button.trigger('keydown', { key: 'ArrowDown' })
    await nextTick()
    const panel = document.getElementById(button.attributes('aria-controls'))!
    expect(panel.contains(document.activeElement)).toBe(true)
    panel.querySelector<HTMLButtonElement>('[data-phase="gateway"]')!.click()
    await nextTick()
    expect(panel.querySelector('[data-testid="timing-measurements"]')).toBeTruthy()
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    await nextTick()
    expect(button.attributes('aria-expanded')).toBe('false')
    expect(document.activeElement).toBe(button.element)
    await finishMotion(panel)
    await button.trigger('click')
    expect(panel.querySelector('[data-testid="timing-measurements"]')).toBeNull()
    document.body.dispatchEvent(new Event('pointerdown', { bubbles: true }))
    await nextTick()
    expect(button.attributes('aria-expanded')).toBe('false')
  })

  it('shows incomplete admission details with measured zeros and suppresses inapplicable events', async () => {
    const wrapper = mount(RequestTimingDetails, {
      props: {
        timing: {
          timing_admitted: 0,
          request_body_read_ms: 3,
          user_slot_wait_ms: 0,
          timing_stream: 0,
          first_visible_output_ms: 1200,
        },
        stream: true,
      },
      global: { stubs: { Teleport: true } },
    })
    await wrapper.get('button[aria-haspopup]').trigger('click')
    expect(wrapper.text()).toContain('requests.timing.notAdmitted')
    expect(wrapper.text()).toContain('0ms')
    expect(wrapper.text()).not.toContain('requests.timingNames.first_visible_output_ms')
    expect(wrapper.text()).not.toContain('requests.timingNames.provider_slot_wait_ms')
  })
})
