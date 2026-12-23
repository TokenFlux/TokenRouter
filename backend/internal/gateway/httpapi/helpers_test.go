package httpapi

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/ops"
)

// Ops fixtures replace and restore the queue for each serial test.
var (
	opsErrorLogQueue    chan opsErrorLogJob
	testOpsCaptureQueue *captureOpsErrorQueue
)

// opsErrorLogJob retains one prepared fixture observation with its target Ops
// service.
type opsErrorLogJob struct {
	ops *ops.OpsService // target fixture Ops service
	// entry retains prepared mutable input submitted through the test
	// queue. Producers stop mutating it after send, and tests inspect it
	// after request logging finishes.
	entry *ops.OpsInsertErrorLogInput
}

// opsErrorLogQueueHealth records serial submission counters for
// captureOpsErrorQueue fixtures.
type opsErrorLogQueueHealth struct {
	Length, Enqueued, Dropped, Sanitized int64
}

// captureOpsErrorQueue prepares synchronous fixture inputs and counts
// nonblocking channel submissions.
type captureOpsErrorQueue struct {
	// health changes during synchronous Enqueue and remains a plain value.
	// Tests serialize those submissions with Health reads and inspect
	// returned copies.
	health opsErrorLogQueueHealth // serial submission health counters
}

// Enqueue prepares mutable fixture input synchronously before a nonblocking
// submission. Missing service or entry is ignored. Preparation records
// sanitation even when an error later drops the input, and a full channel
// increments dropped without queue admission.
//
// The queue retains the prepared pointer after send, so callers stop changing
// it and manually drain jobs only after request logging finishes. Length and
// enqueued counters advance on accepted send and are not decremented by those
// manual receives. Tests serialize global channel and health access rather than
// using this fixture as a production concurrent worker.
func (q *captureOpsErrorQueue) Enqueue(s *ops.OpsService, e *ops.OpsInsertErrorLogInput) {
	if s == nil || e == nil {
		return
	}
	// Prepare the mutable entry before channel submission, matching the
	// fixture's assertion that raw attempts are serialized and sanitized
	// even when preparation later drops input.
	sanitized, err := ops.PrepareErrorLogInput(e)
	if sanitized {
		q.health.Sanitized++
	}
	if err != nil {
		q.health.Dropped++
		return
	}
	// Use a nonblocking fixture send after preparation so a full channel
	// records a drop without blocking the HTTP request being asserted by
	// the test.
	select {
	case opsErrorLogQueue <- opsErrorLogJob{ops: s, entry: e}:
		q.health.Length++
		q.health.Enqueued++
	default:
		q.health.Dropped++
	}
}

// Shutdown accepts fixture shutdown and leaves its queue and counters
// unchanged.
func (q *captureOpsErrorQueue) Shutdown(context.Context) error { return nil }

// Health returns current fixture health counters by value. Callers serialize
// this read with Enqueue because its plain fields change during submission;
// the returned copy can be inspected independently afterward.
func (q *captureOpsErrorQueue) Health() opsErrorLogQueueHealth { return q.health }

// opsAccessFixture supplies read-only Key and ingress-marker callbacks for Ops
// tests. Effective loaded Key evidence wins before the fallback fixture Key;
// returned Key storage remains shared, and rejection uses the fixture's typed
// Gin marker.
func opsAccessFixture() OpsObservationAccess {
	return OpsObservationAccess{
		APIKey: func(c *gin.Context) *apikey.APIKey {
			if key, ok := EffectiveAPIKey(c); ok && key != nil {
				return key
			}
			// When effective request Key evidence is absent, use
			// the explicit fixture fallback so error-attribution
			// tests can supply identity independently of normal
			// authentication setup.
			value, _ := c.Get("ops_fallback_api_key")
			key, _ := value.(*apikey.APIKey)
			return key
		},
		Rejected: func(c *gin.Context) bool { return c != nil && c.GetBool("ops_test_rejected") },
	}
}

// opsLoggerFixture constructs error middleware with the current fixture queue
// and accessors.
func opsLoggerFixture(service *ops.OpsService) gin.HandlerFunc {
	return OpsErrorLoggerMiddleware(service, testOpsCaptureQueue, opsAccessFixture())
}

// newObservedLogger constructs an in-memory zap observer for warning-level
// fixture diagnostics.
func newObservedLogger(t *testing.T) (*zap.Logger, *observer.ObservedLogs) {
	t.Helper()
	core, logs := observer.New(zap.WarnLevel)
	return zap.New(core), logs
}

// parseResponsesFailedSSE checks one synthetic response.failed event and
// extracts response/error maps. It requires the exact event prefix, a
// data-prefixed JSON remainder and blank terminator, then checks payload type,
// failed response shape and sequence_number omission. SplitN accepts JSON
// whitespace containing extra lines within that remainder.
func parseResponsesFailedSSE(t *testing.T, body string) (map[string]any, map[string]any) {
	t.Helper()
	require.True(t, strings.HasPrefix(body, "event: response.failed\n"),
		"expect event: response.failed prefix, got: %q", body)
	require.True(t, strings.HasSuffix(body, "\n\n"))

	lines := strings.SplitN(strings.TrimSuffix(body, "\n\n"), "\n", 2)
	require.Len(t, lines, 2)
	require.True(t, strings.HasPrefix(lines[1], "data: "))
	jsonStr := strings.TrimPrefix(lines[1], "data: ")

	var parsed map[string]any
	require.NoError(t, json.Unmarshal([]byte(jsonStr), &parsed), "data must be valid JSON: %s", jsonStr)

	assert.Equal(t, "response.failed", parsed["type"])
	// The synthetic failure event omits sequence_number.
	_, hasSeq := parsed["sequence_number"]
	assert.False(t, hasSeq, "synthetic event must not emit sequence_number")

	resp, ok := parsed["response"].(map[string]any)
	require.True(t, ok, "response object missing")
	assert.Equal(t, "response", resp["object"])
	assert.Equal(t, "failed", resp["status"])

	errObj, ok := resp["error"].(map[string]any)
	require.True(t, ok, "error object missing")

	return resp, errObj
}
