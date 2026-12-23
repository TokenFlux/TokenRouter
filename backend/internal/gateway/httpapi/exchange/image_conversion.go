package exchange

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/TokenFlux/TokenRouter/internal/gateway/errorpolicy"
	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/images"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/transport"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/codec/generatecontent"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// image_conversion.go connects the two HTTP ingress families to one selected
// image exchange. The ingress keeps its admission, error shape, completion
// recorder and retry loop. A validated receipt survives downstream failures.

// ImageConversion executes a single image-producing provider attempt.
type ImageConversion struct {
	Dependencies images.Dependencies
	Keepalive    time.Duration
}

// FromImages carries parsed multipart bytes straight to GenerateContent.
func (s *ImageConversion) FromImages(ctx context.Context, c *gin.Context, target *gatewayprovider.ExecutionProvider, parsed *upstream.ImageRequest) (*gatewayexecution.Observation, error) {
	selected, err := gatewayprovider.ProviderForProtocolAttempt(ctx, target)
	if err != nil {
		return nil, err
	}
	return s.execute(ctx, c, selected, parsed.Request)
}

// FromGemini decodes the original body after selection. The inference case
// only reaches this boundary on a confirmed image-only model.
func (s *ImageConversion) FromGemini(ctx context.Context, c *gin.Context, target *gatewayprovider.ExecutionProvider, body []byte, clientModel string, stream bool) (*gatewayexecution.Observation, error) {
	req, err := generatecontent.DecodeImageRequest(body)
	if err != nil {
		gatewayhttp.WriteGoogleError(c, http.StatusBadRequest, "Invalid image generation request")
		return nil, apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", "invalid image generation request")
	}
	req.Model, req.Stream = clientModel, stream
	return s.execute(ctx, c, target, req)
}

// execute invokes the resolved endpoint exactly once, then converts only
// the response presentation. The caller decides whether to try another target.
// @project-doc docs/architecture/protocol_conversion.md#image_conversion
func (s *ImageConversion) execute(ctx context.Context, c *gin.Context, target *gatewayprovider.ExecutionProvider, req *ir.Request) (*gatewayexecution.Observation, error) {
	if s == nil {
		return nil, errors.New("image conversion is unavailable")
	}
	started := time.Now()
	candidate, err := gatewayprovider.ResolveImageCapabilities(ctx, target, s.Dependencies.Attributes)
	if err != nil {
		return nil, err
	}
	client, upstream := candidate.ClientProtocol, candidate.UpstreamProtocol
	endpoint := map[protocol.ProtocolID]string{
		protocol.ProtocolGeminiGenerateContent: gatewayhttp.EndpointGeminiModels,
		protocol.ProtocolOpenAIResponses:       gatewayhttp.EndpointResponses,
		protocol.ProtocolImagesGenerations:     gatewayhttp.EndpointImagesGenerations,
		protocol.ProtocolImagesEdits:           gatewayhttp.EndpointImagesEdits,
	}[upstream]
	if endpoint == "" {
		return nil, errors.New("invalid image route")
	}
	model := candidate.Models.ProviderMappedModel
	gatewayhttp.SetOpsUpstreamModel(c, model)
	gatewayhttp.SetActualUpstreamEndpoint(c, endpoint)
	// Keep generation independent of the client connection, but retain server
	// cancellation and the request's shared accounting/telemetry scope.
	detached, release := transport.DetachUpstreamContext(ctx)
	defer release()
	if req.Stream && client != protocol.ProtocolGeminiGenerateContent {
		stop := gatewayhttp.StartOpenAISSEKeepalive(c, s.Keepalive)
		defer stop()
	}
	diag := s.Dependencies.ExecuteIR(detached, target, req)
	if diag.SkipOps {
		gatewayhttp.MarkOpsSkipMonitoring(c)
	}
	if diag.ExcludeSLA {
		gatewayhttp.MarkOpsSkipSLA(c)
	}
	if diag.StatusCode >= 400 {
		gatewayhttp.SetOpsUpstreamError(c, diag.StatusCode, http.StatusText(diag.StatusCode), diag.Detail)
	}
	counts := make(map[string]int)
	for _, loss := range diag.Losses {
		counts[string(loss.Kind)]++
	}
	snapshot := telemetry.NewProtocolConversion(telemetry.ConversionModeIRConverted, string(client), string(upstream), target.Record.Platform, "", counts)
	telemetry.ReplaceProtocolConversion(ctx, snapshot)
	if diag.FailoverErr != nil && diag.ObservedImages == 0 && diag.Response == nil {
		return nil, diag.FailoverErr
	}
	var result *gatewayexecution.Observation
	if diag.ObservedImages > 0 || diag.Response != nil {
		result = imageCompletion(req, diag, model, endpoint)
		result.ProtocolConversion = snapshot
		result.Duration = time.Since(started)
	}
	if diag.TerminalErr != nil || diag.Response == nil {
		return result, writeImageFailure(c, client, diag)
	}
	view := ir.ClientView{Model: req.Model, Request: req, Runtime: ir.DefaultRuntime()}
	parts, losses, err := convert.ImageOutput(client, diag.Response, view)
	if len(losses) > 0 {
		for _, loss := range losses {
			counts[string(loss.Kind)]++
		}
		result.ProtocolConversion = telemetry.NewProtocolConversion(telemetry.ConversionModeIRConverted, string(client), string(upstream), target.Record.Platform, "", counts)
		telemetry.ReplaceProtocolConversion(ctx, result.ProtocolConversion)
	}
	remaining := s.Dependencies.ImageLimits.Resolved().ResponseBytes
	for _, p := range parts {
		remaining -= int64(len(p.Data))
	}
	if err != nil || remaining < 0 {
		return result, writeImageFailure(c, client, &images.AttemptDiagnostics{StatusCode: http.StatusBadGateway})
	}
	if req.Stream {
		c.Header("Content-Type", "text/event-stream")
		c.Header("Cache-Control", "no-cache")
	} else {
		c.Header("Content-Type", "application/json; charset=utf-8")
	}
	for _, part := range parts {
		data := part.Data
		if req.Stream {
			data = sse.Append(nil, part)
		}
		if _, err = c.Writer.Write(data); err != nil {
			result.ClientDisconnect = true
			return result, err
		}
		if req.Stream {
			c.Writer.Flush()
		}
	}
	return result, nil
}

// imageCompletion projects disjoint billing counters and inclusive OpenAI
// presentation counters from the same receipt, even after delivery failure.
func imageCompletion(req *ir.Request, diag *images.AttemptDiagnostics, model, endpoint string) *gatewayexecution.Observation {
	out := &gatewayexecution.Observation{
		ModelIdentity:      gatewayexecution.ModelIdentity{Model: req.Model, UpstreamModel: model, UpstreamResponseModel: diag.ModelVersion},
		UpstreamEndpoint:   endpoint,
		Stream:             req.Stream,
		RequestID:          diag.RequestID,
		ConversationResult: gatewayexecution.ConversationResult{UpstreamResponseServiceTier: diag.ServiceTier},
		ImageResult:        gatewayexecution.ImageResult{ImageOperation: req.Image.Operation, ImageQuality: diag.SentQuality, ServedImageQuality: diag.ServedImageQuality, ImageInputCount: diag.InputImageCount, ImageCount: diag.ObservedImages, ImageFrameCount: diag.ImageFrameCount, FixedImageTier: diag.FixedImageTier, ImageInputSize: req.Image.Size, ImageOutputSizes: diag.ImageOutputSizes},
	}
	if diag.Response != nil {
		out.ImageCount = max(out.ImageCount, 1)
	}
	// Conversion counts only observed outputs, including a completed image
	// whose URL could not be downloaded. Model estimates never reach this path.
	out.ImageReceipt = out.ImageCount > 0
	if len(diag.ImageOutputSizes) == 1 {
		out.ImageOutputSize = diag.ImageOutputSizes[0]
	}
	if usage := diag.Usage; usage != nil {
		native := usage.ToTokenUsage()
		out.Accounting = protocol.InputDisjoint
		out.UsageState = protocol.UsageValid
		out.NativeUsage = &native
		out.Usage = openai.ForwardUsage{
			InputTokens:              native.InputTokens + native.CacheReadInputTokens + native.CacheCreationInputTokens,
			CacheReadInputTokens:     native.CacheReadInputTokens,
			CacheCreationInputTokens: native.CacheCreationInputTokens,
			OutputTokens:             native.OutputTokens,
			ImageInputTokens:         native.ImageInputTokens,
			ImageOutputTokens:        native.ImageOutputTokens,
			ImageCacheReadTokens:     native.ImageCacheReadTokens,
		}
	}
	return out
}

// writeImageFailure presents a bounded public diagnosis without using a
// provider body, signed URL or prompt as client-facing error text.
func writeImageFailure(c *gin.Context, client protocol.ProtocolID, diag *images.AttemptDiagnostics) error {
	status := http.StatusBadGateway
	kind, code, message := "upstream_error", "image_generation_failed", "Image generation failed"
	if diag.UserError {
		status = http.StatusBadRequest
		kind = "invalid_request_error"
		code = "invalid_image_request"
		message = "Unsupported image request or content"
	}
	if classified, ok := errors.AsType[*gatewayimage.UpstreamError](diag.TerminalErr); ok && classified.Code != "" {
		code = classified.Code
		// gatewayimage.DefaultErrorMessage returns neutral phrasing without
		// Creative Studio hold or refund claims.
		switch code {
		case upstream.ImageDownloadFailed:
			message = "Unable to retrieve the generated image"
		case upstream.InvalidImageOutputCode:
			message = "The upstream image is invalid"
		case upstream.ImageRateLimited:
			status = http.StatusTooManyRequests
			kind = "rate_limit_error"
			message = "The image model is temporarily rate limited"
		case upstream.ImageContentPolicyBlocked, upstream.ImageCopyrightBlocked,
			upstream.ImageModelNoImageReturned, upstream.ImageUnsupportedInput,
			upstream.ImageInvalidRequestParams, upstream.ImageResponseTooLarge,
			upstream.ImageOutputTooLarge, upstream.InvalidImageResponseCode:
			message = gatewayimage.DefaultErrorMessage(code, status)
		}
	}
	if errorpolicy.RequestRejection(diag.StatusCode) || diag.StatusCode == http.StatusNotFound {
		out := errorpolicy.Rejection(diag.StatusCode)
		status, kind = out.Status, out.Type
		if diag.StatusCode != 400 {
			message, code = out.Message, out.Type
		}
	}
	if out := diag.Presentation; out != nil {
		status, kind, code, message = out.Status, out.Type, out.Type, out.Message
	}
	if client == protocol.ProtocolGeminiGenerateContent {
		gatewayhttp.WriteGoogleError(c, status, message)
	} else {
		gatewayhttp.WriteImageError(c, &gatewayhttp.ImageErrorResponse{Status: status, Type: kind, Code: code, Message: message})
	}
	if diag.UserError {
		return apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", message)
	}
	return errors.New(message)
}
