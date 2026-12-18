package protocol

// usage.go represents token and audio usage and reconciles independently
// reported reasoning tokens with inclusive output totals.
// Token and audio usage feed different pricing dimensions after upstream
// execution. Audio quantities depend on their processing mode, while cache
// writes carry an aggregate token count alongside five-minute and one-hour
// detail counters reported by the upstream response.
//
// Independently reported reasoning tokens require an overlap rule when
// upstreams report reasoning outside output_tokens while total_tokens includes
// it. IncludeIndependentReasoningTokens adds only the positive gap between the
// total and existing input plus output, capped by the reported reasoning count,
// so inclusive output totals are never double-counted and inconsistent totals
// leave output unchanged.

const (
	// UsageMissing means no recognized token counters were supplied.
	UsageMissing UsageState = iota
	// UsageInvalid retains a rejected observation until usable counters arrive.
	UsageInvalid
	// UsageValid includes an explicit zero snapshot.
	UsageValid

	// InputInclusive counts cache buckets inside total input.
	InputInclusive InputAccounting = 0
	// InputDisjoint counts ordinary input separately from cache buckets.
	InputDisjoint InputAccounting = 1
)

// UsageState describes wire evidence independently of the quantities billed.
// Values are ordered so a malformed tail cannot erase earlier usable evidence.
type UsageState uint8

// InputAccounting distinguishes overlapping and separate prompt counters.
type InputAccounting uint8

// UsageEvidence is the token snapshot shared by attempt reporting and capture.
// The counters retain their source semantics until the billing boundary.
type UsageEvidence struct {
	State      UsageState
	Accounting InputAccounting
	Tokens     TokenUsage
}

// AudioUsage records the processing mode and quantity consumed by audio pricing.
type AudioUsage struct {
	// Mode selects DurationOrUnits' unit in CalculateAudioCost: realtime uses
	// minutes, tts uses millions of characters, and stt uses hours. The producer
	// computes the quantity before passing both fields to pricing.
	Mode            string  // audio processing mode
	DurationOrUnits float64 // mode-specific billable quantity
}

// ServerToolUse records provider-reported successful server-side web tool
// operations within one model response. Each counter represents completed
// billable tool invocations rather than failed attempts or token quantities.
type ServerToolUse struct {
	Search      int `json:"tool_search,omitempty"`       // successful web search operations
	Fetch       int `json:"tool_fetch,omitempty"`        // successful webpage fetch operations
	ImageSearch int `json:"tool_image_search,omitempty"` // successful image search operations
}

// TokenUsage holds input, output, and cache token counts.
type TokenUsage struct {
	InputTokens              int `json:"input_tokens"`                // reported input tokens
	OutputTokens             int `json:"output_tokens"`               // reported output tokens
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"` // aggregate cache-write tokens
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`     // reported cache-read tokens
	// CacheCreation5mTokens and CacheCreation1hTokens hold upstream-reported
	// TTL detail counts beneath CacheCreationInputTokens for separate
	// five-minute and one-hour cache-write billing.
	CacheCreation5mTokens int `json:"cache_creation_input_5m_tokens,omitempty"` // five-minute cache-write tokens
	CacheCreation1hTokens int `json:"cache_creation_input_1h_tokens,omitempty"` // one-hour cache-write tokens
	// ImageInputTokens and ImageCacheReadTokens retain the image-modality
	// subsets of input and cached input tokens so multimodal calculators can
	// price image inputs without double-counting aggregate prompt counters.
	ImageInputTokens     int `json:"image_input_tokens,omitempty"`      // image subset of input tokens
	ImageCacheReadTokens int `json:"image_cache_read_tokens,omitempty"` // cached image subset of cache-read tokens
	ImageOutputTokens    int `json:"image_output_tokens,omitempty"`     // generated image tokens
	// Speed records Claude's processing mode. Completion's ClaudeServiceTier
	// maps a trimmed, case-insensitive "fast" value to the internal priority billing tier.
	Speed string `json:"speed,omitempty"`
	// ServerToolUse holds upstream server-side tool counts excluded from wire serialization.
	ServerToolUse ServerToolUse `json:"-"`
}

// HasCalls reports whether any server-side tool counter is positive.
func (s ServerToolUse) HasCalls() bool {
	return s.Search > 0 || s.Fetch > 0 || s.ImageSearch > 0
}

// IncludeIndependentReasoningTokens adds separately reported reasoning to
// output within the positive gap between total and input plus output. Missing
// reasoning or total counts, negative input/output, and totals that already
// include all observed output leave the supplied output unchanged.
//
// An xAI Chat observation with input=32, output=9, reasoning=94, and total=135
// yields output=103. Inclusive OpenAI output already closes that total gap and
// receives no addition. When the gap is smaller than the reasoning count, the
// gap caps the addition; when reasoning is smaller, its count caps the addition.
func IncludeIndependentReasoningTokens(input, output, total, reasoning int64) int64 {
	if input < 0 || output < 0 || reasoning <= 0 || total <= 0 {
		return output
	}
	if total == input+output {
		return output
	}
	gap := total - input - output
	if gap <= 0 {
		return output
	}
	if reasoning < gap {
		// The total gap can include work beyond the separately reported reasoning.
		// Cap the addition at that reasoning observation so the helper does not invent extra output.
		gap = reasoning
	}
	return output + gap
}

// HasObservedTokens reports whether any stored token bucket is positive.
// Nil receivers and all-zero counts return false; speed labels alone and
// explicit zero-token usage observations do not establish positive token work.
func (u *TokenUsage) HasObservedTokens() bool {
	if u == nil {
		return false
	}
	return u.InputTokens > 0 || u.OutputTokens > 0 ||
		u.CacheCreationInputTokens > 0 || u.CacheReadInputTokens > 0 ||
		u.CacheCreation5mTokens > 0 || u.CacheCreation1hTokens > 0 ||
		u.ImageInputTokens > 0 || u.ImageCacheReadTokens > 0 ||
		u.ImageOutputTokens > 0
}

// Evidence preserves explicit zero and invalid observations. Producers of
// numeric receipts without a wire envelope can still prove positive usage.
func (u TokenUsage) Evidence(state UsageState, accounting InputAccounting) UsageEvidence {
	if state == UsageMissing && (u.HasObservedTokens() || u.ServerToolUse.HasCalls()) {
		state = UsageValid
	}
	return UsageEvidence{State: state, Accounting: accounting, Tokens: u}
}
