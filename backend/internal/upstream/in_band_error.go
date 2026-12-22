package upstream

import "github.com/tidwall/gjson"

// InBandError is a protocol failure inside a successful HTTP exchange. Keep
// the original payload for rule matching, never for the public error string.
type InBandError struct {
	Status int
	Body   []byte
	Cause  error
}

func (e *InBandError) Unwrap() error { return e.Cause }

func (e *InBandError) Error() string { return "upstream returned a protocol error" }

// HasErrorObject distinguishes a top-level failure from error:null, nested
// tool results and text that merely mentions an error.
func HasErrorObject(body []byte) bool {
	return gjson.GetBytes(body, "error").IsObject() && gjson.ValidBytes(body)
}
