package httpapi

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewaysession "github.com/TokenFlux/TokenRouter/internal/gateway/session"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// openai_token_ports.go defines controlled token-count targets and binds
// counting admission services.
// Token counting exposes controlled provider targets separately from diagnostic
// snapshots. HTTP adapters bind an effective-key copy, route plan, funding
// reader, response-ownership reader, and request-local body cache, then use
// the dedicated count loops to execute auxiliary queries with their own error
// output.

// InputTokensTarget binds provider metadata and retry allowance to native input
// counting.
type InputTokensTarget interface {
	// Snapshot returns selected-provider metadata for count observations
	// and error logs.
	Snapshot() provider.ProviderSnapshot
	// RetryLimit returns the selected provider's configured same-provider
	// counting retry allowance.
	RetryLimit() int
	// ForwardInputTokens executes native Responses counting for the
	// selected target. The target writes count or error output and can
	// return a classified failover error. Its caller owns any separate
	// selection release callback.
	ForwardInputTokens(context.Context, *gin.Context, []byte) error
}

// InputTokensSelection carries a controlled count target and optional selection
// cleanup. The forwarding adapter retires Release before the count loop retries
// or switches.
type InputTokensSelection struct {
	Target InputTokensTarget // selected controlled counting target
	// Release retires any resource returned by selection. The counting
	// forward adapter invokes it on both successful and failed exchanges
	// before retry handling.
	Release func()
}

// OpenAITokenExecution supplies route planning and selection for auxiliary
// token counts. Selected targets carry execution authority; snapshots provide
// only request observations.
type OpenAITokenExecution interface {
	// PlanTokenRoute resolves the effective key and model into a counting
	// route. Callers bind its result before selection. Group mapping
	// retains the requested identity separately from the model used to
	// select and prepare upstream input.
	PlanTokenRoute(context.Context, *apikey.APIKey, string) routing.RoutePlan
	// TokenSessionHash derives the counting request's session identity from
	// HTTP input. The result seeds compatible-provider selection and is
	// reused through any native preflight retries associated with the same
	// request.
	TokenSessionHash(*gin.Context, []byte) string
	// SelectInputTokens selects a native count target using group, optional
	// previous_response_id, session hash, client and routing models, and an
	// excluded-provider set. Selection uses select-only scheduler context.
	// Any resource returned with a usable target is owned by the forwarding
	// adapter and released before another attempt.
	SelectInputTokens(context.Context, *int64, string, string, string, string, map[int64]struct{}, string) (InputTokensSelection, error)
}

// TokenFunding checks current funding eligibility for authenticated auxiliary
// counting input.
type TokenFunding interface {
	// CheckKey checks funding admission for the supplied key, subscription,
	// and request flags. Counting callers pass an empty model and false
	// flag, then format any returned admission error before selecting a
	// count target.
	CheckKey(context.Context, *apikey.APIKey, *billing.UserSubscription, string, bool) error
}

// OpenAITokenPorts binds shared readers to request-local token counting
// adapters.
type OpenAITokenPorts struct {
	Diagnoser         routing.ModelAvailabilityDiagnoser            // compatibility-count model availability reader
	ResolvedDiagnoser routing.ModelAvailabilityDiagnoser            // routed preflight model availability reader
	Execution         OpenAITokenExecution                          // app-bound route and counting selection
	Funding           TokenFunding                                  // auxiliary funding admission checker
	ResponseOwner     func() gatewaysession.HTTPResponseOwnerReader // grouped HTTP response ownership reader
	// MissingDependencies stores app assembly failures. A nonempty list
	// causes Dependencies to reject entry processing before any counting
	// operation is called.
	MissingDependencies []string
	Rules               gatewayhttp.ErrorRuleMatcher // terminal preflight error-rule matcher
	// TempUnschedule optionally applies provider cooldowns after retryable
	// input-token failures exhaust same-provider retries.
	TempUnschedule func(context.Context, int64, *failover.UpstreamFailoverError)
}

// Access returns the effective key or a copy of the authenticated context key.
// EffectiveAPIKey supplies request-owned data when present. The availability
// boolean from the authentication lookup is retained when that path provides
// the key.
func (p OpenAITokenPorts) Access(c *gin.Context) (*apikey.APIKey, bool) {
	if key, ok := gatewayhttp.EffectiveAPIKey(c); ok {
		return key, true
	}
	key, ok := keyhttp.GetAPIKeyFromContext(c)
	return apikey.CopyAPIKey(key), ok
}

// Dependencies reports whether app assembly recorded missing token-entry
// services. It logs the stored names, using the request logger when log is nil.
// A 503 is written only when the HTTP response writer exists and remains
// unwritten.
func (p OpenAITokenPorts) Dependencies(c *gin.Context, log *zap.Logger) bool {
	if len(p.MissingDependencies) == 0 {
		return true
	}
	if log == nil {
		log = gatewayhttp.RequestLogger(c, "handler.openai_gateway.responses")
	}
	log.Error("openai.handler_dependencies_missing", zap.Strings("missing_dependencies", p.MissingDependencies))
	if c != nil && c.Writer != nil && !c.Writer.Written() {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": gin.H{"type": "api_error", "message": "Service temporarily unavailable"}})
	}
	return false
}

// tokenSelectionError classifies counting selection using the effective key's
// group. The routing model drives availability diagnosis, while displayModel
// drives client text. Model-not-found results mark a local configuration
// limitation in Gin observations.
func tokenSelectionError(c *gin.Context, diagnose routing.ModelAvailabilityDiagnoser, key *apikey.APIKey, routingModel, displayModel string) gatewayhttp.SelectionErrorResponse {
	var group *int64
	if key != nil {
		group = key.GroupID
	}
	result := gatewayhttp.ClassifySelectionError(c.Request.Context(), diagnose, group, routingModel, displayModel, "")
	if result.ModelNotFound {
		gatewayhttp.MarkOpsClientBusinessLimited(c, gatewayhttp.OpsClientBusinessLimitedReasonLocalModelConfiguration)
	}
	return result
}
