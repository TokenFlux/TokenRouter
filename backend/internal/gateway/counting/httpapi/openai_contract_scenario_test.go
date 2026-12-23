package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// openai_contract_scenario_test.go checks input_tokens.go and openai_input_token_attempt.go.

// tokenExecutionContract records selection and HTTP exchange order through the
// real token adapters.
type tokenExecutionContract struct {
	continuation bool
	previous     string
	t            *testing.T // owning fixture assertion context
	events       []string   // ordered token execution phases
	selections   int        // numbered provider selection count
}

// tokenContractTarget identifies one numbered provider for serial
// token-execution fixture exchanges.
type tokenContractTarget struct {
	f  *tokenExecutionContract // shared token phase recorder
	id int64                   // selected fixture provider number
}

// PlanTokenRoute records planning order and constructs the fixture group-model
// route. It requires a Key and keeps its group identity available to the shared
// planner before the token adapter selects an execution target.
func (f *tokenExecutionContract) PlanTokenRoute(_ context.Context, key *apikey.APIKey, model string) routing.RoutePlan {
	f.events = append(f.events, "plan")
	return routing.Plan(routing.PlanInput{GroupID: key.GroupID, RequestedModel: model, GroupMapping: routing.GroupMappingResult{Mapped: true, MappedModel: "group-model"}})
}

// TokenSessionHash records session lookup and returns the fixed fixture
// token-session identity.
func (f *tokenExecutionContract) TokenSessionHash(*gin.Context, []byte) string {
	f.events = append(f.events, "session")
	return "token-session"
}

// CheckKey records funding order and requires empty platform with afterWait
// false. It returns successful fixture admission, allowing the test to inspect
// whether route planning occurs before or after that initial check.
func (f *tokenExecutionContract) CheckKey(_ context.Context, _ *apikey.APIKey, _ *billing.UserSubscription, platform string, afterWait bool) error {
	f.events = append(f.events, "funding")
	require.Empty(f.t, platform)
	require.False(f.t, afterWait)
	return nil
}

// ApplyUserPromptReplacementToBody returns supplied token fixture bytes without
// prompt rewriting.
func (*tokenExecutionContract) ApplyUserPromptReplacementToBody(_ context.Context, body []byte, _ string) []byte {
	return body
}

// SelectInputTokens records numbered provider selection while checking client
// and mapped model identity separately. Second selection requires provider one
// excluded; each returned release callback records invocation, so tests can
// assert cleanup for both attempts.
func (f *tokenExecutionContract) SelectInputTokens(_ context.Context, _ *int64, previousResponseID, hash, model, routingModel string, excluded map[int64]struct{}, platform string) (InputTokensSelection, error) {
	f.events = append(f.events, "select")
	f.selections++
	if f.continuation {
		f.previous = previousResponseID
		require.Equal(f.t, "resp_owned_7", previousResponseID)
		require.Equal(f.t, "gpt-5.4", model)
	} else {
		require.Empty(f.t, previousResponseID)
		require.Equal(f.t, "client-model", model)
	}
	require.Equal(f.t, "token-session", hash)

	require.Equal(f.t, "group-model", routingModel)
	require.Empty(f.t, platform)
	if f.selections == 2 {
		require.Contains(f.t, excluded, int64(1))
	}
	return InputTokensSelection{
		Target:  tokenContractTarget{f: f, id: int64(f.selections)},
		Release: func() { f.events = append(f.events, "release") },
	}, nil
}

// Snapshot returns this numbered token fixture target on the OpenAI platform.
func (t tokenContractTarget) Snapshot() providercore.ProviderSnapshot {
	return providercore.ProviderSnapshot{ID: t.id, Platform: "openai"}
}

// RetryLimit disables retry on the same token fixture provider.
func (tokenContractTarget) RetryLimit() int { return 0 }

// ForwardInputTokens records exchange order and requires mapped body model
// identity. Provider one returns retryable 503; another target writes
// input_tokens 17, exposing provider exclusion and release order through the
// real input-token attempt loop.
func (t tokenContractTarget) ForwardInputTokens(_ context.Context, c *gin.Context, body []byte) error {
	t.f.events = append(t.f.events, "forward")
	require.Equal(t.f.t, "group-model", gjson.GetBytes(body, "model").String())
	// Fail the first provider before token output so the real adapter must exclude
	// it and run its release callback before another target succeeds.
	if t.id == 1 && !t.f.continuation {
		return &failover.UpstreamFailoverError{StatusCode: http.StatusServiceUnavailable}
	}
	c.JSON(http.StatusOK, gin.H{"input_tokens": 17})
	return nil
}

// TestOpenAITokensNativeHTTPContracts invokes Messages count and Responses
// input-token adapters with grouped access. It requires their distinct
// funding/planning order, two released attempts for Responses failover, and the
// same successful token-count JSON.
func TestOpenAITokensNativeHTTPContracts(t *testing.T) {
	fixture := &tokenExecutionContract{t: t}
	handler := NewOpenAITokensHandler(OpenAITokenOptions{MaxSwitches: 2}, OpenAITokenPorts{Execution: fixture, Funding: fixture, Diagnoser: routing.ModelAvailabilityDiagnoserFunc(unexpectedCountModelDiagnosis), ResolvedDiagnoser: routing.ModelAvailabilityDiagnoserFunc(unexpectedCountModelDiagnosis)}, fixture)
	writer := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(writer)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses/input_tokens", strings.NewReader(`{"model":"client-model","input":"hello","messages":[{"role":"user","content":"hello"}]}`))
	group := int64(7)
	c.Set(string(keyhttp.ContextKeyAPIKey), &apikey.APIKey{ID: 9, UserID: 7, GroupID: &group, Group: &routing.Group{
		ID: group, AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolAnthropicMessages, protocol.ProtocolOpenAIResponses},
	}})
	c.Set(authctx.ContextKeyUser, authctx.AuthSubject{UserID: 7})
	handler.ResponsesInputTokens(c)
	require.Equal(t, []string{"funding", "plan", "session", "select", "forward", "release", "select", "forward", "release"}, fixture.events)
	require.Equal(t, http.StatusOK, writer.Code)
	require.JSONEq(t, `{"input_tokens":17}`, writer.Body.String())
}
