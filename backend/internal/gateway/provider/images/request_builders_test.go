package images

import (
	"bytes"
	"io"
	"mime"
	"mime/multipart"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/creative"
	gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// request_builders_test.go checks that creative inputs reach each provider
// through the same IR preparation used by cross-protocol image requests.

func prepareCreative(t *testing.T, platform string, run creative.CreativeRun, payload creative.CreativeRunPayload, model string, media ...*modelcatalog.MediaCapabilities) imageAttempt {
	t.Helper()
	target := gatewayprovider.NewExecutionProvider(&provider.Record{Platform: platform, Type: capability.ProviderTypeAPIKey})
	if len(media) > 0 {
		target.Capabilities = &modelrules.Resolution{Target: modelrules.Target{Model: model}, Attributes: modelcatalog.Attributes{Media: media[0]}}
	}
	req := gatewayimage.ConstructIR(run, payload)
	a, err := prepareRequest(selectedImageTarget(t, target, req, model), req)
	require.NoError(t, err)
	return a
}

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
	a := prepareCreative(t, capability.PlatformOpenAI, genRun, genPayload, "gpt-image-2.6-flare")
	body := a.body
	require.Equal(t, "application/json", a.contentType)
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
	dalleBody := prepareCreative(t, capability.PlatformOpenAI, dalleRun, dallePayload, "dall-e-3").body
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
	edit := prepareCreative(t, capability.PlatformOpenAI, editRun, editPayload, "gpt-image-1.5")
	mpBody, mpType := edit.body, edit.contentType
	require.Equal(t, edit, prepareCreative(t, capability.PlatformOpenAI, editRun, editPayload, "gpt-image-1.5"))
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

func TestPrepareCreativeGeminiAndGrokRequests(t *testing.T) {
	geminiReq := prepareCreative(t, capability.PlatformGemini,
		creative.CreativeRun{Operation: creative.CreativeOperationGenerate, ImageSize: "1536x1024"},
		creative.CreativeRunPayload{Prompt: "sunset over lake", Background: "auto", ThinkingLevel: "medium"},
		"gemini-image",
	)
	config := gjson.GetBytes(geminiReq.body, "generationConfig")
	require.Equal(t, "1K", config.Get("imageConfig.imageSize").String())
	require.Equal(t, "3:2", config.Get("imageConfig.aspectRatio").String())
	require.False(t, config.Get("imageConfig.background").Exists())
	require.Equal(t, "medium", config.Get("thinkingConfig.thinkingLevel").String())
	require.Equal(t, "false", config.Get("thinkingConfig.includeThoughts").Raw)

	banana3Req := prepareCreative(t, capability.PlatformGemini,
		creative.CreativeRun{Operation: creative.CreativeOperationGenerate, ImageSize: "8K", AspectRatio: "16:9"},
		creative.CreativeRunPayload{Prompt: "transparent mascot", Background: "transparent", ThinkingLevel: "high"},
		"gemini-image",
	)
	config = gjson.GetBytes(banana3Req.body, "generationConfig.imageConfig")
	require.Equal(t, "8K", config.Get("imageSize").String())
	require.Equal(t, "16:9", config.Get("aspectRatio").String())
	require.Equal(t, "TRANSPARENT", config.Get("background").String())

	grok := prepareCreative(t, capability.PlatformGrok,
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
	require.Equal(t, protocol.ProtocolImagesEdits, grok.operation)
	grokBody := grok.body
	require.Equal(t, "2k", gjson.GetBytes(grokBody, "resolution").String())
	require.Equal(t, "16:9", gjson.GetBytes(grokBody, "aspect_ratio").String())
	require.Equal(t, 2, len(gjson.GetBytes(grokBody, "images").Array()))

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

	body := prepareCreative(t, capability.PlatformOpenAI,
		creative.CreativeRun{Operation: creative.CreativeOperationGenerate, ImageSize: "4K", AspectRatio: "16:9"},
		creative.CreativeRunPayload{Prompt: "panorama"},
		"custom-image-alias",
		&modelcatalog.MediaCapabilities{ImageSizeMode: &customMode},
	).body
	require.Equal(t, "3840x2160", gjson.GetBytes(body, "size").String())

	// Legacy DALL-E reference_model aliases with empty OutputFormats and false
	// OutputCompression emit response_format="b64_json" instead of output_format.
	legacyBody := prepareCreative(t, capability.PlatformOpenAI,
		creative.CreativeRun{Operation: creative.CreativeOperationGenerate, ImageSize: "1024x1024"},
		creative.CreativeRunPayload{Prompt: "vintage poster", Style: "vivid"},
		"custom-dalle3-alias",
		&modelcatalog.MediaCapabilities{
			ImageSizeMode:     &presetMode,
			ImageSizes:        []string{"1024x1024", "1792x1024", "1024x1792"},
			OutputFormats:     []string{},
			OutputCompression: new(false),
		},
	).body
	require.Equal(t, "b64_json", gjson.GetBytes(legacyBody, "response_format").String())
	require.False(t, gjson.GetBytes(legacyBody, "output_format").Exists())
}

func TestPrepareRequestReusesBorrowedIRAndPreservesUnsupportedOptionsOnRetry(t *testing.T) {
	original := gatewayimage.ConstructIR(creative.CreativeRun{Operation: "edit", ImageSize: "8K", AspectRatio: "21:9"}, creative.CreativeRunPayload{
		Prompt: "edit this", Quality: "high", Sources: []creative.CreativeInputImage{{Mime: "image/png", Bytes: []byte("abc")}},
	})
	target := gatewayprovider.NewExecutionProvider(&provider.Record{Platform: capability.PlatformGemini, Type: capability.ProviderTypeAPIKey})
	target.Capabilities = &modelrules.Resolution{Target: modelrules.Target{Model: "gemini-image"}, Attributes: modelcatalog.Attributes{Media: &modelcatalog.MediaCapabilities{
		ImageSizes: []string{"1K", "2K"}, AspectRatios: []string{"1:1", "16:9"}, Qualities: []string{},
	}}}
	a, err := prepareRequest(selectedImageTarget(t, target, original, "gemini-image"), original)
	require.NoError(t, err)
	require.Equal(t, "2K", gjson.GetBytes(a.body, "generationConfig.imageConfig.imageSize").String())
	require.Equal(t, "16:9", gjson.GetBytes(a.body, "generationConfig.imageConfig.aspectRatio").String())
	require.Equal(t, "YWJj", gjson.GetBytes(a.body, "contents.0.parts.1.inlineData.data").String())
	require.Contains(t, a.losses, ir.Loss{Kind: ir.LossImageOptionDropped, Path: "image.quality"})
	require.Contains(t, a.losses, ir.Loss{Kind: ir.LossImageSizeApproximated, Path: "image.size"})
	require.Equal(t, "8K", original.Image.Size)
	require.Equal(t, "21:9", original.Image.AspectRatio)
	require.Equal(t, "high", original.Image.Quality)
}

func TestPrepareRequestProjectsLegalGeometry(t *testing.T) {
	preset := &modelcatalog.MediaCapabilities{
		ImageSizeMode: new(modelcatalog.ImageSizeModePixelPresets),
		ImageSizes:    []string{"1024x1024", "1536x1024", "1024x576", "2048x1152"},
	}
	require.Equal(t, "2048x1152", ResolveOpenAIWireSize("2K", "16:9", "alias", preset))
	require.Equal(t, "1024x576", ResolveOpenAIWireSize("1K", "16:9", "alias", preset))
	require.Equal(t, "3840x2160", ResolveOpenAIWireSize("8K", "16:9", "gpt-image-2"))
	sent := prepareCreative(t, capability.PlatformGrok, creative.CreativeRun{Operation: "generate", ImageSize: "1.5K"},
		creative.CreativeRunPayload{Prompt: "gradient", Quality: "medium"}, "grok-imagine-image-2.0")
	require.Equal(t, "1.5K", sent.fixedTier)
	require.Equal(t, "1.5k", gjson.GetBytes(sent.body, "resolution").String())
	require.Equal(t, sent.quality, gjson.GetBytes(sent.body, "quality").String())
}

func TestConstructIROAuthAndStreamingEdit(t *testing.T) {
	req := gatewayimage.ConstructIR(creative.CreativeRun{Model: "alias", Operation: "edit", ImageSize: "1K"},
		creative.CreativeRunPayload{Prompt: "edit", Sources: []creative.CreativeInputImage{{Mime: "image/jpeg", Bytes: []byte("abc")}}})

	oauth := gatewayprovider.NewExecutionProvider(&provider.Record{
		Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeOAuth,
		Extra: map[string]any{provider.CodexImageResponsesModelKey: "driver"},
	})
	tool, err := prepareRequest(selectedImageTarget(t, oauth, req, "gpt-image-2"), req)
	require.NoError(t, err)
	require.Equal(t, "application/json", tool.contentType)
	require.Equal(t, "driver", gjson.GetBytes(tool.body, "model").String())
	require.Equal(t, "gpt-image-2", gjson.GetBytes(tool.body, "tools.0.model").String())
	require.Equal(t, "edit", gjson.GetBytes(tool.body, "tools.0.action").String())
	require.Equal(t, "data:image/jpeg;base64,YWJj", gjson.GetBytes(tool.body, "input.0.content.1.image_url").String())
	key := gatewayprovider.NewExecutionProvider(&provider.Record{
		Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey,
		Credentials: map[string]any{"images_edits_mode": "streaming"},
	})
	edit, err := prepareRequest(selectedImageTarget(t, key, req, "gpt-image-2"), req)
	require.NoError(t, err)
	require.True(t, edit.stream)
	require.Contains(t, string(edit.body), "name=\"stream\"\r\n\r\ntrue")
	require.Contains(t, string(edit.body), "name=\"partial_images\"\r\n\r\n0")
	require.Nil(t, req.Image.PartialImages)
	require.False(t, req.Stream)
	require.Equal(t, "alias", req.Model)
}
