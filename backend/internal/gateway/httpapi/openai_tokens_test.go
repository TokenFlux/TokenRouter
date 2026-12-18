package httpapi

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/counting"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewaysession "github.com/TokenFlux/TokenRouter/internal/gateway/session"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// Count entry fixtures record routing, funding, selection, and forwarding
// events without supplying generation operations. Their assertions distinguish
// the single upstream compatibility path from Grok's local estimator and check
// that failed funding prevents a count target from being selected.

// tokenEntryProbeForTest supplies token entry operations with ordered
// observations and funding failures.
type tokenEntryProbeForTest struct {
	OpenAITokenPorts                // unoverridden token backend defaults
	events           []string       // observed entry operation sequence
	key              *apikey.APIKey // configured effective API key
	eligibility      error          // configured funding admission failure
}

// inputTokensLoopProbe records native Responses input_tokens loop invocations
// after ingress and funding validation succeed.
type inputTokensLoopProbe struct {
	parent *tokenEntryProbeForTest // shared ordered-observation fixture
	call   InputTokensCall         // captured preflight call arguments
}

// newOpenAITokensEntryProbe binds one fixture to token backend and prompt
// operations.
func newOpenAITokensEntryProbe(p *tokenEntryProbeForTest) *OpenAITokensHandler {
	return NewOpenAITokensHandler(OpenAITokenOptions{MaxBodyBytes: 1024 * 1024, MaxSwitches: 2}, p, p)
}

// mark appends one observed operation to the fixture's event sequence.
func (p *tokenEntryProbeForTest) mark(value string) { p.events = append(p.events, value) }

// Access records the authentication read and returns the configured fixture
// key.
func (p *tokenEntryProbeForTest) Access(*gin.Context) (*apikey.APIKey, bool) {
	p.mark("access")
	return p.key, p.key != nil
}

// Plan records route planning and returns a plan for the key's group.
func (p *tokenEntryProbeForTest) Plan(_ context.Context, key *apikey.APIKey, model string) routing.RoutePlan {
	p.mark("plan")
	return routing.Plan(routing.PlanInput{GroupID: key.GroupID, RequestedModel: model})
}

// Eligibility records funding admission and returns the configured fixture
// failure.
func (p *tokenEntryProbeForTest) Eligibility(context.Context, *apikey.APIKey, *billing.UserSubscription) error {
	p.mark("eligibility")
	return p.eligibility
}

// SessionHash supplies a fixed sticky identity for all counting fixture
// requests.
func (p *tokenEntryProbeForTest) SessionHash(*gin.Context, OpenAISessionInput, []byte) string {
	return "session"
}

// MappedBodyCache records cache construction and returns a reader of the
// supplied body. The fixture reader ignores mapping arguments and retains the
// same byte slice. Callers use immutable fixture input for these ordering
// assertions.
func (p *tokenEntryProbeForTest) MappedBodyCache(body []byte) func(bool, string) []byte {
	p.mark("mapped-cache")
	return func(bool, string) []byte { return body }
}

// ApplyUserPromptReplacementToBody passes fixture input through for token entry
// parsing.
func (p *tokenEntryProbeForTest) ApplyUserPromptReplacementToBody(_ context.Context, body []byte, _ string) []byte {
	return body
}

// newNativeTokenEntryProbe creates HTTP counting input with an authenticated
// user and key. It returns the recorder, handler, and request body for
// assertions. The test context owns those resources throughout the synchronous
// entry call.
func newNativeTokenEntryProbe(t *testing.T, body string) (*tokenEntryProbeForTest, *OpenAITokensHandler, *gin.Context, *httptest.ResponseRecorder, io.ReadCloser) {
	t.Helper()
	writer := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(writer)
	c.Request = httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(body))
	c.Set(authctx.ContextKeyUser, authctx.AuthSubject{UserID: 7, Concurrency: 2})
	p := &tokenEntryProbeForTest{key: &apikey.APIKey{ID: 9, UserID: 7}}
	return p, newOpenAITokensEntryProbe(p), c, writer, c.Request.Body
}

// Context returns a background context for synchronous preflight probe checks.
func (*inputTokensLoopProbe) Context() context.Context { return context.Background() }

// Select records native preflight selection and returns one synthetic target.
func (p *inputTokensLoopProbe) Select(map[int64]struct{}, int64) (failover.Selection, bool, error) {
	p.parent.mark("input-select:" + p.call.PreviousResponseID)
	return failover.Selection{}, true, nil
}

// SelectionFailed records preflight selection failure in the parent sequence.
func (p *inputTokensLoopProbe) SelectionFailed(error, *failover.AttemptFailure, bool) {
	p.parent.mark("input-selection-failed")
}

// Forward records preflight forwarding and completes without failure.
func (p *inputTokensLoopProbe) Forward(failover.Selection) *failover.AttemptFailure {
	p.parent.mark("input-forward")
	return nil
}

// ForwardFailed records unclassified preflight failure in the parent sequence.
func (p *inputTokensLoopProbe) ForwardFailed(failover.Selection, error) {
	p.parent.mark("input-forward-failed")
}

// Exhausted records exhausted preflight retries in the parent sequence.
func (p *inputTokensLoopProbe) Exhausted(*failover.AttemptFailure) {
	p.parent.mark("input-exhausted")
}

// InputTokensExecution captures InputTokensCall and returns a loop probe.
func (p *tokenEntryProbeForTest) InputTokensExecution(_ *gin.Context, call InputTokensCall) counting.InputTokensPorts {
	p.mark("input-execution")
	return &inputTokensLoopProbe{parent: p, call: call}
}

// TestResponsesInputTokens_PreviousResponseIDValidation checks that non-string
// values, message IDs, and unowned response IDs fail closed with HTTP 400
// before funding or provider selection, while owned response IDs pass through
// to InputTokensExecution.
func TestResponsesInputTokens_PreviousResponseIDValidation(t *testing.T) {
	t.Run("rejects non-string previous_response_id", func(t *testing.T) {
		p, h, c, w, _ := newNativeTokenEntryProbe(t, `{"model":"gpt-5.4","previous_response_id":123,"input":"hi"}`)
		h.ResponsesInputTokens(c)
		require.Equal(t, http.StatusBadRequest, w.Code)
		require.Contains(t, w.Body.String(), "previous_response_id must be a string")
		require.NotContains(t, p.events, "eligibility")
		require.NotContains(t, p.events, "input-execution")
	})

	t.Run("rejects message_id spelling", func(t *testing.T) {
		p, h, c, w, _ := newNativeTokenEntryProbe(t, `{"model":"gpt-5.4","previous_response_id":"msg_123","input":"hi"}`)
		h.ResponsesInputTokens(c)
		require.Equal(t, http.StatusBadRequest, w.Code)
		require.Contains(t, w.Body.String(), "previous_response_id must be a response.id")
		require.NotContains(t, p.events, "eligibility")
		require.NotContains(t, p.events, "input-execution")
	})

	t.Run("rejects unowned response_id", func(t *testing.T) {
		p, h, c, w, _ := newNativeTokenEntryProbe(t, `{"model":"gpt-5.4","previous_response_id":"resp_unowned","input":"hi"}`)
		h.ResponsesInputTokens(c)
		require.Equal(t, http.StatusBadRequest, w.Code)
		require.Contains(t, w.Body.String(), "previous_response_id is not available for this user")
		require.NotContains(t, p.events, "eligibility")
		require.NotContains(t, p.events, "input-execution")
	})

	t.Run("admits owned response_id and forwards to selection", func(t *testing.T) {
		store := newResponsesFixture(responsesFixtureInputs{}).Lineage.Store
		require.NoError(t, store.BindHTTPResponseOwner(context.Background(), 0, "resp_owned_7", 7, 9, 0))

		p, h, c, w, _ := newNativeTokenEntryProbe(t, `{"model":"gpt-5.4","previous_response_id":"resp_owned_7","input":"hi"}`)
		p.ResponseOwner = func() gatewaysession.HTTPResponseOwnerReader { return store }
		h.ResponsesInputTokens(c)
		require.Equal(t, http.StatusOK, w.Code)
		require.Contains(t, p.events, "input-select:resp_owned_7")
		require.Contains(t, p.events, "input-forward")
	})
}

func (p *inputTokensLoopProbe) Release() { p.parent.mark("input-release") }
