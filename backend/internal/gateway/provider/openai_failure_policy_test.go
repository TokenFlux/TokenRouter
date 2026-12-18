package provider

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
)

// TestClassifyOpenAIAPIKeyHealthFailureExclusions compares a
// provider-attributed 502 with shared, request-scoped, authentication, and
// same-provider retry failures. Only the ordinary provider failure qualifies
// for the API Key health classification.
func TestClassifyOpenAIAPIKeyHealthFailureExclusions(t *testing.T) {
	tests := []struct {
		name     string // health classification case label
		err      error  // forwarding failure under evaluation
		eligible bool   // expected provider health eligibility
	}{
		{name: "provider attributed 502", err: &failover.UpstreamFailoverError{StatusCode: http.StatusBadGateway}, eligible: true},
		{name: "request scoped capacity", err: &failover.UpstreamFailoverError{StatusCode: 529, RequestScopedTransient: true}},
		{name: "provider scoped overload", err: &failover.UpstreamFailoverError{StatusCode: 529, Scope: failover.GatewayFailureScopeShared}},
		{name: "dedicated same provider retry", err: &failover.UpstreamFailoverError{StatusCode: http.StatusTooManyRequests, RetryableOnSameProvider: true}},
		{name: "credential disable path", err: &failover.UpstreamFailoverError{StatusCode: http.StatusUnauthorized, Stage: failover.GatewayFailureStageProviderAuth, Scope: failover.GatewayFailureScopeProvider}},
		{name: "client request", err: &failover.UpstreamFailoverError{StatusCode: http.StatusBadRequest}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, eligible := ClassifyOpenAIAPIKeyHealthFailure(tt.err)
			require.Equal(t, tt.eligible, eligible)
		})
	}
}
