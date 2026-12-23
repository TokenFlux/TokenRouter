package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	gatewaygeneration "github.com/TokenFlux/TokenRouter/internal/gateway/generation"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
)

// mediaFailureProbe captures classifications and client errors from terminal
// media presentation.
type mediaFailureProbe struct {
	// MediaFailurePorts leaves unneeded operations unset. Calling any promoted
	// method outside this probe's implemented paths fails the test immediately.
	MediaFailurePorts
	result MediaNoProvider // configured classification return value
	status int             // captured HTTP failure status
	// typ: captured error category. message: captured client error.
	typ, message string
	// stream: captured presentation mode. conditional: captured capacity condition.
	stream, conditional bool
	// classified: classification call count. capacity: capacity observation count.
	classified, capacity int
}

// MediaClassify counts classification requests and returns the configured
// route failure.
func (p *mediaFailureProbe) MediaClassify() MediaNoProvider { p.classified++; return p.result }

// MediaCapacity counts capacity observations and retains their conditional
// marking flag.
func (p *mediaFailureProbe) MediaCapacity(_ error, conditional bool) {
	p.capacity++
	p.conditional = conditional
}

// MediaError captures status and error fields for later test assertions.
func (p *mediaFailureProbe) MediaError(status int, typ, message string, stream bool) {
	p.status = status
	p.typ = typ
	p.message = message
	p.stream = stream
}

// MediaNoAvailable treats every injected selection error as scheduler
// candidate absence.
func (p *mediaFailureProbe) MediaNoAvailable(error) bool { return true }

// TestMediaFailureHTTPPreservesImageCapacityAndGrokEligibility presents empty
// image selection and excluded Grok eligibility failure. Images use generic
// compatible capacity wording, while Grok takes its specialized eligibility
// path.
func TestMediaFailureHTTPPreservesImageCapacityAndGrokEligibility(t *testing.T) {
	p := &mediaFailureProbe{result: MediaNoProvider{Status: 503, Type: "api_error", Message: "original"}}
	WriteGenerationFailure(gatewaygeneration.GenerationFailure{Stage: "empty_selection"}, MediaFailureContext{Log: zap.NewNop()}, p)
	require.Equal(t, 503, p.status)
	require.Equal(t, "No available compatible providers", p.message)
	require.True(t, p.stream)
	require.False(t, p.conditional)
	p = &mediaFailureProbe{}
	WriteGenerationFailure(gatewaygeneration.GenerationFailure{Stage: "selection", Err: errors.New("no provider"), EligibilityRejected: true, Excluded: 2}, MediaFailureContext{Grok: true, Generation: true, Log: zap.NewNop()}, p)
	require.Equal(t, 503, p.status)
	require.Equal(t, "grok_media_no_eligible_provider", p.typ)
	require.Zero(t, p.classified)
	require.True(t, p.conditional)
}

// TestWriteGenerationFailure_ClientDisconnectSkipsFallback sends an unexpected
// context cancellation on both OpenAI Images and Grok Media paths. Both must
// short-circuit before Cyber warnings, provider feedback, or 502 fallback
// synthesis, marking unwritten responses with 499 and preserving committed
// status codes.
func TestWriteGenerationFailure_ClientDisconnectSkipsFallback(t *testing.T) {
	for _, grokMode := range []bool{false, true} {
		for _, committed := range []bool{false, true} {
			name := "openai_images"
			if grokMode {
				name = "grok_media"
			}
			if committed {
				name += "_committed"
			} else {
				name += "_unwritten"
			}
			t.Run(name, func(t *testing.T) {
				rec := httptest.NewRecorder()
				c, _ := gin.CreateTestContext(rec)
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				c.Request = httptest.NewRequest(http.MethodPost, "/v1/images/generations", nil).WithContext(ctx)
				if committed {
					c.String(http.StatusOK, "partial")
				}
				// mediaFailureProbe leaves MediaForwardCyber, MediaReportUnexpected,
				// MediaEnsureFallback, and MediaCommunicated nil so calling any of
				// them fails immediately.
				p := &mediaFailureProbe{}
				WriteGenerationFailure(
					gatewaygeneration.GenerationFailure{Stage: "unexpected", Err: context.Canceled},
					MediaFailureContext{Grok: grokMode, ProviderID: 9, Context: c, Log: zap.NewNop()},
					p,
				)
				require.Zero(t, p.status)
				if committed {
					require.Equal(t, http.StatusOK, c.Writer.Status())
				} else {
					require.Equal(t, gatewayhttp.StatusClientClosedRequest, c.Writer.Status())
					require.Empty(t, rec.Body.String())
				}
			})
		}
	}
}
