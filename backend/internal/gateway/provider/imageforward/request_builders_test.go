package imageforward

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"mime"
	"mime/multipart"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/creative"
	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
	"github.com/TokenFlux/TokenRouter/internal/upstream/grok"
)

// request_builders_test.go verifies vendor-native image payload serialization
// for OpenAI, Gemini, and Grok image protocols alongside URL-fallback output
// decoding. Offline request assertions protect pixel geometry, output format,
// compression, style, fidelity, and reasoning fields across protocol boundaries.

// TestBuildOpenAIRequestPreservesNativeDimensionsCompressionStyleAndFidelity
// constructs JSON generation and multipart edit/inpaint payloads across GPT
// Image and DALL-E families. It verifies that custom pixel dimensions, auto
// sizing, output formats, compression, style, input fidelity, and legacy
// response_format fields serialize without lossy aspect-ratio remapping.
func TestBuildOpenAIRequestPreservesNativeDimensionsCompressionStyleAndFidelity(t *testing.T) {
	compression := 82
	genRun := creative.CreativeRun{
		Operation:        creative.CreativeOperationGenerate,
		ImageSize:        "1920x1088",
		ResponseMIMEType: "image/webp",
	}
	genPayload := creative.CreativeRunPayload{
		Prompt:            "studio product render",
		ImageSize:         "1920x1088",
		OutputFormat:      "webp",
		OutputCompression: &compression,
		Quality:           "high",
		Complexity:        "low",
		Background:        "opaque",
	}
	body, contentType, err := BuildOpenAIRequest(genRun, genPayload, "gpt-image-2.6-flare")
	require.NoError(t, err)
	require.Equal(t, "application/json", contentType)
	require.Equal(t, "1920x1088", gjson.GetBytes(body, "size").String())
	require.Equal(t, "webp", gjson.GetBytes(body, "output_format").String())
	require.EqualValues(t, 82, gjson.GetBytes(body, "output_compression").Int())
	require.Equal(t, "high", gjson.GetBytes(body, "quality").String())
	require.Equal(t, "low", gjson.GetBytes(body, "complexity").String())
	require.Equal(t, "opaque", gjson.GetBytes(body, "background").String())
	require.False(t, gjson.GetBytes(body, "response_format").Exists())

	dalleRun := creative.CreativeRun{
		Operation: creative.CreativeOperationGenerate,
		ImageSize: "1792x1024",
	}
	dallePayload := creative.CreativeRunPayload{
		Prompt:     "watercolor mountains",
		Quality:    "hd",
		Complexity: "low",
		Style:      "vivid",
	}
	dalleBody, _, err := BuildOpenAIRequest(dalleRun, dallePayload, "dall-e-3")
	require.NoError(t, err)
	require.Equal(t, "1792x1024", gjson.GetBytes(dalleBody, "size").String())
	require.Equal(t, "b64_json", gjson.GetBytes(dalleBody, "response_format").String())
	require.Equal(t, "vivid", gjson.GetBytes(dalleBody, "style").String())
	require.False(t, gjson.GetBytes(dalleBody, "complexity").Exists())
	require.False(t, gjson.GetBytes(dalleBody, "output_format").Exists())

	editRun := creative.CreativeRun{
		Operation:        creative.CreativeOperationInpaint,
		ImageSize:        "auto",
		ResponseMIMEType: "image/jpeg",
	}
	jpegComp := 90
	editPayload := creative.CreativeRunPayload{
		Prompt:            "replace background sky",
		ImageSize:         "auto",
		OutputFormat:      "jpeg",
		OutputCompression: &jpegComp,
		Complexity:        "medium",
		InputFidelity:     "high",
		Sources:           []creative.CreativeInputImage{{Bytes: []byte("src"), Mime: "image/png"}},
		Mask:              &creative.CreativeInputImage{Bytes: []byte("msk"), Mime: "image/png"},
	}
	mpBody, mpType, err := BuildOpenAIRequest(editRun, editPayload, "gpt-image-1.5")
	require.NoError(t, err)
	mediaType, params, err := mime.ParseMediaType(mpType)
	require.NoError(t, err)
	require.Equal(t, "multipart/form-data", mediaType)

	fields := map[string]string{}
	files := map[string]int{}
	mr := multipart.NewReader(bytes.NewReader(mpBody), params["boundary"])
	for {
		part, nextErr := mr.NextPart()
		if nextErr == io.EOF {
			break
		}
		require.NoError(t, nextErr)
		data, readErr := io.ReadAll(part)
		require.NoError(t, readErr)
		if part.FileName() != "" {
			files[part.FormName()]++
		} else {
			fields[part.FormName()] = string(data)
		}
	}
	require.Equal(t, 1, files["image"])
	require.Equal(t, 1, files["mask"])
	require.Equal(t, "auto", fields["size"])
	require.Equal(t, "jpeg", fields["output_format"])
	require.Equal(t, "90", fields["output_compression"])
	require.Equal(t, "medium", fields["complexity"])
	require.Equal(t, "high", fields["input_fidelity"])
}

// TestBuildGeminiGrokAndOutputDecoding exercises Gemini cross-protocol pixel
// geometry conversion, Grok multi-source edit payload construction, and OpenAI
// temporary URL download backfilling. It protects cross-vendor fallback requests
// and URL-only image responses from losing dimensions, reasoning levels, or
// decoded image bytes.
func TestBuildGeminiGrokAndOutputDecoding(t *testing.T) {
	geminiReq := BuildGeminiRequest(
		creative.CreativeRun{Operation: creative.CreativeOperationGenerate, ImageSize: "1536x1024"},
		creative.CreativeRunPayload{Prompt: "sunset over lake", ThinkingLevel: "medium"},
	)
	require.NotNil(t, geminiReq.GenerationConfig.ImageConfig)
	require.Equal(t, "1K", geminiReq.GenerationConfig.ImageConfig.ImageSize)
	require.Equal(t, "3:2", geminiReq.GenerationConfig.ImageConfig.AspectRatio)
	require.NotNil(t, geminiReq.GenerationConfig.ThinkingConfig)
	require.Equal(t, "medium", geminiReq.GenerationConfig.ThinkingConfig.ThinkingLevel)

	banana3Req := BuildGeminiRequest(
		creative.CreativeRun{Operation: creative.CreativeOperationGenerate, ImageSize: "8K", AspectRatio: "16:9"},
		creative.CreativeRunPayload{Prompt: "transparent mascot", Background: "transparent", ThinkingLevel: "high"},
	)
	require.NotNil(t, banana3Req.GenerationConfig.ImageConfig)
	require.Equal(t, "8K", banana3Req.GenerationConfig.ImageConfig.ImageSize)
	require.Equal(t, "16:9", banana3Req.GenerationConfig.ImageConfig.AspectRatio)
	require.Equal(t, "TRANSPARENT", banana3Req.GenerationConfig.ImageConfig.Background)

	grokBody, endpoint, err := BuildGrokRequest(
		creative.CreativeRun{Operation: creative.CreativeOperationEdit, ImageSize: "2K", AspectRatio: "16:9"},
		creative.CreativeRunPayload{
			Prompt:  "stylize",
			Quality: "medium",
			Sources: []creative.CreativeInputImage{
				{Bytes: []byte("a"), Mime: "image/png"},
				{Bytes: []byte("b"), Mime: "image/jpeg"},
			},
		},
		"grok-imagine-image-2.0",
	)
	require.NoError(t, err)
	require.Equal(t, grok.GrokMediaEndpointImagesEdits, endpoint)
	require.Equal(t, "2k", gjson.GetBytes(grokBody, "resolution").String())
	require.Equal(t, "16:9", gjson.GetBytes(grokBody, "aspect_ratio").String())
	require.Equal(t, 2, len(gjson.GetBytes(grokBody, "images").Array()))

	pngBytes := []byte("\x89PNG\r\n\x1a\ncontent")
	outputs, err := ParseOpenAIShapedImageOutputs(
		context.Background(),
		[]byte(`{"data":[{"url":"https://cdn.example.com/result.png"}]}`),
		func(_ context.Context, rawURL string) (string, error) {
			require.True(t, strings.HasPrefix(rawURL, "https://cdn.example.com/"))
			return base64.StdEncoding.EncodeToString(pngBytes), nil
		},
	)
	require.NoError(t, err)
	require.Len(t, outputs, 1)
	require.Equal(t, pngBytes, outputs[0].Bytes)

	// OpenAI-compatible relays serving resolution_and_aspect models (such as
	// Nano Banana 2 at 512 tier) must receive 512-scale dimensions instead of 1024x1024.
	require.Equal(t, "512x512", ResolveOpenAIWireSize("512", "1:1", "Nano Banana 2"))
	require.Equal(t, "512x288", ResolveOpenAIWireSize("512", "16:9", "Nano Banana 2"))
	require.Equal(t, "2048x2048", ResolveOpenAIWireSize("2K", "1:1", "Nano Banana 2"))
	require.Equal(t, "4096x4096", ResolveOpenAIWireSize("4K", "1:1", "Nano Banana 2"))
	require.Equal(t, "8192x8192", ResolveOpenAIWireSize("8K", "1:1", "gemini-nano-banana-3"))
	require.Equal(t, "8192x4608", ResolveOpenAIWireSize("8K", "16:9", "gemini-nano-banana-3"))
	require.Equal(t, "2880x2880", ResolveOpenAIWireSize("4K", "1:1", "gpt-image-2"))
}

// TestResolveOpenAIWireSizePrefersMediaCapabilities verifies that resolved
// MediaCapabilities.ImageSizeMode governs OpenAI wire geometry before model-name
// prefix heuristics run, while nil media attributes retain legacy prefix behavior.
func TestResolveOpenAIWireSizePrefersMediaCapabilities(t *testing.T) {
	customMode := modelcatalog.ImageSizeModeCustomDimensions
	presetMode := modelcatalog.ImageSizeModePixelPresets
	proportionalMode := modelcatalog.ImageSizeModeResolutionAndAspect

	require.Equal(
		t,
		"3840x2160",
		ResolveOpenAIWireSize("4K", "16:9", "custom-image-alias", &modelcatalog.MediaCapabilities{ImageSizeMode: &customMode}),
	)
	require.Equal(
		t,
		"1536x1024",
		ResolveOpenAIWireSize("2K", "16:9", "custom-preset-alias", &modelcatalog.MediaCapabilities{
			ImageSizeMode: &presetMode,
			ImageSizes:    []string{"auto", "1024x1024", "1536x1024", "1024x1536"},
		}),
	)
	require.Equal(
		t,
		"4096x4096",
		ResolveOpenAIWireSize("4K", "1:1", "gpt-image-2-proxy", &modelcatalog.MediaCapabilities{ImageSizeMode: &proportionalMode}),
	)
	require.Equal(
		t,
		"2880x2880",
		ResolveOpenAIWireSize("4K", "1:1", "gpt-image-2-proxy", nil),
	)

	body, _, err := BuildOpenAIRequest(
		creative.CreativeRun{Operation: creative.CreativeOperationGenerate, ImageSize: "4K", AspectRatio: "16:9"},
		creative.CreativeRunPayload{Prompt: "panorama"},
		"custom-image-alias",
		&modelcatalog.MediaCapabilities{ImageSizeMode: &customMode},
	)
	require.NoError(t, err)
	require.Equal(t, "3840x2160", gjson.GetBytes(body, "size").String())

	// Legacy DALL-E reference_model aliases with empty OutputFormats and false
	// OutputCompression emit response_format="b64_json" instead of output_format.
	legacyBody, _, err := BuildOpenAIRequest(
		creative.CreativeRun{Operation: creative.CreativeOperationGenerate, ImageSize: "1024x1024"},
		creative.CreativeRunPayload{Prompt: "vintage poster", Style: "vivid"},
		"custom-dalle3-alias",
		&modelcatalog.MediaCapabilities{
			ImageSizeMode:     &presetMode,
			ImageSizes:        []string{"1024x1024", "1792x1024", "1024x1792"},
			OutputFormats:     []string{},
			OutputCompression: new(false),
		},
	)
	require.NoError(t, err)
	require.Equal(t, "b64_json", gjson.GetBytes(legacyBody, "response_format").String())
	require.False(t, gjson.GetBytes(legacyBody, "output_format").Exists())
}
