package textattempt

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/egress"
	forwardcore "github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewaycapture "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// messages_gemini_attempts_test.go verifies admission timing and schedule
// feedback gating for Messages requests converted to Gemini execution. Its
// shared HTTP and scheduler scenarios preserve the distinction between
// successful acquisition, retry waiting and refusal, and confirm that local
// model-attribute rejections skip scheduler penalties.

// TestGeminiMessagesAcquireAdmissionTiming exercises selected capacity, waiting
// and failure through the Gemini Messages adapter. Retry acquisition must retain
// the initial admission endpoint without extending preprocessing.
func TestGeminiMessagesAcquireAdmissionTiming(t *testing.T) {
	testProviderAdmissionTiming(t, "/v1/messages", func(base textSession) admissionTimingAttempt {
		base.source = protocol.ProtocolAnthropicMessages
		bridge := &base
		return admissionTimingAttempt{acquire: bridge.Acquire, release: &bridge.providerReleaseFunc}
	})
}

// TestGeminiMessagesForwardSkipsScheduleReportOnModelAttributeError dispatches
// a forced-Gemini Messages attempt returning MODEL_CAPABILITY_UNSUPPORTED.
// ReportSchedule must stay uninvoked so client capability rejections do not
// penalize healthy Gemini accounts.
func TestGeminiMessagesForwardSkipsScheduleReportOnModelAttributeError(t *testing.T) {
	reported := 0
	runtime := New(Bindings{
		Forward: ForwardPorts{
			ForwardAsAnthropic: func(context.Context, *gin.Context, *gatewaycapture.ExecutionProvider, []byte, string, string, ...egress.TLSFingerprintRouterMatchResult) (*forwardcore.OpenAIResult, error) {
				return nil, apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", "ultra effort unsupported")
			},
		},
		Selection: SelectionPorts{
			ReportSelection: func(*gatewaycapture.SelectionResult, int64, string, bool, *int) {
				reported++
			},
		},
	})

	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/gemini/v1/messages", nil)

	execProv := &gatewaycapture.ExecutionProvider{
		Record: provider.Record{ID: 77, Platform: capability.PlatformGemini},
	}
	bridge := &textSession{
		source:        protocol.ProtocolAnthropicMessages,
		bindings:      runtime.bindings,
		c:             c,
		apiKey:        &apikey.APIKey{ID: 5},
		provider:      execProv,
		selection:     &gatewaycapture.SelectionResult{Provider: execProv},
		streamStarted: new(bool), reqLog: zap.NewNop(),
		forwardModel: "gemini-2.5-pro",
		forwardBody:  []byte(`{"model":"gemini-2.5-pro"}`),
	}

	out := bridge.Forward()
	bridge.OtherFailure(out.Err)
	require.Error(t, out.Err)
	require.Zero(t, reported)
}
