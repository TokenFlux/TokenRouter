package imageforward

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	"github.com/TokenFlux/TokenRouter/internal/creative"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream/grok"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// request_builders.go maps a validated creative task into the gateway image IR
// and prepares one selected provider's wire document. Each attempt projects
// the original geometry independently and borrows immutable source uploads.

// imageAttempt keeps the encoded payload with its request identity so a
// credential recovery can replay it without rebuilding or remapping the IR.
type imageAttempt struct {
	size           string
	quality        string
	body           []byte
	contentType    string
	requestedModel string
	model          string
	prompt         string
	references     int
	operation      protocol.ProtocolID
	stream         bool
	gif            bool
	losses         []ir.Loss
}

// ConstructIR restores transient references and the saved defaults of queued
// tasks. Protocol choice and model mapping are deferred until provider selection.
func ConstructIR(run creative.CreativeRun, payload creative.CreativeRunPayload) *ir.Request {
	media := func(source creative.CreativeInputImage) *ir.Media {
		return &ir.Media{Type: ir.MediaImage, Source: ir.MediaSourceBytes, MIME: requeststate.FirstNonEmpty(source.Mime, "image/png"), Bytes: source.Bytes}
	}
	options := &ir.ImageOptions{
		Operation:         requeststate.FirstNonEmpty(run.Operation, payload.Operation),
		N:                 1,
		Size:              requeststate.FirstNonEmpty(payload.ImageSize, run.ImageSize),
		AspectRatio:       requeststate.FirstNonEmpty(payload.AspectRatio, run.AspectRatio),
		OutputFormat:      ResolveRequestedOutputFormat(run, payload),
		OutputCompression: payload.OutputCompression,
		Quality:           payload.Quality,
		Complexity:        payload.Complexity,
		Style:             payload.Style,
		Background:        payload.Background,
		InputFidelity:     payload.InputFidelity,
		ThinkingLevel:     payload.ThinkingLevel,
	}
	if run.FrameCount > 0 && options.OutputFormat == "gif" {
		options.FrameCount = new(run.FrameCount)
		options.FrameDurationMS = new(run.FrameDurationMS)
	}
	parts := make([]ir.Part, 1, len(payload.Sources)+1)
	parts[0] = ir.Part{Kind: ir.PartText, Text: payload.Prompt}
	for _, source := range payload.Sources {
		parts = append(parts, ir.Part{Kind: ir.PartMedia, Media: media(source)})
	}
	if payload.Mask != nil {
		options.Mask = media(*payload.Mask)
	}
	return &ir.Request{
		Model:    requeststate.FirstNonEmpty(run.RequestedModel, run.Model),
		Image:    options,
		Messages: []ir.Message{{Role: ir.RoleUser, Parts: parts}},
	}
}

// prepareRequest resolves only capability policy. The fully mapped model is
// already fixed by the routing plan and is never mapped again here.
func (d *Dependencies) prepareRequest(ctx context.Context, target *gatewayprovider.ExecutionProvider, original *ir.Request, client protocol.ProtocolID, model string) (imageAttempt, error) {
	if original == nil || original.Image == nil {
		return imageAttempt{}, errors.New("image request is required")
	}
	intent := original.ImageIntent()
	if intent.Count > 1 || intent.Preview || original.Sampling.CandidateCount != nil && *original.Sampling.CandidateCount > 1 {
		return imageAttempt{}, errors.New("multiple outputs or previews require a native image route")
	}
	a := imageAttempt{
		requestedModel: original.Model, model: model,
		operation: protocol.ProtocolImagesGenerations, gif: intent.GIF, references: intent.References,
	}
	a.prompt, _ = original.ImageInputs()
	if original.Image.Operation != "generate" {
		a.operation = protocol.ProtocolImagesEdits
	}
	route := convert.Route{Client: client, Upstream: a.operation}
	dialect := &route.Dialect.Image
	switch target.Record.Platform {
	case capability.PlatformGemini:
		route.Upstream = protocol.ProtocolGeminiGenerateContent
	case capability.PlatformGrok:
		dialect.Grok = true
	case capability.PlatformOpenAI:
		if target.View().IsOpenAIOAuthLike() {
			route.Upstream = protocol.ProtocolOpenAIResponses
			dialect.OAuth = true
			dialect.MainModel = target.View().CodexImageResponsesModel()
			a.stream = true
		} else {
			mode, err := gatewayprovider.ExecutionProtocolRecord(target).ImageStreamMode(a.operation)
			if err != nil {
				return a, err
			}
			a.stream = mode.UpstreamStream(false)
			if a.gif && a.stream {
				return a, errors.New("GIF output requires a buffered Images endpoint")
			}
		}
	default:
		return a, errors.New("unsupported image execution platform")
	}
	attributes := gatewayprovider.ExecutionModelAttributes(target, model)
	if (target.Capabilities == nil || target.Capabilities.Target.Model != model) && d.Attributes != nil {
		resolved, err := gatewayprovider.ResolveModelAttributes(ctx, target, model, d.Attributes, string(route.Upstream))
		if err != nil {
			return a, err
		}
		attributes = resolved.Attributes
	}
	req := *original
	req.Model = model
	req.Stream = a.stream
	req.Image = original.Image.Clone()
	if a.stream && !dialect.OAuth {
		req.Image.PartialImages = new(0)
	}
	if target.Record.Platform == capability.PlatformOpenAI {
		dialect.DallE = UsesOpenAILegacyResponseFormatForMedia(model, attributes.Media)
		dialect.PassN = openai.ShouldPassOpenAIImagesNForMedia(model, req.Image.N, attributes.Media)
	}
	a.losses = projectImageOptions(&req, route, attributes)
	if target.Record.Platform == capability.PlatformOpenAI && req.Image.Size == "" && original.Image.Size != "" {
		return a, errors.New("no compatible image dimensions")
	}
	a.size = req.Image.Size
	if dialect.Grok {
		a.size = strings.ToLower(a.size)
	}
	if route.Upstream != protocol.ProtocolGeminiGenerateContent {
		a.quality = strings.TrimSpace(req.Image.Quality)
	}
	x, err := convert.NewExchangeFromIR(&req, convert.Options{Route: route, ClientModel: a.requestedModel})
	if err != nil {
		return a, err
	}
	a.body, a.contentType, err = x.UpstreamPayload()
	a.losses = append(a.losses, x.Losses()...)
	return a, err
}

// projectImageOptions adapts optional quality and geometry to the selected
// model. The caller supplies a private copy so route changes never compound
// approximation or discard a setting that another provider supports.
func projectImageOptions(req *ir.Request, route convert.Route, attributes modelcatalog.Attributes) []ir.Loss {
	o, media := req.Image, attributes.Media
	size, ratio := o.Size, o.AspectRatio
	var losses []ir.Loss
	drop := func(field *string, name string) {
		losses = append(losses, ir.Loss{Kind: ir.LossImageOptionDropped, Path: "image." + name})
		*field = ""
	}
	if media != nil && o.Quality != "" && media.Qualities != nil && !slices.Contains(media.Qualities, o.Quality) {
		drop(&o.Quality, "quality")
	}
	if o.ThinkingLevel != "" {
		if supported := attributes.EffortSupport(o.ThinkingLevel); supported != nil && !*supported {
			drop(&o.ThinkingLevel, "thinking_level")
		}
	}
	switch {
	case route.Upstream == protocol.ProtocolGeminiGenerateContent:
		o.Size, o.AspectRatio = normalizeGeminiGeometry(size, ratio)
		if media != nil {
			o.Size = nearestTier(o.Size, media.ImageSizes)
			if w, h, ok := creative.ParsePixelDimensions(size); ok && (ratio == "" || ratio == "auto") && len(media.AspectRatios) > 0 {
				o.AspectRatio = fmt.Sprintf("%d:%d", w, h)
			}
			o.AspectRatio = nearestAspect(o.AspectRatio, media.AspectRatios)
			if o.Background != "" && media.BackgroundOptions != nil && !slices.Contains(media.BackgroundOptions, o.Background) {
				drop(&o.Background, "background")
			}
		}
	case route.Dialect.Image.Grok:
		codec := gatewayprovider.GrokMediaCodec()
		o.Size = codec.GrokImagineImageResolutionFromSize(size)
		if o.Size == "" {
			o.Size = "2k"
		}
		if size == "512" {
			o.Size = "1k"
		}
		if o.AspectRatio == "" {
			o.AspectRatio = codec.GrokImagineAspectRatioFromSize(size)
		}
		if media != nil {
			o.Size = nearestTier(o.Size, media.ImageSizes)
			o.AspectRatio = nearestAspect(o.AspectRatio, media.AspectRatios)
		}
		o.AspectRatio = grok.NormalizeImagineAspectRatio(o.AspectRatio)
	default:
		o.Size = ResolveOpenAIWireSize(size, ratio, req.Model, media)
		o.AspectRatio = ""
	}
	if (size != "" && size != "auto" && !strings.EqualFold(size, o.Size)) || (ratio != "" && ratio != "auto" && ratio != o.AspectRatio) {
		losses = append(losses, ir.Loss{Kind: ir.LossImageSizeApproximated, Path: "image.size"})
	}
	return losses
}

// nearestTier compares the long edges of named tiers, preserving the
// declared order on ties and leaving unrelated pixel presets alone.
func nearestTier(size string, choices []string) string {
	edge := func(label string) float64 {
		if label == "512" {
			return 512
		}
		value, _ := strconv.ParseFloat(strings.TrimSuffix(strings.ToUpper(label), "K"), 64)
		return value * 1024
	}
	want := edge(size)
	if want <= 0 {
		return size
	}
	best := math.Inf(1)
	for _, candidate := range choices {
		if n := edge(candidate); n > 0 && math.Abs(n-want) < best {
			size, best = candidate, math.Abs(n-want)
		}
	}
	return size
}

// nearestAspect minimizes the relative distortion for known model ratios.
func nearestAspect(ratio string, choices []string) string {
	w, h, ok := parseAspectRatioPair(ratio)
	if !ok {
		return ratio
	}
	best := math.Inf(1)
	for _, candidate := range choices {
		cw, ch, valid := parseAspectRatioPair(candidate)
		if !valid {
			continue
		}
		score := math.Abs(math.Log((cw / ch) / (w / h)))
		if score < best {
			ratio, best = candidate, score
		}
	}
	return ratio
}

// ResolveOpenAIWireSize preserves valid dimensions and projects tier/ratio
// requests onto the selected model's legal pixel geometry. Legacy queued
// runs without catalog metadata retain their family-specific fallbacks.
func ResolveOpenAIWireSize(imageSize, aspectRatio string, upstreamModel string, mediaCaps ...*modelcatalog.MediaCapabilities) string {
	trimmed := strings.TrimSpace(imageSize)
	ratio := strings.TrimSpace(aspectRatio)
	var media *modelcatalog.MediaCapabilities
	if len(mediaCaps) > 0 {
		media = mediaCaps[0]
	}
	mode := creative.EffectiveMediaSizeMode(media)
	if strings.EqualFold(trimmed, "auto") {
		if mode == modelcatalog.ImageSizeModeResolutionAndAspect || creative.ExecutionRouteSupportsImageSize(media, "auto") {
			return "auto"
		}
		trimmed = "1K"
	}
	if w, h, ok := creative.ParsePixelDimensions(trimmed); ok {
		pixels := creative.FormatPixelDimensions(w, h)
		if mode == modelcatalog.ImageSizeModeResolutionAndAspect || creative.ExecutionRouteSupportsImageSize(media, pixels) {
			return pixels
		}
		ratio = fmt.Sprintf("%d:%d", w, h)
	}
	if media != nil {
		switch mode {
		case modelcatalog.ImageSizeModeCustomDimensions:
			size := resolveGPTImage2FallbackSize(trimmed, ratio)
			if creative.ExecutionRouteSupportsImageSize(media, size) {
				return size
			}
			return nearestPixelPreset(media, trimmed, ratio)
		case modelcatalog.ImageSizeModePixelPresets:
			if len(media.ImageSizes) > 0 {
				return nearestPixelPreset(media, trimmed, ratio)
			}
		case modelcatalog.ImageSizeModeResolutionAndAspect:
			if media.ImageSizeMode != nil || len(media.ImageSizes) > 0 {
				return resolveProportionalTierSize(nearestTier(trimmed, media.ImageSizes), nearestAspect(ratio, media.AspectRatios))
			}
		}
	}

	normalizedModel := strings.ToLower(strings.TrimSpace(upstreamModel))
	isGPTImage1 := strings.HasPrefix(normalizedModel, "gpt-image-1") || strings.HasPrefix(normalizedModel, "openai/gpt-image-1") || strings.Contains(normalizedModel, "chatgpt-image")
	isGPTImage2 := strings.HasPrefix(normalizedModel, "gpt-image-2") || strings.HasPrefix(normalizedModel, "openai/gpt-image-2")
	isDallE3 := strings.Contains(normalizedModel, "dall-e-3")

	if isGPTImage1 || isDallE3 {
		longEdge := 1536
		if isDallE3 {
			longEdge = 1792
		}
		w, h, _ := parseAspectRatioPair(ratio)
		switch {
		case w > h:
			return creative.FormatPixelDimensions(longEdge, 1024)
		case w < h:
			return creative.FormatPixelDimensions(1024, longEdge)
		default:
			return "1024x1024"
		}
	}
	if isGPTImage2 {
		return resolveGPTImage2FallbackSize(trimmed, ratio)
	}
	return resolveProportionalTierSize(trimmed, ratio)
}

// resolveProportionalTierSize scales resolution tier labels ("512", "1K", "2K",
// "4K", "8K") to 16-pixel-aligned dimensions matching ratio.
func resolveProportionalTierSize(sizeHint, ratio string) string {
	if strings.EqualFold(sizeHint, "512") {
		return formatProportionalTierDimensions(512, ratio)
	}
	tier := pricing.NormalizeImageBillingTierOrDefault(sizeHint)
	switch tier {
	case pricing.ImageBillingSize8K:
		return formatProportionalTierDimensions(8192, ratio)
	case pricing.ImageBillingSize4K:
		return formatProportionalTierDimensions(4096, ratio)
	case pricing.ImageBillingSize2K:
		return formatProportionalTierDimensions(2048, ratio)
	case pricing.ImageBillingSize1Point5K:
		return formatProportionalTierDimensions(1536, ratio)
	default:
		return formatProportionalTierDimensions(1024, ratio)
	}
}

// nearestPixelPreset minimizes aspect distortion first and long-edge
// distance second. Declared order settles ties between equivalent presets.
func nearestPixelPreset(media *modelcatalog.MediaCapabilities, size, ratio string) string {
	rw, rh, ok := parseAspectRatioPair(ratio)
	if !ok {
		rw, rh = 1, 1
	}
	w, h, ok := creative.ParsePixelDimensions(size)
	if !ok {
		w, h, _ = creative.ParsePixelDimensions(resolveProportionalTierSize(size, ratio))
	}
	var selected string
	bestShape, bestSize := math.Inf(1), math.Inf(1)
	for _, preset := range media.ImageSizes {
		pw, ph, valid := creative.ParsePixelDimensions(preset)
		if !valid || creative.ValidateCustomDimensions(pw, ph, media.CustomSize) != nil {
			continue
		}
		shape := math.Abs(math.Log(float64(pw) / float64(ph) / (rw / rh)))
		distance := math.Abs(float64(max(pw, ph)) - float64(max(w, h)))
		if shape < bestShape || shape == bestShape && distance < bestSize {
			selected = creative.FormatPixelDimensions(pw, ph)
			bestShape, bestSize = shape, distance
		}
	}
	if selected == "" && creative.ExecutionRouteSupportsImageSize(media, "auto") {
		return "auto"
	}
	return selected
}

// resolveGPTImage2FallbackSize maps legacy tier labels onto valid 16-pixel
// step-aligned dimensions satisfying GPT Image 2 edge (480..3840), area
// (655,360..8,294,400), and 3:1 aspect-ratio limits.
func resolveGPTImage2FallbackSize(sizeHint, ratio string) string {
	tier := pricing.NormalizeImageBillingTierOrDefault(sizeHint)
	if strings.EqualFold(sizeHint, "512") {
		tier = pricing.ImageBillingSize1K
	}
	switch tier {
	case pricing.ImageBillingSize4K, pricing.ImageBillingSize8K:
		switch ratio {
		case "16:9", "21:9", "19.5:9", "20:9", "2:1":
			return "3840x2160"
		case "9:16", "9:21", "9:19.5", "9:20", "1:2":
			return "2160x3840"
		case "3:2":
			return "3456x2304"
		case "2:3":
			return "2304x3456"
		case "4:3":
			return "3264x2448"
		case "3:4":
			return "2448x3264"
		default:
			return "2880x2880"
		}
	case pricing.ImageBillingSize2K:
		switch ratio {
		case "21:9", "19.5:9", "20:9":
			return "2048x880"
		case "9:21", "9:19.5", "9:20":
			return "880x2048"
		default:
			return formatProportionalTierDimensions(2048, ratio)
		}
	default:
		switch ratio {
		case "16:9":
			return "1152x640"
		case "9:16":
			return "640x1152"
		case "21:9", "19.5:9", "20:9":
			return "1440x608"
		case "9:21", "9:19.5", "9:20":
			return "608x1440"
		case "2:1":
			return "1280x640"
		case "1:2":
			return "640x1280"
		case "3:2":
			return "1024x688"
		case "2:3":
			return "688x1024"
		case "4:3":
			return "1024x768"
		case "3:4":
			return "768x1024"
		default:
			if strings.EqualFold(sizeHint, "512") {
				return "816x816"
			}
			return "1024x1024"
		}
	}
}

// formatProportionalTierDimensions scales a resolution tier's long edge by an
// aspect ratio ("W:H") and rounds the shorter edge to the nearest 16-pixel
// multiple (minimum 64px). Empty, "auto", or 1:1 ratios produce a square.
func formatProportionalTierDimensions(longEdge int, aspectRatio string) string {
	ratio := strings.TrimSpace(aspectRatio)
	if ratio == "" || strings.EqualFold(ratio, "auto") || ratio == "1:1" {
		return fmt.Sprintf("%dx%d", longEdge, longEdge)
	}
	rw, rh, ok := parseAspectRatioPair(ratio)
	if !ok || rw == rh {
		return fmt.Sprintf("%dx%d", longEdge, longEdge)
	}
	if rw > rh {
		shortEdge := max(64, int((float64(longEdge)*rh/rw)+8)/16*16)
		return fmt.Sprintf("%dx%d", longEdge, shortEdge)
	}
	shortEdge := max(64, int((float64(longEdge)*rw/rh)+8)/16*16)
	return fmt.Sprintf("%dx%d", shortEdge, longEdge)
}

// parseAspectRatioPair parses positive numeric "W:H" ratios such as "16:9" or "19.5:9".
func parseAspectRatioPair(raw string) (float64, float64, bool) {
	left, right, ok := strings.Cut(strings.TrimSpace(raw), ":")
	if !ok {
		return 0, 0, false
	}
	w, errW := strconv.ParseFloat(strings.TrimSpace(left), 64)
	h, errH := strconv.ParseFloat(strings.TrimSpace(right), 64)
	if errW != nil || errH != nil || w <= 0 || h <= 0 || math.IsNaN(w) || math.IsNaN(h) || math.IsInf(w, 0) || math.IsInf(h, 0) {
		return 0, 0, false
	}
	return w, h, true
}

// UsesOpenAILegacyResponseFormat reports whether model belongs to the DALL-E
// family that selects base64 delivery via response_format rather than output_format.
func UsesOpenAILegacyResponseFormat(model string) bool {
	lower := strings.ToLower(strings.TrimSpace(model))
	return strings.HasPrefix(lower, "dall-e") || strings.Contains(lower, "/dall-e")
}

// UsesOpenAILegacyResponseFormatForMedia reports whether an OpenAI Images route
// requires response_format="b64_json" instead of output_format. Explicit empty
// OutputFormats paired with disabled OutputCompression on resolved
// MediaCapabilities identifies legacy DALL-E payloads across reference_model
// aliases before falling back to UsesOpenAILegacyResponseFormat.
func UsesOpenAILegacyResponseFormatForMedia(model string, media *modelcatalog.MediaCapabilities) bool {
	if media != nil && media.OutputFormats != nil && len(media.OutputFormats) == 0 &&
		media.OutputCompression != nil && !*media.OutputCompression {
		return true
	}
	return UsesOpenAILegacyResponseFormat(model)
}

// ResolveRequestedOutputFormat returns the normalized lowercase output format
// ("png", "jpeg", "webp", or "gif") from payload or run MIME metadata.
func ResolveRequestedOutputFormat(run creative.CreativeRun, payload creative.CreativeRunPayload) string {
	if format := strings.ToLower(strings.TrimSpace(payload.OutputFormat)); format != "" {
		if format == "jpg" {
			return "jpeg"
		}
		return format
	}
	return creative.OutputFormatFromMIME(run.ResponseMIMEType)
}

// normalizeGeminiGeometry maps pixel dimensions or "auto" to Gemini tier and
// aspect-ratio tokens when a mixed-platform group fails over from OpenAI to Gemini.
func normalizeGeminiGeometry(imageSize, aspectRatio string) (string, string) {
	trimmed := strings.TrimSpace(imageSize)
	ratio := strings.TrimSpace(aspectRatio)
	if strings.EqualFold(trimmed, "auto") {
		if ratio == "" || strings.EqualFold(ratio, "auto") {
			return "1K", ""
		}
		return "1K", ratio
	}
	if strings.EqualFold(ratio, "auto") {
		ratio = ""
	}
	w, h, ok := creative.ParsePixelDimensions(trimmed)
	if !ok {
		return trimmed, ratio
	}
	maxEdge := max(w, h)
	tier := "1K"
	switch {
	case maxEdge <= 512:
		tier = "512"
	case maxEdge > 4096 && w > 5120*4096/h:
		tier = "8K"
	case maxEdge >= 3000:
		tier = "4K"
	case maxEdge >= 1600:
		tier = "2K"
	}
	if ratio == "" {
		ratio = nearestAspect(fmt.Sprintf("%d:%d", w, h), []string{"1:1", "3:2", "2:3", "16:9", "9:16", "4:3", "3:4", "21:9", "9:21"})
	}
	return tier, ratio
}
