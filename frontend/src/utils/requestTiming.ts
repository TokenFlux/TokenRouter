import type { UsageLogTiming } from '@/api/usage.types'

/**
 * requestTiming.ts converts recorded ingress offsets to non-overlapping intervals for
 * request lookup and usage inspection. Admission counters, nested preprocessing work
 * and delivery observations describe the intervals without extending the elapsed time.
 */

/**
 * admissionTimingKeys fixes the admission-duration row order and selects the fields
 * required before a complete admission total can be displayed.
 */
export const admissionTimingKeys = [
  'request_body_read_ms',
  'preprocess_ms',
  'user_slot_wait_ms',
  'provider_slot_wait_ms',
] as const

/**
 * preprocessTimingKeys orders optional gateway sub-stages executed inside preprocess_ms
 * prior to provider slot acquisition.
 */
export const preprocessTimingKeys = [
  'request_body_decode_ms',
  'ingress_validate_ms',
  'bootstrap_ms',
  'moderation_extract_ms',
  'moderation_external_ms',
  'session_ms',
  'scheduler_select_ms',
] as const

/**
 * eventTimingKeys fixes the display order of ingress-relative event offsets, keeping
 * transport milestones and downstream delivery observations in one timeline.
 */
export const eventTimingKeys = [
  'provider_slot_acquired_ms',
  'upstream_started_ms',
  'upstream_get_conn_ms',
  'upstream_got_conn_ms',
  'upstream_wrote_request_ms',
  'upstream_first_response_byte_ms',
  'upstream_first_event_ms',
  'upstream_first_output_ms',
  'upstream_last_output_ms',
  'upstream_completed_ms',
  'upstream_finished_ms',
  'first_visible_output_ms',
  'first_downstream_flush_ms',
] as const

/**
 * streamOnlyTimingKeys identifies downstream delivery events hidden when the resolved
 * client stream flag indicates a nonstreaming response for the record.
 */
const streamOnlyTimingKeys: ReadonlySet<TimingKey> = new Set([
  'first_visible_output_ms',
  'first_downstream_flush_ms',
])

/**
 * TimingKey names one recognized timing duration or event-offset display field.
 */
export type TimingKey =
  | (typeof admissionTimingKeys)[number]
  | (typeof preprocessTimingKeys)[number]
  | 'provider_prepare_ms'
  | 'upstream_request_compression_ms'
  | 'retry_provider_slot_wait_ms'
  | (typeof eventTimingKeys)[number]

/**
 * TimingRow pairs a recognized metric with observed milliseconds or a missing value.
 */
export interface TimingRow {
  key: TimingKey // recognized metric name
  value: number | null // observed milliseconds or null
}

/**
 * EventTimingRow pairs an ingress-relative milestone with its positive step delta from
 * the preceding observed milestone when monotonic.
 */
export interface EventTimingRow extends TimingRow {
  deltaMs: number | null // positive elapsed milliseconds since previous observed event
}

/**
 * TimingBreakdown groups display rows, payload metadata, completeness totals, and
 * admission state for one request.
 */
export interface TimingBreakdown {
  /**
   * durations and admissionTotal describe the admission split together. Any
   * observed component creates four duration rows; the total remains null until
   * all four component values exist.
   */
  durations: TimingRow[] // admission duration rows
  admissionTotal: number | null // complete duration sum

  /**
   * preprocessSubstages holds observed gateway sub-stages executed inside
   * preprocess_ms in execution order, omitting steps not run on the recorded route.
   */
  preprocessSubstages: TimingRow[]

  /**
   * Later attempts can record a zero wait. A zero counter without a retry
   * only represents initialization, so it does not create a queue step.
   */
  providerPrepare: TimingRow | null // post-slot attempt preparation duration
  upstreamCompression: TimingRow | null // encoder work within the preparation duration
  retryWait: TimingRow | null // positive retry provider queue duration

  events: EventTimingRow[] // ingress-relative event offsets with step deltas

  /**
   * requestBytes, decodedBytes, upstreamBytes, and compressed expose wire, normalized,
   * and outbound payload measurements; requestBytes prefers request_raw_bytes over
   * request_content_length so chunked uploads still report ingress size.
   */
  requestBytes: number | null // wire or declared ingress bytes
  decodedBytes: number | null // normalized JSON request bytes
  upstreamOriginalBytes: number | null // final JSON before outbound compression
  upstreamBytes: number | null // serialized upstream request bytes
  compressed: boolean | null // transport compression state, or null when unrecorded

  /**
   * admitted is null when timing_admitted was absent; otherwise it reports whether
   * the stored flag equals one for this record.
   */
  admitted: boolean | null
  retried: boolean // Earlier exchanges can contribute time before this dispatch.
}

/**
 * timingValue reads one observation without deriving it from adjacent measurements.
 * Nullish values become null, while measured zero remains numeric zero so all display
 * consumers can distinguish missing observations.
 */
export function timingValue(timing: UsageLogTiming, key: TimingKey): number | null {
  return timing[key] ?? null
}

/**
 * timingBreakdown selects timing rows using admission completeness and independent
 * client/upstream stream flags. The record's timing_stream takes precedence over the
 * optional legacy argument, and unresolved flags leave corresponding event rows
 * visible.
 *
 * At least one admission measurement creates all four duration rows, but their sum is
 * available only when every row has a value. Retry queue time appears separately when
 * applicable, and missing observations remain null. This keeps incomplete historical
 * records distinguishable from recorded zero durations while filtering delivery events
 * according to their own transport mode.
 */
export function timingBreakdown(timing: UsageLogTiming, stream?: boolean): TimingBreakdown {
  /**
   * Prefer the persisted client mode over the legacy argument so a separately supplied
   * flag cannot relabel recorded downstream delivery milestones.
   */
  const streaming = timing.timing_stream == null ? stream : timing.timing_stream === 1
  /**
   * row pairs a recognized timing key with its stored observation.
   */
  const row = (key: TimingKey): TimingRow => ({ key, value: timingValue(timing, key) })
  /**
   * Create the duration group when any component exists, retaining null companions so
   * partial records remain distinguishable from a complete zero-duration split.
   */
  const durations = admissionTimingKeys.some((key) => timing[key] != null)
    ? admissionTimingKeys.map(row)
    : []
  const complete = durations.length > 0 && durations.every((item) => item.value != null)
  const preprocessSubstages = preprocessTimingKeys.filter((key) => timing[key] != null).map(row)
  const retried =
    (timing.attempt_number ?? 0) > 1 ||
    (timing.upstream_attempt_count ?? 0) > 1 ||
    (timing.retry_provider_slot_wait_ms ?? 0) > 0
  const providerPrepare = timing.provider_prepare_ms != null ? row('provider_prepare_ms') : null
  /**
   * Filter upstream milestones by upstream mode and downstream delivery by client mode
   * because protocol conversion can make those stream settings differ.
   */
  let prevObservedEventMs: number | null = null
  const events: EventTimingRow[] = eventTimingKeys
    .filter(
      (key) =>
        (streaming !== false || !streamOnlyTimingKeys.has(key)) &&
        (timing.upstream_stream !== false ||
          ![
            'upstream_first_event_ms',
            'upstream_first_output_ms',
            'upstream_last_output_ms',
            'upstream_completed_ms',
          ].includes(key)),
    )
    .map((key) => {
      const value = timingValue(timing, key)
      let deltaMs: number | null = null
      if (value != null) {
        if (prevObservedEventMs != null && value > prevObservedEventMs) {
          deltaMs = value - prevObservedEventMs
        }
        prevObservedEventMs = value
      }
      return { key, value, deltaMs }
    })
  return {
    durations,
    admissionTotal: complete ? durations.reduce((sum, item) => sum + (item.value ?? 0), 0) : null,
    preprocessSubstages,
    providerPrepare,
    upstreamCompression:
      timing.upstream_request_compression_ms != null
        ? row('upstream_request_compression_ms')
        : null,

    /**
     * Retry queue time is reported separately from the initial admission
     * split, so it cannot inflate the complete admission duration total.
     */
    retryWait:
      retried && timing.retry_provider_slot_wait_ms != null
        ? row('retry_provider_slot_wait_ms')
        : null,
    events,
    requestBytes: timing.request_raw_bytes ?? timing.request_content_length ?? null,
    decodedBytes: timing.request_decoded_bytes ?? null,
    upstreamOriginalBytes: timing.upstream_request_original_bytes ?? null,
    upstreamBytes: timing.upstream_request_bytes ?? null,
    compressed: timing.request_compressed == null ? null : timing.request_compressed === 1,
    retried,
    admitted: timing.timing_admitted == null ? null : timing.timing_admitted === 1,
  }
}

// RequestTiming includes the failure endpoint specific to request lookup snapshots.
export interface RequestTiming extends UsageLogTiming {
  failed_at_ms?: number // Failed attempt offset from request ingress.
}

// Phase names identify stable translation and palette entries, including combined
// intervals when older records lack one of the intermediate measurements.
export type TimingPhase =
  | 'gateway'
  | 'beforeRetry'
  | 'send'
  | 'waitByte'
  | 'waitContent'
  | 'output'
  | 'finish'
  | 'toByte'
  | 'toContent'
  | 'receive'
  | 'response'
  | 'exchange'
  | 'unknown'

// TimingStep is a duration within a phase. Substeps may only cover part of their parent.
export interface TimingStep {
  key: TimingKey | 'acquireConnection' | 'sendRequest' // Duration label.
  value: number // Recorded or bounded elapsed milliseconds.
  nested?: boolean // Belongs to preprocessing.
}

// TimingObservation describes a point on the request clock, never an additional duration.
export interface TimingObservation {
  key: TimingKey // Recorded event.
  value: number // Original ingress offset.
  outside: boolean // Outside the selected time range.
}

// TimingSegment owns one interval and the observations shown when it is selected.
export interface TimingSegment {
  phase: TimingPhase // Interval label.
  start: number // Inclusive start from ingress.
  end: number // Next recorded boundary.
  duration: number // Width in milliseconds.
  percent: number // Unrounded fraction of the chosen time range in percent.
  steps: TimingStep[] // Optional duration split.
  events: TimingObservation[] // Ordered original observations.
}

// PayloadSize groups equal byte counts before formatting, even when sizes round alike.
interface PayloadSize {
  bytes: number // Unrounded byte count.
  labels: string[] // Ordered size labels sharing this count.
}

// payloadSizes preserves the order of the first occurrence of each distinct size.
function payloadSizes(data: TimingBreakdown) {
  const sizes: PayloadSize[] = []
  for (const [label, bytes] of [
    ['requestSize', data.requestBytes],
    ['decodedSize', data.decodedBytes],
    [
      'upstreamOriginalSize',
      data.upstreamOriginalBytes === data.upstreamBytes ? null : data.upstreamOriginalBytes,
    ],
    ['upstreamRequestSize', data.upstreamBytes],
  ] as const) {
    if (bytes == null) continue
    const group = sizes.find((size) => size.bytes === bytes)
    if (group) group.labels.push(label)
    else sizes.push({ bytes, labels: [label] })
  }
  return sizes
}

// gatewaySteps keeps preparation and retry waits outside the frozen admission sum.
// Missing parent measurements must not hide recorded preprocessing subtasks.
function gatewaySteps(data: TimingBreakdown): TimingStep[] {
  const steps: TimingStep[] = []
  const append = (row: TimingRow | null, nested = false) => {
    if (row?.value != null) steps.push({ key: row.key, value: row.value, nested })
  }
  for (const row of data.durations) {
    append(row)
    if (row.key === 'preprocess_ms') {
      data.preprocessSubstages.forEach((step) => append(step, row.value != null))
    }
  }
  if (!data.durations.length) data.preprocessSubstages.forEach((step) => append(step))
  append(data.retryWait)
  append(data.providerPrepare)
  append(data.upstreamCompression, data.providerPrepare != null)
  return steps
}

// transportSteps only compares endpoints from the same observed transport sequence.
function transportSteps(timing: RequestTiming, start: number, end: number) {
  const steps: TimingStep[] = []
  const get = timing.upstream_get_conn_ms
  const got = timing.upstream_got_conn_ms
  const wrote = timing.upstream_wrote_request_ms
  if (got == null || got < start || got > end) return steps
  if (get != null && get >= start && get <= got) {
    steps.push({ key: 'acquireConnection', value: got - get })
  }
  if (wrote != null && wrote >= got && wrote <= end) {
    steps.push({ key: 'sendRequest', value: wrote - got })
  }
  return steps
}

// Boundary identifies the clock observations that can split the main timeline.
// Client delivery and protocol events may overlap and never introduce boundaries.
type Boundary = 'ingress' | 'started' | 'written' | 'byte' | 'first' | 'last' | 'end'

// phaseBetween describes only what the two observed endpoints establish. Missing
// transport hooks are common on WebSockets and must not be interpreted as zero latency.
const phaseBetween: Partial<Record<Boundary, Partial<Record<Boundary, TimingPhase>>>> = {
  ingress: { started: 'gateway' },
  started: { written: 'send', byte: 'toByte', first: 'toContent', end: 'exchange' },
  written: { byte: 'waitByte', first: 'waitContent', end: 'response' },
  byte: { first: 'waitContent', last: 'receive', end: 'receive' },
  first: { last: 'output', end: 'receive' },
  last: { end: 'finish' },
}

// Boundary keys also identify the owning segment when multiple milestones share
// one millisecond. A single output chunk can be both the first and last content.
const boundaryKeys = {
  started: 'upstream_started_ms',
  written: 'upstream_wrote_request_ms',
  byte: 'upstream_first_response_byte_ms',
  first: 'upstream_first_output_ms',
  last: 'upstream_last_output_ms',
  end: 'upstream_finished_ms',
} as const

// partitionTimeline never moves backwards. Late, reversed and concurrent observations
// remain inspectable without allocating any of the same elapsed time twice.
function partitionTimeline(
  timing: RequestTiming,
  data: TimingBreakdown,
  events: TimingObservation[],
  steps: TimingStep[],
  total: number | null,
  partial: boolean,
): TimingSegment[] {
  if (data.admitted === false || total == null || total <= 0) return []
  const segments: TimingSegment[] = []
  const owners = new Map<TimingKey, TimingSegment>()
  let previous: Boundary = 'ingress'
  let start = 0
  for (const boundary of Object.keys(boundaryKeys) as (keyof typeof boundaryKeys)[]) {
    const key = boundaryKeys[boundary]
    const at =
      boundary === 'end'
        ? total
        : events.find((event) => event.key === key && !event.outside)?.value
    if (at == null || at < start) continue
    if (boundary === 'end' && start === total && partial) break
    const phase: TimingPhase = phaseBetween[previous]?.[boundary] ?? 'unknown'
    const segment: TimingSegment = {
      phase: phase === 'gateway' && data.retried ? 'beforeRetry' : phase,
      start,
      end: at,
      duration: at - start,
      percent: ((at - start) / total) * 100,
      steps: previous === 'ingress' ? steps : [],
      events: [],
    }
    if (previous === 'started') {
      segment.steps = transportSteps(timing, start, at)
      owners.set('upstream_get_conn_ms', segment)
      owners.set('upstream_got_conn_ms', segment)
    }
    owners.set(key, segment)
    segments.push(segment)
    previous = boundary
    start = at
  }
  if (segments.every((segment) => segment.phase === 'unknown')) return []
  for (const event of events) {
    const owner = owners.get(event.key)
    if (owner && event.value >= owner.start && event.value <= owner.end) {
      owner.events.push(event)
      continue
    }
    const interval =
      segments.find((segment) => event.value <= segment.end) ?? segments[segments.length - 1]
    interval.events.push(event)
  }
  return segments
}

// Status codes are shared by HTTP usage and failed WebSocket bridge attempts.
// Earlier observations only have a boolean flag.
const compressionLabels: Readonly<Record<number, string>> = {
  1: 'requests.timing.zstdDisabled',
  2: 'requests.timing.zstdBelowThreshold',
  3: 'requests.timing.zstdBusy',
  4: 'requests.timing.zstdMemoryLimit',
  5: 'requests.timing.zstdNoGain',
  6: 'requests.timing.zstdEncodeError',
  7: 'requests.timing.upstreamCompressed',
  8: 'requests.timing.zstdCanceled',
}

function upstreamCompressionLabel(timing: RequestTiming) {
  const code = timing.upstream_request_compression_status
  if (code != null && compressionLabels[code]) return compressionLabels[code]
  if (timing.upstream_request_compressed == null) return null
  return timing.upstream_request_compressed === 1
    ? 'requests.timing.upstreamCompressed'
    : 'requests.timing.upstreamIdentity'
}

// @project-doc docs/interfaces/http_api.md#response_errors
// requestTimeline uses the request duration when supplied by lookup. Usage duration
// starts at dispatch, so the compact panel must instead use the upstream end offset.
// If neither endpoint exists, the last observation is explicitly a partial range.
export function requestTimeline(timing: RequestTiming, duration?: number | null, stream?: boolean) {
  const data = timingBreakdown(timing, stream)
  const steps = gatewaySteps(data)
  const endpoint = [
    { key: 'totalDuration', value: duration },
    { key: 'timing.failedAt', value: timing.failed_at_ms },
    { key: 'timing.upstreamEnd', value: timing.upstream_finished_ms },
  ].find(({ value }) => value != null && Number.isFinite(value) && value >= 0)
  const end = endpoint?.value
  const events = data.events
    .flatMap(({ key, value }) =>
      value == null || !Number.isFinite(value)
        ? []
        : [{ key, value, outside: value < 0 || (end != null && value > end) }],
    )
    .sort((a, b) => a.value - b.value)
  const lastObserved = events[events.length - 1]
  const total =
    end ?? (lastObserved && !lastObserved.outside ? lastObserved.value : data.admissionTotal)
  const segments = partitionTimeline(timing, data, events, steps, total, end == null)
  const longest = segments.reduce<TimingSegment | undefined>(
    (best, segment) => (!best || segment.duration > best.duration ? segment : best),
    undefined,
  )
  return {
    segments,
    longest,
    events,
    steps,
    endpoint: endpoint?.key ?? 'timing.observedUntil',
    total,
    admitted: data.admitted,
    sizes: payloadSizes(data),
    compressed: data.compressed,
    upstreamCompressionLabel: upstreamCompressionLabel(timing),
    zstdLevel: timing.upstream_request_zstd_level,
    attempts: timing.upstream_attempt_count,
    reused: timing.upstream_connection_reused,
    writeError: timing.upstream_wrote_request_error,
  }
}

/**
 * formatTimingMs renders milliseconds below one second, two-decimal seconds below one
 * minute, and minute/second pairs thereafter. Nullish inputs render a dash;
 * minute-scale values round to whole seconds before decomposition.
 */
export function formatTimingMs(ms: number | null | undefined): string {
  if (ms == null) return '-'
  /**
   * Use milliseconds below one second to retain the recorded granularity.
   */
  if (ms < 1000) return `${ms}ms`
  /**
   * Convert milliseconds into seconds before rounding the displayed interval.
   */
  if (ms < 60_000) return `${(ms / 1000).toFixed(2)}s`

  /**
   * Round before decomposing minutes so second rollover remains consistent.
   */
  const totalSec = Math.round(ms / 1000)
  return `${Math.floor(totalSec / 60)}m ${totalSec % 60}s`
}

/**
 * formatRequestSize renders bytes using binary thresholds with B, KB, or MB labels.
 * Nullish observations render a dash, while kilobytes retain one decimal and
 * megabytes retain two decimals.
 */
export function formatRequestSize(bytes: number | null | undefined): string {
  if (bytes == null) return '-'
  /**
   * Use binary unit thresholds for recorded request payload sizes.
   */
  if (bytes < 1024) return `${bytes}B`
  if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(1)}KB`
  return `${(bytes / (1024 * 1024)).toFixed(2)}MB`
}
