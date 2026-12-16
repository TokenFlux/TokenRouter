package usageprovider

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/upstream/usagecontract"
	"github.com/TokenFlux/TokenRouter/internal/upstream/usageview"
)

// getoken_test.go covers the GeToken balance envelope and wallet authentication errors.

func TestParseGeTokenUsage(t *testing.T) {
	for _, tc := range []struct {
		amount string
		want   float64
	}{
		{`"12.345600"`, 12.3456},
		{`"0.00"`, 0},
		{`-0.125`, -0.125},
	} {
		t.Run(tc.amount, func(t *testing.T) {
			got, err := ParseGeTokenUsage([]byte(`{"data":{"balance":` + tc.amount + `,"currency":"USD"}}`))
			require.NoError(t, err)
			require.Equal(t, &usageview.UpstreamUsageInfo{
				Provider: "getoken", Mode: "balance", Unit: "USD",
				Balance: &usageview.UpstreamUsageAmount{Remaining: &tc.want},
			}, got)
		})
	}
}

func TestParseGeTokenUsageRejectsInvalidResponse(t *testing.T) {
	for _, body := range []string{
		`{"message":"expired","code":"unauthorized"}`,
		`{"code":"unauthorized","data":{"balance":"10","currency":"USD"}}`,
		`{"balance":"1","currency":"USD"}`,
		`{"data":{"currency":"USD"}}`,
		`{"data":{"balance":null,"currency":"USD"}}`,
		`{"data":{"balance":"","currency":"USD"}}`,
		`{"data":{"balance":"NaN","currency":"USD"}}`,
		`{"data":{"balance":"1e999","currency":"USD"}}`,
		`{"data":{"balance":false,"currency":"USD"}}`,
		`{"data":{"balance":"1","currency":"CNY"}}`,
		`{"data":{"balance":"1"}}`,
		`{"data":{"balance":"1","Balance":"2","currency":"USD"}}`,
		`{"data":{"balance":"1","balance":"2","currency":"USD"}}`,
		`{"data":`,
	} {
		got, err := ParseGeTokenUsage([]byte(body))
		require.ErrorIs(t, err, usageview.ErrUpstreamUsageInvalidResponse, body)
		require.Nil(t, got)
	}
}

func TestGeTokenUsageQueryRejectsHTTPFailures(t *testing.T) {
	for _, tc := range []struct {
		status int
		want   error
	}{
		{http.StatusUnauthorized, usageview.ErrUpstreamUsageWalletAuthFailed},
		{http.StatusForbidden, usageview.ErrUpstreamUsageWalletAuthFailed},
		{http.StatusTooManyRequests, usageview.ErrUpstreamUsageRateLimited},
		{http.StatusNotFound, usageview.ErrUpstreamUsageUnsupported},
		{http.StatusFound, usageview.ErrUpstreamUsageInvalidResponse},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			input := &usagecontract.Request{
				BaseURL: "https://management.example.test", APIKey: "model-key", WalletToken: "balance-key",
				Context:      func(ctx context.Context) context.Context { return ctx },
				ApplyHeaders: func(http.Header) {},
				Do: func(*http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(`{"data":{"balance":"1","currency":"USD"}}`))}, nil
				},
			}
			got, err := (&GeTokenUsageAdapter{}).Query(context.Background(), input)
			require.ErrorIs(t, err, tc.want)
			require.Nil(t, got)
		})
	}
}
