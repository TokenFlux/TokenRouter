package ir

// response.go defines the buffered response intermediate representation,
// normalized completion finish reasons, and disjoint token usage counters.
// Input, cache-read, and cache-write counts occupy non-overlapping buckets so
// protocol encoders can derive inclusive or exclusive wire totals without
// double-counting cached tokens across hops.

const (
	// FinishReason values normalize protocol-specific stop indicators into a
	// closed set shared by Response and terminal stream Events.
	FinishStop          FinishReason = "stop"           // natural end of assistant turn
	FinishLength        FinishReason = "length"         // token or context window limit reached
	FinishToolCalls     FinishReason = "tool_calls"     // turn paused to execute tool calls
	FinishContentFilter FinishReason = "content_filter" // safety or refusal filter stopped output
	FinishStopSequence  FinishReason = "stop_sequence"  // custom stop sequence matched
	FinishPause         FinishReason = "pause"          // server-side pause_turn boundary
	FinishError         FinishReason = "error"          // abnormal error termination
	FinishOther         FinishReason = "other"          // unrecognized upstream finish reason
)

// FinishReason classifies why generation ended for a Response or stream.
type FinishReason string

// Response represents a complete normalized model reply assembled either from
// a non-streaming upstream payload or by folding a canonical Event stream.
type Response struct {
	ID          string `json:"id,omitzero"`           // upstream or synthesized response identifier
	Model       string `json:"model,omitzero"`        // upstream reported model identifier
	CreatedAt   int64  `json:"created_at,omitzero"`   // Unix creation timestamp in seconds
	Parts       []Part `json:"parts"`                 // ordered assistant output parts
	Finish      Finish `json:"finish"`                // normalized completion reason
	Usage       *Usage `json:"usage,omitzero"`        // observed token usage snapshot
	ServiceTier string `json:"service_tier,omitzero"` // upstream reported service tier
	Extra       Extra  `json:"extra,omitzero"`        // unmodeled response-level members
}

// Finish pairs a normalized FinishReason with any matched stop sequence text.
type Finish struct {
	Reason       FinishReason `json:"reason"`                 // normalized stop category
	StopSequence string       `json:"stop_sequence,omitzero"` // matched stop string when Reason is stop_sequence
}

// Usage stores disjoint prompt and completion token buckets. Messages input_tokens
// equals Input directly, whereas Chat prompt_tokens and Responses input_tokens
// equal Input plus CacheRead plus CacheWrite.
type Usage struct {
	Input      int64 `json:"input"`       // fresh uncached prompt tokens
	CacheRead  int64 `json:"cache_read"`  // prompt tokens served from cache
	CacheWrite int64 `json:"cache_write"` // aggregate prompt tokens written to cache

	// CacheWrite5m, CacheWrite30m, CacheWrite1h, and CacheWrite12h record
	// optional per-TTL breakdowns beneath CacheWrite; nil means the upstream did
	// not report that TTL bucket.
	CacheWrite5m  *int64 `json:"cache_write_5m,omitzero"`  // five-minute TTL cache writes
	CacheWrite30m *int64 `json:"cache_write_30m,omitzero"` // thirty-minute TTL cache writes
	CacheWrite1h  *int64 `json:"cache_write_1h,omitzero"`  // one-hour TTL cache writes
	CacheWrite12h *int64 `json:"cache_write_12h,omitzero"` // twelve-hour TTL cache writes

	Output             int64  `json:"output"`                       // total generated tokens including reasoning
	Reasoning          int64  `json:"reasoning,omitzero"`           // reasoning tokens included within Output
	ImageInput         int64  `json:"image_input,omitzero"`         // prompt image tokens
	ImageOutput        int64  `json:"image_output,omitzero"`        // generated image tokens
	AudioInput         int64  `json:"audio_input,omitzero"`         // prompt audio tokens
	AudioOutput        int64  `json:"audio_output,omitzero"`        // generated audio tokens
	AcceptedPrediction int64  `json:"accepted_prediction,omitzero"` // accepted predicted output tokens
	RejectedPrediction int64  `json:"rejected_prediction,omitzero"` // rejected predicted output tokens
	Speed              string `json:"speed,omitzero"`               // Anthropic usage.speed mode such as "fast"
}
