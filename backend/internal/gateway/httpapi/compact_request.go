package httpapi

import (
	"context"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
)

// compact_request.go identifies remote compaction and retains its session
// seed. Outcome logging checks the stream error as a heartbeat may commit
// HTTP 200 before the upstream attempt fails.

// OpenAICompactSessionSeedKey stores a captured prompt-cache seed before Compact
// normalization removes that field, allowing later request construction to retain its session input.
const OpenAICompactSessionSeedKey = "openai_compact_session_seed"

// IsOpenAIResponsesCompactPath identifies the legacy compact endpoint and allowed subpaths.
// It compares the trimmed Responses path suffix with compact or its descendants.
// Missing request context produces no matching suffix, leaving ordinary Responses
// paths available for body-triggered detection.
func IsOpenAIResponsesCompactPath(c *gin.Context) bool {
	suffix := strings.TrimSpace(OpenAIResponsesRequestPathSuffix(c))
	return suffix == "/compact" || strings.HasPrefix(suffix, "/compact/")
}

// ResolveOpenAICompactSessionID selects session_id, conversation_id, then the
// saved prompt-cache seed for legacy Compact construction. A nonnil context
// carries a request; header candidates are trimmed, and a blank or mistyped
// saved seed is skipped.
//
// Compact normalization removes prompt_cache_key from the body, so the captured
// context seed supplies that identity after header candidates have been checked.
// With no usable candidate, including a nil context, each call generates a fresh
// UUID. Callers retain the returned value when repeated construction needs to
// use one generated session.
func ResolveOpenAICompactSessionID(c *gin.Context) string {
	if c != nil {
		if sessionID := strings.TrimSpace(c.GetHeader("session_id")); sessionID != "" {
			return sessionID
		}
		if conversationID := strings.TrimSpace(c.GetHeader("conversation_id")); conversationID != "" {
			return conversationID
		}
		if seed, ok := c.Get(OpenAICompactSessionSeedKey); ok {
			if seedStr, ok := seed.(string); ok && strings.TrimSpace(seedStr) != "" {
				return strings.TrimSpace(seedStr)
			}
		}
	}
	// Normalization may remove prompt_cache_key before upstream construction. If
	// no captured seed or client session remains, give this call a generated session value.
	return uuid.NewString()
}

// LogRemoteCompactOutcome reports legacy Compact status and request observations.
// Non-Compact paths are skipped. startedAt anchors nonnegative elapsed
// milliseconds, and available request, model, provider, and upstream-ID values
// are included in the structured event.
//
// A 2xx status initially counts as success, but a recorded Ops stream error
// changes the outcome to failed. This accounts for heartbeats committing HTTP
// 200 before a terminal error is emitted. Success logs at info and failure
// at warn, so consumers use compact_outcome together with the retained HTTP status.
func LogRemoteCompactOutcome(c *gin.Context, startedAt time.Time, forceCodexCLI bool) {
	if !IsOpenAIResponsesCompactPath(c) {
		return
	}

	var (
		ctx    = context.Background()
		path   string
		status int
	)
	if c != nil {
		if c.Request != nil {
			ctx = c.Request.Context()
			if c.Request.URL != nil {
				path = strings.TrimSpace(c.Request.URL.Path)
			}
		}
		if c.Writer != nil {
			status = c.Writer.Status()
		}
	}

	outcome := "failed"
	if status >= 200 && status < 300 {
		outcome = "succeeded"
	}
	// Heartbeats can commit HTTP 200 before an upstream failure. Consult the
	// recorded stream error so that committed status cannot turn this diagnostic into success.
	if outcome == "succeeded" && c != nil {
		if _, hasStreamErr := GetOpsStreamError(c); hasStreamErr {
			outcome = "failed"
		}
	}
	// Clamp elapsed milliseconds when the supplied start lies in the future.
	latencyMs := max(time.Since(startedAt).Milliseconds(), 0)

	fields := []zap.Field{
		zap.String("component", "handler.openai_gateway.responses"),
		zap.Bool("remote_compact", true),
		zap.String("compact_outcome", outcome),
		zap.Int("status_code", status),
		zap.Int64("latency_ms", latencyMs),
		zap.String("path", path),
		zap.Bool("force_codex_cli", forceCodexCLI),
	}

	if c != nil {
		if userAgent := strings.TrimSpace(c.GetHeader("User-Agent")); userAgent != "" {
			fields = append(fields, zap.String("request_user_agent", userAgent))
		}
		if model := strings.TrimSpace(GetOpsModel(c)); model != "" {
			fields = append(fields, zap.String("request_model", model))
		}
		if providerID, ok := GetOpsProviderID(c); ok {
			fields = append(fields, zap.Int64("provider_id", providerID))
		}
		if c.Writer != nil {
			if upstreamRequestID := strings.TrimSpace(c.Writer.Header().Get("x-request-id")); upstreamRequestID != "" {
				fields = append(fields, zap.String("upstream_request_id", upstreamRequestID))
			} else if upstreamRequestID := strings.TrimSpace(c.Writer.Header().Get("X-Request-Id")); upstreamRequestID != "" {
				fields = append(fields, zap.String("upstream_request_id", upstreamRequestID))
			}
		}
	}

	log := logging.FromContext(ctx).With(fields...)
	if outcome == "succeeded" {
		log.Info("codex.remote_compact.succeeded")
		return
	}
	log.Warn("codex.remote_compact.failed")
}
