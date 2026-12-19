package antigravity

import (
	"context"
	"encoding/hex"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/protocol/google"
)

// oauth_test.go exercises OAuth secrets, Hub User-Agent formatting, endpoint
// ordering, and state or session helpers independently of live upstream requests.
// Tests that replace package globals restore them after completion and run
// serially; generated-value checks describe the observed samples.

// TestGetClientSecret_环境变量设置 copies a test environment value into the already
// initialized secret cache. Retrieval must return that cached value, and
// cleanup restores the cache for later serialized tests.
func TestGetClientSecret_环境变量设置(t *testing.T) {
	old := defaultClientSecret
	defaultClientSecret = ""
	t.Cleanup(func() { defaultClientSecret = old })
	ConfigureIdentity("my-secret-value", "")

	// Initialization has already completed; copy the test environment value into
	// its cached variable so this fixture exercises retrieval of startup state.
	defaultClientSecret = "my-secret-value"

	secret, err := getClientSecret()
	if err != nil {
		t.Fatalf("获取 client_secret 失败: %v", err)
	}
	if secret != "my-secret-value" {
		t.Errorf("client_secret 不匹配: got %s, want my-secret-value", secret)
	}
}

// TestGetClientSecret_环境变量为空 sets the cached secret to empty and restores it
// during cleanup. Retrieval must fail with guidance naming the environment
// variable used for configuration.
func TestGetClientSecret_环境变量为空(t *testing.T) {
	old := defaultClientSecret
	defaultClientSecret = ""
	t.Cleanup(func() { defaultClientSecret = old })

	_, err := getClientSecret()
	if err == nil {
		t.Fatal("defaultClientSecret 为空时应返回错误")
	}
	if !strings.Contains(err.Error(), "provider.antigravity.oauth_client_secret") {
		t.Errorf("错误信息应包含环境变量名: got %s", err.Error())
	}
}

// TestGetClientSecret_环境变量未设置 empties the cached secret without rerunning
// initialization. Retrieval must reject that state, while cleanup restores the
// value used by subsequent serialized OAuth tests.
func TestGetClientSecret_环境变量未设置(t *testing.T) {
	old := defaultClientSecret
	defaultClientSecret = ""
	t.Cleanup(func() { defaultClientSecret = old })

	_, err := getClientSecret()
	if err == nil {
		t.Fatal("defaultClientSecret 为空时应返回错误")
	}
}

// TestGetClientSecret_环境变量含空格 sets the cached secret to whitespace and
// restores it during cleanup. Trimming must make retrieval fail rather than
// treating whitespace as a usable credential.
func TestGetClientSecret_环境变量含空格(t *testing.T) {
	old := defaultClientSecret
	defaultClientSecret = "   "
	t.Cleanup(func() { defaultClientSecret = old })

	_, err := getClientSecret()
	if err == nil {
		t.Fatal("defaultClientSecret 仅含空格时应返回错误")
	}
}

// TestGetClientSecret_环境变量有前后空格 surrounds a usable cached secret with spaces.
// Retrieval must return the trimmed credential, and cleanup restores the
// shared startup cache afterward.
func TestGetClientSecret_环境变量有前后空格(t *testing.T) {
	old := defaultClientSecret
	defaultClientSecret = "  valid-secret  "
	t.Cleanup(func() { defaultClientSecret = old })

	secret, err := getClientSecret()
	if err != nil {
		t.Fatalf("获取 client_secret 失败: %v", err)
	}
	if secret != "valid-secret" {
		t.Errorf("应去除前后空格: got %q, want %q", secret, "valid-secret")
	}
}

// TestForwardBaseURLs_Daily优先 checks the configured endpoint copy against its
// daily-first rule. The resulting list must retain the configured count and
// include the production endpoint as well.
func TestForwardBaseURLs_Daily优先(t *testing.T) {
	urls := ForwardBaseURLs()
	if len(urls) == 0 {
		t.Fatal("ForwardBaseURLs 返回空列表")
	}
	if antigravityDailyBaseURL != "https://daily-cloudcode-pa.googleapis.com" {
		t.Fatalf("daily URL 未与官方客户端对齐: got %s", antigravityDailyBaseURL)
	}

	if urls[0] != antigravityDailyBaseURL {
		t.Errorf("第一个 URL 应为 daily: got %s, want %s", urls[0], antigravityDailyBaseURL)
	}

	if len(urls) != len(BaseURLs) {
		t.Errorf("URL 数量不匹配: got %d, want %d", len(urls), len(BaseURLs))
	}

	found := slices.Contains(urls, google.CodeAssistBaseURL)
	if !found {
		t.Error("ForwardBaseURLs 中缺少 prod URL")
	}
}

// TestForwardBaseURLs_不修改原切片 records the first configured endpoint before
// requesting a forwarding-order copy. The first BaseURLs element must retain
// its observed value after the helper returns.
func TestForwardBaseURLs_不修改原切片(t *testing.T) {
	originalFirst := BaseURLs[0]
	_ = ForwardBaseURLs()
	if BaseURLs[0] != originalFirst {
		t.Errorf("ForwardBaseURLs 不应修改原始 BaseURLs: got %s, want %s", BaseURLs[0], originalFirst)
	}
}

// TestNewURLAvailability constructs a tracker with a five-minute failure TTL.
// The result must contain initialized failure storage and retain the supplied
// duration for subsequent endpoint marks.
func TestNewURLAvailability(t *testing.T) {
	ua := NewURLAvailability(5 * time.Minute)
	if ua == nil {
		t.Fatal("NewURLAvailability 返回 nil")
	}
	if ua.ttl != 5*time.Minute {
		t.Errorf("TTL 不匹配: got %v, want 5m", ua.ttl)
	}
	if ua.unavailable == nil {
		t.Error("unavailable map 不应为 nil")
	}
}

// TestGenerateState_返回值格式 checks one generated OAuth state sample. The result
// must be nonempty, contain no standard-base64 punctuation or padding, and
// have forty-three encoded characters.
func TestGenerateState_返回值格式(t *testing.T) {
	state, err := GenerateState()
	if err != nil {
		t.Fatalf("GenerateState 失败: %v", err)
	}
	if state == "" {
		t.Error("GenerateState 返回空字符串")
	}
	if strings.ContainsAny(state, "+/=") {
		t.Errorf("GenerateState 返回值包含非 base64url 字符: %s", state)
	}
	// Encoding 32 bytes without base64 padding produces 43 characters.
	if len(state) != 43 {
		t.Errorf("GenerateState 返回值长度不匹配: got %d, want 43", len(state))
	}
}

// TestGenerateState_唯一性 compares two generated OAuth state samples. The
// observed pair must differ in this run, exercising fresh generation without
// proving collision-free output for every call.
func TestGenerateState_唯一性(t *testing.T) {
	s1, _ := GenerateState()
	s2, _ := GenerateState()
	if s1 == s2 {
		t.Error("两次 GenerateState 结果相同")
	}
}

// TestGenerateSessionID_返回值格式 checks a generated session-key sample. It must
// be nonempty, have thirty-two characters, and decode successfully as the
// hexadecimal representation of random bytes.
func TestGenerateSessionID_返回值格式(t *testing.T) {
	id, err := GenerateSessionID()
	if err != nil {
		t.Fatalf("GenerateSessionID 失败: %v", err)
	}
	if id == "" {
		t.Error("GenerateSessionID 返回空字符串")
	}
	// Hex encoding uses two characters per byte.
	if len(id) != 32 {
		t.Errorf("GenerateSessionID 返回值长度不匹配: got %d, want 32", len(id))
	}
	if _, err := hex.DecodeString(id); err != nil {
		t.Errorf("GenerateSessionID 返回值不是合法的 hex 字符串: %s, err: %v", id, err)
	}
}

// TestGenerateSessionID_唯一性 compares two generated session-key samples. The
// observed pair must differ in this run, checking fresh allocation and
// generation without asserting universal uniqueness.
func TestGenerateSessionID_唯一性(t *testing.T) {
	id1, _ := GenerateSessionID()
	id2, _ := GenerateSessionID()
	if id1 == id2 {
		t.Error("两次 GenerateSessionID 结果相同")
	}
}

// TestBuildAuthorizationURL_参数验证 parses a consent URL built with supplied
// state and challenge values. Its query must match all ten configured OAuth,
// PKCE, and offline-consent parameters.
func TestBuildAuthorizationURL_参数验证(t *testing.T) {
	state := "test-state-123"
	codeChallenge := "test-challenge-abc"

	authURL := BuildAuthorizationURL(state, codeChallenge)

	if !strings.HasPrefix(authURL, google.OAuthAuthorizeURL+"?") {
		t.Errorf("URL 应以 %s? 开头: got %s", google.OAuthAuthorizeURL, authURL)
	}

	parsed, err := url.Parse(authURL)
	if err != nil {
		t.Fatalf("解析 URL 失败: %v", err)
	}

	params := parsed.Query()

	expectedParams := map[string]string{
		"client_id":              ClientID,
		"redirect_uri":           RedirectURI,
		"response_type":          "code",
		"scope":                  Scopes,
		"state":                  state,
		"code_challenge":         codeChallenge,
		"code_challenge_method":  "S256",
		"access_type":            "offline",
		"prompt":                 "consent",
		"include_granted_scopes": "true",
	}

	for key, want := range expectedParams {
		got := params.Get(key)
		if got != want {
			t.Errorf("参数 %s 不匹配: got %q, want %q", key, got, want)
		}
	}
}

// TestBuildAuthorizationURL_参数数量 parses the consent query for simple state and
// challenge input. The resulting parameter map must contain exactly the ten
// keys asserted by this fixture.
func TestBuildAuthorizationURL_参数数量(t *testing.T) {
	authURL := BuildAuthorizationURL("s", "c")
	parsed, err := url.Parse(authURL)
	if err != nil {
		t.Fatalf("解析 URL 失败: %v", err)
	}

	params := parsed.Query()
	expectedCount := 10
	if len(params) != expectedCount {
		t.Errorf("参数数量不匹配: got %d, want %d", len(params), expectedCount)
	}
}

// TestBuildAuthorizationURL_特殊字符编码 puts query-special characters in the
// supplied state value. Parsing the resulting consent URL must recover that
// state exactly from the encoded query.
func TestBuildAuthorizationURL_特殊字符编码(t *testing.T) {
	state := "state+with/special=chars"
	codeChallenge := "challenge+value"

	authURL := BuildAuthorizationURL(state, codeChallenge)

	parsed, err := url.Parse(authURL)
	if err != nil {
		t.Fatalf("解析 URL 失败: %v", err)
	}

	if got := parsed.Query().Get("state"); got != state {
		t.Errorf("state 参数编码/解码不匹配: got %q, want %q", got, state)
	}
}

// TestConstants_值正确 pins configured OAuth endpoints, client identity,
// lifetimes, and startup identity values. The fixture expects built-in secret
// and User-Agent settings, so external startup overrides affect its
// assertions.
func TestConstants_值正确(t *testing.T) {
	if google.OAuthAuthorizeURL != "https://accounts.google.com/o/oauth2/v2/auth" {
		t.Errorf("AuthorizeURL 不匹配: got %s", google.OAuthAuthorizeURL)
	}
	if google.OAuthTokenURL != "https://oauth2.googleapis.com/token" {
		t.Errorf("TokenURL 不匹配: got %s", google.OAuthTokenURL)
	}
	if UserInfoURL != "https://www.googleapis.com/oauth2/v2/userinfo" {
		t.Errorf("UserInfoURL 不匹配: got %s", UserInfoURL)
	}
	if ClientID != "1071006060591-tmhssin2h21lcre235vtolojh4g403ep.apps.googleusercontent.com" {
		t.Errorf("ClientID 不匹配: got %s", ClientID)
	}
	secret, err := getClientSecret()
	if err != nil {
		t.Fatalf("getClientSecret 应返回默认值，但报错: %v", err)
	}
	if secret != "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" {
		t.Errorf("默认 client_secret 不匹配: got %s", secret)
	}
	if RedirectURI != "http://localhost:8085/callback" {
		t.Errorf("RedirectURI 不匹配: got %s", RedirectURI)
	}
	expectedDefaultUA := "antigravity/hub/2.33.0 (aidev_client; os_type=darwin; arch=arm64; cl=1023160026)"
	if GetUserAgentForContext(context.Background()) != expectedDefaultUA {
		t.Errorf("UserAgent 不匹配: got %s, want %s", GetUserAgentForContext(context.Background()), expectedDefaultUA)
	}
	if URLAvailabilityTTL != 5*time.Minute {
		t.Errorf("URLAvailabilityTTL 不匹配: got %v", URLAvailabilityTTL)
	}
}

// TestScopes_包含必要范围 checks the configured scope string for six required
// permissions. Each expected cloud, user-information, logging, experiment, and
// aicode scope must occur in the consent configuration.
func TestScopes_包含必要范围(t *testing.T) {
	expectedScopes := []string{
		"https://www.googleapis.com/auth/cloud-platform",
		"https://www.googleapis.com/auth/userinfo.email",
		"https://www.googleapis.com/auth/userinfo.profile",
		"https://www.googleapis.com/auth/cclog",
		"https://www.googleapis.com/auth/experimentsandconfigs",
		"https://www.googleapis.com/auth/aicode",
	}

	for _, scope := range expectedScopes {
		if !strings.Contains(Scopes, scope) {
			t.Errorf("Scopes 缺少 %s", scope)
		}
	}
}

// TestBuildUserAgent_VersionFloorAndChangelist verifies Hub User-Agent strings
// across legacy 1.x versions, minimum 2.23.0, current 2.33.0, and future 2.99.0.
// Versions older than 2.23.0 must clamp up to 2.33.0, while onboard User-Agents
// append the Node.js API client suffix.
func TestBuildUserAgent_VersionFloorAndChangelist(t *testing.T) {
	if got := BuildUserAgent("1.23.2"); got != "antigravity/hub/2.33.0 (aidev_client; os_type=darwin; arch=arm64; cl=1023160026)" {
		t.Fatalf("legacy 1.23.2 should upgrade to 2.33.0 Hub UA, got %q", got)
	}
	if got := BuildUserAgent("2.23.0"); got != "antigravity/hub/2.23.0 (aidev_client; os_type=darwin; arch=arm64; cl=990814210)" {
		t.Fatalf("2.23.0 should keep its version and changelist, got %q", got)
	}
	if got := BuildUserAgent("2.99.0"); got != "antigravity/hub/2.99.0 (aidev_client; os_type=darwin; arch=arm64; cl=1023160026)" {
		t.Fatalf("future 2.99.0 should use fallback changelist, got %q", got)
	}
	if got := BuildOnboardUserAgent("2.33.0"); !strings.HasSuffix(got, " google-api-nodejs-client/10.3.0") {
		t.Fatalf("onboard User-Agent missing google-api-nodejs-client suffix: %q", got)
	}
}

// TestResolveAntigravityForwardBaseURLs_PaidAndFree checks candidate lists for
// paid auto, free auto, and explicit daily/prod overrides. Paid auto must return
// [daily, prod], free auto must return [prod], and explicit modes pin one URL.
func TestResolveAntigravityForwardBaseURLs_PaidAndFree(t *testing.T) {
	oldBaseURLs := append([]string(nil), BaseURLs...)
	defer func() { BaseURLs = oldBaseURLs }()

	BaseURLs = []string{"https://prod.example", "https://daily.example"}

	paidAuto := ResolveAntigravityForwardBaseURLs("auto", true)
	if !slices.Equal(paidAuto, []string{"https://daily.example", "https://prod.example"}) {
		t.Fatalf("paid auto URLs mismatch: got %v", paidAuto)
	}

	freeAuto := ResolveAntigravityForwardBaseURLs("", false)
	if !slices.Equal(freeAuto, []string{"https://prod.example"}) {
		t.Fatalf("free auto URLs mismatch: got %v", freeAuto)
	}

	pinnedDaily := ResolveAntigravityForwardBaseURLs("daily", false)
	if !slices.Equal(pinnedDaily, []string{"https://daily.example"}) {
		t.Fatalf("pinned daily URLs mismatch: got %v", pinnedDaily)
	}
}
