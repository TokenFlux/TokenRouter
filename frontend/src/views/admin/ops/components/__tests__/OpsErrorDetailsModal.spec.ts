import { createPinia, setActivePinia } from 'pinia'
import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { createI18n } from 'vue-i18n'
import OpsErrorDetailsModal from '../OpsErrorDetailsModal.vue'
import RequestIdSearch from '@/components/common/RequestIdSearch.vue'
import SearchInput from '@/components/common/SearchInput.vue'
import { SEARCH_DEBOUNCE_MS } from '@/constants/ui'
import zhLocale from '@/i18n/locales/zh'

// OpsErrorDetailsModal.spec.ts exercises both error lists with real search and
// selection controls, checking visible labels against the resulting API filters.

// Mock API calls capture query parameters sent by OpsErrorDetailsModal without
// performing network requests.
const mocks = vi.hoisted(() => ({
  listRequestErrors: vi.fn(),
  listUpstreamErrors: vi.fn(),
}))

vi.mock('@/api/admin/ops', () => ({ default: mocks, opsAPI: mocks }))

// i18n compiles Chinese operational strings so trigger aria-labels and
// parameterized selected-status labels render their production text.
const i18n = createI18n({
  legacy: false,
  locale: 'zh',
  messages: { zh: zhLocale as any },
})

// mountModal opens the request list with both the header actions and body visible.
async function mountModal() {
  const wrapper = mount(OpsErrorDetailsModal, {
    attachTo: document.body,
    props: { show: false, timeRange: '1h', errorType: 'request' },
    global: {
      plugins: [i18n],
      stubs: {
        BaseDialog: {
          props: ['show'],
          template: '<div v-if="show"><slot name="header-actions" /><slot /></div>',
        },
        MotionTransition: { template: '<div><slot /></div>' },
        OpsErrorLogTable: true,
        IpGeoBatchToolbar: true,
      },
    },
  })
  await wrapper.setProps({ show: true })
  await flushPromises()
  return wrapper
}

// choose clicks a teleported option and returns the menu labels for the opened field.
async function choose(
  wrapper: Awaited<ReturnType<typeof mountModal>>,
  field: string,
  label: string,
) {
  await wrapper.get(`button[aria-label="${field}"]`).trigger('click')
  await flushPromises()
  const options = Array.from(document.querySelectorAll<HTMLElement>('[role="option"]'))
  const labels = options.map((el) => el.textContent?.trim())
  expect(labels).toContain(label)
  options[labels.indexOf(label)].click()
  await flushPromises()
  return labels
}

describe('OpsErrorDetailsModal filters', () => {
  beforeEach(() => {
    setActivePinia(createPinia())
    vi.resetAllMocks()
    mocks.listRequestErrors.mockResolvedValue({ items: [], total: 0 })
    mocks.listUpstreamErrors.mockResolvedValue({ items: [], total: 0 })
  })

  afterEach(() => vi.useRealTimers())

  // Keyword edits debounce in the current interval. An ID draft must not escape
  // into other queries before Enter, and clearing it must restore the interval.
  it('uses the shared search inputs and keeps partial and exact ID searches distinct', async () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] })
    const wrapper = await mountModal()
    const keyword = wrapper.getComponent(SearchInput).get('input')
    const requestId = wrapper.getComponent(RequestIdSearch).get('input')
    expect(keyword.attributes('placeholder')).toContain('错误消息')
    expect(requestId.attributes('placeholder')).toContain('回车')
    expect(wrapper.findAll('input.input.input-has-icon')).toHaveLength(3)
    expect(wrapper.findAll('.input-icon-wrap .input-icon')).toHaveLength(3)
    expect(wrapper.get('input[aria-label="上游事件码"]').attributes('title')).toContain('HTTP')

    mocks.listRequestErrors.mockClear()
    await requestId.setValue('  req-1  ')
    await keyword.setValue('  timeout  ')
    expect(mocks.listRequestErrors).not.toHaveBeenCalled()
    await vi.advanceTimersByTimeAsync(SEARCH_DEBOUNCE_MS)
    expect(mocks.listRequestErrors).toHaveBeenCalledTimes(1)
    expect(mocks.listRequestErrors.mock.lastCall?.[0]).toMatchObject({
      q: 'timeout',
      time_range: '1h',
    })
    expect(mocks.listRequestErrors.mock.lastCall?.[0].request_id).toBeUndefined()

    await requestId.trigger('keydown.enter')
    expect(mocks.listRequestErrors.mock.lastCall?.[0]).toMatchObject({
      q: 'timeout',
      request_id: 'req-1',
    })
    expect(mocks.listRequestErrors.mock.lastCall?.[0].time_range).toBeUndefined()
    expect(wrapper.text()).toContain('不限时间范围')
    await wrapper.get('button[aria-label="清除请求 ID"]').trigger('click')
    expect(mocks.listRequestErrors.mock.lastCall?.[0].time_range).toBe('1h')

    // Reset also discards an unsubmitted ID and any pending debounced search.
    await requestId.setValue('pending')
    await keyword.setValue('pending')
    mocks.listRequestErrors.mockClear()
    await wrapper.get('button.btn-secondary').trigger('click')
    await vi.advanceTimersByTimeAsync(SEARCH_DEBOUNCE_MS)
    expect(mocks.listRequestErrors).toHaveBeenCalledTimes(1)
    expect(mocks.listRequestErrors.mock.lastCall?.[0].q).toBeUndefined()
    expect(wrapper.getComponent(RequestIdSearch).get('input').element.value).toBe('')
    wrapper.unmount()
  })

  // Phase and ownership must stay identifiable after selection. The SLA
  // selector is shared by both lists and sends the original API values.
  it('names the phase, owner and SLA filters and preserves their query values', async () => {
    const wrapper = await mountModal()
    expect(wrapper.get('button[aria-label="阶段"]').text()).toBe('全部错误阶段')
    expect(wrapper.get('button[aria-label="归属方"]').text()).toBe('全部错误归属方')
    expect(wrapper.get('button[aria-label="SLA 统计范围"]').text()).toBe('计入 SLA 统计')

    await choose(wrapper, '阶段', '提供商认证')
    await choose(wrapper, '归属方', '提供商')
    expect(await choose(wrapper, 'SLA 统计范围', '不计入 SLA 统计')).toEqual([
      '计入 SLA 统计',
      '不计入 SLA 统计',
      '全部错误',
    ])
    expect(wrapper.get('button[aria-label="阶段"]').text()).toBe('错误阶段：提供商认证')
    expect(wrapper.get('button[aria-label="归属方"]').text()).toBe('错误归属方：提供商')
    expect(mocks.listRequestErrors.mock.lastCall?.[0]).toMatchObject({
      phase: 'provider_auth',
      error_owner: 'provider',
      view: 'excluded',
    })

    await wrapper.setProps({ errorType: 'upstream' })
    expect(wrapper.get('button[aria-label="SLA 统计范围"]').text()).toBe('计入 SLA 统计')
    await choose(wrapper, 'SLA 统计范围', '全部错误')
    expect(mocks.listUpstreamErrors.mock.lastCall?.[0].view).toBe('all')
    expect(mocks.listUpstreamErrors.mock.lastCall?.[0].phase).toBeUndefined()
    expect(mocks.listUpstreamErrors.mock.lastCall?.[0].error_owner).toBeUndefined()
    wrapper.unmount()
  })

  // Both status dropdowns can select the same numeric code, including 200.
  // Retain the status source on each button and send independent parameters.
  it('exposes distinct localized accessible names and retains status type labels after selection', async () => {
    const wrapper = await mountModal()
    const clientTrigger = wrapper.get('button[aria-label="客户端状态码"]')
    const upstreamTrigger = wrapper.get('button[aria-label="上游状态码"]')
    expect(wrapper.findAll('button[aria-label="Select option"]')).toHaveLength(0)
    for (const field of ['客户端状态码', '上游状态码']) {
      expect(await choose(wrapper, field, '429')).toEqual(expect.arrayContaining(['200', '413']))
    }

    expect(clientTrigger.text()).toContain('客户端状态码：429')
    expect(upstreamTrigger.text()).toContain('上游状态码：429')
    const eventFilter = wrapper.get('input[aria-label="上游事件码"]')
    await eventFilter.setValue('413， 429,413')
    await flushPromises()
    expect(mocks.listRequestErrors).toHaveBeenLastCalledWith(
      expect.objectContaining({
        status_codes: '429',
        upstream_status_codes: '429',
        upstream_event_status_codes: '413,429',
      }),
    )

    // An incomplete edit or invalid code never replaces a valid server filter.
    mocks.listRequestErrors.mockClear()
    await eventFilter.setValue('413,4')
    expect(eventFilter.attributes('aria-invalid')).toBe('false')
    for (const invalid of ['200', '600', '600,4']) {
      await eventFilter.setValue(invalid)
      expect(eventFilter.attributes('aria-invalid')).toBe('true')
    }
    expect(mocks.listRequestErrors).not.toHaveBeenCalled()
    await eventFilter.trigger('blur')
    expect((eventFilter.element as HTMLInputElement).value).toBe('413,429')

    // Switching lists starts from a fresh selection. Clearing only the event
    // predicate must also remove it from the next upstream query.
    expect(wrapper.find('button[aria-label="阶段"]').exists()).toBe(true)
    expect(wrapper.find('button[aria-label="归属方"]').exists()).toBe(true)
    await wrapper.setProps({ errorType: 'upstream' })
    await flushPromises()
    const upstreamFilter = wrapper.get('input[aria-label="上游事件码"]')
    expect((upstreamFilter.element as HTMLInputElement).value).toBe('')
    expect(wrapper.find('button[aria-label="阶段"]').exists()).toBe(false)
    expect(wrapper.find('button[aria-label="归属方"]').exists()).toBe(false)
    expect(mocks.listUpstreamErrors.mock.lastCall?.[0].view).toBe('errors')
    expect(mocks.listUpstreamErrors.mock.lastCall?.[0].phase).toBeUndefined()
    expect(mocks.listUpstreamErrors.mock.lastCall?.[0].error_owner).toBeUndefined()
    expect(mocks.listUpstreamErrors.mock.lastCall?.[0].upstream_event_status_codes).toBeUndefined()
    await choose(wrapper, '上游状态码', '0（上游凭证获取失败）')
    expect(wrapper.get('button[aria-label="上游状态码"]').text()).toBe('0（上游凭证获取失败）')
    expect(mocks.listUpstreamErrors.mock.lastCall?.[0].upstream_status_codes).toBe('0')
    await upstreamFilter.setValue('422')
    await flushPromises()
    expect(mocks.listUpstreamErrors.mock.lastCall?.[0].upstream_event_status_codes).toBe('422')
    await upstreamFilter.setValue('')
    await flushPromises()
    expect(mocks.listUpstreamErrors.mock.lastCall?.[0].upstream_event_status_codes).toBeUndefined()
    wrapper.unmount()
  })
})
