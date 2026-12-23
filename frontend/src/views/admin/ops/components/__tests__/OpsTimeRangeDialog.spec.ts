import { mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { describe, expect, it } from 'vitest'
import DateTimePicker from '@/components/common/DateTimePicker.vue'
import zh from '@/i18n/locales/zh'
import OpsTimeRangeDialog from '../OpsTimeRangeDialog.vue'

// OpsTimeRangeDialog.spec.ts checks local picker values, API interval limits,
// and publication of complete timestamps only on explicit confirmation.
describe('OpsTimeRangeDialog', () => {
  // Both dashboard and log intervals use the same pair of controlled pickers.
  it('restores the local window and only applies valid ordered bounds', async () => {
    const start = new Date(2026, 0, 1, 9).toISOString()
    const end = new Date(2026, 0, 1, 10).toISOString()
    const wrapper = mount(OpsTimeRangeDialog, {
      props: { start, end },
      global: {
        plugins: [createI18n({ legacy: false, locale: 'zh', messages: { zh } })],
        stubs: { BaseDialog: { template: '<div><slot/><slot name="footer"/></div>' } },
      },
    })
    const [from, to] = wrapper.findAllComponents(DateTimePicker)
    expect(from.props('modelValue')).toBe('2026-01-01T09:00')
    expect(to.props('modelValue')).toBe('2026-01-01T10:00')
    const apply = wrapper.get('button.btn-primary')
    expect(apply.text()).toBe('确认')
    for (const invalid of ['', '2026-01-01T08:00', '2026-01-01T09:00', '2026-02-02T10:00']) {
      to.vm.$emit('update:modelValue', invalid)
      await wrapper.vm.$nextTick()
      expect(apply.attributes('disabled')).toBeDefined()
      expect(wrapper.get('[role="alert"]').text()).toContain('30')
    }
    expect(wrapper.emitted('apply')).toBeUndefined()
    to.vm.$emit('update:modelValue', '2026-01-01T10:00')
    await wrapper.vm.$nextTick()
    await apply.trigger('click')
    expect(wrapper.emitted('apply')).toEqual([[start, end]])
    wrapper.unmount()
  })
})
