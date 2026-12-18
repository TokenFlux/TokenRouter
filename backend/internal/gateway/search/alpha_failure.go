package search

// alpha_failure.go decides which upstream statuses allow fallback without
// penalizing a provider for an unsupported endpoint.

// AlphaFailurePorts binds search endpoint recovery to optional preparation
// and health effects.
type AlphaFailurePorts struct {
	// Prepare optionally runs after Failover or EndpointUnsupported permits
	// recovery. It executes before allowed provider side effects and
	// classified failure construction.
	Prepare func() // optional selected-failure preparation callback
	// Failover is consulted first and short-circuits EndpointUnsupported when
	// true. When both predicates decline, ResolveAlphaFailure returns nil and
	// performs no preparation or health callback.
	Failover func() bool // Alpha provider recovery predicate
	// EndpointUnsupported runs when Failover declines and can independently
	// select recovery. API-key 404/405 handling supplies this compatibility
	// decision through the request adapter.
	EndpointUnsupported func() bool // search endpoint incompatibility predicate
	// ApplySideEffects is required on selected recovery paths except statuses
	// 401, 404 and 405. Its returned disable flag reaches NewFailover after
	// optional preparation.
	ApplySideEffects func() bool // selected provider health-effect callback
	// NewFailover receives the provider-disable observation, false when health
	// effects are suppressed. Its returned value becomes the resolver result,
	// leaving error construction with the request adapter.
	NewFailover func(bool) error // Alpha classified failure constructor
}

// AlphaEndpointUnsupported reports whether an API-key search response
// permits unsupported-endpoint switching. Only 404 and 405 qualify, and
// OAuth or other credential paths keep their separate status handling.
func AlphaEndpointUnsupported(apiKey bool, statusCode int) bool {
	return apiKey && (statusCode == 404 || statusCode == 405)
}

// AlphaProviderErrorSideEffects reports whether search status handling
// permits provider-health effects. Authentication status 401 and
// missing/unsupported endpoint statuses 404 and 405 suppress those effects;
// other codes permit them.
func AlphaProviderErrorSideEffects(statusCode int) bool {
	switch statusCode {
	case 401, 404, 405:
		return false
	default:
		return true
	}
}

// ResolveAlphaFailure returns selected search recovery or nil when both
// recovery predicates decline. Failover is evaluated first, with
// EndpointUnsupported considered only when it returns false.
//
// Selected recovery invokes optional Prepare before provider side effects.
// Statuses 401, 404 and 405 suppress ApplySideEffects while still reaching
// NewFailover with disabled false; other statuses use its returned disable
// flag. Preparation and health callbacks therefore occur only for chosen
// recovery paths, and the caller owns the constructed error and any
// captured response replay.
func ResolveAlphaFailure(status int, p AlphaFailurePorts) error {
	// Choose recovery before preparation or health work, allowing unsupported
	// search endpoints to switch independently of ordinary provider failover
	// classification.
	if !p.Failover() && !p.EndpointUnsupported() {
		return nil
	}
	if p.Prepare != nil {
		p.Prepare()
	}
	disabled := false
	// Selected authentication or endpoint-compatibility statuses skip
	// provider-health mutation while still producing recovery evidence, so
	// NewFailover receives false for their disable observation.
	if AlphaProviderErrorSideEffects(status) {
		disabled = p.ApplySideEffects()
	}
	return p.NewFailover(disabled)
}
