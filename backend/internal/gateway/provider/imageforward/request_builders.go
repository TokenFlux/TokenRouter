package imageforward

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"strconv"
	"strings"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	"github.com/TokenFlux/TokenRouter/internal/creative"
	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	geminiwire "github.com/TokenFlux/TokenRouter/internal/protocol/gemini"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
	gemininative "github.com/TokenFlux/TokenRouter/internal/upstream/gemini"
	"github.com/TokenFlux/TokenRouter/internal/upstream/grok"
)

// request_builders.go encodes vendor-native image generation, edit, and inpaint
// payloads for OpenAI, Gemini, and Grok protocols and decodes image outputs.
// OpenAI models accept literal "auto" or "WIDTHxHEIGHT" pixel dimensions,
// model-native output formats, JPEG/WebP compression, complexity, style, and
// edit input fidelity, while legacy tier strings remain supported for
// pre-upgrade queued runs. Grok and Gemini builders retain resolution-tier and
// aspect-ratio wire representations without forcing OpenAI pixel geometries
// into ratio buckets.

// ResolveOpenAIWireSize converts a saved creative image_size and aspect_ratio
// into an OpenAI wire size parameter. Explicit "auto" and positive
// "WIDTHxHEIGHT" tokens pass through verbatim; when resolved MediaCapabilities
// declare an ImageSizeMode, custom_dimensions, pixel_presets, and
// resolution_and_aspect rules govern geometry selection before model-prefix
// fallbacks run for uncatalogued routes.
func ResolveOpenAIWireSize(imageSize, aspectRatio string, upstreamModel string, mediaCaps ...*modelcatalog.MediaCapabilities) string {
	trimmed := strings.TrimSpace(imageSize)
	if strings.EqualFold(trimmed, "auto") {
		return "auto"
	}
	if w, h, ok := creative.ParsePixelDimensions(trimmed); ok {
		return creative.FormatPixelDimensions(w, h)
	}
	ratio := strings.TrimSpace(aspectRatio)
	var media *modelcatalog.MediaCapabilities
	if len(mediaCaps) > 0 {
		media = mediaCaps[0]
	}
	if media != nil && media.ImageSizeMode != nil && *media.ImageSizeMode != "" {
		switch *media.ImageSizeMode {
		case modelcatalog.ImageSizeModeCustomDimensions:
			return resolveGPTImage2FallbackSize(trimmed, ratio)
		case modelcatalog.ImageSizeModePixelPresets:
			if preset := selectPixelPresetForRatio(media.ImageSizes, ratio); preset != "" {
				return preset
			}
		case modelcatalog.ImageSizeModeResolutionAndAspect:
			return resolveProportionalTierSize(trimmed, ratio)
		}
	}

	normalizedModel := strings.ToLower(strings.TrimSpace(upstreamModel))
	isGPTImage1 := strings.HasPrefix(normalizedModel, "gpt-image-1") || strings.HasPrefix(normalizedModel, "openai/gpt-image-1") || strings.Contains(normalizedModel, "chatgpt-image")
	isGPTImage2 := strings.HasPrefix(normalizedModel, "gpt-image-2") || strings.HasPrefix(normalizedModel, "openai/gpt-image-2")
	isDallE3 := strings.Contains(normalizedModel, "dall-e-3")

	if isGPTImage1 {
		switch ratio {
		case "16:9", "3:2", "4:3", "2:1", "21:9", "19.5:9", "20:9":
			return "1536x1024"
		case "9:16", "3:4", "2:3", "1:2", "9:21", "9:19.5", "9:20":
			return "1024x1536"
		default:
			return "1024x1024"
		}
	}
	if isDallE3 {
		switch ratio {
		case "16:9", "3:2", "4:3", "2:1", "21:9", "19.5:9", "20:9":
			return "1792x1024"
		case "9:16", "3:4", "2:3", "1:2", "9:21", "9:19.5", "9:20":
			return "1024x1792"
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
	default:
		return formatProportionalTierDimensions(1024, ratio)
	}
}

// selectPixelPresetForRatio chooses a declared WIDTHxHEIGHT preset matching the
// landscape, portrait, or square orientation of ratio, returning empty when
// presets contain no parseable pixel dimensions.
func selectPixelPresetForRatio(presets []string, ratio string) string {
	rw, rh := 1.0, 1.0
	if ratio != "" && !strings.EqualFold(ratio, "auto") {
		if parsedW, parsedH, ok := parseAspectRatioPair(ratio); ok {
			rw, rh = parsedW, parsedH
		}
	}
	var squareFallback, firstValid string
	for _, raw := range presets {
		pw, ph, ok := creative.ParsePixelDimensions(raw)
		if !ok {
			continue
		}
		formatted := creative.FormatPixelDimensions(pw, ph)
		if firstValid == "" {
			firstValid = formatted
		}
		switch {
		case rw > rh && pw > ph:
			return formatted
		case rh > rw && ph > pw:
			return formatted
		case rw == rh && pw == ph:
			if formatted == "1024x1024" {
				return formatted
			}
			squareFallback = formatted
		case pw == ph:
			if squareFallback == "" || formatted == "1024x1024" {
				squareFallback = formatted
			}
		}
	}
	if squareFallback != "" {
		return squareFallback
	}
	return firstValid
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
	case pricing.ImageBillingSize4K:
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
	if errW != nil || errH != nil || w <= 0 || h <= 0 {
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

// BuildOpenAIRequest encodes a JSON generation body or a multipart edit/inpaint
// form for upstreamModel, preserving model-native dimensions, format,
// compression, background, quality, complexity, style, and input_fidelity controls.
func BuildOpenAIRequest(run creative.CreativeRun, payload creative.CreativeRunPayload, upstreamModel string, mediaCaps ...*modelcatalog.MediaCapabilities) ([]byte, string, error) {
	imageSize := strings.TrimSpace(payload.ImageSize)
	if imageSize == "" {
		imageSize = run.ImageSize
	}
	aspectRatio := strings.TrimSpace(payload.AspectRatio)
	if aspectRatio == "" {
		aspectRatio = run.AspectRatio
	}
	var media *modelcatalog.MediaCapabilities
	if len(mediaCaps) > 0 {
		media = mediaCaps[0]
	}
	wireSize := ResolveOpenAIWireSize(imageSize, aspectRatio, upstreamModel, mediaCaps...)
	outputFormat := ResolveRequestedOutputFormat(run, payload)
	legacyDallE := UsesOpenAILegacyResponseFormatForMedia(upstreamModel, media)

	if run.Operation == creative.CreativeOperationGenerate {
		bodyMap := map[string]any{
			"model":  upstreamModel,
			"prompt": payload.Prompt,
			"n":      1,
			"size":   wireSize,
		}
		if legacyDallE {
			bodyMap["response_format"] = "b64_json"
		} else {
			bodyMap["output_format"] = outputFormat
			if payload.OutputCompression != nil && (outputFormat == "jpeg" || outputFormat == "webp") {
				bodyMap["output_compression"] = *payload.OutputCompression
			}
		}
		if run.FrameCount > 0 && outputFormat == "gif" {
			bodyMap["frame_count"] = run.FrameCount
			bodyMap["frame_duration_ms"] = run.FrameDurationMS
		}
		if quality := strings.TrimSpace(payload.Quality); quality != "" {
			bodyMap["quality"] = quality
		}
		if complexity := strings.TrimSpace(payload.Complexity); complexity != "" && !legacyDallE {
			bodyMap["complexity"] = complexity
		}
		if background := strings.TrimSpace(payload.Background); background != "" && !legacyDallE {
			bodyMap["background"] = background
		}
		if style := strings.TrimSpace(payload.Style); style != "" {
			bodyMap["style"] = style
		}
		body, err := json.Marshal(bodyMap)
		if err != nil {
			return nil, "", err
		}
		return body, "application/json", nil
	}

	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)
	for i, image := range payload.Sources {
		part, err := writer.CreateFormFile("image", fmt.Sprintf("source_%d.%s", i, fileExtensionForMIME(image.Mime)))
		if err != nil {
			return nil, "", err
		}
		if _, err := part.Write(image.Bytes); err != nil {
			return nil, "", err
		}
	}
	if payload.Mask != nil {
		part, err := writer.CreateFormFile("mask", "mask."+fileExtensionForMIME(payload.Mask.Mime))
		if err != nil {
			return nil, "", err
		}
		if _, err := part.Write(payload.Mask.Bytes); err != nil {
			return nil, "", err
		}
	}
	writeField := func(key, value string) error {
		if value == "" {
			return nil
		}
		return writer.WriteField(key, value)
	}
	for _, field := range [][2]string{
		{"model", upstreamModel},
		{"prompt", payload.Prompt},
		{"size", wireSize},
		{"n", "1"},
	} {
		if err := writer.WriteField(field[0], field[1]); err != nil {
			return nil, "", err
		}
	}
	if legacyDallE {
		if err := writer.WriteField("response_format", "b64_json"); err != nil {
			return nil, "", err
		}
	} else {
		if err := writer.WriteField("output_format", outputFormat); err != nil {
			return nil, "", err
		}
		if payload.OutputCompression != nil && (outputFormat == "jpeg" || outputFormat == "webp") {
			if err := writer.WriteField("output_compression", strconv.Itoa(*payload.OutputCompression)); err != nil {
				return nil, "", err
			}
		}
	}
	if run.FrameCount > 0 && outputFormat == "gif" {
		if err := writer.WriteField("frame_count", strconv.Itoa(run.FrameCount)); err != nil {
			return nil, "", err
		}
		if err := writer.WriteField("frame_duration_ms", strconv.Itoa(run.FrameDurationMS)); err != nil {
			return nil, "", err
		}
	}
	if err := writeField("quality", strings.TrimSpace(payload.Quality)); err != nil {
		return nil, "", err
	}
	if !legacyDallE {
		if err := writeField("complexity", strings.TrimSpace(payload.Complexity)); err != nil {
			return nil, "", err
		}
		if err := writeField("background", strings.TrimSpace(payload.Background)); err != nil {
			return nil, "", err
		}
	}
	if err := writeField("input_fidelity", strings.TrimSpace(payload.InputFidelity)); err != nil {
		return nil, "", err
	}
	if err := writeField("style", strings.TrimSpace(payload.Style)); err != nil {
		return nil, "", err
	}
	if err := writer.Close(); err != nil {
		return nil, "", err
	}
	return buffer.Bytes(), writer.FormDataContentType(), nil
}

// BuildGeminiRequest constructs a Gemini GenerateContent image request from run
// and transient payload parameters.
func BuildGeminiRequest(run creative.CreativeRun, payload creative.CreativeRunPayload) geminiwire.ImageGenerateRequest {
	imageSize := strings.TrimSpace(payload.ImageSize)
	if imageSize == "" {
		imageSize = run.ImageSize
	}
	aspectRatio := strings.TrimSpace(payload.AspectRatio)
	if aspectRatio == "" {
		aspectRatio = run.AspectRatio
	}
	// When a mixed-platform group routes a pixel-preset or auto request to a
	// native Gemini provider, normalize WxH/auto into a valid Gemini tier and ratio.
	imageSize, aspectRatio = normalizeGeminiGeometry(imageSize, aspectRatio)
	input := gemininative.ImageRequestInput{
		Prompt:        payload.Prompt,
		ImageSize:     imageSize,
		AspectRatio:   aspectRatio,
		Background:    strings.TrimSpace(payload.Background),
		ThinkingLevel: payload.ThinkingLevel,
		Sources:       make([]upstream.DecodedImage, len(payload.Sources)),
	}
	for i, source := range payload.Sources {
		input.Sources[i] = upstream.DecodedImage{Bytes: source.Bytes, Mime: source.Mime}
	}
	return gemininative.BuildImageRequest(input)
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
	case maxEdge > 4096 && int64(w)*int64(h) > 5120*4096:
		tier = "8K"
	case maxEdge >= 3000:
		tier = "4K"
	case maxEdge >= 1600:
		tier = "2K"
	}
	if ratio == "" {
		ratio = deriveAspectRatioFromPixels(w, h)
	}
	return tier, ratio
}

// deriveAspectRatioFromPixels derives a common canonical aspect ratio from
// positive pixel width and height when cross-platform failover maps WxH to
// ratio-based Gemini or Grok wire protocols.
func deriveAspectRatioFromPixels(w, h int) string {
	switch {
	case w <= 0 || h <= 0:
		return ""
	case w == h:
		return "1:1"
	case w*2 == h*3:
		return "3:2"
	case w*3 == h*2:
		return "2:3"
	case w*9 == h*16:
		return "16:9"
	case w*16 == h*9:
		return "9:16"
	case w*3 == h*4:
		return "4:3"
	case w*4 == h*3:
		return "3:4"
	case w*9 == h*21:
		return "21:9"
	case w*21 == h*9:
		return "9:21"
	case w > h:
		return "16:9"
	default:
		return "9:16"
	}
}

// BuildGrokRequest constructs an xAI image generation or edit JSON payload and
// selects the matching GrokMediaEndpoint.
func BuildGrokRequest(run creative.CreativeRun, payload creative.CreativeRunPayload, upstreamModel string) ([]byte, grok.GrokMediaEndpoint, error) {
	if run.Operation != creative.CreativeOperationGenerate && run.Operation != creative.CreativeOperationEdit {
		return nil, "", creative.CreativeNonRetryableError("grok platform does not support creative operation %s", run.Operation)
	}
	if run.Operation == creative.CreativeOperationEdit {
		if len(payload.Sources) == 0 {
			return nil, "", creative.CreativeNonRetryableError("grok image edit requires at least one source image")
		}
		if len(payload.Sources) > 3 {
			return nil, "", creative.CreativeNonRetryableError("grok image edit supports at most 3 source images")
		}
	}
	imageSize := strings.TrimSpace(payload.ImageSize)
	if imageSize == "" {
		imageSize = run.ImageSize
	}
	aspectRatio := strings.TrimSpace(payload.AspectRatio)
	if aspectRatio == "" {
		aspectRatio = run.AspectRatio
	}
	if aspectRatio == "" {
		if w, h, ok := creative.ParsePixelDimensions(imageSize); ok {
			aspectRatio = deriveAspectRatioFromPixels(w, h)
		}
	}
	resolution := "2k"
	if strings.EqualFold(imageSize, "1.5K") {
		resolution = "1.5k"
	}
	if pricing.NormalizeImageBillingTierOrDefault(imageSize) == pricing.ImageBillingSize1K || strings.EqualFold(imageSize, "512") {
		resolution = "1k"
	}
	reqMap := map[string]any{
		"model":           upstreamModel,
		"prompt":          payload.Prompt,
		"n":               1,
		"response_format": "b64_json",
		"resolution":      resolution,
	}
	if normalizedRatio := grok.NormalizeImagineAspectRatio(aspectRatio); normalizedRatio != "" {
		reqMap["aspect_ratio"] = normalizedRatio
	}
	if quality := strings.TrimSpace(payload.Quality); quality != "" {
		reqMap["quality"] = quality
	}
	endpoint := grok.GrokMediaEndpointImagesGenerations
	if run.Operation == creative.CreativeOperationEdit {
		endpoint = grok.GrokMediaEndpointImagesEdits
		images := make([]map[string]string, 0, len(payload.Sources))
		for _, source := range payload.Sources {
			mime := strings.TrimSpace(source.Mime)
			if mime == "" {
				mime = "image/png"
			}
			images = append(images, map[string]string{
				"type": "image_url",
				"url":  "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(source.Bytes),
			})
		}
		if len(images) == 1 {
			reqMap["image"] = images[0]
		} else {
			reqMap["images"] = images
		}
	}
	encoded, err := json.Marshal(reqMap)
	if err != nil {
		return nil, "", err
	}
	return encoded, endpoint, nil
}

// ParseOpenAIShapedImageOutputs extracts the first valid base64 image from an
// OpenAI/Grok data array, or downloads the first result URL with up to three
// bounded attempts when fetchImage is supplied.
func ParseOpenAIShapedImageOutputs(
	ctx context.Context,
	body []byte,
	fetchImage func(context.Context, string) (string, error),
) ([]creative.CreativeOutput, error) {
	response := upstream.NewImageResponse(protocol.ImageLimits{})
	doc, raw, err := response.InspectImages(body)
	if err != nil || raw != nil {
		return nil, creative.CreativeImageResultError(creative.CreativeErrorCodeInvalidImageResponse, "")
	}
	return consumeImageOutputs(ctx, doc, response, fetchImage)
}

// consumeImageOutputs borrows verified item spans until the first usable
// file is decoded. A failed generation is never resubmitted for a download.
func consumeImageOutputs(ctx context.Context, doc *upstream.ImageDocument, response *upstream.ImageResponse, fetchImage func(context.Context, string) (string, error)) ([]creative.CreativeOutput, error) {
	for _, item := range doc.Items {
		if len(item.Encoded) == 0 {
			continue
		}
		decoded, err := response.Decode(item.Encoded)
		if err != nil {
			if failure, ok := errors.AsType[*upstream.ImageFailure](err); ok && failure.Code == upstream.ImageOutputTooLarge {
				return nil, err
			}
			continue
		}
		return []creative.CreativeOutput{{Index: 0, Bytes: decoded.Bytes, Mime: decoded.Mime}}, nil
	}
	for _, item := range doc.Items {
		if len(item.URL) == 0 {
			continue
		}
		rawURL := string(item.URL)
		if fetchImage != nil {
			for attempt := 0; attempt < 3 && ctx.Err() == nil; attempt++ {
				encoded, err := fetchImage(ctx, rawURL)
				if err == nil {
					decoded, decodeErr := response.Decode([]byte(encoded))
					if failure, ok := errors.AsType[*upstream.ImageFailure](decodeErr); ok && failure.Code == upstream.ImageOutputTooLarge {
						return nil, decodeErr
					}
					if decodeErr == nil && len(decoded.Bytes) > 0 {
						return []creative.CreativeOutput{{Index: 0, Bytes: decoded.Bytes, Mime: decoded.Mime}}, nil
					}
				}
				if attempt < 2 {
					timer := time.NewTimer(time.Second)
					select {
					case <-ctx.Done():
						timer.Stop()
					case <-timer.C:
					}
				}
			}
		}
		return nil, upstream.ImageDownloadFailure()
	}
	return nil, upstream.InvalidImageOutput("Upstream image data could not be decoded")
}

// fileExtensionForMIME maps image MIME types to standard multipart filename suffixes.
func fileExtensionForMIME(mime string) string {
	switch strings.ToLower(strings.TrimSpace(mime)) {
	case "image/jpeg", "image/jpg":
		return "jpg"
	case "image/gif":
		return "gif"
	case "image/webp":
		return "webp"
	default:
		return "png"
	}
}
