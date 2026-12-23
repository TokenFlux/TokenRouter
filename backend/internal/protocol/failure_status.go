package protocol

import "github.com/tidwall/gjson"

// failure_status.go reads numeric error evidence without guessing a status
// from a symbolic code, descriptive message, or nested tool output.

// ExplicitFailureStatus accepts only integral HTTP errors in protocol fields.
// A bare numeric code is used by Google error envelopes.
func ExplicitFailureStatus(raw []byte) int {
	if !gjson.ValidBytes(raw) {
		return 0
	}
	for _, path := range []string{"response.error.status_code", "response.error.status", "error.status_code", "error.status", "status_code", "status", "error.code", "response.error.code"} {
		v := gjson.GetBytes(raw, path)
		if v.Type != gjson.Number && v.Type != gjson.String {
			continue
		}
		if n := int(v.Int()); n >= 400 && n <= 599 && v.Float() == float64(n) {
			return n
		}
	}
	return 0
}
