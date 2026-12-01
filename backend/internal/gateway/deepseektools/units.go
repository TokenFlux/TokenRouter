package deepseektools

import (
	"encoding/json"
)

// BillableUnits returns the quantity to charge for one successful tool
// response. A page-billed tool reads its documented count field, while a
// call-billed tool reports one unit per successful response.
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

// BillsPages reports whether the tool bills per page, which requires reading a
// reported count instead of charging one call.
func (s Spec) BillsPages() bool {
	return s.Unit == UnitPage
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
