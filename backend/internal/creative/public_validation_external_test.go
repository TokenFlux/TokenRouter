package creative_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/creative"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	testassert "github.com/TokenFlux/TokenRouter/internal/testutil/assertion"
)

// TestValidateCreateParams exercises model-specific options, product defaults
// and the listed invalid input cases. Assertions inspect normalized controls
// and single-output counts, plus errors for unsupported models/operations,
// limits, MIME and inpaint mask requirements.
func TestValidateCreateParams(t *testing.T) {
	t.Run("OpenAI 模型参数通过且固定单输出", func(t *testing.T) {
		svc := newCreativeTestService()
		configureOpenAICreativeTestService(svc)
		params := validCreateParams()
		params.Model = "gpt-image-2"
		params.ImageSize = "1536x1024"
		params.Quality = "auto"
		params.Background = "transparent"
		validated, err := svc.ValidateCreateParams(context.Background(), 7, &params)
		require.NoError(t, err)
		require.Equal(t, 1, validated.OutputCount)
		require.Equal(t, "1536x1024", validated.ImageSize)
		require.Empty(t, validated.AspectRatio)
		require.Equal(t, "auto", validated.Quality)
		require.Equal(t, "transparent", validated.Background)

		// Fake aspect ratios and resolution tiers are rejected on custom_dimensions models.
		params.AspectRatio = "16:9"
		_, err = svc.ValidateCreateParams(context.Background(), 7, &params)
		require.ErrorIs(t, err, creative.ErrCreativeInvalidParams)
	})

	t.Run("OpenAI 支持多格式压缩且拦截透明背景配 JPEG", func(t *testing.T) {
		svc := newCreativeTestService()
		configureOpenAICreativeTestService(svc)
		params := validCreateParams()
		params.Model = "gpt-image-2"
		params.ImageSize = "1024x1024"
		params.OutputFormat = "webp"
		comp := 85
		params.OutputCompression = &comp
		params.Background = "transparent"
		validated, err := svc.ValidateCreateParams(context.Background(), 7, &params)
		require.NoError(t, err)
		require.Equal(t, "webp", validated.OutputFormat)
		require.NotNil(t, validated.OutputCompression)
		require.Equal(t, 85, *validated.OutputCompression)
		require.Equal(t, "medium", validated.Quality)
		require.Equal(t, "transparent", validated.Background)

		// Compression is rejected on lossless PNG.
		pngParams := params
		pngParams.OutputFormat = "png"
		_, err = svc.ValidateCreateParams(context.Background(), 7, &pngParams)
		require.ErrorIs(t, err, creative.ErrCreativeInvalidParams)

		// Transparent background is incompatible with opaque-only JPEG.
		jpegParams := params
		jpegParams.OutputFormat = "jpeg"
		_, err = svc.ValidateCreateParams(context.Background(), 7, &jpegParams)
		require.ErrorIs(t, err, creative.ErrCreativeInvalidParams)

		params.OutputCount = 11
		_, err = svc.ValidateCreateParams(context.Background(), 7, &params)
		require.ErrorIs(t, err, creative.ErrCreativeInvalidParams)
	})

	t.Run("Grok 2.0 质量比例通过且固定单输出", func(t *testing.T) {
		svc := newCreativeTestService()
		configureGrok2CreativeTestService(svc)
		params := validCreateParams()
		params.Model = "grok-imagine-image-2.0"
		params.AspectRatio = "21:9"
		params.Quality = "low"
		validated, err := svc.ValidateCreateParams(context.Background(), 7, &params)
		require.NoError(t, err)
		require.Equal(t, "low", validated.Quality)
		require.Equal(t, "21:9", validated.AspectRatio)
		require.Equal(t, 1, validated.OutputCount)
	})

	t.Run("支持模型缺省参数自动选择产品默认值", func(t *testing.T) {
		svc := newCreativeTestService()
		configureGrok2CreativeTestService(svc)
		params := validCreateParams()
		params.Model = "grok-imagine-image-2.0"
		validated, err := svc.ValidateCreateParams(context.Background(), 7, &params)
		require.NoError(t, err)
		require.Equal(t, "auto", validated.AspectRatio)
		require.Equal(t, "medium", validated.Quality)

		svc = newCreativeTestService()
		configureOpenAICreativeTestService(svc)
		params = validCreateParams()
		params.Model = "gpt-image-2"
		params.ImageSize = ""
		validated, err = svc.ValidateCreateParams(context.Background(), 7, &params)
		require.NoError(t, err)
		require.Equal(t, "auto", validated.ImageSize)
		require.Empty(t, validated.AspectRatio)
		require.Equal(t, "medium", validated.Quality)
		require.Equal(t, "auto", validated.Background)

		svc = newCreativeTestService()
		params = validCreateParams()
		validated, err = svc.ValidateCreateParams(context.Background(), 7, &params)
		require.NoError(t, err)
		require.Equal(t, "1:1", validated.AspectRatio)
		require.Equal(t, "minimal", validated.ThinkingLevel)
	})

	t.Run("Gemini 3.1 支持 512 和思考强度但保持单输出", func(t *testing.T) {
		svc := newCreativeTestService()
		params := validCreateParams()
		params.ImageSize = "512"
		params.AspectRatio = "21:9"
		params.ThinkingLevel = "high"
		validated, err := svc.ValidateCreateParams(context.Background(), 7, &params)
		require.NoError(t, err)
		require.Equal(t, "512", validated.ImageSize)
		require.Equal(t, "high", validated.ThinkingLevel)

		params.OutputCount = 2
		_, err = svc.ValidateCreateParams(context.Background(), 7, &params)
		require.ErrorIs(t, err, creative.ErrCreativeInvalidParams)
	})

	t.Run("模型不存在", func(t *testing.T) {
		svc := newCreativeTestService()
		params := validCreateParams()
		params.Model = "gemini-9.9-unknown"
		_, err := svc.ValidateCreateParams(context.Background(), 7, &params)
		require.ErrorIs(t, err, creative.ErrCreativeInvalidModel)
	})

	t.Run("分组未开启图片生成", func(t *testing.T) {
		svc := newCreativeTestService()
		group := newCreativeTestGroup()
		group.AllowImageGeneration = false
		testassert.MustType[*creativeFakeGroupRepo](testassert.MustType[creativeGroupReader](svc.GroupRepo).source).byID[12] = group
		params := validCreateParams()
		_, err := svc.ValidateCreateParams(context.Background(), 7, &params)
		require.ErrorIs(t, err, creative.ErrCreativeGroupImageDisabled)
	})

	t.Run("grok 平台不支持 inpaint", func(t *testing.T) {
		svc := newCreativeTestService()
		group := newCreativeTestGroup()

		testassert.MustType[*creativeFakeGroupRepo](testassert.MustType[creativeGroupReader](svc.GroupRepo).source).byID[12] = group
		testassert.MustType[*creativeFakeProviderRepo](testassert.MustType[creativeProviderReader](svc.ProviderRepo).source).byGroup[12] = []providercore.Record{{
			ID:          56,
			Platform:    capability.PlatformGrok,
			Status:      billing.StatusActive,
			Schedulable: true,
			Credentials: map[string]any{"model_mapping": map[string]any{"grok-imagine-image-2.0": "grok-imagine-image-2.0"}},
		}}
		params := validCreateParams()
		params.Model = "grok-imagine-image-2.0"
		params.Operation = creative.CreativeOperationInpaint
		_, err := svc.ValidateCreateParams(context.Background(), 7, &params)
		require.ErrorIs(t, err, creative.ErrCreativeOperationUnsupported)
	})

	t.Run("grok edit 支持单图且最多三张源图", func(t *testing.T) {
		svc := newCreativeTestService()
		group := newCreativeTestGroup()

		testassert.MustType[*creativeFakeGroupRepo](testassert.MustType[creativeGroupReader](svc.GroupRepo).source).byID[12] = group
		testassert.MustType[*creativeFakeProviderRepo](testassert.MustType[creativeProviderReader](svc.ProviderRepo).source).byGroup[12] = []providercore.Record{{
			ID: 56, Platform: capability.PlatformGrok, Status: billing.StatusActive, Schedulable: true,
			Credentials: map[string]any{"model_mapping": map[string]any{"grok-imagine-image-2.0": "grok-imagine-image-2.0"}},
		}}
		params := validCreateParams()
		params.Model = "grok-imagine-image-2.0"
		params.Operation = creative.CreativeOperationEdit
		params.SourceImages = []creative.CreativeInputImage{{Bytes: makeTestPNG(t, 8, 8), Mime: "image/png"}}
		_, err := svc.ValidateCreateParams(context.Background(), 7, &params)
		require.NoError(t, err)

		params.SourceImages = []creative.CreativeInputImage{
			{Bytes: makeTestPNG(t, 2, 2), Mime: "image/png"},
			{Bytes: makeTestPNG(t, 2, 2), Mime: "image/png"},
			{Bytes: makeTestPNG(t, 2, 2), Mime: "image/png"},
			{Bytes: makeTestPNG(t, 2, 2), Mime: "image/png"},
		}
		_, err = svc.ValidateCreateParams(context.Background(), 7, &params)
		require.ErrorIs(t, err, creative.ErrCreativeInvalidParams)
	})

	t.Run("prompt 超长", func(t *testing.T) {
		svc := newCreativeTestService()
		params := validCreateParams()
		params.Prompt = strings.Repeat("a", 9000)
		_, err := svc.ValidateCreateParams(context.Background(), 7, &params)
		require.ErrorIs(t, err, creative.ErrCreativePromptTooLong)
	})

	t.Run("非法 MIME", func(t *testing.T) {
		svc := newCreativeTestService()
		params := validCreateParams()
		params.SourceImages = []creative.CreativeInputImage{{Bytes: []byte("not-an-image"), Mime: "image/gif"}}
		_, err := svc.ValidateCreateParams(context.Background(), 7, &params)
		require.ErrorIs(t, err, creative.ErrCreativeInvalidMime)
	})

	t.Run("单文件超限", func(t *testing.T) {
		svc := newCreativeTestService()
		svc.Options.MaxAssetBytes = 16
		params := validCreateParams()
		params.SourceImages = []creative.CreativeInputImage{{Bytes: makeTestPNG(t, 4, 4), Mime: "image/png"}}
		_, err := svc.ValidateCreateParams(context.Background(), 7, &params)
		require.ErrorIs(t, err, creative.ErrCreativeAssetTooLarge)
	})

	t.Run("总输入超限", func(t *testing.T) {
		svc := newCreativeTestService()
		svc.Options.MaxTotalInputBytes = 100
		params := validCreateParams()
		params.SourceImages = []creative.CreativeInputImage{
			{Bytes: makeTestPNG(t, 8, 8), Mime: "image/png"},
			{Bytes: makeTestPNG(t, 8, 8), Mime: "image/png"},
		}
		_, err := svc.ValidateCreateParams(context.Background(), 7, &params)
		require.ErrorIs(t, err, creative.ErrCreativeInputTooLarge)
	})

	t.Run("generate 参考图数量超限", func(t *testing.T) {
		svc := newCreativeTestService()
		configureOpenAICreativeTestService(svc)
		params := validCreateParams()
		params.Model = "gpt-image-2"
		params.SourceImages = make([]creative.CreativeInputImage, 17)
		for i := range params.SourceImages {
			params.SourceImages[i] = creative.CreativeInputImage{Bytes: makeTestPNG(t, 2, 2), Mime: "image/png"}
		}
		_, err := svc.ValidateCreateParams(context.Background(), 7, &params)
		require.ErrorIs(t, err, creative.ErrCreativeInvalidParams)
	})

	t.Run("inpaint 缺 mask", func(t *testing.T) {
		svc := newCreativeTestService()
		configureOpenAICreativeTestService(svc)
		params := validCreateParams()
		params.Model = "gpt-image-2"
		params.ImageSize = ""
		params.Operation = creative.CreativeOperationInpaint
		params.SourceImages = []creative.CreativeInputImage{{Bytes: makeTestPNG(t, 8, 8), Mime: "image/png"}}
		_, err := svc.ValidateCreateParams(context.Background(), 7, &params)
		require.ErrorIs(t, err, creative.ErrCreativeMaskRequired)
	})

	t.Run("gemini inpaint 直接拒绝", func(t *testing.T) {
		svc := newCreativeTestService()
		params := validCreateParams()
		params.Operation = creative.CreativeOperationInpaint
		params.SourceImages = []creative.CreativeInputImage{{Bytes: makeTestPNG(t, 8, 8), Mime: "image/png"}}
		params.Mask = &creative.CreativeInputImage{Bytes: makeTestPNG(t, 8, 8), Mime: "image/png"}
		_, err := svc.ValidateCreateParams(context.Background(), 7, &params)
		require.ErrorIs(t, err, creative.ErrCreativeOperationUnsupported)
	})

	t.Run("gemini edit 不接受 mask", func(t *testing.T) {
		svc := newCreativeTestService()
		params := validCreateParams()
		params.Operation = creative.CreativeOperationEdit
		params.SourceImages = []creative.CreativeInputImage{{Bytes: makeTestPNG(t, 8, 8), Mime: "image/png"}}
		params.Mask = &creative.CreativeInputImage{Bytes: makeTestPNG(t, 8, 8), Mime: "image/png"}
		_, err := svc.ValidateCreateParams(context.Background(), 7, &params)
		require.ErrorIs(t, err, creative.ErrCreativeInvalidParams)
	})

	t.Run("mask 非 PNG", func(t *testing.T) {
		svc := newCreativeTestService()
		configureOpenAICreativeTestService(svc)
		params := validCreateParams()
		params.Model = "gpt-image-2"
		params.ImageSize = ""
		params.Operation = creative.CreativeOperationInpaint
		params.SourceImages = []creative.CreativeInputImage{{Bytes: makeTestPNG(t, 8, 8), Mime: "image/png"}}
		params.Mask = &creative.CreativeInputImage{Bytes: []byte{0xFF, 0xD8, 0xFF, 0x00}, Mime: "image/jpeg"}
		_, err := svc.ValidateCreateParams(context.Background(), 7, &params)
		require.ErrorIs(t, err, creative.ErrCreativeMaskRequired)
	})

	t.Run("mask 尺寸不一致", func(t *testing.T) {
		svc := newCreativeTestService()
		configureOpenAICreativeTestService(svc)
		params := validCreateParams()
		params.Model = "gpt-image-2"
		params.ImageSize = ""
		params.Operation = creative.CreativeOperationInpaint
		params.SourceImages = []creative.CreativeInputImage{{Bytes: makeTestPNG(t, 8, 8), Mime: "image/png"}}
		params.Mask = &creative.CreativeInputImage{Bytes: makeTestPNG(t, 16, 16), Mime: "image/png"}
		_, err := svc.ValidateCreateParams(context.Background(), 7, &params)
		require.ErrorIs(t, err, creative.ErrCreativeMaskSizeMismatch)
	})

	t.Run("非 inpaint 不允许 mask", func(t *testing.T) {
		svc := newCreativeTestService()
		configureOpenAICreativeTestService(svc)
		params := validCreateParams()
		params.Model = "gpt-image-2"
		params.ImageSize = ""
		params.SourceImages = []creative.CreativeInputImage{{Bytes: makeTestPNG(t, 8, 8), Mime: "image/png"}}
		params.Mask = &creative.CreativeInputImage{Bytes: makeTestPNG(t, 8, 8), Mime: "image/png"}
		_, err := svc.ValidateCreateParams(context.Background(), 7, &params)
		require.ErrorIs(t, err, creative.ErrCreativeInvalidParams)
	})

	t.Run("edit 必须带源图", func(t *testing.T) {
		svc := newCreativeTestService()
		params := validCreateParams()
		params.Operation = creative.CreativeOperationEdit
		_, err := svc.ValidateCreateParams(context.Background(), 7, &params)
		require.ErrorIs(t, err, creative.ErrCreativeInvalidParams)
	})

	t.Run("合法 inpaint 通过且默认值生效", func(t *testing.T) {
		svc := newCreativeTestService()
		configureOpenAICreativeTestService(svc)
		params := validCreateParams()
		params.Model = "gpt-image-2"
		params.Operation = creative.CreativeOperationInpaint
		params.ImageSize = ""
		params.SourceImages = []creative.CreativeInputImage{{Bytes: makeTestPNG(t, 8, 8), Mime: "image/png"}}
		params.Mask = &creative.CreativeInputImage{Bytes: makeTestPNG(t, 8, 8), Mime: "image/png"}
		validated, err := svc.ValidateCreateParams(context.Background(), 7, &params)
		require.NoError(t, err)
		require.Equal(t, "auto", validated.ImageSize)
		require.Equal(t, 1, validated.OutputCount)
		require.NotEmpty(t, validated.Fingerprint)
		require.NotEmpty(t, validated.PromptHash)
	})
}

// TestValidateCreateParamsCustomDimensionsAndNativeControls exercises 16-pixel
// step/area/ratio validation for custom_dimensions, DALL-E 3 style presets,
// reference input_fidelity gating, and catalog DefaultReasoningEffort defaults.
func TestValidateCreateParamsCustomDimensionsAndNativeControls(t *testing.T) {
	svc := newCreativeTestService()
	configureOpenAICreativeTestService(svc)
	providers := testassert.MustType[*creativeFakeProviderRepo](testassert.MustType[creativeProviderReader](svc.ProviderRepo).source)
	settings := testassert.MustType[*creativeFakeSettingReader](svc.Settings)
	providers.byGroup[12] = []providercore.Record{
		{
			ID:          55,
			Platform:    capability.PlatformOpenAI,
			Type:        providercore.ProviderTypeAPIKey,
			Status:      billing.StatusActive,
			Schedulable: true,
			Credentials: map[string]any{
				"model_whitelist": []string{"gpt-image-2", "gpt-image-2.6-flare", "gpt-image-1", "dall-e-3"},
			},
		},
		{
			ID:          56,
			Platform:    capability.PlatformGemini,
			Type:        providercore.ProviderTypeAPIKey,
			Status:      billing.StatusActive,
			Schedulable: true,
			Credentials: map[string]any{
				"model_whitelist": []string{"gemini-nano-banana-2.1", "gemini-nano-banana-3"},
			},
		},
	}
	settings.models = []creative.CreativeModelSetting{
		{GroupID: 12, Model: "gpt-image-2", Operations: []string{creative.CreativeOperationGenerate, creative.CreativeOperationEdit, creative.CreativeOperationInpaint}},
		{GroupID: 12, Model: "gpt-image-2.6-flare", Operations: []string{creative.CreativeOperationGenerate, creative.CreativeOperationEdit, creative.CreativeOperationInpaint}},
		{GroupID: 12, Model: "gpt-image-1", Operations: []string{creative.CreativeOperationGenerate, creative.CreativeOperationEdit}},
		{GroupID: 12, Model: "dall-e-3", Operations: []string{creative.CreativeOperationGenerate, creative.CreativeOperationEdit}},
		{GroupID: 12, Model: "gemini-nano-banana-2.1", Operations: []string{creative.CreativeOperationGenerate}},
		{GroupID: 12, Model: "gemini-nano-banana-3", Operations: []string{creative.CreativeOperationGenerate}},
	}
	svc.ImageUnitPrice = func(context.Context, *creative.GroupView, string, string) (float64, bool) { return 0.04, true }

	// Valid 16-pixel custom dimensions normalize to WIDTHxHEIGHT.
	w, h := 2560, 1440
	validated, err := svc.ValidateCreateParams(context.Background(), 7, &creative.CreateCreativeRunParamsPublic{
		GroupID:   12,
		Model:     "gpt-image-2",
		Operation: creative.CreativeOperationGenerate,
		Prompt:    "panoramic studio skyline",
		Width:     &w,
		Height:    &h,
	})
	require.NoError(t, err)
	require.Equal(t, "2560x1440", validated.ImageSize)
	require.Equal(t, 2560, validated.Width)
	require.Equal(t, 1440, validated.Height)

	for _, bad := range [][2]int{
		{1000, 1024}, // non-16-pixel step
		{256, 256},   // below 480 min edge and 655,360 min pixel area
		{800, 800},   // 640,000 px below 655,360 min pixel area
		{3200, 1024}, // exceeds 3:1 aspect ratio
		{3840, 3840}, // exceeds 8,294,400 max pixel area
	} {
		bw, bh := bad[0], bad[1]
		_, err := svc.ValidateCreateParams(context.Background(), 7, &creative.CreateCreativeRunParamsPublic{
			GroupID:   12,
			Model:     "gpt-image-2",
			Operation: creative.CreativeOperationGenerate,
			Prompt:    "invalid bounds probe",
			Width:     &bw,
			Height:    &bh,
		})
		require.ErrorIs(t, err, creative.ErrCreativeInvalidParams, "dimensions %dx%d should fail", bw, bh)
	}

	// DALL-E 3 exposes pixel presets and vivid/natural style, and rejects edit because input modalities lack image.
	dalleValidated, err := svc.ValidateCreateParams(context.Background(), 7, &creative.CreateCreativeRunParamsPublic{
		GroupID:   12,
		Model:     "dall-e-3",
		Operation: creative.CreativeOperationGenerate,
		Prompt:    "oil painting of lighthouse",
		ImageSize: "1792x1024",
		Quality:   "hd",
		Style:     "natural",
	})
	require.NoError(t, err)
	require.Equal(t, "1792x1024", dalleValidated.ImageSize)
	require.Equal(t, "natural", dalleValidated.Style)

	_, err = svc.ValidateCreateParams(context.Background(), 7, &creative.CreateCreativeRunParamsPublic{
		GroupID:      12,
		Model:        "dall-e-3",
		Operation:    creative.CreativeOperationEdit,
		Prompt:       "edit lighthouse",
		ImageSize:    "1024x1024",
		SourceImages: []creative.CreativeInputImage{{Bytes: makeTestPNG(t, 8, 8), Mime: "image/png"}},
	})
	require.ErrorIs(t, err, creative.ErrCreativeOperationUnsupported)

	// gpt-image-1 accepts input_fidelity on edit and rejects it on generate.
	editValidated, err := svc.ValidateCreateParams(context.Background(), 7, &creative.CreateCreativeRunParamsPublic{
		GroupID:       12,
		Model:         "gpt-image-1",
		Operation:     creative.CreativeOperationEdit,
		Prompt:        "preserve product logo",
		ImageSize:     "1536x1024",
		InputFidelity: "high",
		SourceImages:  []creative.CreativeInputImage{{Bytes: makeTestPNG(t, 8, 8), Mime: "image/png"}},
	})
	require.NoError(t, err)
	require.Equal(t, "high", editValidated.InputFidelity)

	_, err = svc.ValidateCreateParams(context.Background(), 7, &creative.CreateCreativeRunParamsPublic{
		GroupID:       12,
		Model:         "gpt-image-1",
		Operation:     creative.CreativeOperationGenerate,
		Prompt:        "no reference image",
		ImageSize:     "1024x1024",
		InputFidelity: "high",
	})
	require.ErrorIs(t, err, creative.ErrCreativeInvalidParams)

	// gpt-image-2.6-flare accepts complexity choices across operations, changes
	// fingerprint when explicit, and rejects unknown values or older models.
	flareDefault, err := svc.ValidateCreateParams(context.Background(), 7, &creative.CreateCreativeRunParamsPublic{
		GroupID:   12,
		Model:     "gpt-image-2.6-flare",
		Operation: creative.CreativeOperationGenerate,
		Prompt:    "layered sci-fi market",
		ImageSize: "1024x1024",
	})
	require.NoError(t, err)
	require.Empty(t, flareDefault.Complexity)

	flareLow, err := svc.ValidateCreateParams(context.Background(), 7, &creative.CreateCreativeRunParamsPublic{
		GroupID:    12,
		Model:      "gpt-image-2.6-flare",
		Operation:  creative.CreativeOperationGenerate,
		Prompt:     "layered sci-fi market",
		ImageSize:  "1024x1024",
		Complexity: "LOW",
	})
	require.NoError(t, err)
	require.Equal(t, "low", flareLow.Complexity)
	require.NotEqual(t, flareDefault.Fingerprint, flareLow.Fingerprint)

	_, err = svc.ValidateCreateParams(context.Background(), 7, &creative.CreateCreativeRunParamsPublic{
		GroupID:    12,
		Model:      "gpt-image-2.6-flare",
		Operation:  creative.CreativeOperationGenerate,
		Prompt:     "layered sci-fi market",
		ImageSize:  "1024x1024",
		Complexity: "ultra",
	})
	require.ErrorIs(t, err, creative.ErrCreativeInvalidParams)

	// Animated GIF accepts auto and opaque backgrounds while rejecting transparent output.
	flareGIFOpaque, err := svc.ValidateCreateParams(context.Background(), 7, &creative.CreateCreativeRunParamsPublic{
		GroupID:      12,
		Model:        "gpt-image-2.6-flare",
		Operation:    creative.CreativeOperationGenerate,
		Prompt:       "looping cat mascot",
		ImageSize:    "1024x1024",
		OutputFormat: "gif",
		Background:   "opaque",
	})
	require.NoError(t, err)
	require.Equal(t, "gif", flareGIFOpaque.OutputFormat)
	require.Equal(t, "opaque", flareGIFOpaque.Background)

	_, err = svc.ValidateCreateParams(context.Background(), 7, &creative.CreateCreativeRunParamsPublic{
		GroupID:      12,
		Model:        "gpt-image-2.6-flare",
		Operation:    creative.CreativeOperationGenerate,
		Prompt:       "looping cat mascot",
		ImageSize:    "1024x1024",
		OutputFormat: "gif",
		Background:   "transparent",
	})
	require.ErrorIs(t, err, creative.ErrCreativeInvalidParams)

	_, err = svc.ValidateCreateParams(context.Background(), 7, &creative.CreateCreativeRunParamsPublic{
		GroupID:    12,
		Model:      "gpt-image-2",
		Operation:  creative.CreativeOperationGenerate,
		Prompt:     "older model rejects complexity",
		ImageSize:  "1024x1024",
		Complexity: "low",
	})
	require.ErrorIs(t, err, creative.ErrCreativeInvalidParams)

	// gemini-nano-banana-2.1 defaults thinking_level to catalog DefaultReasoningEffort ("medium")
	// and rejects 8K or background controls reserved for Nano Banana 3.
	bananaValidated, err := svc.ValidateCreateParams(context.Background(), 7, &creative.CreateCreativeRunParamsPublic{
		GroupID:   12,
		Model:     "gemini-nano-banana-2.1",
		Operation: creative.CreativeOperationGenerate,
		Prompt:    "botanical watercolor",
		ImageSize: "1K",
	})
	require.NoError(t, err)
	require.Equal(t, "medium", bananaValidated.ThinkingLevel)

	_, err = svc.ValidateCreateParams(context.Background(), 7, &creative.CreateCreativeRunParamsPublic{
		GroupID:   12,
		Model:     "gemini-nano-banana-2.1",
		Operation: creative.CreativeOperationGenerate,
		Prompt:    "botanical watercolor",
		ImageSize: "8K",
	})
	require.ErrorIs(t, err, creative.ErrCreativeInvalidParams)

	banana3Validated, err := svc.ValidateCreateParams(context.Background(), 7, &creative.CreateCreativeRunParamsPublic{
		GroupID:    12,
		Model:      "gemini-nano-banana-3",
		Operation:  creative.CreativeOperationGenerate,
		Prompt:     "botanical watercolor",
		ImageSize:  "8K",
		Background: "transparent",
	})
	require.NoError(t, err)
	require.Equal(t, "8K", banana3Validated.ImageSize)
	require.Equal(t, "transparent", banana3Validated.Background)
	require.Equal(t, "medium", banana3Validated.ThinkingLevel)
}

// TestCreativeModelSettingsFilterAndCreateValidation permits editing alone for
// one saved Gemini model. Listing advertises edit, generation validation fails,
// and an edit request with its source image succeeds.
func TestCreativeModelSettingsFilterAndCreateValidation(t *testing.T) {
	svc := newCreativeTestService()
	svc.Settings = &creativeFakeSettingReader{
		enabled: true,
		models: []creative.CreativeModelSetting{{
			GroupID:    12,
			Model:      "gemini-3.1-flash-image",
			Operations: []string{creative.CreativeOperationEdit},
		}},
	}

	models, err := svc.ListModels(context.Background(), 7)
	require.NoError(t, err)
	require.Len(t, models.Data, 1)
	require.Equal(t, []string{creative.CreativeOperationEdit}, models.Data[0].Operations)

	params := validCreateParams()
	params.Operation = creative.CreativeOperationGenerate
	_, err = svc.ValidateCreateParams(context.Background(), 7, &params)
	require.ErrorIs(t, err, creative.ErrCreativeOperationUnsupported)

	params.Operation = creative.CreativeOperationEdit
	params.SourceImages = []creative.CreativeInputImage{{Bytes: makeTestPNG(t, 8, 8), Mime: "image/png"}}
	_, err = svc.ValidateCreateParams(context.Background(), 7, &params)
	require.NoError(t, err)
}

// TestBuildCreativeRequestFingerprint repeats one supplied normalized payload
// and then changes prompt digest or group. Repeated hashing is equal, while
// each of those two individual changes produces a different observed
// fingerprint.
func TestBuildCreativeRequestFingerprint(t *testing.T) {
	base := creative.CreativeFingerprintPayload{
		GroupID:      12,
		Model:        "gemini-3.1-flash-image",
		Operation:    creative.CreativeOperationGenerate,
		PromptSHA256: creative.Sha256Hex([]byte("hello")),
		ImageSHA256:  []string{creative.Sha256Hex([]byte("img"))},
		ImageSize:    "1K",
		AspectRatio:  "1:1",
		OutputCount:  1,
	}
	first := creative.BuildCreativeRequestFingerprint(base)
	require.NotEmpty(t, first)
	require.Equal(t, first, creative.BuildCreativeRequestFingerprint(base))

	changedPrompt := base
	changedPrompt.PromptSHA256 = creative.Sha256Hex([]byte("world"))
	require.NotEqual(t, first, creative.BuildCreativeRequestFingerprint(changedPrompt))

	changedGroup := base
	changedGroup.GroupID = 13
	require.NotEqual(t, first, creative.BuildCreativeRequestFingerprint(changedGroup))
}

// BenchmarkCreativeConfiguredValidation measures selected-model validation over
// sixty-five fixture providers sharing 186 configured allowlist and mapping
// entries. It resets timing after setup, reports allocations and fails if any
// measured validation returns an error.
func BenchmarkCreativeConfiguredValidation(b *testing.B) {
	service := newCreativeTestService()
	configureOpenAICreativeTestService(service)
	rows := testassert.MustType[*creativeFakeProviderRepo](testassert.MustType[creativeProviderReader](service.ProviderRepo).source)
	// Share the same large rules across many provider records to measure one
	// selected image model against configured candidates after service setup.
	whitelist := make([]any, 186)
	mapping := map[string]any{}
	for i := range whitelist {
		model := fmt.Sprintf("probe-model-%03d", i)
		if i == 0 {
			model = "gpt-image-2"
		}
		whitelist[i] = model
		mapping[model] = model
	}
	records := make([]providercore.Record, 65)
	for i := range records {
		records[i] = providercore.Record{ID: int64(i + 1), Platform: "openai", Type: "apikey", Status: "active", Schedulable: true, Credentials: map[string]any{"model_whitelist": whitelist, "model_mapping": mapping}}
	}
	rows.byGroup[12] = records
	params := validCreateParams()
	params.Model = "gpt-image-2"
	b.ReportAllocs()
	// Exclude fixture assembly from the measured iterations while retaining
	// validation and rule preparation in each timed service call below.
	b.ResetTimer()
	for range b.N {
		if _, err := service.ValidateCreateParams(context.Background(), 7, &params); err != nil {
			b.Fatal(err)
		}
	}
}
