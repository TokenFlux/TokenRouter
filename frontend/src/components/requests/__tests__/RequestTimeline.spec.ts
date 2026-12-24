import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import RequestTimeline from '../RequestTimeline.vue'

// RequestTimeline.spec.ts tests the relationship between proportional intervals,
// keyboard-accessible phase labels, observed details and the payload summary.
vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))

const timing = {
  request_raw_bytes: 1048576,
  request_decoded_bytes: 4194304,
  upstream_request_bytes: 4198400,
  request_compressed: 1,
  request_body_read_ms: 2,
  preprocess_ms: 8,
  user_slot_wait_ms: 0,
  provider_slot_wait_ms: 0,
  request_body_decode_ms: 6,
  session_ms: 2,
  provider_prepare_ms: 15,
  provider_slot_acquired_ms: 10,
  upstream_started_ms: 25,
  upstream_get_conn_ms: 25,
  upstream_got_conn_ms: 110,
  upstream_wrote_request_ms: 200,
  upstream_first_response_byte_ms: 900,
  upstream_finished_ms: 948,
}

describe('request timeline', () => {
  it.each([
    [1, 'zstdDisabled'],
    [2, 'zstdBelowThreshold'],
    [3, 'zstdBusy'],
    [4, 'zstdMemoryLimit'],
    [5, 'zstdNoGain'],
    [6, 'zstdEncodeError'],
    [7, 'upstreamCompressed'],
    [8, 'zstdCanceled'],
    [null, 'upstreamIdentity'],
    [99, 'upstreamIdentity'],
  ] as const)('renders compression status %s for a failed dispatch', (code, label) => {
    const wrapper = mount(RequestTimeline, {
      props: {
        timing: {
          failed_at_ms: 10,
          upstream_request_compressed: code === 7 ? 1 : 0,
          upstream_request_compression_status: code,
        },
      },
    })
    expect(wrapper.text()).toContain('requests.timing.' + label)
    wrapper.unmount()
  })

  it('shows independent inbound and upstream compression without extending the timeline', async () => {
    const wrapper = mount(RequestTimeline, {
      props: {
        timing: {
          ...timing,
          request_compressed: 0,
          upstream_request_original_bytes: 8388608,
          upstream_request_compressed: 1,
          upstream_request_zstd_level: 3,
          upstream_request_compression_ms: 7,
        },
        duration: 1000,
      },
    })
    expect(wrapper.text()).toContain('requests.timing.compressedNo')
    expect(wrapper.text()).toContain('requests.timing.upstreamCompressed')
    expect(wrapper.text()).toContain('requests.timing.zstdLevel')
    expect(wrapper.text()).toContain('8.00MB')
    const gateway = wrapper.get<HTMLButtonElement>('[data-segment]')
    expect(gateway.element.style.width).toBe('2.5%')
    await gateway.trigger('click')
    expect(wrapper.text()).toContain('requests.timingNames.upstream_request_compression_ms')
    wrapper.unmount()
  })

  it('renders one scaled strip and distinguishes the longest interval from its end offset', () => {
    const wrapper = mount(RequestTimeline, { props: { timing, duration: 1000 } })
    const segments = wrapper.findAll<HTMLButtonElement>('[data-segment]')
    expect(segments.map((segment) => segment.element.style.width)).toEqual([
      '2.5%',
      '17.5%',
      '70%',
      '10%',
    ])
    expect(wrapper.text()).toContain('requests.totalDuration')
    expect(wrapper.text()).toContain('700ms · 70%')
    expect(wrapper.text()).not.toContain('requests.timingNames.upstream_first_response_byte_ms')
    expect(wrapper.text()).toContain('1.00MB')
    expect(wrapper.text().match(/4\.00MB/g)).toHaveLength(2)
    expect(wrapper.text()).not.toContain('requests.timing.sameSize')
    expect(wrapper.text()).toContain('requests.timing.compressedYes')
    expect(wrapper.text().indexOf('requests.requestSize')).toBeGreaterThan(
      wrapper.text().indexOf('requests.timing.phases.receive'),
    )
    wrapper.unmount()
  })

  it('links hover, selection, nested preparation steps and raw events in a single detail panel', async () => {
    const wrapper = mount(RequestTimeline, { props: { timing, duration: 1000 } })
    const gateway = wrapper.get('[data-phase="gateway"]')
    const send = wrapper.get('[data-segment="send"]')
    await gateway.trigger('mouseenter')
    const hoveredClasses = gateway.classes()
    expect(send.classes()).toContain('opacity-90')
    await gateway.trigger('mouseleave')
    expect(send.classes()).not.toContain('opacity-90')
    await gateway.trigger('click')
    expect(gateway.classes()).toEqual(hoveredClasses)
    expect(wrapper.get('[data-segment="gateway"]').attributes('aria-expanded')).toBe('true')
    const text = wrapper.get('[data-testid="timing-measurements"]').text()
    expect(text).toContain('requests.timingNames.provider_prepare_ms')
    expect(text).toContain('requests.timingNames.request_body_decode_ms')
    expect(text.indexOf('requests.timingNames.request_body_decode_ms')).toBeLessThan(
      text.indexOf('requests.timingNames.user_slot_wait_ms'),
    )
    expect(text).toContain('0ms')
    await send.trigger('click')
    expect(gateway.attributes('aria-expanded')).toBe('false')
    expect(wrapper.findAll('[data-testid="timing-measurements"]')).toHaveLength(1)
    expect(wrapper.text()).not.toContain('requests.timingNames.provider_prepare_ms')
    expect(wrapper.text()).toContain('85ms')
    expect(wrapper.text()).toContain('90ms')
    expect(wrapper.text()).toContain('requests.timingNames.upstream_wrote_request_ms')
    await wrapper.get('[data-phase="send"]').trigger('click')
    expect(wrapper.find('[data-testid="timing-measurements"]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('keeps sub-percent intervals selectable and preserves late events outside the request range', async () => {
    const wrapper = mount(RequestTimeline, {
      props: {
        timing: { upstream_started_ms: 1, upstream_finished_ms: 12000 },
        duration: 10000,
      },
    })
    expect(wrapper.get<HTMLButtonElement>('[data-segment="gateway"]').element.style.width).toBe(
      '0.01%',
    )
    await wrapper.get('[data-phase="exchange"]').trigger('click')
    expect(wrapper.text()).toContain('requests.timing.outside')
    expect(wrapper.text()).toContain('12.00s')
    wrapper.unmount()
  })

  it('shows an unsuccessful admission directly, without suggesting upstream work', () => {
    const wrapper = mount(RequestTimeline, {
      props: {
        timing: {
          timing_admitted: 0,
          request_body_read_ms: 3,
          preprocess_ms: 4,
          user_slot_wait_ms: 0,
          provider_slot_wait_ms: 30,
        },
      },
    })
    expect(wrapper.text()).toContain('requests.timing.notAdmitted')
    expect(wrapper.text()).toContain('37ms')
    expect(wrapper.text()).toContain('0ms')
    expect(wrapper.text()).not.toContain('requests.totalDuration')
    expect(wrapper.find('[data-segment]').exists()).toBe(false)
    wrapper.unmount()
  })

  it('shows partial legacy observations and never substitutes retired SSE fields', () => {
    const wrapper = mount(RequestTimeline, {
      props: {
        timing: {
          request_content_length: 8360000,
          upstream_first_sse_data_ms: 1500,
          first_visible_output_ms: 1060,
        },
      },
    })
    expect(wrapper.text()).toContain('7.97MB')
    expect(wrapper.text()).toContain('1.06s')
    expect(wrapper.text()).not.toContain('1.50s')
    expect(wrapper.text()).not.toContain('requests.timing.notAdmitted')
    wrapper.unmount()
  })
})
