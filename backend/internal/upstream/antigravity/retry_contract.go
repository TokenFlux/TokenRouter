package antigravity

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"time"
)

// retry_contract.go defines structured Google model quota evidence.
const (
	AntigravityRateLimitThreshold       = 7 * time.Second
	AntigravitySmartRetryMinWait        = time.Second
	AntigravityDefaultRateLimitDuration = 30 * time.Second
	AntigravityModelCapacityRetryWait   = time.Second
	GoogleRPCStatusResourceExhausted    = "RESOURCE_EXHAUSTED"
	GoogleRPCStatusUnavailable          = "UNAVAILABLE" // RPC status for capacity observations
	// RPC retry-delay detail identifier.
	GoogleRPCTypeRetryInfo = "type.googleapis.com/google.rpc.RetryInfo"
	// RPC model-reason detail identifier.
	GoogleRPCTypeErrorInfo = "type.googleapis.com/google.rpc.ErrorInfo"
	// shared model-capacity reason marker.
	GoogleRPCReasonModelCapacityExhausted = "MODEL_CAPACITY_EXHAUSTED"
	GoogleRPCReasonRateLimitExceeded      = "RATE_LIMIT_EXCEEDED"
)

// AntigravityProviderSwitchError records an active model restriction.
type AntigravityProviderSwitchError struct {
	// No HTTP evidence exists for a cached model cooldown.
	StatusCode         int
	Headers            http.Header
	Body               []byte
	OriginalProviderID int64  // provider that requested a switch
	RateLimitedModel   string // model selected for limit handling
}

// Error formats the limited provider and model into the switch message.
func (e *AntigravityProviderSwitchError) Error() string {
	return fmt.Sprintf("provider %d model %s rate limited, need switch",
		e.OriginalProviderID, e.RateLimitedModel)
}

// IsAntigravityProviderSwitchError unwraps a typed switch signal from err
// using errors.AsType. An unmatched or nil error returns false; a typed nil
// match can return true with a nil pointer.
func IsAntigravityProviderSwitchError(err error) (*AntigravityProviderSwitchError, bool) {
	if switchErr, ok := errors.AsType[*AntigravityProviderSwitchError](err); ok {
		return switchErr, true
	}
	return nil, false
}

// WithResponse snapshots the original error before the transport body closes.
func (e *AntigravityProviderSwitchError) WithResponse(status int, headers http.Header, body []byte) *AntigravityProviderSwitchError {
	snapshot := *e
	snapshot.StatusCode = status
	snapshot.Headers = headers.Clone()
	snapshot.Body = bytes.Clone(body)
	return &snapshot
}
