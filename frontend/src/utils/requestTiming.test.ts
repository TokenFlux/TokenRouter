import { describe, expect, it } from 'vitest'
import {
  formatRequestSize,
  formatRequestTimingForExport,
  formatTimingMs,
  requestTimeline,
  timingBreakdown,
  timingValue,
} from './requestTiming'

/**
 * requestTiming.test.ts tests timing observation grouping, units, and export
 * text. Fixtures distinguish measured zero from absence, complete admission
 * totals from partial rows, independent stream applicability, positive retry
 * waits, and raw field-name retention during export.
 */

describe('request timing breakdown', () => {
  /**
   * Missing observations and measured zero are read from timing fields. The helper
   * returns null for absence and retains zero for both event offsets and admission
   * durations.
   */
  it('uses current event offsets without historical SSE fallback', () => {
    expect(timingValue({}, 'upstream_first_event_ms')).toBeNull()
    expect(timingValue({ upstream_first_event_ms: 0 }, 'upstream_first_event_ms')).toBe(0)
    expect(timingValue({ user_slot_wait_ms: 0 }, 'user_slot_wait_ms')).toBe(0)
  })

  /**
   * Timing records combine partial durations, retry waits, stream flags, and admission
   * flags. Row selection retains observed groups, hides inapplicable events, and
   * distinguishes missing admission state from false.
   */
  it('selects duration and event rows from the recorded fields', () => {
    expect(timingBreakdown({ provider_slot_acquired_ms: 118235 }).durations).toEqual([])
    expect(timingBreakdown({ user_slot_wait_ms: 0 }).durations.map((row) => row.key)).toEqual([
      'request_body_read_ms',
      'preprocess_ms',
      'user_slot_wait_ms',
      'provider_slot_wait_ms',
    ])
    expect(
      timingBreakdown({ user_slot_wait_ms: 0, retry_provider_slot_wait_ms: 0 }).retryWait,
    ).toBeNull()
    expect(
      timingBreakdown({ user_slot_wait_ms: 0, retry_provider_slot_wait_ms: 9 }).retryWait?.value,
    ).toBe(9)
    expect(
      timingBreakdown({ user_slot_wait_ms: 0, retry_provider_slot_wait_ms: 9 }).durations,
    ).toHaveLength(4)
    expect(timingBreakdown({ upstream_stream: false }, false).events).toHaveLength(7)
    expect(timingBreakdown({ timing_stream: 1 }, false).events).toHaveLength(13)
    expect(timingBreakdown({}).events).toHaveLength(13)
    expect(timingBreakdown({}).admitted).toBeNull()
    expect(timingBreakdown({ timing_admitted: 0 }).admitted).toBe(false)
  })

  /**
   * A complete admission split sums to the supplied provider-slot offset in the
   * fixture. Partial and absent duration groups leave the total null rather than
   * inventing missing values.
   */
  it('sums complete admission durations to the slot offset', () => {
    const timing = {
      request_body_read_ms: 12,
      preprocess_ms: 4,
      user_slot_wait_ms: 0,
      provider_slot_wait_ms: 104,
      provider_slot_acquired_ms: 120,
    }
    expect(timingBreakdown(timing).admissionTotal).toBe(timing.provider_slot_acquired_ms)
    expect(timingBreakdown({ user_slot_wait_ms: 0 }).admissionTotal).toBeNull()
    expect(timingBreakdown({}).admissionTotal).toBeNull()
  })

  /**
   * Missing, zero, second-scale, and minute-scale durations enter the formatter. Output
   * retains the missing distinction and converts recorded milliseconds into the
   * expected display units and precision.
   */
  it('formats milliseconds, seconds and minutes', () => {
    expect(formatTimingMs(null)).toBe('-')
    expect(formatTimingMs(0)).toBe('0ms')
    expect(formatTimingMs(1500)).toBe('1.50s')
    expect(formatTimingMs(118235)).toBe('1m 58s')
  })

  /**
   * Missing, byte, kilobyte, and megabyte payload sizes enter the request-size
   * formatter. Output keeps nullish values distinct from zero and applies binary unit
   * thresholds with one or two decimal places.
   */
  it('formats request payload sizes across binary thresholds', () => {
    expect(formatRequestSize(null)).toBe('-')
    expect(formatRequestSize(0)).toBe('0B')
    expect(formatRequestSize(512)).toBe('512B')
    expect(formatRequestSize(2048)).toBe('2.0KB')
    expect(formatRequestSize(8360000)).toBe('7.97MB')
  })

  /**
   * A timing object contains wire, normalized, and outbound payload sizes alongside
   * pre-slot preprocess sub-stages, post-slot attempt preparation, and timeline events.
   * Breakdown separates preprocess sub-stages from post-slot preparation and computes
   * positive step deltas between consecutive observed timeline milestones.
   */
  it('separates preprocess substages from post-slot preparation and computes event deltas', () => {
    const detailed = timingBreakdown({
      request_content_length: 1024,
      request_raw_bytes: 2048,
      request_decoded_bytes: 8192,
      request_compressed: 1,
      upstream_request_bytes: 8400,
      request_body_decode_ms: 3,
      ingress_validate_ms: 0,
      bootstrap_ms: 14,
      session_ms: 2,
      scheduler_select_ms: 1,
      provider_prepare_ms: 19,
      provider_slot_acquired_ms: 20,
      upstream_started_ms: 39,
      upstream_wrote_request_ms: 39,
      upstream_first_response_byte_ms: 540,
    })
    expect(detailed.requestBytes).toBe(2048)
    expect(detailed.decodedBytes).toBe(8192)
    expect(detailed.upstreamBytes).toBe(8400)
    expect(detailed.compressed).toBe(true)
    expect(detailed.preprocessSubstages).toEqual([
      { key: 'request_body_decode_ms', value: 3 },
      { key: 'ingress_validate_ms', value: 0 },
      { key: 'bootstrap_ms', value: 14 },
      { key: 'session_ms', value: 2 },
      { key: 'scheduler_select_ms', value: 1 },
    ])
    expect(detailed.providerPrepare).toEqual({ key: 'provider_prepare_ms', value: 19 })
    expect(
      detailed.events
        .filter((row) => row.value != null)
        .map((row) => ({ key: row.key, value: row.value, deltaMs: row.deltaMs })),
    ).toEqual([
      { key: 'provider_slot_acquired_ms', value: 20, deltaMs: null },
      { key: 'upstream_started_ms', value: 39, deltaMs: 19 },
      { key: 'upstream_wrote_request_ms', value: 39, deltaMs: null },
      { key: 'upstream_first_response_byte_ms', value: 540, deltaMs: 501 },
    ])

    const historical = timingBreakdown({ request_content_length: 512 })
    expect(historical.requestBytes).toBe(512)
    expect(historical.decodedBytes).toBeNull()
    expect(historical.upstreamBytes).toBeNull()
    expect(historical.compressed).toBeNull()
    expect(historical.preprocessSubstages).toEqual([])
    expect(historical.providerPrepare).toBeNull()
  })

  /**
   * A timing object contains a measured zero duration and a provider admission offset.
   * Export retains both raw names and units, while a missing object yields empty text.
   */
  it('exports available raw metrics without inventing durations', () => {
    expect(
      formatRequestTimingForExport({ user_slot_wait_ms: 0, provider_slot_acquired_ms: 118235 }),
    ).toBe('user_slot_wait_ms=0ms; provider_slot_acquired_ms=118235ms')
    expect(formatRequestTimingForExport()).toBe('')
  })
})

describe('request timeline intervals', () => {
  // The same upstream attempt is rendered with two different clocks at its end.
  const timing = {
    timing_admitted: 1,
    request_body_read_ms: 0,
    preprocess_ms: 46,
    request_body_decode_ms: 2,
    moderation_extract_ms: 1,
    user_slot_wait_ms: 0,
    provider_slot_wait_ms: 0,
    provider_prepare_ms: 5,
    provider_slot_acquired_ms: 46,
    upstream_started_ms: 54,
    upstream_get_conn_ms: 54,
    upstream_got_conn_ms: 312,
    upstream_wrote_request_ms: 419,
    upstream_first_response_byte_ms: 4340,
    upstream_first_event_ms: 4340,
    first_downstream_flush_ms: 4340,
    upstream_first_output_ms: 5022,
    first_visible_output_ms: 5022,
    upstream_last_output_ms: 5292,
    upstream_completed_ms: 5292,
    upstream_finished_ms: 5311,
  }

  it('partitions elapsed time once and associates concurrent observations with an interval', () => {
    const view = requestTimeline(timing, 5320)
    expect(view.endpoint).toBe('totalDuration')
    expect(view.segments.map(({ phase, duration }) => [phase, duration])).toEqual([
      ['gateway', 54],
      ['send', 365],
      ['waitByte', 3921],
      ['waitContent', 682],
      ['output', 270],
      ['finish', 28],
    ])
    expect(view.longest?.percent).toBeCloseTo(73.7, 1)
    expect(view.segments[0].steps).toContainEqual({
      key: 'request_body_decode_ms',
      value: 2,
      nested: true,
    })
    expect(view.segments[1].events.map((event) => event.key)).toEqual([
      'upstream_get_conn_ms',
      'upstream_got_conn_ms',
      'upstream_wrote_request_ms',
    ])
    expect(view.segments[1].steps).toEqual([
      { key: 'acquireConnection', value: 258 },
      { key: 'sendRequest', value: 107 },
    ])
    expect(view.segments[2].events.map((event) => event.key)).toEqual([
      'upstream_first_response_byte_ms',
      'upstream_first_event_ms',
      'first_downstream_flush_ms',
    ])
    expect(view.segments.flatMap((segment) => segment.events)).toEqual(view.events)
    const usage = requestTimeline(timing)
    expect(usage.endpoint).toBe('timing.upstreamEnd')
    expect(usage.total).toBe(5311)
    expect(usage.segments[5].duration).toBe(19)
  })

  it('associates same-millisecond boundaries with their own zero-duration stages', () => {
    const { segments } = requestTimeline({
      upstream_started_ms: 1,
      upstream_get_conn_ms: 1,
      upstream_got_conn_ms: 1,
      upstream_wrote_request_ms: 1,
      upstream_first_response_byte_ms: 100,
      upstream_first_output_ms: 100,
      upstream_last_output_ms: 100,
      upstream_finished_ms: 100,
    })
    expect(segments.map((segment) => segment.duration)).toEqual([1, 0, 99, 0, 0, 0])
    expect(segments[1].steps.map((step) => step.value)).toEqual([0, 0])
    expect(segments[4].events.map((event) => event.key)).toEqual(['upstream_last_output_ms'])
    expect(segments[5].events.map((event) => event.key)).toEqual(['upstream_finished_ms'])
  })

  it('applies upstream and client stream modes independently', () => {
    const buffered = requestTimeline(
      { ...timing, timing_stream: 0, upstream_stream: true },
      null,
      true,
    )
    expect(buffered.segments.map((segment) => segment.phase)).toContain('output')
    expect(buffered.events.some((event) => event.key === 'first_visible_output_ms')).toBe(false)
    const sync = requestTimeline(
      { ...timing, timing_stream: 1, upstream_stream: false },
      5320,
      false,
    )
    expect(sync.segments.map((segment) => segment.phase)).toEqual([
      'gateway',
      'send',
      'waitByte',
      'receive',
    ])
    expect(sync.segments[3].duration).toBe(980)
    expect(sync.events.some((event) => event.key === 'first_visible_output_ms')).toBe(true)
    expect(sync.events.some((event) => event.key === 'upstream_first_event_ms')).toBe(false)
  })

  it('keeps retry waits and previous work before the current attempt', () => {
    const result = requestTimeline({ ...timing, attempt_number: 2, retry_provider_slot_wait_ms: 3 })
    expect(result.segments[0]).toMatchObject({ phase: 'beforeRetry', duration: 54 })
    expect(result.segments[0].steps).toContainEqual({
      key: 'retry_provider_slot_wait_ms',
      value: 3,
      nested: false,
    })
    expect(result.segments[2].duration).toBe(3921)
    const failed = requestTimeline({ upstream_started_ms: 50, failed_at_ms: 150 })
    expect(failed.endpoint).toBe('timing.failedAt')
    expect(failed.total).toBe(150)
  })

  it('combines missing boundaries and keeps partial ranges explicit', () => {
    const { segments, endpoint } = requestTimeline({
      upstream_started_ms: 4,
      upstream_first_response_byte_ms: 19,
    })
    expect(segments.map((segment) => segment.phase)).toEqual(['gateway', 'toByte'])
    expect(segments[1].duration).toBe(15)
    expect(endpoint).toBe('timing.observedUntil')
    expect(
      requestTimeline({ upstream_wrote_request_ms: 10, upstream_first_response_byte_ms: 20 }, 50)
        .segments[0],
    ).toMatchObject({ phase: 'unknown', duration: 10 })
    expect(requestTimeline({ request_raw_bytes: 0 }).total).toBeNull()
    expect(requestTimeline({ upstream_started_ms: 0, upstream_finished_ms: 0 }).segments).toEqual(
      [],
    )
    expect(
      requestTimeline({ upstream_started_ms: 0, upstream_wrote_request_ms: 0 }, 20).segments[1]
        .duration,
    ).toBe(0)
  })

  it('bounds geometry without discarding late or reversed observations', () => {
    const view = requestTimeline({ ...timing, upstream_first_response_byte_ms: 300 }, 5200)
    expect(view.segments.reduce((sum, segment) => sum + segment.duration, 0)).toBe(5200)
    expect(view.segments.reduce((sum, segment) => sum + segment.percent, 0)).toBeCloseTo(100)
    expect(view.segments.every((segment) => segment.duration >= 0)).toBe(true)
    expect(
      view.events.find((event) => event.key === 'upstream_first_response_byte_ms')?.value,
    ).toBe(300)
    expect(view.events.find((event) => event.key === 'upstream_finished_ms')).toMatchObject({
      outside: true,
      value: 5311,
    })
    expect(view.segments.flatMap((segment) => segment.events)).toEqual(view.events)
  })

  it('compares raw bytes even when the display values round to the same size', () => {
    const view = requestTimeline({
      request_raw_bytes: 2048,
      request_decoded_bytes: 2049,
      upstream_request_bytes: 2048,
    })
    expect(view.sizes).toEqual([
      { bytes: 2048, labels: ['requestSize', 'upstreamRequestSize'] },
      { bytes: 2049, labels: ['decodedSize'] },
    ])
  })
})
