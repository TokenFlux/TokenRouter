package app

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRecoveryGrokPoolAfterRateLimit(t *testing.T) {
	_, repo, upstream, router, cleanup := newGrokCredentialFailoverHandler(t, "oauth_429_apikey_500")
	defer cleanup()
	repo.mu.Lock()
	repo.providers[1].Record.Credentials["pool_mode"] = true
	repo.providers[1].Record.Credentials["pool_mode_retry_count"] = 2
	repo.mu.Unlock()
	upstream.mu.Lock()
	upstream.failureStatus[802] = 503
	upstream.mu.Unlock()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/openai/v1/responses", strings.NewReader(`{"model":"grok","input":"hello","stream":false}`))
	r.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(w, r)
	t.Logf("status=%d providers=%v", w.Code, upstream.providerHits())
	if w.Code != 200 || !slices.Equal(upstream.providerHits(), []int64{801, 802, 802, 802, 803}) {
		t.Error("unexpected provider sequence")
	}
}

// Use the real HTTP route with one transient throttle followed by a hard
// subscription limit, or a single 503 provider with a long Retry-After.
func TestRecoveryPoolRestrictions(t *testing.T) {
	for _, status := range []int{429, 503} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			_, repo, up, router, cleanup := newGrokCredentialFailoverHandler(t, "oauth_429_apikey_500")
			defer cleanup()
			repo.mu.Lock()
			repo.providers[1].Record.Credentials["pool_mode"] = true
			repo.providers[1].Record.Credentials["pool_mode_retry_count"] = 2
			if status == 503 {
				repo.providers = repo.providers[1:2]
			}
			repo.mu.Unlock()
			up.mu.Lock()
			up.failureResponse = func(id int64) *http.Response {
				if id != 802 {
					return nil
				}
				h := http.Header{"Content-Type": {"application/json"}}
				body := `{"error":{"code":"subscription:free-usage-exhausted","message":"free usage exhausted"}}`
				if status == 503 {
					h.Set("Retry-After", "30")
					body = `{"error":{"message":"busy"}}`
				}
				return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body))}
			}
			up.mu.Unlock()
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/openai/v1/responses", strings.NewReader(`{"model":"grok","input":"hello","stream":false}`))
			req.Header.Set("Content-Type", "application/json")
			router.ServeHTTP(rec, req)
			if status == 429 {
				require.Equal(t, 200, rec.Code)
				require.Equal(t, []int64{801, 802, 803}, up.providerHits())
			} else {
				require.Equal(t, 502, rec.Code)
				require.Equal(t, "30", rec.Header().Get("Retry-After"))
				require.Equal(t, []int64{802}, up.providerHits())
			}
		})
	}
}
