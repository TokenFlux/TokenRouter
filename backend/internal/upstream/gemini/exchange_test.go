package gemini

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// A signature fix can change the body once. A second rejection is terminal.
func TestExchangeSignatureRepairOnce(t *testing.T) {
	options := exchangeTestOptions()
	options.Platform = "gemini"
	options.ProviderID = 42
	options.ProviderName = "gemini-fixture"

	var notices []ExchangeNotice
	options.Observe = func(n ExchangeNotice) { notices = append(notices, n) }

	calls := 0
	repairs := 0
	options.RepairToolReplay = func() bool {
		repairs++
		return true
	}
	options.Do = func(*http.Request) (*http.Response, error) {
		calls++
		if calls <= 2 {
			return &http.Response{
				StatusCode: http.StatusBadRequest,
				Header:     http.Header{"X-Goog-Request-Id": {"sig-req-1"}},
				Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"Invalid thought_signature"}}`)),
			}, nil
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{},
			Body:       io.NopCloser(strings.NewReader(`{}`)),
		}, nil
	}

	res, err := exchange(context.Background(), options)
	require.NoError(t, err)
	require.NotNil(t, res.Response)
	defer func() {
		require.NoError(t, res.Response.Body.Close())
	}()

	require.Equal(t, 2, calls)
	require.Equal(t, 1, repairs)
	require.Equal(t, http.StatusBadRequest, res.Response.StatusCode)
	bodyBytes, readErr := io.ReadAll(res.Response.Body)
	require.NoError(t, readErr)
	require.Contains(t, string(bodyBytes), "Invalid thought_signature")
	require.Len(t, notices, 1)
	require.Equal(t, "signature_error", notices[0].Kind)
	require.Equal(t, "sig-req-1", notices[0].UpstreamRequestID)
}

// TestExchangeConverted_ExternalPolicyStopsBeforeSignatureRepair models an
// upstream provider whose CheckPolicy matches an HTTP 400 response. The
// exchange must stop immediately and return the policy-rebuilt response without
// invoking RepairToolReplay.
func TestExchangeConverted_ExternalPolicyStopsBeforeSignatureRepair(t *testing.T) {
	options := exchangeTestOptions()
	repaired := false
	options.RepairToolReplay = func() bool {
		repaired = true
		return true
	}
	options.CheckPolicy = func(_ context.Context, resp *http.Response) (bool, *http.Response) {
		_ = resp.Body.Close()
		rebuilt := &http.Response{
			StatusCode: resp.StatusCode,
			Header:     http.Header{"X-Policy": {"matched"}},
			Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"rebuilt"}}`)),
		}
		return true, rebuilt
	}
	options.Do = func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusBadRequest,
			Header:     http.Header{},
			Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"thought_signature invalid"}}`)),
		}, nil
	}

	res, err := exchange(context.Background(), options)
	require.NoError(t, err)
	defer func() {
		require.NoError(t, res.Response.Body.Close())
	}()
	require.False(t, repaired)
	require.Equal(t, "matched", res.Response.Header.Get("X-Policy"))
}

// A failure returns directly to the shared budget, including transport
// timeouts that leave the downstream context alive.
func TestExchangeNoOrdinaryReplay(t *testing.T) {
	for _, status := range []int{0, 403, 429, 500, 502, 503, 504, 529} {
		options := exchangeTestOptions()
		options.FinalError = errors.New
		calls := 0
		options.Do = func(*http.Request) (*http.Response, error) {
			calls++
			if status == 0 {
				return nil, context.DeadlineExceeded
			}
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader("upstream"))}, nil
		}
		result, err := exchange(t.Context(), options)
		require.Equal(t, 1, calls)
		if status == 0 {
			require.Error(t, err)
			continue
		}
		require.NoError(t, err)
		require.Equal(t, status, result.Response.StatusCode)
		require.NoError(t, result.Response.Body.Close())
	}
}

func TestExchangeCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	options := exchangeTestOptions()
	options.Do = func(*http.Request) (*http.Response, error) { cancel(); return nil, io.ErrUnexpectedEOF }
	_, err := exchange(ctx, options)
	require.ErrorIs(t, err, context.Canceled)
}
