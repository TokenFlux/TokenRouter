import { defineComponent } from 'vue'
import { shallowMount } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'
import RequestDetailCard from '../RequestDetailCard.vue'
import requests from '@/i18n/locales/en/requests'
import type { RequestDetail } from '@/api/requests'

// RequestDetailCard.spec.ts tests identifier ownership, provider labels, and timing
// captions in the detail card. Shallow mounting keeps the card selection logic active
// while nested presentation components and identifier links are replaced for text assertions.

vi.mock('vue-i18n', async (importOriginal) => ({
  ...(await importOriginal<typeof import('vue-i18n')>()),
  useI18n: () => ({
    t: (key: string, params?: unknown) => {
      const value = key
        .split('.')
        .reduce<unknown>(
          (node, part) =>
            node && typeof node === 'object' ? (node as Record<string, unknown>)[part] : undefined,
          { requests },
        )
      if (typeof value !== 'string') return key
      // Named placeholders such as {source} are filled the way vue-i18n fills them.
      const named = params && typeof params === 'object' ? (params as Record<string, unknown>) : {}
      return value.replace(/\{(\w+)\}/g, (match, name: string) =>
        name in named ? String(named[name]) : match,
      )
    },
  }),
}))

vi.mock('@/composables/useBalanceDisplay', () => ({
  useBalanceDisplay: () => ({ formatBalanceAmount: (value: number) => String(value) }),
}))

// renderDetail shallow-mounts a request card with a supplied detail record. Identifier
// links render plain values so ownership assertions can inspect the card text independently
// of navigation controls.
function renderDetail(item: RequestDetail) {
  return shallowMount(RequestDetailCard, {
    props: { item },
    global: {
      stubs: {
        RequestIdLink: defineComponent({
          props: [
            'value', // complete request identifier text
          ],
          template: '<span>{{ value }}</span>',
        }),
      },
    },
  })
}

// detail returns a fresh completed request fixture with empty usage and error arrays.
function detail(): RequestDetail {
  return {
    request_id: 'local',
    started_at: '2026-10-17T10:00:00Z',
    method: 'POST',
    path: '/v1/responses',
    state: 'completed',
    legacy: false,
    usage: [],
    errors: [],
  }
}

describe('RequestDetailCard identifiers', () => {
  // The request inspector keeps stream event codes distinct from the HTTP
  // and logical error fields, without inferring missing historical codes.
  it('shows recorded event codes on attempts and errors only', () => {
    const wrapper = renderDetail({
      ...detail(),
      attempts: [
        { number: 1, status_code: 200, upstream_event_status_code: 413 },
        { number: 2, status_code: 413, upstream_event_status_code: null },
      ],
      errors: [
        {
          id: 11,
          status_code: 200,
          logical_status_code: 422,
          upstream_event_status_code: 413,
          phase: 'upstream',
        },
        { id: 12, status_code: 413, phase: 'upstream' },
      ],
    })
    expect(wrapper.text().match(/admin\.ops\.errorLog\.upstreamEventStatus/g)).toHaveLength(2)
    expect(wrapper.get('ol li').text()).toContain('413')
    expect(wrapper.text()).toContain('422')
    wrapper.unmount()
  })

  // Identifiers include matched attempt ownership and unmatched aliases with source
  // metadata. The test protects placement under the owning attempt, with the configured
  // provider names displayed on both the attempt and the unmatched identifier.
  it('shows owned identifiers on their attempt and lists each identifier once', () => {
    const item = detail()
    item.provider_names = { 7: 'Primary upstream', 8: 'Alternate upstream' }
    item.attempts = [
      {
        number: 1,
        provider_id: 7,
        upstream_request_id: 'chosen',
        upstream_request_id_header: 'X-Client-Request-Id',
      },
    ]
    item.aliases = [
      { kind: 'caller', value: 'client', source: 'X-Client-Request-ID' },
      {
        kind: 'upstream_request',
        value: 'chosen',
        source: 'X-Client-Request-Id',
        attempt_number: 1,
        provider_id: 7,
      },
      {
        kind: 'response',
        value: 'resp_result',
        source: 'response.id',
        attempt_number: 1,
        provider_id: 7,
      },
      {
        kind: 'upstream_request',
        value: 'chosen',
        source: 'X-Request-Id',
        attempt_number: 2,
        provider_id: 8,
      },
    ]
    const wrapper = renderDetail(item)
    const attempt = wrapper.get('ol li')
    expect(attempt.text()).toContain('Primary upstream')
    expect(attempt.text()).not.toContain('Provider #7')
    const [attemptDetails, related] = wrapper.findAll('dl').slice(-2)
    expect(attemptDetails.text()).toContain('Upstream request ID')
    expect(attemptDetails.text()).toContain('from X-Client-Request-Id')
    expect(attemptDetails.text()).toContain('Response ID')
    expect(attemptDetails.text()).toContain('resp_result')
    expect(related.findAll('dd')).toHaveLength(2)
    expect(related.text()).toContain('Caller request ID')
    expect(related.text()).toContain('from X-Client-Request-ID')
    expect(related.text()).toContain('from X-Request-Id · Alternate upstream · Attempt #2')
    expect(related.text()).not.toContain('resp_result')
  })

  // Several provider authentication failures have no attempt number recorded. The test
  // protects retaining every failure reason, the unnumbered label, and numeric provider
  // labels for attempts whose names are missing.
  it('shows multiple unnumbered provider failures', () => {
    const item = detail()
    item.attempts = [
      {
        number: 0,
        provider_id: 7,
        outcome: 'failed',
        stage: 'provider_auth',
        reason: 'first failure',
      },
      {
        number: 0,
        provider_id: 8,
        outcome: 'failed',
        stage: 'provider_auth',
        reason: 'second failure',
      },
    ]
    const wrapper = renderDetail(item)
    expect(wrapper.text()).toContain('Provider authentication error')
    expect(wrapper.text()).toContain('first failure')
    expect(wrapper.text()).toContain('second failure')
    expect(wrapper.text()).toContain('Provider #7')
    expect(wrapper.text()).toContain('Provider #8')
    expect(wrapper.text()).toContain('Unnumbered')
    expect(wrapper.text()).not.toContain('#0')
  })

  // A historical unclassified identifier happens to begin with a response-like prefix. The
  // test protects its recorded classification and unknown source instead of inferring
  // response identity.
  it('does not infer historical response identity from a prefix', () => {
    const item = detail()
    item.aliases = [{ kind: 'upstream', value: 'resp_historical' }]
    const wrapper = renderDetail(item)
    expect(wrapper.text()).toContain('Upstream identifier (unclassified)')
    expect(wrapper.text()).toContain('Source not recorded')
    expect(wrapper.text()).not.toContain('Response ID')
    expect(wrapper.text()).toContain('resp_historical')
  })

  // A request first has one failure timeline, then gains usage performance data. The test
  // protects the single-timeline title and separate captions when several timelines
  // coexist.
  it('titles one failure timeline and captions several timelines', () => {
    const item = detail()
    item.failure_timings = { upstream_started_ms: 12 }
    expect(renderDetail(item).find('section h3').text()).toBe('Failure timing')

    item.usage = [
      {
        id: 3,
        model: 'model-a',
        input_tokens: 1,
        output_tokens: 1,
        actual_cost: 0,
        timings: {
          ttft_mode: 'first_output',
          upstream_stream: true,
          values: { attempt_number: 2, upstream_started_ms: 40 },
        },
      },
    ]
    const wrapper = renderDetail(item)
    expect(wrapper.find('section h3').text()).toBe('Timing')
    expect(wrapper.text()).toContain('Failure timing')
    expect(wrapper.text()).toContain('model-a · Attempt #2')
  })

  // Failover requests can convert on a failed attempt and succeed via native
  // passthrough, while expired historical records retain conversion metadata only
  // on usage_logs. The card must show per-attempt conversion details without
  // duplicating identical snapshots in Usage, and fall back to Usage on legacy rows.
  it('renders per-attempt protocol conversion without duplicating matched usage and falls back on legacy rows', () => {
    const item = detail()
    const conversion = {
      mode: 'ir_converted' as const,
      client_protocol: 'anthropic_messages',
      upstream_protocol: 'gemini_generate_content',
      dialect: 'gemini',
      replay_scheme: 'gemini',
      loss_counts: {
        cache_mark_dropped: 2,
        replay_token_dropped: 1,
      },
    }
    item.attempts = [
      {
        number: 1,
        provider_id: 7,
        outcome: 'completed',
        status_code: 200,
        protocol_conversion: conversion,
      },
      {
        number: 2,
        provider_id: 8,
        outcome: 'completed',
        status_code: 200,
      },
    ]
    item.usage = [
      {
        id: 11,
        model: 'claude-sonnet-4-5',
        input_tokens: 100,
        output_tokens: 20,
        actual_cost: 0.01,
        protocol_conversion: conversion,
        timings: {
          ttft_mode: 'first_output',
          upstream_stream: true,
          values: { attempt_number: 1, upstream_started_ms: 10 },
        },
      },
    ]

    const wrapper = renderDetail(item)
    const attemptConversions = wrapper.findAll('[data-testid="attempt-protocol-conversion"]')
    expect(attemptConversions).toHaveLength(1)
    expect(attemptConversions[0].text()).toContain('IR converted')
    expect(attemptConversions[0].text()).toContain('Anthropic Messages -> Gemini GenerateContent')
    expect(attemptConversions[0].text()).toContain('Cache breakpoint dropped')
    expect(attemptConversions[0].text()).toContain('×2')
    expect(attemptConversions[0].text()).toContain('Replay token dropped')
    expect(attemptConversions[0].text()).toContain('×1')
    // Matched attempt #1 already displays the identical snapshot, so Usage omits a duplicate block.
    expect(wrapper.find('[data-testid="usage-protocol-conversion"]').exists()).toBe(false)

    // Legacy summary records have no retained attempts, so Usage renders the fallback block.
    const legacyItem = detail()
    legacyItem.legacy = true
    legacyItem.attempts = []
    legacyItem.usage = [
      {
        id: 12,
        model: 'gpt-5.4',
        input_tokens: 50,
        output_tokens: 10,
        actual_cost: 0.005,
        protocol_conversion: {
          mode: 'tool_adapted',
          client_protocol: 'openai_responses',
          upstream_protocol: 'openai_responses',
          dialect: 'openai',
          loss_counts: { tool_lowered: 1 },
        },
      },
    ]
    const legacyWrapper = renderDetail(legacyItem)
    const usageConv = legacyWrapper.get('[data-testid="usage-protocol-conversion"]')
    expect(usageConv.text()).toContain('Tool adapted')
    expect(usageConv.text()).toContain('OpenAI Responses -> OpenAI Responses')
    expect(usageConv.text()).toContain('Client tool lowered')
    expect(usageConv.text()).toContain('×1')
  })
})
