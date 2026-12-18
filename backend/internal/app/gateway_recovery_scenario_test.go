package app

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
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
