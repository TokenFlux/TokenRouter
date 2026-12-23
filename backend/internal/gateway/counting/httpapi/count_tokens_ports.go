package httpapi

import (
	"context"
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/gateway/counting"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	openaiprotocol "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// count_tokens_ports.go adapts provider selection, mapped request preparation,
// and failure output to the Messages count loop.
// Auxiliary count attempts select a provider and prepare mapped input while
// leaving generation slot admission to other request flows. The text count loop
// stores failure history and decides retry actions; these HTTP operations bind
// one current target and translate exhausted or canceled work into client output.
//
// Each preparation begins from the entry's parsed body so an earlier provider's
// mapped model cannot become the next attempt's input model. Parsed structures
// are copied with fresh body references, while unchanged bytes and session
// metadata can remain shared. SelectOnly counting never registers a provider
// session, so failed forwarding does not release shared sessions.

// CountTarget represents a selected token-count provider and exposes its execution metadata.
type CountTarget interface {
	// Snapshot returns provider facts used by selection observations and retry decisions.
	Snapshot() provider.ProviderSnapshot
	// RetryLimit returns the selected provider's same-provider count retry allowance.
	RetryLimit() int
	// ForwardCountTokens handles one prepared request using this selected target.
	// Nil error ends the count loop, including a locally written unsupported
	// response. Typed failover errors permit policy handling; other errors terminate after observation.
	ForwardCountTokens(context.Context, *gin.Context, *requeststate.ParsedRequest) error
}

// CountExecutor selects count providers without slots, plans group routes, and temporarily excludes retryable failures.
type CountExecutor interface {
	// SelectCountTarget selects a usable count target under the group and exclusions.
	// Callers supply the original request model and session hash. Success must
	// return a target whose snapshot and count operations are available for this attempt.
	SelectCountTarget(context.Context, *int64, string, string, map[int64]struct{}) (CountTarget, error)
	// PlanCountRoute resolves the group mapping used when preparing count input.
	PlanCountRoute(context.Context, *apikey.APIKey, string) routing.RoutePlan
	// TempUnscheduleRetryableError applies provider feedback from a typed count failure.
	// The count loop supplies the target ID and captured failure after policy
	// classifies it; the implementation owns the provider's scheduling side effect.
	TempUnscheduleRetryableError(context.Context, int64, *failover.UpstreamFailoverError)
}

// CountHTTPPorts binds shared dependencies and creates request-specific attempt state.
type CountHTTPPorts struct {
	// ClientGroupFallback authorizes a target group when client restrictions apply.
	// A nil callback leaves those incompatible requests with the Claude Code-only error.
	ClientGroupFallback gatewayhttp.ClientGroupFallbackResolver
	Diagnoser           routing.ModelAvailabilityDiagnoser // unavailable-model diagnostic dependency
	Executor            CountExecutor                      // count target and route operations
	Funding             TokenFunding
	// ReadAccess supplies a key when EffectiveAPIKey is absent. Its returned key
	// is copied before preparation, while an effective key is returned as stored.
	ReadAccess func(*gin.Context) (*apikey.APIKey, bool)
	// BusinessError can write a selection rejection through the supplied callback.
	// True means that output was handled; false permits model-availability classification.
	BusinessError func(*gin.Context, error, bool, func(int, string, string, bool)) bool
	// Failure writes the exhausted typed failure. A missing typed cause can pass
	// nil, and callers invoke this before returning from the terminal count path.
	Failure func(*gin.Context, *failover.UpstreamFailoverError, string, bool)
}

// countAttempt retains one HTTP count request across selection and prepared attempts.
type countAttempt struct {
	body  []byte         // group-adjusted count payload, shared across provider attempts
	ports CountHTTPPorts // bound count dependencies
	c     *gin.Context   // current HTTP request context
	key   *apikey.APIKey // copied request key view
	// parsed is the entry's base request, and attempt is replaced by Prepare
	// for each selected target. Unchanged bytes and session metadata can remain shared through shallow parsed copies.
	parsed, attempt *requeststate.ParsedRequest // parsed: original prepared input; attempt: current mapped input
	hash            string                      // selection session hash
	log             *zap.Logger                 // count request diagnostics
	// target is replaced after successful Select and retained on selection error.
	// Forward operates on this target under the count loop's serial call order.
	target CountTarget
}

// Access prefers the effective key and otherwise copies the configured reader's view.
// The returned flag is the source's lookup flag, including true with a nil
// pointer when a source stores one; request preparation requires a usable key on success.
func (p CountHTTPPorts) Access(c *gin.Context) (*apikey.APIKey, bool) {
	if key, ok := gatewayhttp.EffectiveAPIKey(c); ok {
		return key, true
	}
	key, ok := p.ReadAccess(c)
	return apikey.CopyAPIKey(key), ok
}

// Execution publishes the count route and creates serial request-specific attempt operations.
// Callers supply a usable key and parsed request after funding preflight.
// The initial plan receives Messages protocol, and attempt state retains a copied
// key alongside the original parsed input and selection hash.
func (p CountHTTPPorts) Execution(c *gin.Context, key *apikey.APIKey, parsed *requeststate.ParsedRequest, hash string, log *zap.Logger) (counting.CountPorts, error) {
	plan := p.Executor.PlanCountRoute(c.Request.Context(), key, parsed.Model).WithClientProtocol(protocol.ProtocolAnthropicMessages)
	c.Request = c.Request.WithContext(requeststate.WithGroup(c.Request.Context(), key.Group))
	_, admitted, err := gatewayhttp.BindTextRoute(c, key.Group, plan, protocol.ProtocolAnthropicMessages, parsed.Body.Bytes())
	if err != nil {
		return nil, err
	}
	return &countAttempt{ports: p, c: c, key: apikey.CopyAPIKey(key), parsed: parsed, body: admitted, hash: hash, log: log}, nil
}

// PrepareGroupAttempt copies parsed state and resolves group mapping for one attempt.
// CloneForBody creates a new body reference around the supplied bytes, which
// remain shared until replacement; SessionContext is also retained by reference.
// The upstream-accepted callback is cleared by cloning, and the group ID receives
// a separate pointer copied from the key when present.
//
// Reuse the admitted plan across provider retries. Unmapped preparation
// keeps supplied bytes; mapped preparation replaces the body and refreshes its
// parsed fields. Callers leave shared input bytes and SessionContext unchanged
// while an attempt uses them, and provide a route planner. Clone or reparse
// failures terminate preparation with an error.
func PrepareGroupAttempt(ctx context.Context, parsed *requeststate.ParsedRequest, body []byte, key *apikey.APIKey, requested string, plan func(context.Context, *apikey.APIKey, string) routing.RoutePlan) (*requeststate.ParsedRequest, routing.GroupMappingResult, error) {
	attempt, err := parsed.CloneForBody(body)
	if err != nil {
		return nil, routing.GroupMappingResult{}, err
	}
	// Copy group identity onto this attempt rather than retaining the key's pointer.
	// Replanning can then replace attempt metadata while the base parsed request remains available for later tries.
	var groupID *int64
	if key != nil && key.GroupID != nil {
		id := *key.GroupID
		groupID = &id
	}
	attempt.GroupID = groupID
	route, ok := requeststate.RoutePlanFromContext(ctx)
	if !ok || route.Models().RequestedModel != requested || groupID != nil && route.GroupID() != *groupID {
		route = plan(ctx, key, requested)
	}
	mapping := route.Mapping()
	if !mapping.Mapped {
		return attempt, mapping, nil
	}
	attempt.Model = mapping.MappedModel
	if err := attempt.ReplaceBody(openaiprotocol.ReplaceModelInBody(attempt.Body.Bytes(), mapping.MappedModel)); err != nil {
		return nil, routing.GroupMappingResult{}, err
	}
	return attempt, mapping, nil
}

// Context returns the current HTTP request context used by the count loop.
func (b *countAttempt) Context() context.Context { return b.c.Request.Context() }

// Select chooses and stores a count target using the original model and exclusions.
// Errors leave the previous target stored. Success records provider observations
// and returns its snapshot and retry limit; later operations use this selected target.
func (b *countAttempt) Select(excluded map[int64]struct{}, pin int64) (failover.Selection, error) {
	target, err := b.ports.Executor.SelectCountTarget(scheduler.WithRetryProvider(b.Context(), pin), b.key.GroupID, b.hash, b.parsed.Model, excluded)
	if err != nil {
		return failover.Selection{}, err
	}
	b.target = target
	value := target.Snapshot()
	gatewayhttp.SetOpsSelectedProvider(b.c, value)
	return failover.Selection{Provider: value, RetryLimit: target.RetryLimit()}, nil
}

// SelectionFailed writes the terminal error after provider selection stops.
// A retained attempt failure takes precedence over current availability diagnosis.
// Otherwise business errors can claim output before model diagnosis selects a
// local configuration or routing-capacity observation and the Messages error.
//
// The retained cause comes from a prior forward attempt, while the current
// selection error can describe exhaustion of the remaining candidates. Giving
// the captured cause priority keeps its upstream evidence available to Failure.
// With no such cause, diagnostics use the original model and current group;
// business handling can finish first without adding a second error envelope.
func (b *countAttempt) SelectionFailed(err error, last *failover.AttemptFailure) {
	b.log.Warn("gateway.count_tokens_select_provider_failed", zap.Error(err))
	if last != nil {
		// Selection can fail after a provider already returned a concrete failure.
		// Keep that captured response as the terminal evidence rather than replacing it with availability diagnosis.
		b.exhausted(last, "")
		return
	}
	if b.ports.BusinessError(b.c, err, false, func(status int, kind, message string, _ bool) {
		gatewayhttp.WriteAnthropicError(b.c, status, kind, "", message)
	}) {
		return
	}
	result := gatewayhttp.ClassifySelectionError(b.Context(), b.ports.Diagnoser, b.key.GroupID, b.parsed.Model, b.parsed.Model, "")
	if result.ModelNotFound {
		gatewayhttp.MarkOpsClientBusinessLimited(b.c, gatewayhttp.OpsClientBusinessLimitedReasonLocalModelConfiguration)
	} else {
		gatewayhttp.MarkOpsRoutingCapacityLimitedIfNoAvailable(b.c, err)
	}
	gatewayhttp.WriteAnthropicError(b.c, result.Status, result.ErrType, "", result.Message)
}

// Prepare rebuilds mapped input from the original parsed body for the current attempt.
// A clone or reparse failure writes a local bad-request response and returns
// false, stopping the loop before forwarding this selected target.
func (b *countAttempt) Prepare(_ failover.Selection) bool {
	var err error
	b.attempt, _, err = PrepareGroupAttempt(b.Context(), b.parsed, b.body, b.key, b.parsed.Model, b.ports.Executor.PlanCountRoute)
	if err != nil {
		gatewayhttp.WriteAnthropicError(b.c, http.StatusBadRequest, "invalid_request_error", "", "Failed to parse request body")
		return false
	}
	return true
}

// Forward runs the stored target with the freshly prepared count request.
// Nil error ends the loop. A typed failover error adds retry policy to the
// captured cause, while other errors remain terminal failures for observation and session release.
func (b *countAttempt) Forward(_ failover.Selection) *failover.AttemptFailure {
	err := b.target.ForwardCountTokens(b.Context(), b.c, b.attempt)
	if err == nil {
		return nil
	}
	if original, ok := errors.AsType[*failover.UpstreamFailoverError](err); ok {
		return &failover.AttemptFailure{Cause: err, Policy: original.RetryFailure()}
	}
	return &failover.AttemptFailure{Cause: err}
}

// ForwardFailed logs a terminal count error with the selected provider
// identifier. When the client disconnected mid-request, it marks unwritten
// responses with 499 via FailoverClientGone and downgrades logging to info;
// local Anthropic beta policy blocks mark Ops client business limitation and
// return without emitting an error-level forward failure.
func (b *countAttempt) ForwardFailed(selected failover.Selection, err error) {
	// Mark canceled unwritten count requests with 499 and avoid error-level logs
	// when the client disconnected mid-request or hit a local beta policy block.
	if gatewayhttp.FailoverClientGone(b.c) {
		b.log.Info("gateway.count_tokens_client_disconnected", zap.Int64("provider_id", selected.Provider.ID), zap.Error(err))
		return
	}
	if gatewayhttp.IsAnthropicBetaBlockedError(err) {
		gatewayhttp.MarkOpsClientBusinessLimited(b.c, gatewayhttp.OpsClientBusinessLimitedReasonLocalPolicyDenied)
		return
	}
	b.log.Error("gateway.count_tokens_forward_failed", zap.Int64("provider_id", selected.Provider.ID), zap.Error(err))
}

// Canceled applies the HTTP cancellation status policy after the count loop stops.
func (b *countAttempt) Canceled() { gatewayhttp.FailoverClientGone(b.c) }

// Exhausted writes the retained failure using the last selected provider's platform.
func (b *countAttempt) Exhausted(selected failover.Selection, last *failover.AttemptFailure) {
	b.exhausted(last, selected.Provider.Platform)
}

// exhausted extracts a typed failure and invokes the bound terminal error writer.
// An absent last failure or unmatched cause passes nil to that writer.
// The supplied platform identifies the last selection, or remains empty after selection exhaustion.
func (b *countAttempt) exhausted(last *failover.AttemptFailure, platform string) {
	var original *failover.UpstreamFailoverError
	if last != nil {
		errors.As(last.Cause, &original)
	}
	b.ports.Failure(b.c, original, platform, false)
}

// TempUnscheduleRetryableError applies scheduling feedback when the cause contains typed upstream failure.
// The count loop supplies a nonnil failure. Causes without that type are
// ignored, leaving provider feedback to the classification that produced the attempt failure.
func (b *countAttempt) TempUnscheduleRetryableError(ctx context.Context, id int64, failure *failover.AttemptFailure) {
	if original, ok := errors.AsType[*failover.UpstreamFailoverError](failure.Cause); ok {
		b.ports.Executor.TempUnscheduleRetryableError(ctx, id, original)
	}
}
