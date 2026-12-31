import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import { nextTick } from 'vue'
import type { Group } from '@/api/groups.types'
import UseKeyModal from '../UseKeyModal.vue'
import Select from '@/components/common/Select.vue'

// UseKeyModal.spec.ts mounts key setup instructions against controlled group capability
// records and clipboard support. The suite exercises protocol-driven client and model
// selection, generated configuration content, and composite prefixed identifiers through the
// actual modal.

// The clipboard mock captures generated configuration while the mixed-group fixture supplies
// real model identifiers for each supported client protocol.
const { copy } = vi.hoisted(() => ({ copy: vi.fn().mockResolvedValue(true) }))
vi.mock('vue-i18n', async () => ({
  ...(await vi.importActual('vue-i18n')),
  useI18n: () => ({ t: (key: string) => key }),
}))
vi.mock('@/composables/useClipboard', () => ({ useClipboard: () => ({ copyToClipboard: copy }) }))
// mixedGroup pairs each model with its allowed protocol set so client switches can be
// checked against actual capability filtering.
const mixedGroup = {
  id: 7,
  name: 'Mixed',
  allowed_protocols: [
    'anthropic_messages',
    'openai_responses',
    'openai_responses_websocket',
    'gemini_generate_content',
  ],
  models: ['claude-custom', 'gpt-custom', 'gemini-custom'],
  model_protocols: {
    'claude-custom': ['anthropic_messages'],
    'gpt-custom': ['openai_responses', 'openai_responses_websocket'],
    'gemini-custom': ['gemini_generate_content'],
  },
} as Group
// create mounts client setup with a supplied group or the mixed-protocol fixture. Dialog and
// selection controls are stubbed while the production component generates the displayed
// configuration content.
const east = { id: 'east', name: 'East', endpoint: 'https://api.example.com/v1', description: '' }
const west = {
  id: 'west',
  name: 'West',
  endpoint: 'https://api.example.com/proxy/v1beta',
  description: '',
}
const create = (group: Group | null = mixedGroup, endpoints: (typeof east)[] | null = [east]) =>
  mount(UseKeyModal, {
    props: { show: true, apiKey: 'sk-example', endpoints, group },
    global: {
      stubs: { BaseDialog: { template: '<div><slot /></div>' }, Select: true, Toggle: true },
    },
  })
describe('按客户端能力配置 Key', () => {
  // A failed load must not generate any credentials. A confirmed empty
  // collection uses the site, and a single item displays the selected URL.
  it('只有确认空列表才回退到当前站点', async () => {
    const wrapper = create(mixedGroup, null)
    expect(wrapper.find('pre').exists()).toBe(false)
    expect(wrapper.text()).toContain('keys.endpoints.unavailable')
    await wrapper.setProps({ endpoints: [] })
    expect(wrapper.get('pre').text()).toContain(window.location.origin)
    wrapper.unmount()
    const single = create()
    expect(single.get('[data-testid="client-endpoint"]').text()).toContain(east.endpoint)
    single.unmount()
  })

  // Reordered rows retain the selected ID. Closing, changing the credential
  // or replacing a URL invalidates both files and the optional catalog action.
  it('每次打开、多线路切换密钥及地址变更都要重新选择', async () => {
    const wrapper = create(mixedGroup, [east, west])
    await wrapper.findAll('[role="tab"]')[1].trigger('click')
    const catalog = '[data-testid="copy-codex-catalog"]'
    const pick = async () => {
      wrapper.getComponent(Select).vm.$emit('update:modelValue', 'west')
      await nextTick()
    }
    expect(wrapper.find('pre').exists()).toBe(false)
    expect(wrapper.find(catalog).exists()).toBe(false)
    await pick()
    expect(wrapper.get('pre').text()).toContain('https://api.example.com/proxy/v1"')
    expect(wrapper.find(catalog).exists()).toBe(true)
    await wrapper.setProps({ endpoints: [{ ...west, name: 'New name' }, east] })
    expect(wrapper.get('pre').text()).toContain('https://api.example.com/proxy/v1"')
    await wrapper.setProps({ show: false })
    await wrapper.setProps({ show: true })
    expect(wrapper.find('pre').exists()).toBe(false)
    await pick()
    await wrapper.setProps({ apiKey: 'other-test-key' })
    expect(wrapper.find('pre').exists()).toBe(false)
    await pick()
    await wrapper.setProps({ endpoints: [{ ...west, endpoint: 'https://changed.example/v1' }] })
    expect(wrapper.find('pre').exists()).toBe(false)
    await wrapper.get('[data-testid="client-endpoint"] button').trigger('click')
    expect(wrapper.get('pre').text()).toContain('https://changed.example/v1')
    await wrapper.setProps({ endpoints: [] })
    expect(wrapper.find('pre').exists()).toBe(false)
    wrapper.unmount()
  })

  // A key without a bound group opens the setup modal. The test protects the group-selection
  // explanation and prevents generation of configuration from absent capabilities.
  it('未绑定分组时提示选组，不生成配置', () => {
    const wrapper = create(null)
    expect(wrapper.text()).toContain('keys.useKeyModal.noGroupDescription')
    expect(wrapper.find('pre').exists()).toBe(false)
  })
  // A mixed group offers several text protocols with different model capabilities. The test
  // checks client tabs and verifies that changing client selects an actual protocol-
  // compatible model.
  it('混合分组显示多个客户端并按协议筛选真实模型', async () => {
    const wrapper = create()
    expect(wrapper.findAll('[role="tab"]').map((tab) => tab.text())).toEqual([
      'Claude Code',
      'Codex CLI',
      'Gemini CLI',
      'Grok CLI',
      'OpenCode',
    ])
    expect(wrapper.findComponent(Select).props('options')).toEqual([
      { value: 'claude-custom', label: 'claude-custom' },
    ])
    expect(wrapper.get('pre').text()).toContain('claude-custom')
    await wrapper.findAll('[role="tab"]')[1].trigger('click')
    expect(wrapper.findComponent(Select).props('options')).toEqual([
      { value: 'gpt-custom', label: 'gpt-custom' },
    ])
    expect(wrapper.get('pre').text()).toContain('model = "gpt-custom"')
  })
  // The optional compatibility line uses the same deployment prefix and never
  // includes the credential or changes the normal generated configuration.
  it('单独复制旧版 Codex 兼容地址并保留部署前缀', async () => {
    const wrapper = create(mixedGroup, [west])
    const selector = '[data-testid="copy-codex-catalog"]'
    expect(wrapper.find(selector).exists()).toBe(false)
    await wrapper.findAll('[role="tab"]')[1].trigger('click')
    expect(wrapper.get('pre').text()).not.toContain('model_catalog_url')
    await wrapper.get(selector).trigger('click')
    expect(copy).toHaveBeenLastCalledWith(
      'model_catalog_url = "https://api.example.com/proxy/v1/models?format=codex"',
    )
    wrapper.unmount()
  })
  // A bound group has no requestable models in its catalog. The test protects the empty-
  // model explanation and rejects configuration containing an invented example model.
  it('没有可请求模型时不写入默认示例', () => {
    const wrapper = create({ ...mixedGroup, models: [] })
    expect(wrapper.find('pre').exists()).toBe(false)
    expect(wrapper.text()).toContain('keys.useKeyModal.noModels')
  })
  // The bound group changes after a model was selected in the modal. The test checks that
  // generated configuration uses the replacement catalog and drops the unavailable previous
  // model.
  it('切换分组后清除已失效的模型', async () => {
    const wrapper = create()
    await wrapper.setProps({
      group: {
        ...mixedGroup,
        models: ['custom'],
        model_protocols: { custom: ['anthropic_messages'] },
      },
    })
    await nextTick()
    expect(wrapper.get('pre').text()).toContain("ANTHROPIC_MODEL='custom'")
    expect(wrapper.get('pre').text()).not.toContain('claude-custom')
  })
  // A group exposes only a media protocol rather than text client capabilities. The test
  // protects the explanatory empty state and absence of generated text configuration.
  it('仅媒体入口不提供文本客户端配置', () => {
    const wrapper = create({ ...mixedGroup, allowed_protocols: ['openai_images_generations'] })
    expect(wrapper.find('[data-testid="no-text-protocols"]').exists()).toBe(true)
    expect(wrapper.find('pre').exists()).toBe(false)
  })
  // The user copies the configuration displayed by the selected client. The test checks the
  // clipboard receives the actual generated contents shown in the modal.
  it('复制实际生成内容', async () => {
    const wrapper = create()
    const button = wrapper
      .findAll('button')
      .find((button) => button.text() === 'keys.useKeyModal.copy')!
    await button.trigger('click')
    expect(copy).toHaveBeenCalledWith(wrapper.get('pre').text())
    wrapper.unmount()
  })
  // A composite key exposes a prefix binding with requestable models. The test checks the
  // displayed prefixed identifier and verifies that copying retains its routing prefix.
  it('复合 Key 示例使用可请求模型并复制带前缀的 ID', async () => {
    const wrapper = create(null)
    await wrapper.setProps({
      compositeGroups: [{ group_id: 7, prefix: 'shared', group: mixedGroup }],
    })
    expect(wrapper.text()).toContain('shared/claude-custom')
    expect(wrapper.text()).toContain('model_catalog_url')
    await wrapper.get('button').trigger('click')
    expect(copy).toHaveBeenCalledWith('shared/claude-custom')
    wrapper.unmount()
  })
})
