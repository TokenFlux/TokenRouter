import { describe, expect, it } from 'vitest'
import { mount } from '@vue/test-utils'

import UsageSparkline from '../UsageSparkline.vue'

// UsageSparkline.spec.ts checks the production sparkline geometry from exact rendered path
// coordinates. It covers zero-based scaling, single-bucket visibility, and null observations
// so changes to the small chart retain its bucket positions and empty-data behavior.

// pathOf mounts a supplied series and returns its rendered SVG path data. Callers use inputs
// with present points; empty-series behavior is inspected directly through the component
// wrapper.
const pathOf = (values: Array<number | null>) =>
  mount(UsageSparkline, { props: { values } }).get('path[stroke="currentColor"]').attributes('d')

describe('UsageSparkline', () => {
  // A three-point series contains zero, a midpoint, and its maximum. The test checks the
  // exact padded SVG coordinates and evenly spaced bucket positions.
  it('按最大值等比缩放，最高点贴近顶部，0 贴近底部', () => {
    expect(pathOf([0, 5, 10])).toBe('M0.00 30.00 L50.00 16.00 L100.00 2.00')
  })

  it('uses the card color for the translucent area, line and endpoint', () => {
    const wrapper = mount(UsageSparkline, { props: { values: [0, 5] } })
    const area = wrapper.get('path[fill="currentColor"]')
    expect(Number(area.attributes('fill-opacity'))).toBe(0x20 / 255)
    expect(wrapper.get('path[fill="none"]').attributes('stroke')).toBe('currentColor')
    expect(wrapper.get('[data-testid="sparkline-end"]').classes()).toContain('bg-current')
  })

  // The series contains either all zeros or one nonzero bucket. The test protects a visible
  // horizontal line for both cases and the correct vertical level.
  it('全为 0 时画贴底平线，只有一个时段时画成横线', () => {
    expect(pathOf([0, 0])).toBe('M0.00 30.00 L100.00 30.00')
    expect(pathOf([3])).toBe('M0 2.00 L100 2.00')
  })

  // Null observations separate two present values, followed by entirely absent input cases.
  // The test protects gap-spanning paths and omission of paths when no observations exist.
  it('跳过 null 并连接前后时段，没有数据时不画线', () => {
    expect(pathOf([1, null, 1])).toBe('M0.00 2.00 L100.00 2.00')
    expect(
      mount(UsageSparkline, { props: { values: [null, null] } })
        .find('path')
        .exists(),
    ).toBe(false)
    expect(
      mount(UsageSparkline, { props: { values: [] } })
        .find('path')
        .exists(),
    ).toBe(false)
  })

  // Only the links touching a flagged bucket are dashed, and an idle interval
  // leaves the final observed zero disconnected from its previous neighbor.
  it('keeps low-sample links separate from normal segments and gaps', () => {
    const wrapper = mount(UsageSparkline, {
      props: {
        values: [4, 3, 1, 4, null, 0],
        spanGaps: false,
        lowSamples: [false, false, true, false, false, true],
      },
    })
    expect(wrapper.get('path[stroke]:not([stroke-dasharray])').attributes('d')).toBe(
      'M0.00 2.00 L20.00 9.00',
    )
    const dashed = wrapper.get('path[stroke-dasharray]')
    expect(dashed.attributes('d')).toBe('M20.00 9.00 L40.00 23.00 L60.00 2.00M100.00 30.00l0 0')
    expect(dashed.attributes('opacity')).toBe('0.5')
    expect(wrapper.get('path[fill="currentColor"]').attributes('d')).toBe(
      'M0.00 30 L0.00 2.00 L20.00 9.00 L40.00 23.00 L60.00 2.00 V30 Z',
    )
    expect(wrapper.get('[data-testid="sparkline-end"]').classes()).toContain('border-current')
  })

  it('closes each filled area at its own baseline and leaves isolated samples unfilled', async () => {
    const wrapper = mount(UsageSparkline, {
      props: { values: [2, 4, null, 4, 2], spanGaps: false },
    })
    expect(wrapper.get('path[fill="currentColor"]').attributes('d')).toBe(
      'M0.00 30 L0.00 16.00 L25.00 2.00 V30 ZM75.00 30 L75.00 2.00 L100.00 16.00 V30 Z',
    )
    await wrapper.setProps({ values: [2, null, 4] })
    expect(wrapper.find('path[fill="currentColor"]').exists()).toBe(false)
  })
})
