import { flushPromises, mount, type VueWrapper } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import ProviderTestModal from '../ProviderTestModal.vue'
import { ADMIN_UI_REQUEST_HEADER } from '@/api/adminUIRequest'

// ProviderTestModal.spec.ts checks provider test request construction and
// streamed result presentation across vendor modes. Controlled SSE readers
// expose text, images, decisions, failure ordering, and batch selection while
// assertions distinguish explicit protocol choices from persisted provider
// settings.

// getAvailableModels controls the administrator model choices while
// copyToClipboard records exported result content, keeping model selection and
// result copying observable without external services.
const { getAvailableModels, copyToClipboard } = vi.hoisted(() => ({
  getAvailableModels: vi.fn(),
  copyToClipboard: vi.fn(),
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    providers: {
      getAvailableModels,
    },
  },
}))

vi.mock('@/composables/useClipboard', () => ({
  useClipboard: () => ({
    copyToClipboard,
  }),
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  const messages: Record<string, string> = {
    'admin.providers.imagePromptDefault':
      'Generate a cute orange cat astronaut sticker on a clean pastel background.',
    'admin.providers.textPromptDefault': 'hi',
  }
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: Record<string, string | number>) => {
        if (key === 'admin.providers.imageReceived' && params?.count) {
          return `received-${params.count}`
        }
        return messages[key] || key
      },
    }),
  }
})

// createStreamResponse exposes supplied text chunks through a minimal fetch
// reader. Each read consumes the next encoded chunk and returns done after
// exhaustion; all readers from the response share that cursor.
function createStreamResponse(lines: string[]) {
  const encoder = new TextEncoder()
  const chunks = lines.map((line) => encoder.encode(line))
  let index = 0

  return {
    ok: true,
    body: {
      getReader: () => ({
        read: vi.fn().mockImplementation(async () => {
          if (index < chunks.length) {
            return { done: false, value: chunks[index++] }
          }
          return { done: true, value: undefined }
        }),
      }),
    },
  } as Response
}

// mountModal creates a hidden provider test dialog, defaulting to a Gemini API
// Key account. Callers open it after configuring responses; selector and
// textarea stubs expose model changes and prompt input.
function mountModal(
  provider: Record<string, unknown> = {
    id: 42,
    name: 'Gemini Image Test',
    platform: 'gemini',
    type: 'apikey',
    status: 'active',
  },
) {
  return mount(ProviderTestModal, {
    props: {
      show: false,
      provider,
    } as any,
    global: {
      stubs: {
        BaseDialog: { template: '<div><slot name="header-actions" /><slot /></div>' },
        Select: {
          props: [
            'disabled', // control rejects user interaction
            'modelValue', // current controlled input value
          ],
          emits: [
            'update:modelValue', // replacement controlled input value
          ],
          template:
            '<div class="select-stub" :data-disabled="disabled ? \'true\' : \'false\'"></div>',
        },
        PlatformIcon: true,
        TextArea: {
          props: [
            'modelValue', // current controlled input value
          ],
          emits: [
            'update:modelValue', // replacement controlled input value
          ],
          template:
            '<textarea class="textarea-stub" :value="modelValue" @input="$emit(\'update:modelValue\', $event.target.value)" />',
        },
        Icon: true,
      },
    },
  })
}

// chooseModel sends a model ID through the mounted selector update event.
// Awaiting its returned promise lets Vue apply that selection before callers
// start a test or inspect dependent controls.
async function chooseModel(wrapper: VueWrapper, id: string) {
  wrapper.getComponent('[data-testid="provider-test-model"]').vm.$emit('update:modelValue', id)
  await wrapper.vm.$nextTick()
}

describe('ProviderTestModal', () => {
  beforeEach(() => {
    getAvailableModels.mockResolvedValue([
      { id: 'gemini-2.0-flash', display_name: 'Gemini 2.0 Flash' },
      { id: 'gemini-2.5-flash-image', display_name: 'Gemini 2.5 Flash Image' },
      { id: 'gemini-3.1-flash-image', display_name: 'Gemini 3.1 Flash Image' },
    ])
    copyToClipboard.mockReset()
    Object.defineProperty(globalThis, 'localStorage', {
      value: {
        getItem: vi.fn((key: string) => (key === 'auth_token' ? 'test-token' : null)),
        setItem: vi.fn(),
        removeItem: vi.fn(),
        clear: vi.fn(),
      },
      configurable: true,
    })
    global.fetch = vi
      .fn()
      .mockResolvedValue(
        createStreamResponse([
          'data: {"type":"test_start","model":"gemini-2.5-flash-image"}\n',
          'data: {"type":"image","image_url":"data:image/png;base64,QUJD","mime_type":"image/png"}\n',
          'data: {"type":"test_complete","success":true}\n',
        ]),
      ) as any
  })

  afterEach(() => {
    vi.restoreAllMocks()
  })

  // A provider belongs to two groups with different model profiles. The list filter
  // selects the initial group, and switching the selector changes single and batch requests.
  it('carries the selected group into single and batch tests', async () => {
    const wrapper = mountModal({
      id: 42,
      name: 'Grouped provider',
      platform: 'gemini',
      type: 'apikey',
      group_ids: [59, 60],
      groups: [
        { id: 59, name: 'Images' },
        { id: 60, name: 'Text' },
      ],
    })
    await wrapper.setProps({ show: true, initialGroupId: 60 } as any)
    await flushPromises()
    expect(wrapper.getComponent('[data-testid="provider-test-group"]').props('modelValue')).toBe(60)
    await chooseModel(wrapper, 'gemini-2.5-flash-image')
    await (wrapper.vm as any).startTest()
    expect(JSON.parse((global.fetch as any).mock.calls[0][1].body).group_id).toBe(60)
    wrapper.getComponent('[data-testid="provider-test-group"]').vm.$emit('update:modelValue', 59)
    await wrapper.vm.$nextTick()
    ;(wrapper.vm as any).startBatch(['gemini-2.5-flash-image'], false)
    await flushPromises()
    expect(JSON.parse((global.fetch as any).mock.calls[1][1].body).group_id).toBe(59)
    await wrapper.setProps({ show: false })
    await wrapper.setProps({ show: true, initialGroupId: 99 } as any)
    await flushPromises()
    expect(wrapper.getComponent('[data-testid="provider-test-group"]').props('modelValue')).toBe(59)
    wrapper.unmount()
  })

  // A Jev run submits mixed decision questions and returns valid usage with
  // zero output tokens. Answers retain submitted questions, and structured,
  // JSON, log, and copy views expose the response.
  it('Jev 发送混合决策问题并展示概率、选择、评分和有效零用量', async () => {
    getAvailableModels.mockResolvedValue([])
    const response = {
      model: 'jev-1.13.0',
      answers: {
        available: { type: 'noul', noul: 0.95 },
        question_2: {
          type: 'choice',
          choice: 'a',
          confidence: 0.8,
          probabilities: { a: 0.8, b: 0.2 },
        },
        question_3: {
          type: 'score',
          score: 1,
          confidence: 0.9,
          probabilities: { 0: 0.1, 1: 0.9 },
          legend: 'low to high',
        },
      },
      usage: { input_tokens: 32, output_tokens: 0 },
    }
    global.fetch = vi
      .fn()
      .mockResolvedValue(
        createStreamResponse([
          'data: {"type":"test_start","model":"jev-latest"}\n',
          `data: ${JSON.stringify({ type: 'test_complete', success: true, data: { response, usage_valid: true } })}\n`,
        ]),
      ) as any
    const wrapper = mountModal({ id: 42, name: 'Jev', platform: 'jev', type: 'apikey' })
    await wrapper.setProps({ show: true })
    await flushPromises()
    expect(wrapper.get('[data-testid="provider-test-start"]').attributes('disabled')).toBeDefined()
    await chooseModel(wrapper, 'jev-latest')
    expect(wrapper.find('[data-testid="provider-test-prompt"]').exists()).toBe(false)
    expect(wrapper.getComponent('[data-testid="provider-test-protocol"]').props('disabled')).toBe(
      true,
    )
    expect(wrapper.text()).not.toContain('admin.providers.testDialog.metricFirstToken')
    await wrapper.get('[data-testid="systemone-state"]').setValue('service ready')
    for (const [index, type] of [
      [1, 'choice'],
      [2, 'score'],
    ] as const) {
      await wrapper.get('[data-testid="systemone-questions-add"]').trigger('click')
      wrapper
        .getComponent(`[data-testid="decision-type-${index}"]`)
        .vm.$emit('update:modelValue', type)
      await wrapper.vm.$nextTick()
      await wrapper
        .get(`[data-testid="decision-instructions-${index}"]`)
        .setValue('Evaluate this state')
    }
    await wrapper.get('[data-testid="provider-test-start"]').trigger('click')
    await flushPromises()
    const body = JSON.parse((global.fetch as any).mock.calls[0][1].body)
    expect(body).toMatchObject({
      model_id: 'jev-latest',
      test_type: 'decision',
      systemone: {
        state: 'service ready',
        questions: {
          available: { type: 'noul' },
          question_2: { type: 'choice', criteria: { a: '', b: '' } },
          question_3: { type: 'score', criteria: ['', ''] },
        },
      },
    })
    expect(body).not.toHaveProperty('prompt')
    expect(wrapper.get('[data-testid="decision-answer-available"]').text()).toContain('95.00%')
    expect(wrapper.get('[data-testid="decision-answer-question_2"]').text()).toContain('80.00%')
    expect(wrapper.get('[data-testid="decision-answer-question_3"]').text()).toContain(
      'low to high',
    )
    expect(wrapper.get('[data-testid="decision-answer-question_2"]').text()).toContain(
      'Evaluate this state',
    )
    expect(wrapper.find('[data-testid="decision-stale-input"]').exists()).toBe(false)
    await wrapper.get('[data-testid="decision-instructions-1"]').setValue('A different question')
    expect(wrapper.get('[data-testid="decision-stale-input"]').text()).toContain('inputChanged')
    expect(wrapper.get('[data-testid="decision-answer-question_2"]').text()).not.toContain(
      'A different question',
    )
    expect(wrapper.get('[data-testid="systemone-test-result"]').text()).toContain('jev-1.13.0')
    expect(wrapper.text()).not.toContain('admin.providers.decisionTest.usageUnknown')
    const outputPanel = wrapper.get('[data-testid="provider-test-output"]')
    expect(outputPanel.find('[data-testid="decision-answer-available"]').exists()).toBe(true)
    expect(wrapper.text()).toContain('admin.providers.decisionTest.metricUsage')
    expect(wrapper.text()).toContain('32 / 0')
    const jsonView = wrapper
      .findAll('[role="radio"]')
      .find(
        (button) =>
          button.text() === 'JSON' &&
          !button.element.closest('[data-testid="systemone-test-form"]'),
      )!
    await jsonView.trigger('click')
    expect(outputPanel.find('pre').text()).toContain('"answers"')
    await wrapper.get('button[aria-label="admin.providers.testDialog.copy"]').trigger('click')
    expect(copyToClipboard).toHaveBeenLastCalledWith(
      JSON.stringify(response, null, 2),
      'admin.providers.outputCopied',
    )
    await wrapper
      .findAll('[role="radio"]')
      .find((button) => button.text() === 'admin.providers.testDialog.viewLog')!
      .trigger('click')
    expect(outputPanel.text()).toContain('admin.providers.decisionTest.sending')
    expect(outputPanel.find('[data-testid="decision-answer-available"]').exists()).toBe(false)
    wrapper.unmount()
  })

  // Jev JSON state and question identifiers contain invalid inputs before
  // correction. Testing stays disabled until valid, and the request retains
  // the corrected state as an object.
  it('Jev 校验 JSON 状态与问题 ID，结构化状态按原类型发送', async () => {
    const wrapper = mountModal({ id: 42, name: 'Jev', platform: 'jev', type: 'apikey' })
    await wrapper.setProps({ show: true })
    await flushPromises()
    expect(wrapper.get('[data-testid="provider-test-start"]').attributes('disabled')).toBeDefined()
    await chooseModel(wrapper, 'jev-latest')
    const jsonButton = wrapper.findAll('[role="radio"]').find((button) => button.text() === 'JSON')!
    await jsonButton.trigger('click')
    await wrapper.get('[data-testid="systemone-state"]').setValue('false')
    expect(wrapper.get('[data-testid="provider-test-start"]').attributes('disabled')).toBeDefined()
    await wrapper.get('[data-testid="systemone-state"]').setValue('{"ready":true}')
    await wrapper.get('[data-testid="systemone-questions-add"]').trigger('click')
    await wrapper.get('[data-testid="decision-instructions-1"]').setValue('Ready?')
    await wrapper.get('[data-testid="decision-id-1"]').setValue('available')
    expect(wrapper.get('[data-testid="provider-test-start"]').attributes('disabled')).toBeDefined()
    await wrapper.get('[data-testid="decision-id-1"]').setValue('other')
    await wrapper.get('[data-testid="provider-test-start"]').trigger('click')
    await flushPromises()
    expect(JSON.parse((global.fetch as any).mock.calls[0][1].body).systemone.state).toEqual({
      ready: true,
    })
    wrapper.unmount()
  })

  // A Jev batch selects two models using the same decision form. Both requests
  // share the decision payload, and opening one row displays that model's
  // structured answer.
  it('Jev 批量测试共用决策问题并使用决策结果详情', async () => {
    getAvailableModels.mockResolvedValue([{ id: 'jev-latest' }, { id: 'jev-preview' }])
    global.fetch = vi.fn().mockImplementation(async (_url, options) => {
      const body = JSON.parse(options.body)
      return createStreamResponse([
        `data: ${JSON.stringify({ type: 'test_complete', success: true, data: { usage_valid: true, response: { model: body.model_id, answers: { available: { type: 'noul', noul: 0.7 } }, usage: { input_tokens: 3, output_tokens: 0 } } } })}\n`,
      ])
    }) as any
    const wrapper = mountModal({ id: 42, name: 'Jev', platform: 'jev', type: 'apikey' })
    await wrapper.setProps({ show: true })
    await flushPromises()
    ;(wrapper.vm as any).testScope = 'batch'
    const batch = (wrapper.vm as any).batch
    batch.setMany(['jev-latest', 'jev-preview'], true)
    await wrapper.vm.$nextTick()
    expect(wrapper.text()).not.toContain('admin.providers.testDialog.metricFirstToken')
    await wrapper.get('[data-testid="provider-batch-start"]').trigger('click')
    await flushPromises()
    const bodies = (global.fetch as any).mock.calls.map(([, options]: [unknown, RequestInit]) =>
      JSON.parse(String(options.body)),
    )
    expect(bodies.map((body: any) => body.model_id)).toEqual(['jev-latest', 'jev-preview'])
    expect(bodies[0].test_type).toBe('decision')
    expect(bodies[0].systemone).toEqual(bodies[1].systemone)
    batch.showDetail('jev-preview')
    await wrapper.vm.$nextTick()
    expect(wrapper.get('[data-testid="systemone-test-result"]').text()).toContain('jev-preview')
    expect(wrapper.get('[data-testid="decision-answer-available"]').text()).toContain('70.00%')
    wrapper.unmount()
  })

  // A Jev response has a valid zero probability but no valid usage. The answer
  // still displays zero percent while a separate message identifies unknown
  // usage.
  it('Jev 用量缺失时仍展示答案及用量提示', async () => {
    global.fetch = vi
      .fn()
      .mockResolvedValue(
        createStreamResponse([
          `data: ${JSON.stringify({ type: 'test_complete', success: true, data: { usage_valid: false, response: { model: 'jev-latest', answers: { available: { type: 'noul', noul: 0 } } } } })}\n`,
        ]),
      ) as any
    const wrapper = mountModal({ id: 42, name: 'Jev', platform: 'jev', type: 'apikey' })
    await wrapper.setProps({ show: true })
    await flushPromises()
    expect(wrapper.get('[data-testid="provider-test-start"]').attributes('disabled')).toBeDefined()
    await chooseModel(wrapper, 'jev-latest')
    await wrapper.get('[data-testid="provider-test-start"]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[data-testid="decision-answer-available"]').text()).toContain('0.00%')
    expect(wrapper.text()).toContain('admin.providers.decisionTest.usageUnknown')
    wrapper.unmount()
  })

  // The model catalog returns no entries for the provider. The dialog explains
  // the empty catalog and lets the administrator enter a custom model ID
  // through the selector.
  it('空目录提示配置型号，并允许手动输入测试', async () => {
    getAvailableModels.mockResolvedValue([])
    const wrapper = mountModal()
    await wrapper.setProps({ show: true })
    await flushPromises()
    expect(wrapper.get('[data-testid="provider-test-models-empty"]').text()).toContain(
      'admin.providers.testDialog.modelsEmpty',
    )
    expect(wrapper.get('[data-testid="provider-test-model"]').attributes('data-disabled')).toBe(
      'false',
    )
    await chooseModel(wrapper, 'custom-image-model')
    expect(wrapper.getComponent('[data-testid="provider-test-model"]').props('modelValue')).toBe(
      'custom-image-model',
    )
    wrapper.unmount()
  })

  // A Gemini image test uses an explicitly selected model and custom prompt.
  // The request carries image type, and the returned image event becomes a
  // preview with its data URL.
  it('gemini 图片模型测试会携带提示词并渲染图片预览', async () => {
    const wrapper = mountModal()
    await wrapper.setProps({ show: true })
    await flushPromises()
    await chooseModel(wrapper, 'gemini-3.1-flash-image')

    ;(wrapper.vm as any).testType = 'image'

    const promptInput = wrapper.find('textarea.textarea-stub')
    expect(promptInput.exists()).toBe(true)
    await promptInput.setValue('draw a tiny orange cat astronaut')

    const startButton = wrapper.find('[data-testid="provider-test-start"]')
    expect(startButton.exists()).toBe(true)

    await startButton.trigger('click')
    await flushPromises()
    await flushPromises()

    expect(global.fetch).toHaveBeenCalledTimes(1)
    const [, request] = (global.fetch as any).mock.calls[0]
    expect(JSON.parse(request.body)).toEqual({
      model_id: 'gemini-3.1-flash-image',
      prompt: 'draw a tiny orange cat astronaut',
      test_type: 'image',
    })

    const preview = wrapper.find('img[alt="admin.providers.imagePreviewAlt"]')
    expect(preview.exists()).toBe(true)
    expect(preview.attributes('src')).toBe('data:image/png;base64,QUJD')
  })

  // The Grok model catalog contains multiple model IDs. Selecting one sends
  // that exact ID with the default text prompt rather than choosing another
  // catalog entry.
  it('grok 提供商测试使用管理员选择的模型', async () => {
    getAvailableModels.mockResolvedValue([
      { id: 'grok-4.3', display_name: 'Grok 4.3' },
      { id: 'grok-build-0.1', display_name: 'Grok Build 0.1' },
    ])
    global.fetch = vi
      .fn()
      .mockResolvedValue(
        createStreamResponse([
          'data: {"type":"test_start","model":"grok-4.3"}\n',
          'data: {"type":"content","text":"ok"}\n',
          'data: {"type":"test_complete","success":true}\n',
        ]),
      ) as any

    const wrapper = mountModal({
      id: 13,
      name: 'Grok Provider',
      platform: 'grok',
      type: 'oauth',
      status: 'active',
    })
    await wrapper.setProps({ show: true })
    await flushPromises()
    await chooseModel(wrapper, 'grok-4.3')

    const startButton = wrapper.find('[data-testid="provider-test-start"]')
    expect(startButton.exists()).toBe(true)

    await startButton.trigger('click')
    await flushPromises()

    expect(global.fetch).toHaveBeenCalledTimes(1)
    const [, request] = (global.fetch as any).mock.calls[0]
    expect(JSON.parse(request.body)).toEqual({
      model_id: 'grok-4.3',
      prompt: 'hi',
      test_type: 'text',
    })
  })

  // An OpenAI API Key test selects Chat Completions independently of stored
  // routing settings. The request keeps its admin marker, while switching to
  // OAuth fixes the selector to Responses.
  it('OpenAI API Key 显式选择测试协议，保留管理请求标记且不影响提供商配置', async () => {
    const provider = {
      id: 42,
      name: 'Protocol test',
      platform: 'openai',
      type: 'apikey',
      status: 'active',
      extra: { openai_text_route_mode: 'force_responses' },
    }
    const wrapper = mountModal(provider)
    await wrapper.setProps({ show: true })
    await flushPromises()
    await chooseModel(wrapper, 'gpt-5.4')
    expect(wrapper.find('[data-testid="provider-test-protocol"]').exists()).toBe(true)
    ;(wrapper.vm as any).testProtocol = 'chat_completions'
    await (wrapper.vm as any).startTest()
    const request = (global.fetch as any).mock.calls[0][1]
    expect(JSON.parse(request.body).protocol).toBe('chat_completions')
    expect(request.headers[ADMIN_UI_REQUEST_HEADER]).toBe('1')
    expect(provider.extra.openai_text_route_mode).toBe('force_responses')
    expect(wrapper.find('[data-testid="provider-test-protocol"]').attributes('data-disabled')).toBe(
      'false',
    )
    await wrapper.setProps({ provider: { ...provider, type: 'oauth' } } as any)
    // Changing the same row to OAuth exercises the watcher that fixes the
    // protocol to Responses while retaining the disabled selector.
    expect(wrapper.find('[data-testid="provider-test-protocol"]').attributes('data-disabled')).toBe(
      'true',
    )
    expect((wrapper.vm as any).testProtocol).toBe('responses')
    wrapper.unmount()
  })

  // An OpenAI OAuth test selects native compaction mode. The prompt control is
  // hidden and the request carries compact mode with an empty prompt and text
  // test type.
  it('OpenAI 原生 V2 压缩探测会携带 compact 测试模式', async () => {
    getAvailableModels.mockResolvedValue([{ id: 'gpt-5.4', display_name: 'GPT-5.4' }])
    global.fetch = vi
      .fn()
      .mockResolvedValue(
        createStreamResponse(['data: {"type":"test_complete","success":true}\n']),
      ) as any

    const wrapper = mountModal({
      id: 42,
      name: 'OpenAI OAuth',
      platform: 'openai',
      type: 'oauth',
      status: 'active',
    })
    await wrapper.setProps({ show: true })
    await flushPromises()

    ;(wrapper.vm as any).selectedModelId = 'gpt-5.4'
    ;(wrapper.vm as any).testMode = 'compact'
    await wrapper.vm.$nextTick()
    expect(wrapper.find('[data-testid="provider-test-prompt"]').exists()).toBe(false)
    await (wrapper.vm as any).startTest()
    await flushPromises()

    expect(global.fetch).toHaveBeenCalledTimes(1)
    const [, request] = (global.fetch as any).mock.calls[0]
    expect(JSON.parse(request.body)).toMatchObject({
      model_id: 'gpt-5.4',
      prompt: '',
      test_type: 'text',
      mode: 'compact',
    })
  })

  // An OpenAI OAuth test selects legacy compaction compatibility mode. The
  // request uses legacy_compact with an empty prompt, and the prompt control
  // stays hidden.
  it('OpenAI 旧版 Compact 兼容性测试会携带 legacy_compact 模式', async () => {
    getAvailableModels.mockResolvedValue([{ id: 'gpt-5.4', display_name: 'GPT-5.4' }])
    global.fetch = vi
      .fn()
      .mockResolvedValue(
        createStreamResponse(['data: {"type":"test_complete","success":true}\n']),
      ) as any

    const wrapper = mountModal({
      id: 43,
      name: 'OpenAI legacy compact',
      platform: 'openai',
      type: 'oauth',
      status: 'active',
    })
    await wrapper.setProps({ show: true })
    await flushPromises()

    ;(wrapper.vm as any).selectedModelId = 'gpt-5.4'
    ;(wrapper.vm as any).testMode = 'legacy_compact'
    await wrapper.vm.$nextTick()
    expect(wrapper.find('[data-testid="provider-test-prompt"]').exists()).toBe(false)
    await (wrapper.vm as any).startTest()
    await flushPromises()

    const [, request] = (global.fetch as any).mock.calls[0]
    expect(JSON.parse(request.body)).toMatchObject({
      mode: 'legacy_compact',
      prompt: '',
      test_type: 'text',
    })
  })

  // A text test selects a custom model and edits its prompt. The outgoing body
  // retains the selected model, entered prompt, and explicit text test type.
  it('文字测试会发送自定义提示词和显式类型', async () => {
    getAvailableModels.mockResolvedValue([
      { id: 'gemini-custom-text', display_name: 'Custom text model' },
    ])
    global.fetch = vi
      .fn()
      .mockResolvedValue(
        createStreamResponse(['data: {"type":"test_complete","success":true}\n']),
      ) as any

    const wrapper = mountModal()
    await wrapper.setProps({ show: true })
    await flushPromises()
    await chooseModel(wrapper, 'gemini-custom-text')
    await wrapper.find('textarea.textarea-stub').setValue('say hello in one sentence')

    await wrapper.find('[data-testid="provider-test-start"]').trigger('click')
    await flushPromises()

    const [, request] = (global.fetch as any).mock.calls[0]
    expect(JSON.parse(request.body)).toMatchObject({
      model_id: 'gemini-custom-text',
      prompt: 'say hello in one sentence',
      test_type: 'text',
    })
  })

  // A Chinese vendor enables Chat Completions and Messages protocols.
  // Selecting one sends its test protocol, while choosing all omits the
  // protocol field for the server's combined test.
  it('国产平台可只测一个已启用协议，也可依次测试全部协议', async () => {
    getAvailableModels.mockResolvedValue([{ id: 'glm-4.7', display_name: 'GLM 4.7' }])
    global.fetch = vi
      .fn()
      .mockImplementation(async () =>
        createStreamResponse(['data: {"type":"test_complete","success":true}\n']),
      ) as any

    const wrapper = mountModal({
      id: 7,
      name: 'Zhipu',
      platform: 'zhipu',
      type: 'apikey',
      status: 'active',
      credentials: { upstream_protocols: ['anthropic_messages', 'openai_chat_completions'] },
    })
    await wrapper.setProps({ show: true })
    await flushPromises()
    await chooseModel(wrapper, 'glm-4.7')

    expect((wrapper.vm as any).testProtocol).toBe('chat_completions')
    expect(
      (wrapper.vm as any).protocolOptions.map(
        (item: { value: string /* selected option identifier */ }) => item.value,
      ),
    ).toEqual(['chat_completions', 'anthropic', 'all'])

    ;(wrapper.vm as any).testProtocol = 'anthropic'
    await (wrapper.vm as any).startTest()
    await flushPromises()
    expect(JSON.parse((global.fetch as any).mock.calls[0][1].body).protocol).toBe('anthropic')

    ;(wrapper.vm as any).testProtocol = 'all'
    await (wrapper.vm as any).startTest()
    await flushPromises()
    expect(JSON.parse((global.fetch as any).mock.calls[1][1].body)).not.toHaveProperty('protocol')
  })

  // A Chinese vendor enables only Responses in its native protocol set. The
  // protocol selector is disabled, and the test request omits an unnecessary
  // protocol override.
  it('只启用一个协议的国产平台不发送协议字段', async () => {
    const wrapper = mountModal({
      id: 8,
      name: 'Kimi',
      platform: 'kimi',
      type: 'apikey',
      status: 'active',
      credentials: { upstream_protocols: ['openai_responses'] },
    })
    await wrapper.setProps({ show: true })
    await flushPromises()
    await chooseModel(wrapper, 'kimi-k2.5')

    expect(wrapper.find('[data-testid="provider-test-protocol"]').attributes('data-disabled')).toBe(
      'true',
    )
    await (wrapper.vm as any).startTest()
    await flushPromises()
    expect(JSON.parse((global.fetch as any).mock.calls[0][1].body)).not.toHaveProperty('protocol')
  })

  // An OpenCode provider has disabled Responses, Chat, and Gemini. The choices must list
  // Auto followed only by the enabled protocols, because the server rejects tests for
  // disabled ones; choosing SystemOne switches to the decision form by protocol.
  it('offers OpenCode Auto plus enabled protocols and opens SystemOne by protocol', async () => {
    getAvailableModels.mockResolvedValue([{ id: 'minimax-m3' }])
    const wrapper = mountModal({
      id: 9,
      name: 'OpenCode',
      platform: 'opencode',
      type: 'apikey',
      status: 'active',
      credentials: { upstream_protocols: ['anthropic_messages', 'systemone'] },
    })
    await wrapper.setProps({ show: true })
    await flushPromises()

    expect(
      (wrapper.vm as any).protocolOptions.map(
        (item: { value: string /* selected option identifier */ }) => item.value,
      ),
    ).toEqual(['native', 'anthropic', 'systemone'])
    expect((wrapper.vm as any).testProtocol).toBe('native')
    expect(wrapper.find('[data-testid="systemone-test-form"]').exists()).toBe(false)

    ;(wrapper.vm as any).testProtocol = 'systemone'
    await flushPromises()
    expect(wrapper.find('[data-testid="systemone-test-form"]').exists()).toBe(true)
    wrapper.unmount()
  })

  // Stream events report the actual model, status log, content, and
  // completion. The dialog records timings, displays the answer and mapped
  // model, and exposes the status in log view.
  it('展示回复、实际模型和过程日志', async () => {
    getAvailableModels.mockResolvedValue([{ id: 'gpt-5.4', display_name: 'GPT-5.4' }])
    global.fetch = vi
      .fn()
      .mockResolvedValue(
        createStreamResponse([
          'data: {"type":"test_start","model":"gpt-5.4-mapped"}\n',
          'data: {"type":"status","text":"Testing connection through /v1/chat/completions"}\n',
          'data: {"type":"content","text":"hello"}\n',
          'data: {"type":"test_complete","success":true}\n',
        ]),
      ) as any

    const wrapper = mountModal({
      id: 9,
      name: 'OpenAI',
      platform: 'openai',
      type: 'apikey',
      status: 'active',
    })
    await wrapper.setProps({ show: true })
    await flushPromises()
    await chooseModel(wrapper, 'gpt-5.4')
    await wrapper.find('[data-testid="provider-test-start"]').trigger('click')
    await flushPromises()

    expect((wrapper.vm as any).singleRun.status).toBe('success')
    expect(wrapper.find('[data-testid="provider-test-output"]').text()).toContain('hello')
    expect(wrapper.text()).toContain('gpt-5.4-mapped')
    expect((wrapper.vm as any).singleRun.firstTokenMs).not.toBeNull()
    expect((wrapper.vm as any).singleRun.totalMs).not.toBeNull()

    const logButton = wrapper
      .findAll('button')
      .find((button) => button.text() === 'admin.providers.testDialog.viewLog')
    await logButton!.trigger('click')
    expect(wrapper.find('[data-testid="provider-test-output"]').text()).toContain(
      '/v1/chat/completions',
    )
  })

  // An error event precedes a later unsuccessful completion event. The run
  // remains failed with the first upstream error message instead of replacing
  // it with the later message.
  it('错误事件后补发的完成事件不会覆盖失败结果', async () => {
    global.fetch = vi
      .fn()
      .mockResolvedValue(
        createStreamResponse([
          'data: {"type":"error","error":"upstream 401"}\n',
          'data: {"type":"test_complete","success":false,"error":"later"}\n',
        ]),
      ) as any

    const wrapper = mountModal()
    await wrapper.setProps({ show: true })
    await flushPromises()
    await chooseModel(wrapper, 'gemini-2.0-flash')
    await (wrapper.vm as any).startTest()
    await flushPromises()

    expect((wrapper.vm as any).singleRun.status).toBe('error')
    expect((wrapper.vm as any).singleRun.errorMessage).toBe('upstream 401')
  })

  // A batch selects two of three catalog models and one fails. Only selected
  // models run, and retry requests only the failed model while retaining the
  // successful row.
  it('批量模型测试按所选模型逐个请求，并可重试失败的模型', async () => {
    getAvailableModels.mockResolvedValue([
      { id: 'model-a', display_name: 'A' },
      { id: 'model-b', display_name: 'B' },
      { id: 'model-c', display_name: 'C' },
    ])
    global.fetch = vi
      .fn()
      .mockImplementation(
        async (_url: string, request: { body: string /* serialized request JSON */ }) => {
          const model = JSON.parse(request.body).model_id
          return createStreamResponse(
            model === 'model-b'
              ? ['data: {"type":"error","error":"boom"}\n']
              : [
                  `data: {"type":"test_start","model":"${model}"}\n`,
                  'data: {"type":"content","text":"ok"}\n',
                  'data: {"type":"test_complete","success":true}\n',
                ],
          )
        },
      ) as any

    const wrapper = mountModal({
      id: 21,
      name: 'OpenAI',
      platform: 'openai',
      type: 'apikey',
      status: 'active',
    })
    await wrapper.setProps({ show: true })
    await flushPromises()

    ;(wrapper.vm as any).testScope = 'batch'
    await wrapper.vm.$nextTick()
    const batch = (wrapper.vm as any).batch
    expect([...batch.selected]).toEqual([])
    batch.toggle('model-a', true)
    batch.toggle('model-b', true)
    await wrapper.vm.$nextTick()
    await wrapper.find('[data-testid="provider-batch-start"]').trigger('click')
    await flushPromises()

    const requested = (global.fetch as any).mock.calls.map(
      (call: [string, { body: string /* serialized request JSON */ }]) => JSON.parse(call[1].body),
    )
    expect(
      requested
        .map((body: { model_id: string /* requested provider model */ }) => body.model_id)
        .sort(),
    ).toEqual(['model-a', 'model-b'])
    expect(
      requested.every(
        (body: {
          test_type: string // requested test category
          prompt: string // submitted text prompt
        }) => body.test_type === 'text' && body.prompt === 'hi',
      ),
    ).toBe(true)
    expect(batch.rows['model-a'].state).toBe('success')
    expect(batch.rows['model-b'].state).toBe('failed')
    expect(batch.rows['model-c']).toBeUndefined()

    await wrapper.find('[data-testid="provider-batch-retry"]').trigger('click')
    await flushPromises()
    expect((global.fetch as any).mock.calls).toHaveLength(3)
    expect(JSON.parse((global.fetch as any).mock.calls[2][1].body).model_id).toBe('model-b')
    expect(batch.rows['model-a'].state).toBe('success')
  })

  // A single-worker batch is stopped while its first request remains pending.
  // Releasing that request preserves its success and marks both unstarted
  // models stopped without issuing more requests.
  it('停止批量测试后未开始的模型标记为未执行', async () => {
    getAvailableModels.mockResolvedValue([
      { id: 'model-a', display_name: 'A' },
      { id: 'model-b', display_name: 'B' },
      { id: 'model-c', display_name: 'C' },
    ])
    // release starts as a no-op until the pending fetch installs its resolver.
    // The single-worker test calls it only after stopping admission, allowing
    // the active request to complete without starting queued models.
    let release: () => void = () => {}
    global.fetch = vi.fn().mockImplementation(async () => {
      // Hold the sole active request until the stop event reaches the
      // scheduler, then let its successful completion expose whether queued
      // admission resumes.
      await new Promise<void>((resolve) => {
        release = resolve
      })
      return createStreamResponse(['data: {"type":"test_complete","success":true}\n'])
    }) as any

    const wrapper = mountModal({
      id: 22,
      name: 'OpenAI',
      platform: 'openai',
      type: 'apikey',
      status: 'active',
    })
    await wrapper.setProps({ show: true })
    await flushPromises()
    ;(wrapper.vm as any).testScope = 'batch'
    const batch = (wrapper.vm as any).batch
    batch.setMany(['model-a', 'model-b', 'model-c'], true)
    batch.concurrency = 1
    await wrapper.vm.$nextTick()

    await wrapper.find('[data-testid="provider-batch-start"]').trigger('click')
    await flushPromises()
    expect(batch.running).toBe(true)
    await wrapper.find('[data-testid="provider-batch-stop"]').trigger('click')
    release()
    await flushPromises()

    expect((global.fetch as any).mock.calls).toHaveLength(1)
    expect(batch.rows['model-a'].state).toBe('success')
    expect(batch.rows['model-b'].state).toBe('stopped')
    expect(batch.rows['model-c'].state).toBe('stopped')
    expect(batch.running).toBe(false)
  })

  // Each supported platform opens with catalog entries but no administrator
  // selection. Testing remains disabled, and reopening clears an explicitly
  // chosen model rather than selecting a catalog default.
  it.each([
    'anthropic',
    'openai',
    'gemini',
    'grok',
    'kimi',
    'zhipu',
    'deepseek',
    'minimax',
    'qoder',
    'antigravity',
  ])('%s 测试打开后等待管理员选择，不默认选中目录中的 Sonnet', async (platform) => {
    getAvailableModels.mockResolvedValue([
      { id: '302ai/claude-sonnet-4-5-20250929', display_name: 'Claude Sonnet' },
      { id: 'custom-model', display_name: 'Custom Model' },
    ])
    const wrapper = mountModal({
      id: 91,
      name: 'Provider',
      platform,
      type: 'apikey',
      status: 'active',
    })
    await wrapper.setProps({ show: true })
    await flushPromises()
    expect(wrapper.getComponent('[data-testid="provider-test-model"]').props('modelValue')).toBe('')
    expect(wrapper.get('[data-testid="provider-test-start"]').attributes('disabled')).toBeDefined()
    await wrapper.get('[data-testid="provider-test-start"]').trigger('click')
    expect(global.fetch).not.toHaveBeenCalled()
    expect([...(wrapper.vm as any).batch.selected]).toEqual([])
    await chooseModel(wrapper, 'custom-model')
    expect(wrapper.getComponent('[data-testid="provider-test-model"]').props('modelValue')).toBe(
      'custom-model',
    )
    await wrapper.setProps({ show: false })
    await wrapper.setProps({ show: true })
    await flushPromises()
    expect(wrapper.getComponent('[data-testid="provider-test-model"]').props('modelValue')).toBe('')
    wrapper.unmount()
  })

  // Selecting standalone DeepSeek OCR or TTS endpoints hides model selection
  // and submits tool-specific purpose, voice_id, and uploaded file bytes.
  // Returned audio events must render inside an HTML audio player element.
  it('supports standalone DeepSeek OCR upload and TTS audio playback without selecting a model', async () => {
    getAvailableModels.mockResolvedValue([])
    global.fetch = vi
      .fn()
      .mockResolvedValueOnce(
        createStreamResponse([
          'data: {"type":"test_start","model":"deepseek-ocr"}\n',
          'data: {"type":"content","text":"{\\"page_count\\":1}"}\n',
          'data: {"type":"test_complete","success":true}\n',
        ]),
      )
      .mockResolvedValueOnce(
        createStreamResponse([
          'data: {"type":"test_start","model":"deepseek-tts"}\n',
          'data: {"type":"audio","audio_url":"data:audio/wav;base64,UklGRg==","mime_type":"audio/wav"}\n',
          'data: {"type":"content","text":"TTS audio synthesized"}\n',
          'data: {"type":"test_complete","success":true}\n',
        ]),
      ) as any

    const wrapper = mountModal({
      id: 77,
      name: 'DeepSeek Tools',
      platform: 'deepseek',
      type: 'apikey',
      status: 'active',
      credentials: {
        upstream_protocols: [
          'openai_chat_completions',
          'deepseek_search',
          'deepseek_fetch',
          'deepseek_ocr',
          'deepseek_tts',
          'deepseek_asr',
        ],
      },
    })
    await wrapper.setProps({ show: true })
    await flushPromises()

    // Switch to DeepSeek OCR: model selector disappears and Start Test becomes enabled.
    wrapper
      .getComponent('[data-testid="provider-test-protocol"]')
      .vm.$emit('update:modelValue', 'deepseek_ocr')
    await wrapper.vm.$nextTick()
    expect(wrapper.find('[data-testid="provider-test-model"]').exists()).toBe(false)
    expect(
      wrapper.get('[data-testid="provider-test-start"]').attributes('disabled'),
    ).toBeUndefined()

    wrapper
      .getComponent('[data-testid="provider-test-ocr-purpose"]')
      .vm.$emit('update:modelValue', 'text_recognition')
    await wrapper.vm.$nextTick()

    const fileInput = wrapper.get('[data-testid="provider-test-tool-file"]')
    const sampleFile = new File([new Uint8Array([137, 80, 78, 71])], 'invoice.png', {
      type: 'image/png',
    })
    Object.defineProperty(sampleFile, 'arrayBuffer', {
      value: async () => new Uint8Array([137, 80, 78, 71]).buffer,
    })
    Object.defineProperty(fileInput.element, 'files', {
      value: [sampleFile],
      configurable: true,
    })
    await fileInput.trigger('change')
    await flushPromises()

    await wrapper.get('[data-testid="provider-test-start"]').trigger('click')
    await flushPromises()

    const firstCallBody = JSON.parse((global.fetch as any).mock.calls[0][1].body as string)
    expect(firstCallBody).toMatchObject({
      model_id: '',
      prompt: '',
      protocol: 'deepseek_ocr',
      deepseek_tool: {
        purpose: 'text_recognition',
        file_name: 'invoice.png',
        mime_type: 'image/png',
        file_base64: btoa(String.fromCharCode(137, 80, 78, 71)),
      },
    })

    // Switch to DeepSeek TTS: custom Voice ID submits and returned audio renders <audio>.
    wrapper
      .getComponent('[data-testid="provider-test-protocol"]')
      .vm.$emit('update:modelValue', 'deepseek_tts')
    await wrapper.vm.$nextTick()
    await wrapper.get('[data-testid="provider-test-tts-voice"]').setValue('luna')
    await wrapper.get('[data-testid="provider-test-start"]').trigger('click')
    await flushPromises()

    const secondCallBody = JSON.parse((global.fetch as any).mock.calls[1][1].body as string)
    expect(secondCallBody).toMatchObject({
      model_id: '',
      protocol: 'deepseek_tts',
      deepseek_tool: {
        voice_id: 'luna',
      },
    })
    const audioEl = wrapper.get('[data-testid="provider-test-audio"]')
    expect(audioEl.attributes('src')).toBe('data:audio/wav;base64,UklGRg==')
    wrapper.unmount()
  })

  it('sends image search probes without a model and keeps image inputs scoped to the selected mode', async () => {
    getAvailableModels.mockResolvedValue([])
    const send = vi
      .fn()
      .mockImplementation(async () =>
        createStreamResponse([
          'data: {"type":"test_start","model":"deepseek-search"}\n',
          'data: {"type":"image","image_url":"https://example.org/full","thumbnail_url":"https://example.org/thumb"}\n',
          'data: {"type":"content","text":"search results"}\n',
          'data: {"type":"test_complete","success":true}\n',
        ]),
      )
    global.fetch = send
    const wrapper = mountModal({
      id: 77,
      name: 'DeepSeek Search',
      platform: 'deepseek',
      type: 'apikey',
      status: 'active',
      credentials: { upstream_protocols: ['deepseek_search'] },
    })
    await wrapper.setProps({ show: true })
    await flushPromises()
    const chooseMode = async (value: string) => {
      wrapper
        .getComponent('[data-testid="provider-test-search-type"]')
        .vm.$emit('update:modelValue', value)
      await wrapper.vm.$nextTick()
    }
    const submit = async () => {
      await wrapper.get('[data-testid="provider-test-start"]').trigger('click')
      await flushPromises()
      return JSON.parse(send.mock.calls.at(-1)![1].body)
    }
    expect(wrapper.find('[data-testid="provider-test-model"]').exists()).toBe(false)
    await chooseMode('image_to_image')
    const address = wrapper.get('[data-testid="provider-test-search-url"]')
    await address.setValue('https://user:pass@example.org/a')
    expect(wrapper.get('[data-testid="provider-test-start"]').attributes('disabled')).toBeDefined()
    await address.setValue('https://example.org/a?sig=%2F')
    expect(wrapper.find('[data-testid="provider-test-tool-file"]').exists()).toBe(false)
    await wrapper.get('[data-testid="provider-test-search-crop"]').setValue(true)
    await wrapper.get('[data-testid="provider-test-search-x_min"]').setValue('1')
    expect(wrapper.get('[data-testid="provider-test-start"]').attributes('disabled')).toBeDefined()
    await wrapper.get('[data-testid="provider-test-search-x_min"]').setValue('0.15')
    await wrapper.get('[data-testid="provider-test-search-content"]').setValue(true)
    expect(await submit()).toEqual({
      model_id: '',
      test_type: 'text',
      protocol: 'deepseek_search',
      prompt: '',
      deepseek_tool: {
        search_type: 'image_to_image',
        image_url: 'https://example.org/a?sig=%2F',
        need_content: true,
        region: { x_min: 0.15, y_min: 0, x_max: 1, y_max: 1 },
      },
    })
    const preview = wrapper.get('img[alt="admin.providers.imagePreviewAlt"]')
    expect(preview.attributes('src')).toBe('https://example.org/thumb')
    await preview.trigger('click')
    expect(
      document.body
        .querySelector('img[alt="admin.providers.imageLightboxAlt"]')
        ?.getAttribute('src'),
    ).toBe('https://example.org/full')

    await address.setValue('')
    const file = wrapper.get('[data-testid="provider-test-tool-file"]')
    expect(file.attributes('accept')).toContain('.gif')
    Object.defineProperty(file.element, 'files', {
      value: [
        {
          name: 'query.gif',
          type: 'image/gif',
          size: 3,
          arrayBuffer: async () => new Uint8Array([71, 73, 70]).buffer,
        },
      ],
    })
    await file.trigger('change')
    await flushPromises()
    expect(address.attributes('disabled')).toBeDefined()
    await wrapper.get('textarea.textarea-stub').setValue('similar')
    const byFile = await submit()
    expect(byFile.prompt).toBe('similar')
    expect(byFile.deepseek_tool.file_base64).toBe('R0lG')
    expect(byFile.deepseek_tool.image_url).toBeUndefined()
    await chooseMode('text_to_image')
    expect((await submit()).deepseek_tool).toEqual({
      search_type: 'text_to_image',
      need_content: true,
    })
    await chooseMode('image_to_image')
    expect(
      wrapper.get('[data-testid="provider-test-search-url"]').attributes('disabled'),
    ).toBeUndefined()
    expect(wrapper.find('[data-testid="provider-test-tool-file-clear"]').exists()).toBe(false)
    wrapper.unmount()
  })

  // Tool-only DeepSeek providers expose only their enabled standalone tools and
  // omit both batch scope and the multi-text all-protocol option. Mixed providers
  // with two text endpoints still offer "all" and require selecting a chat model.
  it('omits all-protocol on tool-only DeepSeek providers while keeping model requirement on mixed providers', async () => {
    getAvailableModels.mockResolvedValue([])
    const toolOnlyWrapper = mountModal({
      id: 78,
      name: 'DeepSeek Tool Only',
      platform: 'deepseek',
      type: 'apikey',
      status: 'active',
      credentials: {
        upstream_protocols: ['deepseek_ocr', 'deepseek_asr'],
      },
    })
    await toolOnlyWrapper.setProps({ show: true })
    await flushPromises()
    const toolOnlyOptions = (toolOnlyWrapper.vm as any).protocolOptions as Array<{
      value: string // protocol option identifier
    }>
    expect(toolOnlyOptions.map((opt) => opt.value)).toEqual(['deepseek_ocr', 'deepseek_asr'])
    expect(toolOnlyWrapper.find('[data-testid="provider-test-model"]').exists()).toBe(false)
    expect(
      toolOnlyWrapper.get('[data-testid="provider-test-start"]').attributes('disabled'),
    ).toBeUndefined()
    toolOnlyWrapper.unmount()

    const mixedWrapper = mountModal({
      id: 79,
      name: 'DeepSeek Mixed',
      platform: 'deepseek',
      type: 'apikey',
      status: 'active',
      credentials: {
        upstream_protocols: ['openai_chat_completions', 'anthropic_messages', 'deepseek_ocr'],
      },
    })
    await mixedWrapper.setProps({ show: true })
    await flushPromises()
    mixedWrapper
      .getComponent('[data-testid="provider-test-protocol"]')
      .vm.$emit('update:modelValue', 'all')
    await mixedWrapper.vm.$nextTick()
    expect(mixedWrapper.find('[data-testid="provider-test-model"]').exists()).toBe(true)
    expect(
      mixedWrapper.get('[data-testid="provider-test-start"]').attributes('disabled'),
    ).toBeDefined()
    mixedWrapper.unmount()
  })

  // Legacy OpenCode records without saved upstream_protocols exclude standalone
  // DeepSeek tools, and batch scope filters out tool protocols on mixed records.
  // Empty, oversized, or canceled local file reads keep error recovery intact.
  it('excludes DeepSeek tools from legacy OpenCode, validates uploads, and isolates batch scope', async () => {
    getAvailableModels.mockResolvedValue([{ id: 'deepseek-chat', display_name: 'DeepSeek Chat' }])

    const opencodeWrapper = mountModal({
      id: 80,
      name: 'Legacy OpenCode',
      platform: 'opencode',
      type: 'apikey',
      status: 'active',
    })
    await opencodeWrapper.setProps({ show: true })
    await flushPromises()
    const opencodeOptions = (opencodeWrapper.vm as any).protocolOptions as Array<{
      value: string // protocol option identifier
    }>
    expect(opencodeOptions.some((opt) => opt.value.startsWith('deepseek_'))).toBe(false)
    opencodeWrapper.unmount()

    const mixedWrapper = mountModal({
      id: 81,
      name: 'DeepSeek Mixed Batch',
      platform: 'deepseek',
      type: 'apikey',
      status: 'active',
      credentials: {
        upstream_protocols: ['openai_chat_completions', 'deepseek_ocr'],
      },
    })
    await mixedWrapper.setProps({ show: true })
    await flushPromises()
    mixedWrapper
      .getComponent('[data-testid="provider-test-protocol"]')
      .vm.$emit('update:modelValue', 'deepseek_ocr')
    await mixedWrapper.vm.$nextTick()

    // 0-byte file must display fileEmpty error, disable Start Test, and expose clear button.
    const fileInput = mixedWrapper.get('[data-testid="provider-test-tool-file"]')
    const emptyFile = new File([], 'empty.png', { type: 'image/png' })
    Object.defineProperty(fileInput.element, 'files', {
      value: [emptyFile],
      configurable: true,
    })
    await fileInput.trigger('change')
    await flushPromises()
    expect(mixedWrapper.text()).toContain('admin.providers.deepseekToolTest.fileEmpty')
    expect(
      mixedWrapper.get('[data-testid="provider-test-start"]').attributes('disabled'),
    ).toBeDefined()
    await mixedWrapper.get('[data-testid="provider-test-tool-file-clear"]').trigger('click')
    await mixedWrapper.vm.$nextTick()
    expect(mixedWrapper.text()).not.toContain('admin.providers.deepseekToolTest.fileEmpty')
    expect(
      mixedWrapper.get('[data-testid="provider-test-start"]').attributes('disabled'),
    ).toBeUndefined()

    // >10 MB file must display fileTooLarge error.
    const largeFile = new File(['x'], 'huge.pdf', { type: 'application/pdf' })
    Object.defineProperty(largeFile, 'size', { value: 11 * 1024 * 1024 })
    Object.defineProperty(fileInput.element, 'files', {
      value: [largeFile],
      configurable: true,
    })
    await fileInput.trigger('change')
    await flushPromises()
    expect(mixedWrapper.text()).toContain('admin.providers.deepseekToolTest.fileTooLarge')
    await mixedWrapper.get('[data-testid="provider-test-tool-file-clear"]').trigger('click')

    // Stale arrayBuffer completion after clearUploadedToolFile must be ignored.
    let resolveSlowRead!: (buf: ArrayBuffer) => void
    const slowFile = new File([new Uint8Array([1, 2, 3])], 'slow.png', { type: 'image/png' })
    Object.defineProperty(slowFile, 'arrayBuffer', {
      value: () =>
        new Promise<ArrayBuffer>((resolve) => {
          resolveSlowRead = resolve
        }),
    })
    Object.defineProperty(fileInput.element, 'files', {
      value: [slowFile],
      configurable: true,
    })
    const changePromise = fileInput.trigger('change')
    await mixedWrapper.vm.$nextTick()
    ;(mixedWrapper.vm as any).clearUploadedToolFile()
    resolveSlowRead(new Uint8Array([1, 2, 3]).buffer)
    await changePromise
    await flushPromises()
    expect((mixedWrapper.vm as any).uploadedToolFile).toBeNull()

    // Switching to batch scope filters out deepseek_ocr and resets protocol to chat_completions.
    const batchRadio = mixedWrapper
      .findAll('[role="radio"]')
      .find((btn) => btn.text() === 'admin.providers.testDialog.scopeBatch')!
    await batchRadio.trigger('click')
    await mixedWrapper.vm.$nextTick()
    const batchOptions = (mixedWrapper.vm as any).protocolOptions as Array<{
      value: string // protocol option identifier
    }>
    expect(batchOptions.map((opt) => opt.value)).toEqual(['chat_completions'])
    expect((mixedWrapper.vm as any).testProtocol).toBe('chat_completions')
    mixedWrapper.unmount()
  })
})
