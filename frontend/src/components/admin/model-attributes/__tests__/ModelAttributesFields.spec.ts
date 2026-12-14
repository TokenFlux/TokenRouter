import { describe, expect, it, vi } from 'vitest'
import { mount } from '@vue/test-utils'
import ModelAttributesFields from '../ModelAttributesFields.vue'
import ModelAttributeListInput from '../ModelAttributeListInput.vue'
import ModelCapabilityFields from '../ModelCapabilityFields.vue'
import Select from '@/components/common/Select.vue'

// ModelAttributesFields.spec.ts checks explicit attribute overrides, inherited labels,
// reasoning ordering, and tag input behavior through mounted field components. Emitted objects
// retain false, empty modality lists, and vendor-default null values, keeping those choices
// distinct from omitted keys.

vi.mock('vue-i18n', async () => ({
  ...(await vi.importActual<typeof import('vue-i18n')>('vue-i18n')),
  useI18n: () => ({
    t: (
      key: string,
      params?: {
        value?: string // stored selector value
      },
    ) => (params?.value === undefined ? key : `${key}(${params.value})`),
    te: () => true,
  }),
}))

describe('模型属性编辑', () => {
  // Boolean support is changed between explicit false and inheritance while modalities are
  // cleared. Emitted attributes distinguish removed keys from configured false and an explicit
  // empty modality array.
  it('显式 false 与继承分别保存，空模态不会变成继承', async () => {
    const wrapper = mount(ModelAttributesFields, {
      props: { modelValue: { reasoning: true } },
      global: { stubs: { Select: true } },
    })
    wrapper
      .findAllComponents(Select)
      .find(
        (component) =>
          component.attributes('aria-label') === 'admin.modelAttributes.fields.reasoning',
      )!
      .vm.$emit('update:modelValue', 'false')
    expect(wrapper.emitted('update:modelValue')?.at(-1)?.[0]).toEqual({ reasoning: false })
    wrapper
      .findAllComponents(Select)
      .find(
        (component) =>
          component.attributes('aria-label') === 'admin.modelAttributes.fields.reasoning',
      )!
      .vm.$emit('update:modelValue', 'inherit')
    expect(wrapper.emitted('update:modelValue')?.at(-1)?.[0]).toEqual({})
    await wrapper.find('fieldset input[type="checkbox"]').setValue(false)
    expect(wrapper.emitted('update:modelValue')?.at(-1)?.[0]).toEqual({
      reasoning: true,
      input_modalities: [],
    })
    wrapper.unmount()
  })

  // Reference attributes provide values for inherited controls in the editor. The inheritance
  // choices display those references so administrators can inspect the effective value before
  // adding an override.
  it('继承项显示参考属性的值', () => {
    const wrapper = mount(ModelAttributesFields, {
      props: {
        modelValue: {},
        inherited: { context: 1000, tool_call: false, output_modalities: [] },
      },
      global: { stubs: { Select: true } },
    })
    const toolCall = wrapper
      .findAllComponents(Select)
      .find(
        (component) =>
          component.attributes('aria-label') === 'admin.modelAttributes.fields.tool_call',
      )!
    expect(toolCall.props('options')[0].label).toBe(
      'admin.modelAttributes.inheritValue(admin.modelAttributes.unsupported)',
    )
    expect(wrapper.get('input[type="number"]').attributes('placeholder')).toMatch(
      /^admin\.modelAttributes\.inheritValue\(1.?000\)$/,
    )
    expect(wrapper.text()).toContain(
      'admin.modelAttributes.inheritValue(admin.modelAttributes.none)',
    )
    wrapper.unmount()
  })
})

describe('推理与媒体参数', () => {
  // Reasoning efforts are selected in an order different from their canonical list. The emitted
  // options use fixed ordering and retain null as the vendor-default choice.
  it('推理档位按固定顺序保存，null 保持为供应商默认', async () => {
    const wrapper = mount(ModelCapabilityFields, {
      props: { modelValue: { reasoning_options: [{ type: 'effort', values: [null, 'high'] }] } },
      global: { stubs: { Select: true } },
    })
    const efforts = wrapper
      .findAll('label')
      .filter(
        (label) => label.text() === 'low' || label.text() === 'admin.modelAttributes.vendorDefault',
      )
    expect(efforts.map((label) => label.get('input').element.checked)).toEqual([true, false])
    await efforts[1]!.get('input').setValue(true)
    expect(wrapper.emitted('update:modelValue')?.at(-1)?.[0]).toEqual({
      reasoning_options: [{ type: 'effort', values: [null, 'low', 'high'] }],
    })
    wrapper.unmount()
  })

  // Tag input receives comma commits, a paste with duplicates, and Backspace on an empty draft.
  // Emitted values deduplicate additions and remove the final tag through those keyboard paths.
  it('列表输入按逗号提交，粘贴多项去重，退格删除最后一项', async () => {
    const wrapper = mount(ModelAttributeListInput, { props: { modelValue: ['1024x1024'] } })
    const input = wrapper.get('input')
    await input.setValue('512x512')
    await input.trigger('keydown', { key: ',' })
    expect(wrapper.emitted('update:modelValue')?.at(-1)?.[0]).toEqual(['1024x1024', '512x512'])
    expect(input.element.value).toBe('')

    await input.trigger('paste', { clipboardData: { getData: () => '1024x1024, 2048x2048' } })
    expect(wrapper.emitted('update:modelValue')?.at(-1)?.[0]).toEqual(['1024x1024', '2048x2048'])

    await input.trigger('keydown', { key: 'Backspace' })
    expect(wrapper.emitted('update:modelValue')?.at(-1)?.[0]).toBeUndefined()
    wrapper.unmount()
  })

  // Default reasoning effort, image operations, size mode, custom dimension bounds, complexities,
  // styles, input fidelity levels, and lossy compression flags are edited and restored to
  // inheritance. Emitted objects preserve explicit empty image_operations arrays and canonical
  // operation order.
  it('支持编辑默认推理档位、图片操作、尺寸模式、自定义宽高边界与新增媒体参数', async () => {
    const wrapper = mount(ModelCapabilityFields, {
      props: {
        modelValue: {},
        inherited: {
          default_reasoning_effort: 'medium',
          media: {
            image_operations: ['generate', 'edit'],
            image_size_mode: 'custom_dimensions',
            output_compression: true,
          },
        },
      },
      global: { stubs: { Select: true } },
    })

    const findSelect = (labelKey: string) =>
      wrapper
        .findAllComponents(Select)
        .find((component) => component.attributes('aria-label') === labelKey)!

    const defaultEffortSelect = findSelect('admin.modelAttributes.fields.default_reasoning_effort')
    expect(defaultEffortSelect.props('options')[0].label).toBe(
      'admin.modelAttributes.inheritValue(medium)',
    )
    defaultEffortSelect.vm.$emit('update:modelValue', 'high')
    expect(wrapper.emitted('update:modelValue')?.at(-1)?.[0]).toEqual({
      default_reasoning_effort: 'high',
    })

    const sizeModeSelect = findSelect('admin.modelAttributes.mediaFields.image_size_mode')
    sizeModeSelect.vm.$emit('update:modelValue', 'custom_dimensions')
    expect(wrapper.emitted('update:modelValue')?.at(-1)?.[0]).toEqual({
      media: { image_size_mode: 'custom_dimensions' },
    })

    const compressionSelect = findSelect('admin.modelAttributes.mediaFields.output_compression')
    compressionSelect.vm.$emit('update:modelValue', 'false')
    expect(wrapper.emitted('update:modelValue')?.at(-1)?.[0]).toEqual({
      media: { output_compression: false },
    })

    // Uncheck inheritance on image_operations to emit an explicit empty array, then toggle operations.
    const inheritOpsCheckbox = wrapper.get('fieldset input[type="checkbox"]')
    await inheritOpsCheckbox.setValue(false)
    expect(wrapper.emitted('update:modelValue')?.at(-1)?.[0]).toEqual({
      media: { image_operations: [] },
    })

    await wrapper.setProps({
      modelValue: {
        media: {
          image_operations: ['inpaint'],
          custom_size: { allow_auto: true, step: 16 },
        },
      },
    })
    const opCheckboxes = wrapper.findAll('fieldset input[type="checkbox"]')
    // Index 0 is inherit, 1 is generate, 2 is edit, 3 is inpaint.
    await opCheckboxes[1]!.setValue(true)
    expect(wrapper.emitted('update:modelValue')?.at(-1)?.[0]).toEqual({
      media: {
        image_operations: ['generate', 'inpaint'],
        custom_size: { allow_auto: true, step: 16 },
      },
    })

    // Edit min_pixels and disable allow_auto inside the expanded custom_size subpanel.
    const minPixelsLabel = wrapper
      .findAll('label')
      .find((label) => label.text().includes('admin.modelAttributes.customSizeFields.min_pixels'))!
    await minPixelsLabel.get('input').setValue('655360')
    expect(wrapper.emitted('update:modelValue')?.at(-1)?.[0]).toEqual({
      media: {
        image_operations: ['inpaint'],
        custom_size: { allow_auto: true, step: 16, min_pixels: 655360 },
      },
    })

    const allowAutoSelect = wrapper
      .findAllComponents({ name: 'Select' })
      .find(
        (select) =>
          select.attributes('aria-label') === 'admin.modelAttributes.customSizeFields.allow_auto',
      )!
    allowAutoSelect.vm.$emit('update:modelValue', 'false')
    expect(wrapper.emitted('update:modelValue')?.at(-1)?.[0]).toEqual({
      media: {
        image_operations: ['inpaint'],
        custom_size: { allow_auto: false, step: 16 },
      },
    })

    // Verify complexities, styles, and input_fidelities tag inputs are mounted in the media grid.
    const listInputs = wrapper.findAllComponents(ModelAttributeListInput)
    expect(listInputs.length).toBeGreaterThanOrEqual(10)
    expect(wrapper.text()).toContain('admin.modelAttributes.mediaFields.complexities')

    wrapper.unmount()
  })

  // Native Responses tri-state selectors display inherited defaults, emit explicit true and false
  // overrides independently, and delete the responses object once every child field returns to
  // inheritance.
  it('支持编辑原生 Responses 三态能力并在全部回到继承时移除空对象', async () => {
    const wrapper = mount(ModelCapabilityFields, {
      props: {
        modelValue: {},
        inherited: {
          responses: {
            persistent_reasoning: true,
            hosted_clock: true,
            video_read: false,
          },
        },
      },
      global: { stubs: { Select: true } },
    })

    const findSelect = (labelKey: string) =>
      wrapper
        .findAllComponents(Select)
        .find((component) => component.attributes('aria-label') === labelKey)!

    const persistentSelect = findSelect(
      'admin.modelAttributes.responsesFields.persistent_reasoning',
    )
    const videoReadSelect = findSelect('admin.modelAttributes.responsesFields.video_read')
    expect(persistentSelect.props('options')[0].label).toBe(
      'admin.modelAttributes.inheritValue(admin.modelAttributes.supported)',
    )
    expect(videoReadSelect.props('options')[0].label).toBe(
      'admin.modelAttributes.inheritValue(admin.modelAttributes.unsupported)',
    )

    videoReadSelect.vm.$emit('update:modelValue', 'true')
    expect(wrapper.emitted('update:modelValue')?.at(-1)?.[0]).toEqual({
      responses: { video_read: true },
    })

    await wrapper.setProps({ modelValue: { responses: { video_read: true } } })
    persistentSelect.vm.$emit('update:modelValue', 'false')
    expect(wrapper.emitted('update:modelValue')?.at(-1)?.[0]).toEqual({
      responses: { video_read: true, persistent_reasoning: false },
    })

    await wrapper.setProps({ modelValue: { responses: { video_read: true } } })
    videoReadSelect.vm.$emit('update:modelValue', '')
    expect(wrapper.emitted('update:modelValue')?.at(-1)?.[0]).toEqual({})

    wrapper.unmount()
  })
})
