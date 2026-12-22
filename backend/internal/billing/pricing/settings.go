package pricing

import (
	"strings"
	"time"
)

// settings.go defines group billing policies and evaluates peak-rate windows.
// Group billing policy can apply even when no model card matches. Peak windows
// use the clock components already supplied in the billing timezone, and
// operation prices use pointers so omitted values can inherit catalog defaults
// while zero denotes free usage.
//
// DefaultBillingSettings supplies long-context and peak-rate policy defaults,
// and Clone detaches the optional operation amounts from cached settings.
// PeakMultiplierAt accepts one nonwrapping [start,end) window, with invalid or
// inactive windows producing one. It returns the configured peak multiplier
// directly when active; settings validation and conversion into the intended
// billing timezone belong to its callers.

// BillingSettings contains group billing policy that applies independently of a
// matching model card. PeakRateEnabled activates the [PeakStart,PeakEnd) daily
// window, and PeakRateMultiplier supplies its factor. The caller chooses the
// timezone before evaluating those clock values.
//
// WebSearchPricePerCall, SearchPricePer1k, AudioRealtimePricePerMin,
// AudioTTSPricePerMillionChars, AudioSTTPricePerHour, DeepSeekSearchPricePer1k,
// DeepSeekFetchPricePer1k, DeepSeekOCRPricePer1kPages,
// DeepSeekTTSPricePer10kChars, and DeepSeekASRPricePerHour retain optional
// amount presence. Billing consumers resolve nil prices from operation
// defaults; supplied zero remains free. DeepSeekModelToolBillingEnabled
// controls whether DeepSeek model server-side search and fetch tool calls
// incur additional per-call fees.
type BillingSettings struct {
	// daily peak-window selection flag
	PeakRateEnabled bool `json:"peak_rate_enabled"`
	// inclusive minute-resolution peak start
	PeakStart string `json:"peak_start"`
	PeakEnd   string `json:"peak_end"` // exclusive minute-resolution peak end
	// PeakRateMultiplier is returned as stored when the daily window matches.
	// Callers validate a finite supported factor before multiplying token billing
	// rates.
	// active peak-window scaling factor
	PeakRateMultiplier float64 `json:"peak_rate_multiplier"`
	// LongContextPricingEnabled permits built-in catalog thresholds and absolute
	// tiers. Configured token intervals remain effective when this policy is false
	// because they are card prices.
	// built-in context-pricing selection flag
	LongContextPricingEnabled bool `json:"long_context_pricing_enabled"`
	// USD per web-search call
	WebSearchPricePerCall *float64 `json:"web_search_price_per_call"`
	// USD per thousand search calls
	SearchPricePer1k *float64 `json:"search_price_per_1k"`
	// USD per Realtime minute
	AudioRealtimePricePerMin *float64 `json:"audio_realtime_price_per_min"`
	// USD per million TTS characters
	AudioTTSPricePerMillionChars *float64 `json:"audio_tts_price_per_million_chars"`
	// USD per STT hour
	AudioSTTPricePerHour *float64 `json:"audio_stt_price_per_hour"`
	// USD per thousand DeepSeek search calls
	DeepSeekSearchPricePer1k *float64 `json:"deepseek_search_price_per_1k"`
	// USD per thousand DeepSeek fetch calls
	DeepSeekFetchPricePer1k *float64 `json:"deepseek_fetch_price_per_1k"`
	// USD per thousand DeepSeek OCR pages
	DeepSeekOCRPricePer1kPages *float64 `json:"deepseek_ocr_price_per_1k_pages"`
	// USD per ten thousand DeepSeek TTS characters
	DeepSeekTTSPricePer10kChars *float64 `json:"deepseek_tts_price_per_10k_chars"`
	// USD per DeepSeek ASR audio hour
	DeepSeekASRPricePerHour *float64 `json:"deepseek_asr_price_per_hour"`
	// DeepSeekModelToolBillingEnabled activates per-call surcharges on DeepSeek
	// model server-side web tool calls; default false matches official zero-fee billing.
	DeepSeekModelToolBillingEnabled bool `json:"deepseek_model_tool_billing_enabled"`
}

// PeakWindow is the small, immutable portion of group settings carried
// with a resolved card. Its zero value has no peak surcharge.
type PeakWindow struct {
	start, end int
	multiplier float64
}

// DefaultBillingSettings returns policy values for an unconfigured billing
// group. Long-context pricing is enabled and peak-rate pricing is disabled.
// Optional operation prices remain absent.
func DefaultBillingSettings() BillingSettings {
	return BillingSettings{
		PeakRateMultiplier:        1,
		LongContextPricingEnabled: true,
	}
}

// Clone returns settings with separate storage for all ten optional prices.
// Nil and explicit zero amounts retain their meanings, so callers can modify
// copied amounts without altering the cached settings they read.
func (s BillingSettings) Clone() BillingSettings {
	if s.WebSearchPricePerCall != nil {
		v := *s.WebSearchPricePerCall
		s.WebSearchPricePerCall = &v
	}
	if s.SearchPricePer1k != nil {
		v := *s.SearchPricePer1k
		s.SearchPricePer1k = &v
	}
	if s.AudioRealtimePricePerMin != nil {
		v := *s.AudioRealtimePricePerMin
		s.AudioRealtimePricePerMin = &v
	}
	if s.AudioTTSPricePerMillionChars != nil {
		v := *s.AudioTTSPricePerMillionChars
		s.AudioTTSPricePerMillionChars = &v
	}
	if s.AudioSTTPricePerHour != nil {
		v := *s.AudioSTTPricePerHour
		s.AudioSTTPricePerHour = &v
	}
	if s.DeepSeekSearchPricePer1k != nil {
		v := *s.DeepSeekSearchPricePer1k
		s.DeepSeekSearchPricePer1k = &v
	}
	if s.DeepSeekFetchPricePer1k != nil {
		v := *s.DeepSeekFetchPricePer1k
		s.DeepSeekFetchPricePer1k = &v
	}
	if s.DeepSeekOCRPricePer1kPages != nil {
		v := *s.DeepSeekOCRPricePer1kPages
		s.DeepSeekOCRPricePer1kPages = &v
	}
	if s.DeepSeekTTSPricePer10kChars != nil {
		v := *s.DeepSeekTTSPricePer10kChars
		s.DeepSeekTTSPricePer10kChars = &v
	}
	if s.DeepSeekASRPricePerHour != nil {
		v := *s.DeepSeekASRPricePerHour
		s.DeepSeekASRPricePerHour = &v
	}
	return s
}

// parseMinutes parses a supplied clock as minutes since midnight. Hours accept
// one or two digits and minutes require two; surrounding whitespace, malformed
// digits, and values outside 00:00 through 23:59 return false.
func parseMinutes(hhmm string) (int, bool) {
	// Parse directly on the billing hot path. As with time.Parse("15:04", s),
	// hours accept one or two digits (0..23), and minutes require two digits (00..59).
	colon := strings.IndexByte(hhmm, ':')
	if (colon != 1 && colon != 2) || len(hhmm)-colon-1 != 2 {
		return 0, false
	}
	hour := 0
	for i := range colon {
		digit := hhmm[i] - '0'
		if digit > 9 {
			return 0, false
		}
		hour = hour*10 + int(digit)
	}
	minuteTens, minuteOnes := hhmm[colon+1]-'0', hhmm[colon+2]-'0'
	if minuteTens > 9 || minuteOnes > 9 {
		return 0, false
	}
	minute := int(minuteTens)*10 + int(minuteOnes)
	if hour > 23 || minute > 59 {
		return 0, false
	}
	// Use minutes because peak window comparisons ignore clock seconds.
	return hour*60 + minute, true
}

// PeakWindow resolves a non-wrapping daily billing interval in minutes.
func (s *BillingSettings) PeakWindow() PeakWindow {
	if s == nil || !s.PeakRateEnabled {
		return PeakWindow{}
	}
	start, validStart := parseMinutes(s.PeakStart)
	end, validEnd := parseMinutes(s.PeakEnd)
	if !validStart || !validEnd || start >= end {
		return PeakWindow{}
	}
	return PeakWindow{start: start, end: end, multiplier: s.PeakRateMultiplier}
}

// AppliesPeak identifies token pricing, including the default mode.
func AppliesPeak(mode BillingMode) bool { return mode == "" || mode == BillingModeToken }

// MultiplierAt evaluates the half-open window in the caller's billing timezone.
func (w PeakWindow) MultiplierAt(now time.Time) float64 {
	minute := now.Hour()*60 + now.Minute()
	if minute >= w.start && minute < w.end {
		return w.multiplier
	}
	return 1
}

// PeakMultiplierAt evaluates this group's peak window at the billing instant.
func (s *BillingSettings) PeakMultiplierAt(now time.Time) float64 {
	return s.PeakWindow().MultiplierAt(now)
}
