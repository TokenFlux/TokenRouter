package creative

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// execution_error_test.go verifies zero-prompt-retention diagnostic message
// scrubbing and stable failure code classification across upstream error shapes.
// Test cases cover English and CJK prompt echo stripping, credential/URL/IP
// redaction, HTML and JSON payload rejection, and retry suppression on user or
// policy blocks.

// TestSanitizeCreativeDiagnosticMessageStripsPromptSecretsAndMarkup feeds
// upstream error strings containing echoed English and CJK prompt substrings,
// bearer tokens, signed URLs, cloud project IDs, and raw HTML/JSON bodies into
// the diagnostic sanitizer. It verifies that sensitive substrings and raw markup
// never survive into persisted failure messages and long text caps at 280 runes.
func TestSanitizeCreativeDiagnosticMessageStripsPromptSecretsAndMarkup(t *testing.T) {
	prompt := "A photorealistic golden retriever wearing a red spacesuit, standing on Mars at sunset"
	raw := `Your request "wearing a red spacesuit" violated safety policy at https://relay.example.com/v1/images?key=secret123 for projects/my-gcp-prod-01 with Bearer sk-secret-token-1234567890 on 10.20.30.40:8443`
	got := gatewayimage.SanitizeDiagnosticMessage(raw, prompt)
	require.NotContains(t, got, "spacesuit")
	require.NotContains(t, got, "golden retriever")
	require.NotContains(t, got, "relay.example.com")
	require.NotContains(t, got, "secret123")
	require.NotContains(t, got, "my-gcp-prod-01")
	require.NotContains(t, got, "sk-secret-token")
	require.NotContains(t, got, "10.20.30.40")
	require.Contains(t, got, "[prompt]")

	cjkPrompt := "一只穿着宇航服的橘猫在月球表面喝咖啡高清写实摄影风格"
	cjkRaw := "安全策略拒绝了提示词片段：宇航服的橘猫在月球表面喝咖啡，请修改后重试"
	cjkGot := gatewayimage.SanitizeDiagnosticMessage(cjkRaw, cjkPrompt)
	require.NotContains(t, cjkGot, "宇航服的橘猫")
	require.NotContains(t, cjkGot, "月球表面喝咖啡")
	require.Contains(t, cjkGot, "[prompt]")

	require.Empty(t, gatewayimage.SanitizeDiagnosticMessage("<!DOCTYPE html><html><body>502 Bad Gateway</body></html>", prompt))
	require.Empty(t, gatewayimage.SanitizeDiagnosticMessage(`{"error":{"message":"raw json"}}`, prompt))

	longMsg := "Invalid parameter value: " + string(make([]rune, 400))
	for i := range 350 {
		longMsg += string(rune('a' + (i % 26)))
	}
	truncated := gatewayimage.SanitizeDiagnosticMessage(longMsg, "")
	require.LessOrEqual(t, utf8.RuneCountInString(truncated), 280)
}

// TestClassifyCreativeUpstreamFailureAssignsTaxonomyAndRetryability evaluates
// HTTP status codes and semantic finish reasons across safety, copyright,
// no-image, unsupported-image, rate-limit, and gateway-unavailable failures. It
// verifies stable public error codes and confirms that user or policy rejections
// disable queue retries while 429 and 5xx remain retryable.
func TestClassifyCreativeUpstreamFailureAssignsTaxonomyAndRetryability(t *testing.T) {
	safety := gatewayimage.ClassifyUpstreamFailure(400, "moderation_blocked", "image_generation_user_error", "Your request was rejected as a result of our safety system.", "secret prompt", true)
	require.Equal(t, upstream.ImageContentPolicyBlocked, safety.Code)
	require.False(t, safety.Retryable)

	legal451 := gatewayimage.ClassifyUpstreamFailure(451, "", "", "Blocked by Adobe Firefly content safety policy", "", true)
	require.Equal(t, upstream.ImageContentPolicyBlocked, legal451.Code)
	require.False(t, legal451.Retryable)
	require.NotContains(t, strings.ToLower(legal451.Message), "adobe")

	adobeRelaySafety := gatewayimage.ClassifyUpstreamFailure(
		400,
		"",
		"",
		"内容审核未通过：您的提示词或参考图可能涉及 Adobe 内容政策不允许的元素（例如真实人物/名人肖像、暴力血腥、成人内容、受版权保护的角色或品牌等）。 / Content blocked by Adobe's safety policy — please adjust your prompt or reference image and try again.",
		"生成一张r18图",
		true,
	)
	require.Equal(t, upstream.ImageContentPolicyBlocked, adobeRelaySafety.Code)
	require.False(t, adobeRelaySafety.Retryable)
	require.NotContains(t, strings.ToLower(adobeRelaySafety.Message), "adobe")

	copyright := gatewayimage.ClassifyUpstreamFailure(200, "IMAGE_RECITATION", "", "Protected trademark likeness", "", true)
	require.Equal(t, upstream.ImageCopyrightBlocked, copyright.Code)
	require.False(t, copyright.Retryable)

	noImage := gatewayimage.ClassifyUpstreamFailure(200, "NO_IMAGE", "", "I need a clearer visual scene description to draw an image.", "", true)
	require.Equal(t, upstream.ImageModelNoImageReturned, noImage.Code)
	require.False(t, noImage.Retryable)
	require.Contains(t, noImage.Message, "clearer visual scene")

	badImage := gatewayimage.ClassifyUpstreamFailure(415, "", "", "上传图片类型不受支持，仅支持 PNG/JPEG", "", false)
	require.Equal(t, upstream.ImageUnsupportedInput, badImage.Code)
	require.False(t, badImage.Retryable)
	require.Contains(t, badImage.Message, "上传图片类型不受支持")

	rateLimited := gatewayimage.ClassifyUpstreamFailure(429, "rate_limit_exceeded", "", "Too many requests", "", true)
	require.Equal(t, upstream.ImageRateLimited, rateLimited.Code)
	require.True(t, rateLimited.Retryable)

	unavailable := gatewayimage.ClassifyUpstreamFailure(502, "", "", "<!DOCTYPE html><html>502 Bad Gateway</html>", "", true)
	require.Equal(t, upstream.ImageUpstreamUnavailable, unavailable.Code)
	require.True(t, unavailable.Retryable)
	require.NotContains(t, unavailable.Message, "<html")
}

// TestSanitizeCreativeDiagnosticMessageScrubsMultilineShortPromptsAndSocksKeys
// feeds multi-line short-clause CJK prompts, two-rune sensitive keywords, and
// socks5, xai, and IPv6 endpoint literals into gatewayimage.SanitizeDiagnosticMessage.
// It verifies that every echoed prompt fragment and transport secret is replaced
// with neutral placeholders before storage.
func TestSanitizeCreativeDiagnosticMessageScrubsMultilineShortPromptsAndSocksKeys(t *testing.T) {
	multilinePrompt := "张三李四王五,\n赵六孙七周八,\n秘密家庭住址"
	echoed := gatewayimage.SanitizeDiagnosticMessage(
		"Custom filter rejected: 张三李四王五, 赵六孙七周八, 秘密家庭住址",
		multilinePrompt,
	)
	require.NotContains(t, echoed, "张三李四王五")
	require.NotContains(t, echoed, "赵六孙七周八")
	require.NotContains(t, echoed, "秘密家庭住址")

	shortPrompt := "裸体"
	shortEchoed := gatewayimage.SanitizeDiagnosticMessage("Blocked keyword: 裸体 in request", shortPrompt)
	require.NotContains(t, shortEchoed, "裸体")
	require.Contains(t, shortEchoed, "[prompt]")

	creds := gatewayimage.SanitizeDiagnosticMessage(
		"Upstream dial failed via socks5://proxyuser:proxysecret@10.0.0.5:1080 and [fd00::1]:8080 using xai-1234567890abcdef token",
		"",
	)
	require.NotContains(t, creds, "proxysecret")
	require.NotContains(t, creds, "socks5://")
	require.NotContains(t, creds, "fd00::1")
	require.NotContains(t, creds, "xai-1234567890abcdef")
}
