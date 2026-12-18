package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/settings"
)

// Token-count handlers consult prompt policy before rejecting a body missing
// its model. Two handlers receive one prompt service backed by a counting
// settings store, making its lazy initialization and shared rule-cache reuse
// visible even on unsuccessful requests.

// TestPromptPolicyDirectHTTPBindingSharesCache sends invalid model-less
// requests through two handlers sharing one prompt service. It checks no
// settings reads occur during assembly, both requests fail validation, and only
// one lazy settings read occurs.
func TestPromptPolicyDirectHTTPBindingSharesCache(t *testing.T) {
	repository := &readerStoreProbe{}
	prompts := provideGatewayPromptPolicy(settings.New(repository))
	first := provideCountTokensHTTP(nil, nil, nil, nil, nil, nil, prompts, nil, nil, nil, nil, nil, nil)
	second := provideCountTokensHTTP(nil, nil, nil, nil, nil, nil, prompts, nil, nil, nil, nil, nil, nil)
	require.Zero(t, repository.reads)
	for _, serve := range []func(*gin.Context){first.CountTokens, second.CountTokens} {
		response := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(response)
		c.Request = httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", strings.NewReader(`{"messages":[{"role":"user","content":"hello"}]}`))
		c.Set(string(keyhttp.ContextKeyAPIKey), &apikey.APIKey{ID: 1})
		authctx.SetPrincipal(c, identity.Principal{UserID: 2}, 1, "")
		serve(c)
		require.Equal(t, http.StatusBadRequest, response.Code)
	}
	require.Equal(t, 1, repository.reads, "不得为不同 HTTP 实例复制规则缓存")
}
