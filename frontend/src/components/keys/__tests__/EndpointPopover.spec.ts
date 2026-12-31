import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { nextTick } from 'vue'

// The clipboard mock reports success while localized fixture messages let assertions
// distinguish the normal hint from copied feedback.
const copyToClipboard = vi.fn().mockResolvedValue(true)

const messages: Record<string, string> = {
  'keys.endpoints.copied': '已复制',
  'keys.endpoints.copiedHint': '已复制到剪贴板',
  'keys.endpoints.clickToCopy': '点击可复制此端点',
  'keys.endpoints.speedTest': '测速',
}

vi.mock('vue-i18n', () => ({
  useI18n: () => ({
    t: (key: string) => messages[key] ?? key,
  }),
}))

vi.mock('@/composables/useClipboard', () => ({
  useClipboard: () => ({
    copyToClipboard,
  }),
}))

import EndpointPopover from '../EndpointPopover.vue'

// EndpointPopover.spec.ts mounts the endpoint popover with deterministic translations and
// clipboard feedback. The cases verify that endpoint URLs use shared clickable-link
// styling, show descriptions through the shared HelpTooltip panel, and update hover and
// accessible copy hints after a successful clipboard write.

// visibleTooltips returns currently displayed HelpTooltip panels teleported to document.body.
function visibleTooltips(): HTMLElement[] {
  return Array.from(document.body.querySelectorAll<HTMLElement>('[role="tooltip"]')).filter(
    (el) => el.style.display !== 'none',
  )
}

describe('EndpointPopover', () => {
  // Retain the mounted wrapper so afterEach can release teleported tooltips and listeners.
  let wrapper: VueWrapper | null = null

  beforeEach(() => {
    vi.clearAllMocks()
  })

  afterEach(() => {
    wrapper?.unmount()
    wrapper = null
    document.body.innerHTML = ''
  })

  // MCP uses the shared list without the API diagnostics link.
  it('隐藏空列表，MCP 地址可单独关闭测速入口', async () => {
    wrapper = mount(EndpointPopover, { props: { endpoints: [], showSpeedTest: false } })
    expect(wrapper.find('div').exists()).toBe(false)
    await wrapper.setProps({
      endpoints: [
        { id: 'mcp', name: 'MCP', endpoint: 'https://router.example/mcp', description: '' },
      ],
    })
    expect(wrapper.text()).toBe('MCP|https://router.example/mcp')
    expect(wrapper.find('a').exists()).toBe(false)
  })

  // Identical URLs remain independent operations when the names differ.
  it('同址端点只在选中的条目上显示复制反馈', async () => {
    const endpoints = ['east', 'west'].map((id) => ({
      id,
      name: id,
      endpoint: 'https://api.example/v1',
      description: '',
    }))
    wrapper = mount(EndpointPopover, { props: { endpoints } })
    await wrapper.findAll('code')[1].trigger('click')
    await flushPromises()
    expect(wrapper.findAll('button').map((button) => button.attributes('aria-label'))).toEqual([
      '点击可复制此端点',
      '已复制到剪贴板',
    ])
  })

  // A configured endpoint includes descriptive text and a copy hint behind the
  // shared HelpTooltip trigger. The test protects displaying both lines in the shared
  // tooltip panel on hover while rejecting obsolete native title tooltips.
  it('将说明提示通过共享 HelpTooltip 渲染到 URL 上方而不是旧的 title 图标上', async () => {
    wrapper = mount(EndpointPopover, {
      attachTo: document.body,
      props: {
        endpoints: [
          { id: 'main', name: '主线路', endpoint: 'https://api.example.com/v1', description: '' },
          {
            id: 'backup',
            name: '备用线路',
            endpoint: 'https://backup.example.com/v1',
            description: '自定义说明',
          },
        ],
      },
    })

    const endpointButtons = wrapper.findAll('code[role="button"]')
    expect(endpointButtons).toHaveLength(2)
    expect(wrapper.text()).toBe(
      '主线路|https://api.example.com/v1备用线路|https://backup.example.com/v1',
    )
    expect(wrapper.findAll('a')).toHaveLength(2)
    expect(endpointButtons[0].classes()).toEqual(
      expect.arrayContaining([
        'text-link',
        'no-underline',
        'hover:underline',
        'focus-visible:underline',
      ]),
    )
    expect(endpointButtons[0].classes()).not.toContain('decoration-dashed')
    expect(endpointButtons[1].attributes('title')).toBeUndefined()
    expect(wrapper.find('[title="自定义说明"]').exists()).toBe(false)

    await wrapper.findAll('.group')[1].trigger('mouseenter')
    await nextTick()

    const tooltips = visibleTooltips()
    expect(tooltips).toHaveLength(1)
    expect(tooltips[0].classList.contains('tooltip-panel')).toBe(true)
    expect(tooltips[0].querySelector('.tooltip-caret')).not.toBeNull()
    expect(tooltips[0].textContent).toContain('自定义说明')
    expect(tooltips[0].textContent).toContain('点击可复制此端点')
  })

  // A successful clipboard operation follows a URL click while the endpoint tooltip
  // is hovered. The test checks the copied payload and verifies that both the visible shared
  // tooltip and the copy button aria-label switch to the copied confirmation.
  it('点击 URL 后会复制并切换共享提示与按钮标签为已复制提示', async () => {
    wrapper = mount(EndpointPopover, {
      attachTo: document.body,
      props: {
        endpoints: [
          { id: 'main', name: '主线路', endpoint: 'https://api.example.com/v1', description: '' },
        ],
      },
    })

    await wrapper.get('.group').trigger('mouseenter')
    await nextTick()
    expect(visibleTooltips()[0]?.textContent).toContain('点击可复制此端点')

    await wrapper.get('code[role="button"]').trigger('click')
    await flushPromises()
    await nextTick()

    expect(copyToClipboard).toHaveBeenCalledWith('https://api.example.com/v1', '已复制')
    expect(visibleTooltips()[0]?.textContent).toContain('已复制到剪贴板')
    expect(wrapper.find('button[aria-label="已复制到剪贴板"]').exists()).toBe(true)
  })
})
