package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// countHTTPContract records count route, funding and failover behavior around
// the real HTTP loop.
type countHTTPContract struct {
	CountExecutor            // unconfigured fixture executor methods
	t             *testing.T // owning fixture assertion context
	events        []string   // ordered count execution phases
	attempts      int        // selected count target number
	// bodies contains independently copied attempted body bytes. Tests
	// inspect this serially collected history after the real count-attempt
	// loop finishes.
	bodies   [][]byte
	group    int64  // expected selected group identity
	platform string // observed funding platform label
}

// countHTTPContractTarget identifies one numbered attempt in the serial count
// fixture.
type countHTTPContractTarget struct {
	fixture *countHTTPContract // shared count scenario recorder
	id      int64              // selected count attempt number
}

// CheckKey records fixture funding order and its selected platform. It requires
// the final boolean to be false, matching FundingAdmission.CheckKey's initial
// funding/RPM path before waiting. Successful fixture admission lets the real
// count loop continue through its configured two-attempt exchange.
func (f *countHTTPContract) CheckKey(_ context.Context, _ *apikey.APIKey, _ *billing.UserSubscription, platform string, simple bool) error {
	f.events = append(f.events, "funding")
	f.platform = platform
	require.False(f.t, simple)
	return nil
}

// ApplyUserPromptReplacementToBody returns the fixture input bytes with no
// prompt replacement.
func (f *countHTTPContract) ApplyUserPromptReplacementToBody(_ context.Context, body []byte, _ string) []byte {
	return body
}

// SelectCountTarget records selection and allocates the next numbered fixture
// target. It requires the supplied group and client model, and on the second
// selection checks that provider one appears in the exclusion set.
func (f *countHTTPContract) SelectCountTarget(_ context.Context, group *int64, _ string, model string, excluded map[int64]struct{}) (CountTarget, error) {
	f.attempts++
	f.events = append(f.events, "select")
	require.Equal(f.t, f.group, *group)
	require.Equal(f.t, "client-model", model)
	if f.attempts == 2 {
		require.Contains(f.t, excluded, int64(1))
	}
	return countHTTPContractTarget{fixture: f, id: int64(f.attempts)}, nil
}

// PlanCountRoute records planning and builds a route using the current attempt
// counter. Its mapped model lets the test observe route regeneration across
// selections; Key group storage is supplied to the shared planner.
func (f *countHTTPContract) PlanCountRoute(_ context.Context, key *apikey.APIKey, model string) routing.RoutePlan {
	f.events = append(f.events, "plan")
	return routing.Plan(routing.PlanInput{GroupID: key.GroupID, RequestedModel: model, GroupMapping: routing.GroupMappingResult{Mapped: true, MappedModel: fmt.Sprintf("attempt-%d", f.attempts)}})
}

// TempUnscheduleRetryableError accepts fixture failover observations without
// scheduling a cooldown.
func (*countHTTPContract) TempUnscheduleRetryableError(context.Context, int64, *failover.UpstreamFailoverError) {
}

// Snapshot returns this fixture target identity on the Anthropic platform.
func (t countHTTPContractTarget) Snapshot() providercore.ProviderSnapshot {
	return providercore.ProviderSnapshot{ID: t.id, Platform: "anthropic"}
}

// RetryLimit disables retry on the same fixture count target.
func (t countHTTPContractTarget) RetryLimit() int { return 0 }

// ReleaseSession records session release in the fixture call-order evidence.
func (t countHTTPContractTarget) ReleaseSession(context.Context, string) {
	t.fixture.events = append(t.fixture.events, "release")
}

// ForwardCountTokens records forwarding and copies each attempted body for
// later assertions. Provider one returns a 503 failover signal; another target
// writes input_tokens 17 after validating the parsed group identity.
func (t countHTTPContractTarget) ForwardCountTokens(_ context.Context, c *gin.Context, parsed *requeststate.ParsedRequest) error {
	f := t.fixture
	f.events = append(f.events, "forward")
	f.bodies = append(f.bodies, append([]byte(nil), parsed.Body.Bytes()...))
	require.Equal(f.t, f.group, *parsed.GroupID)
	// Fail the first selected target with a retryable 503 so the real count
	// loop must exclude it, release its session and select another
	// provider.
	if t.id == 1 {
		return &failover.UpstreamFailoverError{StatusCode: http.StatusServiceUnavailable}
	}
	c.JSON(http.StatusOK, gin.H{"input_tokens": 17})
	return nil
}

// unexpectedCountModelDiagnosis panics when count execution enters an
// unconfigured diagnosis branch. Fixtures supply it where provider failover
// should resolve the scenario, so unexpected diagnosis fails visibly instead of
// returning empty availability evidence.
func unexpectedCountModelDiagnosis(context.Context, *int64, string, string) routing.ModelAvailabilityDiagnosis {
	panic("计数合同不应进入模型诊断")
}

func prefaceContext(body string) (*gin.Context, *httptest.ResponseRecorder) {
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/test", strings.NewReader(body))
	c.Set(authctx.ContextKeyUser, authctx.AuthSubject{UserID: 42, Concurrency: 0})
	return c, w
}

func prefaceKey() *apikey.APIKey {
	id := int64(7)
	return &apikey.APIKey{ID: 9, GroupID: &id, Group: &routing.Group{ID: id, AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolAnthropicMessages, protocol.ProtocolOpenAIResponses, protocol.ProtocolOpenAIChatCompletions, protocol.ProtocolGeminiGenerateContent}}}
}
