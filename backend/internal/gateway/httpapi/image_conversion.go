package httpapi

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/creative"
	"github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	"github.com/TokenFlux/TokenRouter/internal/gateway/media"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/imageforward"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
)

// image_conversion.go connects the two HTTP ingress families to one selected
// image exchange. The ingress keeps its admission, error shape, completion
// recorder and retry loop. A validated receipt survives downstream failures.

// ImageConversion executes a single image-producing provider attempt.
type ImageConversion struct {
	Dependencies imageforward.Dependencies
	Keepalive    time.Duration
}

// geminiImageIntent inspects only routing evidence. Native paths keep the full
// request, even when it contains fields the cross-protocol codec cannot model.
func geminiImageIntent(body []byte) protocol.ImageIntent {
	in := protocol.ImageIntent{Count: 1}
	var modalitiesSet, imageConfig bool
	for _, key := range []string{"generationConfig", "generation_config"} {
		cfg := gjson.GetBytes(body, key)
		if !cfg.Exists() {
			continue
		}
		for _, k := range []string{"responseModalities", "response_modalities"} {
			modalities := cfg.Get(k)
			if !modalities.Exists() {
				continue
			}
			modalitiesSet = true
			for _, v := range modalities.Array() {
				if strings.EqualFold(v.String(), "IMAGE") {
					in.Explicit = true
				}
			}
		}
		for _, k := range []string{"imageConfig", "image_config"} {
			if cfg.Get(k).IsObject() {
				imageConfig = true
			}
		}
		for _, k := range []string{"candidateCount", "candidate_count"} {
			in.Count = max(in.Count, int(cfg.Get(k).Int()))
		}
	}
	// An explicit text or audio request must never be promoted to a billable
	// image call. Only infer an omitted choice from a resolved image-only model.
	in.Explicit = in.Explicit || !modalitiesSet && imageConfig
	in.Infer = !modalitiesSet && !imageConfig
	if !in.Infer && !in.Explicit {
		return in
	}
	// Most text-only requests contain no image or file parts. Avoid
	// constructing a second copy of the whole conversation on this hot path.
	if !bytes.Contains(body, []byte("inlineData")) && !bytes.Contains(body, []byte("inline_data")) && !bytes.Contains(body, []byte("fileData")) && !bytes.Contains(body, []byte("file_data")) && !bytes.Contains(body, []byte("\\u")) {
		return in
	}
	// Retain only the last user turn's count or one earlier model result.
	var inherited, remote bool
	gjson.GetBytes(body, "contents").ForEach(func(_, turn gjson.Result) bool {
		model := turn.Get("role").String() == "model"
		if !model {
			in.References = 0
			in.Remote = false
		}
		turn.Get("parts").ForEach(func(_, p gjson.Result) bool {
			if p.Get("thought").Bool() {
				return true
			}
			for _, key := range []string{"inlineData", "inline_data", "fileData", "file_data"} {
				ref := p.Get(key)
				if !ref.IsObject() {
					continue
				}
				mime := ref.Get("mimeType").String() + ref.Get("mime_type").String()
				file := strings.HasPrefix(key, "file")
				if mime != "" && !strings.HasPrefix(strings.ToLower(mime), "image/") {
					continue
				}
				if model {
					inherited = true
					remote = file
				} else {
					in.References++
					in.Remote = in.Remote || file
				}
				break
			}
			return true
		})
		return true
	})
	if in.References == 0 && inherited {
		in.References = 1
		in.Remote = remote
	}
	in.Edit = in.References > 0
	return in
}

// FromImages carries parsed multipart bytes straight to GenerateContent.
func (s *ImageConversion) FromImages(ctx context.Context, c *gin.Context, target *gatewayprovider.ExecutionProvider, parsed *media.ImageRequest, mapped string) (*forward.OpenAIResult, error) {
	client := protocol.ProtocolImagesGenerations
	if parsed.IsEdits() {
		client = protocol.ProtocolImagesEdits
	}
	ctx = requeststate.WithClientProtocol(ctx, client)
	selected, err := gatewayprovider.ProviderForProtocolAttempt(ctx, target)
	if err != nil {
		return nil, err
	}
	return s.execute(ctx, c, selected, parsed.IR(), client, mapped)
}

// FromGemini decodes the original body after selection. The inference case
// only reaches this boundary on a confirmed image-only model.
func (s *ImageConversion) FromGemini(ctx context.Context, c *gin.Context, target *gatewayprovider.ExecutionProvider, body []byte, clientModel, mapped string, stream bool) (*forward.OpenAIResult, error) {
	req, err := convert.DecodeRequest(protocol.ProtocolGeminiGenerateContent, body)
	if err != nil {
		WriteGoogleError(c, http.StatusBadRequest, "Invalid image generation request")
		return nil, apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", "invalid image generation request")
	}
	req.Model, req.Stream = clientModel, stream
	if req.Image == nil {
		req.Image = &ir.ImageOptions{Operation: "generate", N: 1}
		if req.Sampling.CandidateCount != nil {
			req.Image.N = int(*req.Sampling.CandidateCount)
		}
		if req.ImageIntent().Edit {
			req.Image.Operation = "edit"
		}
	}
	// Guard against disagreement between the lightweight inspection and the
	// typed decoder before acquiring credentials or sending any user data.
	if req.ImageIntent().Edit != requeststate.ImageIntentFromContext(ctx).Edit {
		WriteGoogleError(c, http.StatusBadRequest, "Ambiguous image editing input")
		return nil, apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", "ambiguous image editing input")
	}
	return s.execute(ctx, c, target, req, protocol.ProtocolGeminiGenerateContent, mapped)
}

// execute invokes the resolved endpoint exactly once, then converts only
// the response presentation. The caller decides whether to try another target.
// @project-doc docs/architecture/protocol_conversion.md#image_conversion
func (s *ImageConversion) execute(ctx context.Context, c *gin.Context, target *gatewayprovider.ExecutionProvider, req *ir.Request, client protocol.ProtocolID, mapped string) (*forward.OpenAIResult, error) {
	if s == nil {
		return nil, errors.New("image conversion is unavailable")
	}
	started := time.Now()
	upstream := target.Route.Protocol()
	endpoint := map[protocol.ProtocolID]string{
		protocol.ProtocolGeminiGenerateContent: EndpointGeminiModels,
		protocol.ProtocolOpenAIResponses:       EndpointResponses,
		protocol.ProtocolImagesGenerations:     EndpointImagesGenerations,
		protocol.ProtocolImagesEdits:           EndpointImagesEdits,
	}[upstream]
	if endpoint == "" {
		return nil, errors.New("invalid image route")
	}
	model := gatewayprovider.ExecutionModelPolicy(target).UpstreamModel(ctx, mapped)
	SetOpsUpstreamModel(c, model)
	SetActualUpstreamEndpoint(c, endpoint)
	// Keep generation independent of the client connection, but retain server
	// cancellation and the request's shared accounting/telemetry scope.
	detached, release := gatewayprovider.DetachUpstreamContext(ctx)
	defer release()
	if req.Stream && client != protocol.ProtocolGeminiGenerateContent {
		stop := StartOpenAISSEKeepalive(c, s.Keepalive)
		defer stop()
	}
	diag := s.Dependencies.ExecuteIR(detached, target, req, client, model)
	counts := make(map[string]int)
	for _, loss := range diag.Losses {
		counts[string(loss.Kind)]++
	}
	snapshot := telemetry.NewProtocolConversion(telemetry.ConversionModeIRConverted, string(client), string(upstream), target.Record.Platform, "", counts)
	telemetry.ReplaceProtocolConversion(ctx, snapshot)
	if diag.FailoverErr != nil && diag.ObservedImages == 0 && diag.Response == nil {
		return nil, diag.FailoverErr
	}
	var result *forward.OpenAIResult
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
		return result, writeImageFailure(c, client, &imageforward.AttemptDiagnostics{StatusCode: http.StatusBadGateway})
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
func imageCompletion(req *ir.Request, diag *imageforward.AttemptDiagnostics, model, endpoint string) *forward.OpenAIResult {
	out := &forward.OpenAIResult{
		Model: req.Model, UpstreamModel: model, UpstreamResponseModel: diag.ModelVersion,
		UpstreamEndpoint: endpoint, Stream: req.Stream, RequestID: diag.RequestID,
		UpstreamResponseServiceTier: diag.ServiceTier, ImageOperation: req.Image.Operation,
		ImageQuality: diag.SentQuality, ServedImageQuality: diag.ServedImageQuality,
		ImageInputCount: diag.InputImageCount, ImageCount: diag.ObservedImages, ImageFrameCount: diag.ImageFrameCount,
		ImageSize: diag.SentSize, ImageInputSize: req.Image.Size, ImageOutputSizes: diag.ImageOutputSizes,
	}
	if diag.Response != nil {
		out.ImageCount = max(out.ImageCount, 1)
	}
	if len(diag.ImageOutputSizes) == 1 {
		out.ImageOutputSize = diag.ImageOutputSizes[0]
	}
	if usage := diag.Usage; usage != nil {
		native := usage.ToTokenUsage()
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
func writeImageFailure(c *gin.Context, client protocol.ProtocolID, diag *imageforward.AttemptDiagnostics) error {
	status := http.StatusBadGateway
	kind, code, message := "upstream_error", "image_generation_failed", "Image generation failed"
	if diag.UserError {
		status = http.StatusBadRequest
		kind = "invalid_request_error"
		code = "invalid_image_request"
		message = "Unsupported image request or content"
	}
	if classified, ok := errors.AsType[*creative.CreativeUpstreamError](diag.TerminalErr); ok && classified.Code != "" {
		code = classified.Code
		// A gateway request has no creative hold. Only use diagnoses that
		// contain no claims about refunds or reserved funds.
		switch code {
		case creative.CreativeErrorCodeImageDownloadFailed:
			message = "Unable to retrieve the generated image"
		case creative.CreativeErrorCodeInvalidImageOutput:
			message = "The upstream image is invalid"
		case creative.CreativeErrorCodeRateLimited:
			status = http.StatusTooManyRequests
			kind = "rate_limit_error"
			message = "The image model is temporarily rate limited"
		case creative.CreativeErrorCodeContentPolicyBlocked, creative.CreativeErrorCodeCopyrightBlocked,
			creative.CreativeErrorCodeModelNoImage, creative.CreativeErrorCodeUnsupportedImage,
			creative.CreativeErrorCodeInvalidParams, creative.CreativeErrorCodeImageResponseTooLarge,
			creative.CreativeErrorCodeImageOutputTooLarge, creative.CreativeErrorCodeInvalidImageResponse:
			message = creative.DefaultCreativeErrorMessage(code, status)
		}
	}
	if client == protocol.ProtocolGeminiGenerateContent {
		WriteGoogleError(c, status, message)
	} else {
		WriteImageError(c, &ImageErrorResponse{Status: status, Type: kind, Code: code, Message: message}, func() int { return HeartbeatAdjustedWrittenSize(c) }, func() { StopOpenAIImagesJSONKeepaliveCommitted(c) })
	}
	if diag.UserError {
		return apperror.BadRequest("MODEL_CAPABILITY_UNSUPPORTED", message)
	}
	return errors.New(message)
}
