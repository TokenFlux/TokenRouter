package httpapi

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/creative"
	gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/images"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream/grok"
)

// creative_requests_scenario_test.go verifies image operation dispatch.

// Grok creative editing sends source data through its JSON image endpoint,
// while Gemini rejects the unsupported inpaint operation before transport work.
// These scenarios inspect returned image bytes, outbound parameters, operation
// paths, and the recorder state on local rejection.

// TestExecuteCreativeGrokEditUsesJSONEditEndpoint supplies an edit source and
// a subsequent generation request. Editing must use the asserted JSON fields
// and data URL, return decoded image bytes, and choose the edit path while
// generation chooses its own endpoint.
func TestExecuteCreativeGrokEditUsesJSONEditEndpoint(t *testing.T) {
	const encoded = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="
	edited, err := base64.StdEncoding.DecodeString(encoded)
	require.NoError(t, err)
	upstream := &auxiliaryHTTPRecorder{responses: []*http.Response{
		{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(fmt.Sprintf(`{"data":[{"b64_json":%q}]}`, encoded)))},
		{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(fmt.Sprintf(`{"data":[{"b64_json":%q}]}`, encoded)))},
	}}
	requests := newAuxiliaryFixture(auxiliaryFixtureInputs{transport: upstream}).Requests
	deps := &images.Dependencies{
		Requests:    requests,
		Credentials: requests.Credentials,
		Identity:    requests.Identity,
		Transport:   upstream,
		Routes:      gatewayprovider.GrokRoutes{Validate: grok.ValidateBaseURL},
	}
	provider := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation, ID: 41,
			Platform: capability.PlatformGrok,
			Type:     capability.ProviderTypeAPIKey,
			Credentials: map[string]any{
				"api_key":  "grok-test-key",
				"base_url": "https://xai.test/v1",
			},
		},
	}
	run := creative.CreativeRun{Operation: creative.CreativeOperationEdit, RequestedOutputCount: 1, ImageSize: "2K", AspectRatio: "16:9"}
	payload := creative.CreativeRunPayload{Prompt: "edit this", Sources: []creative.CreativeInputImage{{Bytes: []byte("source"), Mime: "image/png"}}}
	execute := func(source protocol.ProtocolID, req *ir.Request) *images.AttemptDiagnostics {
		ctx := requeststate.WithClientProtocol(t.Context(), source)
		ctx = requeststate.WithRoutePlan(ctx, routing.Plan(routing.PlanInput{ClientProtocol: source, RequestedModel: "grok-imagine-image-2.0", ImageIntent: req.ImageIntent()}))
		target, err := gatewayprovider.ProviderForProtocolAttempt(ctx, provider)
		require.NoError(t, err)
		return deps.ExecuteIR(ctx, target, req)
	}
	res := execute(protocol.ProtocolImagesEdits, gatewayimage.ConstructIR(run, payload))
	require.NoError(t, res.FailoverErr)
	require.NoError(t, res.TerminalErr)
	require.Len(t, res.Response.Parts, 1)
	require.Equal(t, edited, res.Response.Parts[0].Media.Bytes)
	require.Equal(t, "https://xai.test/v1/images/edits", upstream.lastReq.URL.String())
	require.Equal(t, "application/json", upstream.lastReq.Header.Get("Content-Type"))
	var editBody map[string]any
	require.NoError(t, json.Unmarshal(upstream.lastBody, &editBody))
	require.Equal(t, "grok-imagine-image-2.0", editBody["model"])
	require.Equal(t, "b64_json", editBody["response_format"])
	require.Equal(t, "2k", editBody["resolution"])
	require.Equal(t, "16:9", editBody["aspect_ratio"])
	require.Equal(t, float64(1), editBody["n"])
	image, ok := editBody["image"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, "image_url", image["type"])
	require.Equal(t, "data:image/png;base64,c291cmNl", image["url"])

	generateRun := creative.CreativeRun{Operation: creative.CreativeOperationGenerate, RequestedOutputCount: 1, ImageSize: "1K"}
	generate := gatewayimage.ConstructIR(generateRun, creative.CreativeRunPayload{Prompt: "generate"})
	res = execute(protocol.ProtocolImagesGenerations, generate)
	require.NoError(t, res.FailoverErr)
	require.NoError(t, res.TerminalErr)
	require.Equal(t, "https://xai.test/v1/images/generations", upstream.lastReq.URL.String())
}

// TestCreativeGeminiInpaintIsRejectedBeforeUpstream supplies an inpaint operation
// to Gemini execution. The returned failure must be nonretryable and leave
// the recording transport empty, locating rejection before an upstream request.
func TestCreativeGeminiInpaintIsRejectedBeforeUpstream(t *testing.T) {
	upstream := &auxiliaryHTTPRecorder{}
	requests := newAuxiliaryFixture(auxiliaryFixtureInputs{transport: upstream}).Requests
	deps := &images.Dependencies{
		Requests:    requests,
		Credentials: requests.Credentials,
		Identity:    requests.Identity,
		Transport:   upstream,
		Routes:      gatewayprovider.GrokRoutes{Validate: grok.ValidateBaseURL},
	}
	geminiTarget := &gatewayprovider.ExecutionProvider{
		Record: providercore.Record{
			LoadLocation: time.LoadLocation,
			ID:           1,
			Platform:     capability.PlatformGemini,
		},
	}
	req := gatewayimage.ConstructIR(creative.CreativeRun{Operation: creative.CreativeOperationInpaint},
		creative.CreativeRunPayload{Prompt: "edit", Sources: []creative.CreativeInputImage{{Bytes: []byte("src")}}, Mask: &creative.CreativeInputImage{Bytes: []byte("mask")}})
	ctx := requeststate.WithClientProtocol(t.Context(), protocol.ProtocolGeminiGenerateContent)
	ctx = requeststate.WithRoutePlan(ctx, routing.Plan(routing.PlanInput{ClientProtocol: protocol.ProtocolGeminiGenerateContent, RequestedModel: "gemini-3.1-flash-image", ImageIntent: req.ImageIntent()}))
	_, routeErr := gatewayprovider.ProviderForProtocolAttempt(ctx, geminiTarget)
	require.Error(t, routeErr)
	res := deps.ExecuteIR(ctx, geminiTarget, req)
	require.NoError(t, res.FailoverErr)
	err := res.TerminalErr
	require.Error(t, err)
	require.False(t, creative.IsRetryableCreativeError(err))
	require.Empty(t, upstream.requests)
}
