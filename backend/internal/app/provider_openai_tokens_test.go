package app

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/egress"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
)

// provider_openai_tokens_test.go exercises quota assembly with unavailable dependencies.

// TestOpenAIQuotaWithoutAdmin checks both admission orders avoid calling a nil admin.
func TestOpenAIQuotaWithoutAdmin(t *testing.T) {
	proxies := struct{ egress.ProxyRepository }{}
	service := provideOpenAIQuota(nil, nil, proxies, nil, nil, nil, nil, nil, nil)

	_, err := service.QueryUsage(t.Context(), 42)
	require.Equal(t, "OPENAI_QUOTA_NOT_CONFIGURED", apperror.Reason(err))
	_, err = service.ResetCredit(t.Context(), 42)
	require.Equal(t, "OPENAI_QUOTA_NOT_CONFIGURED", apperror.Reason(err))
}
