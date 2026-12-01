package deepseektools

import (
	"encoding/json"
)

// BillableUnits returns the quantity to charge for one successful tool
// response. A page-billed tool reads its documented count field, a
// millisecond-billed tool converts the reported duration, and a call-billed
// tool reports one unit per successful response.
//
// The count field is read from the vendor's JSON object. When it is absent,
// malformed, or not a positive integer the tool still served the request but
// cannot state a quantity, so the caller receives zero and decides whether to
// bill the request as one call or to reject it. Fractions are truncated because
// the vendor reports whole pages.
func BillableUnits(spec Spec, body []byte) int {
	if !spec.BillsPages() {
		return 1
	}
	var payload struct {
		PageCount json.RawMessage `json:"page_count"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return 0
	}
	return positiveInt(payload.PageCount)
}

// BilledHours returns the audio duration in hours that one successful
// transcription bills. DeepSeek reports duration_ms, while the operator prices
// speech recognition per hour, so the conversion happens before pricing and a
// missing or non-positive duration reports zero rather than an invented length.
func BilledHours(spec Spec, body []byte) float64 {
	if !spec.BillsHours() {
		return 0
	}
	var payload struct {
		DurationMS json.RawMessage `json:"duration_ms"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return 0
	}
	milliseconds := positiveFloat(payload.DurationMS)
	if milliseconds <= 0 {
		return 0
	}
	return milliseconds / millisecondsPerHour
}

// millisecondsPerHour converts the vendor's reported audio length into the unit
// the operator prices, keeping the divisor named instead of inlined.
const millisecondsPerHour = 3600000.0

// BillsPages reports whether the tool bills per page, which requires reading a
// reported count instead of charging one call.
func (s Spec) BillsPages() bool {
	return s.Unit == UnitPage
}

// BillsHours reports whether the tool bills audio duration, which requires
// converting the vendor's reported milliseconds into hours.
func (s Spec) BillsHours() bool {
	return s.Unit == UnitHour
}

// positiveInt decodes a JSON number or numeric string into a positive integer.
// Absent, non-numeric, non-positive, and fractional-only values return zero so a
// malformed count never charges an invented quantity.
func positiveInt(raw json.RawMessage) int {
	if len(raw) == 0 {
		return 0
	}
	var asNumber float64
	if err := json.Unmarshal(raw, &asNumber); err == nil {
		if asNumber < 1 {
			return 0
		}
		return int(asNumber)
	}
	var asText string
	if err := json.Unmarshal(raw, &asText); err != nil {
		return 0
	}
	total := 0
	for _, r := range asText {
		if r < '0' || r > '9' {
			return 0
		}
		total = total*10 + int(r-'0')
	}
	return total
}

// positiveFloat decodes a JSON number or numeric string into a non-negative
// amount. Absent, non-numeric, and negative values return zero so an unusable
// duration never bills a fabricated length.
func positiveFloat(raw json.RawMessage) float64 {
	if len(raw) == 0 {
		return 0
	}
	var asNumber float64
	if err := json.Unmarshal(raw, &asNumber); err == nil {
		if asNumber <= 0 {
			return 0
		}
		return asNumber
	}
	var asText string
	if err := json.Unmarshal(raw, &asText); err != nil {
		return 0
	}
	var parsed float64
	if err := json.Unmarshal([]byte(asText), &parsed); err != nil || parsed <= 0 {
		return 0
	}
	return parsed
}
