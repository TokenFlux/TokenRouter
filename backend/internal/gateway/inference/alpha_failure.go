package inference

// alpha_failure.go decides which upstream statuses allow fallback without
// penalizing a provider for an unsupported endpoint.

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
