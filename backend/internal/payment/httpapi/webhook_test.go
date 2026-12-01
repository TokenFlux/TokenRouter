package httpapi

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/payment"
)

// webhook_test.go checks unsigned merchant-order hint extraction and
// provider-specific acknowledgement responses in webhook.go. Candidate loops
// verify Infini callbacks in order and reply with HTTP 200 {"status":"ok"} even
// when a verified account event yields a nil order notification.

// webhookCandidateStub implements payment.Provider for testing candidate
// verification loops and acknowledgement bodies without persistence.
type webhookCandidateStub struct {
	payment.Provider                              // unused provider methods
	key              string                       // reported provider key
	notification     *payment.PaymentNotification // returned verified notification
	err              error                        // returned verification error
}

// ProviderKey returns the configured candidate provider key.
func (s *webhookCandidateStub) ProviderKey() string { return s.key }

// VerifyNotification returns the configured notification or verification error.
func (s *webhookCandidateStub) VerifyNotification(_ context.Context, _ string, _ map[string]string) (*payment.PaymentNotification, error) {
	return s.notification, s.err
}

// TestWebhookInfiniHintAndAcknowledgement checks Infini client_reference hint
// extraction, multi-candidate fallback verification, and JSON ok responses.
// Malformed payloads yield empty hints while accepted callbacks return HTTP 200
// with {"status":"ok"}.
func TestWebhookInfiniHintAndAcknowledgement(t *testing.T) {
	gin.SetMode(gin.TestMode)

	raw := `{"event":"order.completed","order_id":"ord_1","client_reference":" tr_20261201INF0001 "}`
	require.Equal(t, "tr_20261201INF0001", WebhookExtractOutTradeNo(raw, payment.TypeInfini))
	require.Empty(t, WebhookExtractOutTradeNo("{not-json", payment.TypeInfini))

	resolvedKey, notif, err := WebhookVerifyNotificationWithProviders(
		context.Background(),
		[]payment.Provider{
			&webhookCandidateStub{key: payment.TypeInfini, err: fmt.Errorf("signature mismatch")},
			&webhookCandidateStub{key: payment.TypeInfini, notification: nil, err: nil},
		},
		raw,
		map[string]string{"x-webhook-signature": "abcd"},
	)
	require.NoError(t, err)
	require.Equal(t, payment.TypeInfini, resolvedKey)
	require.Nil(t, notif)

	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodPost, "/api/v1/payment/webhook/infini", strings.NewReader(raw))
	WebhookWriteSuccessResponse(ctx, payment.TypeInfini)

	require.Equal(t, http.StatusOK, recorder.Code)
	require.JSONEq(t, `{"status":"ok"}`, recorder.Body.String())
}
