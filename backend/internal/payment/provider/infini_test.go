package provider

import (
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/payment"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
)

// infini_test.go verifies Infini Acquiring v2 credential validation, canonical
// Ed25519 request signing, transient creation retries, overpayment-tolerant
// status queries, and HMAC-SHA256 webhook handling against local TLS servers.
// Synthetic OAuth buyer addresses, late-completed partial payments, and
// non-order account callbacks remain covered across adapter entry points.

// infiniTestKeyID is a valid 32-character Base58 identifier used across unit fixtures.
const infiniTestKeyID = "123456789ABCDEFGHJKLMNPQRSTUVWXY"

// infiniRewriteTransport routes requests targeting Infini's sandbox host to an
// in-process TLS test server while preserving the original Host and RequestURI
// signed by the adapter.
type infiniRewriteTransport struct {
	target *url.URL          // local httptest TLS server URL
	base   http.RoundTripper // TLS client transport trusting the test server
}

// RoundTrip rewrites the network dial target to the local TLS server while
// keeping the request URI intact. Server-side handlers verify the exact signed
// path and query sent by the adapter.
func (rt *infiniRewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	cloned := req.Clone(req.Context())
	cloned.URL.Scheme = rt.target.Scheme
	cloned.URL.Host = rt.target.Host
	return rt.base.RoundTrip(cloned)
}

// generateInfiniTestKeyPair creates an Ed25519 public key and unencrypted
// PKCS#8 PEM private key for signing and verifying test requests. Any key
// generation or marshaling error fails the owning test immediately.
func generateInfiniTestKeyPair(t *testing.T) (ed25519.PublicKey, string) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	require.NoError(t, err)
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	return pub, string(pemBytes)
}

// verifyReceivedInfiniSignature checks every Infini OpenAPI v2 header and
// verifies the canonical seven-line Ed25519 signature sent by the adapter. It
// returns the received X-API-Nonce value so retry tests can assert nonce rotation.
func verifyReceivedInfiniSignature(t *testing.T, r *http.Request, body []byte, pub ed25519.PublicKey, expectedTimestamp string) string {
	t.Helper()
	require.Equal(t, infiniTestKeyID, r.Header.Get("X-API-Key-ID"))
	require.Equal(t, expectedTimestamp, r.Header.Get("X-API-Timestamp"))
	nonce := r.Header.Get("X-API-Nonce")
	require.NotEmpty(t, nonce)

	sum := sha256.Sum256(body)
	expectedDigest := "SHA-256=" + base64.StdEncoding.EncodeToString(sum[:])
	require.Equal(t, expectedDigest, r.Header.Get("Digest"))

	auth := r.Header.Get("Authorization")
	require.True(t, strings.HasPrefix(auth, `Ed25519 signature="`))
	require.True(t, strings.HasSuffix(auth, `"`))
	sigB64 := strings.TrimSuffix(strings.TrimPrefix(auth, `Ed25519 signature="`), `"`)
	sigBytes, err := base64.StdEncoding.DecodeString(sigB64)
	require.NoError(t, err)

	canonical := strings.Join([]string{
		"INFINI-OPENAPI-V2",
		infiniTestKeyID,
		r.Method,
		r.URL.RequestURI(),
		expectedTimestamp,
		nonce,
		expectedDigest,
	}, "\n") + "\n"
	require.True(t, ed25519.Verify(pub, []byte(canonical), sigBytes), "canonical signature verification failed")
	return nonce
}

// signInfiniWebhook computes lowercase hex HMAC-SHA256 headers for a test
// webhook delivery at the supplied Unix timestamp.
func signInfiniWebhook(secret, timestamp, eventID, rawBody string) map[string]string {
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(timestamp + "." + eventID + "." + rawBody))
	return map[string]string{
		"x-webhook-signature": hex.EncodeToString(mac.Sum(nil)),
		"x-webhook-timestamp": timestamp,
		"x-webhook-event-id":  eventID,
	}
}

// TestNewInfiniValidation checks origin allowlisting, Base58 keyId syntax,
// PKCS#8 Ed25519 key parsing, supported fiat currencies, and factory dispatch.
// Malformed credentials, non-Ed25519 keys, or unsupported currencies fail
// construction before an instance can serve traffic.
func TestNewInfiniValidation(t *testing.T) {
	_, edPEM := generateInfiniTestKeyPair(t)
	baseCfg := func() map[string]string {
		return map[string]string{
			"keyId":         infiniTestKeyID,
			"privateKey":    edPEM,
			"webhookSecret": "whsec_test_123",
		}
	}

	prov, err := CreateProvider(payment.TypeInfini, "9", baseCfg())
	require.NoError(t, err)
	infiniProv, ok := prov.(*Infini)
	require.True(t, ok)
	require.Equal(t, "Infini", infiniProv.Name())
	require.Equal(t, payment.TypeInfini, infiniProv.ProviderKey())
	require.Equal(t, []payment.PaymentType{payment.TypeInfini}, infiniProv.SupportedTypes())
	require.Equal(t, "https://openapi.infini.money", infiniProv.baseURL)
	require.Equal(t, "USD", infiniProv.currency)
	require.True(t, infiniProv.acceptLatePayment)
	require.Equal(t, map[string]string{"key_id": infiniTestKeyID, "currency": "USD"}, infiniProv.MerchantIdentityMetadata())

	for _, currency := range []string{"USD", "EUR", "GBP", "CAD", "SGD", "AUD", "HKD", "JPY", "KRW"} {
		cfg := baseCfg()
		cfg["apiBase"] = "https://openapi-sandbox.infini.money/"
		cfg["currency"] = currency
		cfg["payMethods"] = "2,1,6"
		cfg["acceptLatePayment"] = "false"
		instance, createErr := NewInfini("10", cfg)
		require.NoError(t, createErr)
		require.Equal(t, "https://openapi-sandbox.infini.money", instance.baseURL)
		require.Equal(t, currency, instance.currency)
		require.Equal(t, []int{1, 2, 6}, instance.payMethods)
		require.False(t, instance.acceptLatePayment)
	}

	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	rsaDER, err := x509.MarshalPKCS8PrivateKey(rsaKey)
	require.NoError(t, err)
	rsaPEM := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: rsaDER}))

	invalidCases := []struct {
		name   string                      // validation failure case label
		mutate func(cfg map[string]string) // config mutation triggering rejection
	}{
		{"evil_host", func(cfg map[string]string) { cfg["apiBase"] = "https://evil.example.com" }},
		{"http_scheme", func(cfg map[string]string) { cfg["apiBase"] = "http://openapi.infini.money" }},
		{"non_empty_path", func(cfg map[string]string) { cfg["apiBase"] = "https://openapi.infini.money/v2" }},
		{"bad_base58_char", func(cfg map[string]string) { cfg["keyId"] = "023456789ABCDEFGHJKLMNPQRSTUVWXY" }},
		{"short_key_id", func(cfg map[string]string) { cfg["keyId"] = "12345" }},
		{"rsa_private_key", func(cfg map[string]string) { cfg["privateKey"] = rsaPEM }},
		{"trailing_pem_data", func(cfg map[string]string) { cfg["privateKey"] = edPEM + "\nextra" }},
		{"missing_webhook_secret", func(cfg map[string]string) { cfg["webhookSecret"] = "  " }},
		{"unsupported_cny", func(cfg map[string]string) { cfg["currency"] = "CNY" }},
		{"invalid_pay_method", func(cfg map[string]string) { cfg["payMethods"] = "1,9" }},
		{"invalid_late_flag", func(cfg map[string]string) { cfg["acceptLatePayment"] = "1" }},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := baseCfg()
			tc.mutate(cfg)
			_, createErr := NewInfini("11", cfg)
			require.Error(t, createErr)
		})
	}
}

// TestInfiniCreatePaymentAndRetry verifies signed order creation, single 5xx
// retry with a stable request_id and fresh nonce, and buyer email sanitization.
// Definite pre-creation rejections fail fast while ambiguous upstream responses
// return CodePaymentCreateUnconfirmed.
func TestInfiniCreatePaymentAndRetry(t *testing.T) {
	pub, edPEM := generateInfiniTestKeyPair(t)
	fixedNow := time.Unix(1760000000, 0).UTC()

	var attempts atomic.Int32
	var firstReqID, firstNonce string

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodPost, r.Method)
		require.Equal(t, "/v2/acquiring/order", r.URL.RequestURI())
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		nonce := verifyReceivedInfiniSignature(t, r, body, pub, "1760000000")

		var parsed infiniCreateOrderRequest
		require.NoError(t, json.Unmarshal(body, &parsed))
		require.Equal(t, "25.00", parsed.Amount)
		require.Equal(t, "USD", parsed.Currency)
		require.Equal(t, "tr_20261201ABCD1234", parsed.ClientReference)
		require.Equal(t, int64(60), parsed.ExpiresIn)
		require.Equal(t, []int{1, 2}, parsed.PayMethods)
		require.Equal(t, "TokenRouter Store", parsed.MerchantAlias)
		require.Equal(t, "buyer@example.com", parsed.Email)
		require.Equal(t, "https://app.example.com/payment/result?order_id=5", parsed.SuccessURL)
		require.Equal(t, "https://app.example.com/payment/result?order_id=5", parsed.FailureURL)

		call := attempts.Add(1)
		if call == 1 {
			firstReqID = parsed.RequestID
			firstNonce = nonce
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"code":502,"message":"bad gateway"}`))
			return
		}
		require.Equal(t, firstReqID, parsed.RequestID)
		require.NotEqual(t, firstNonce, nonce)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"message":"ok","data":{"order_id":"ord_live_123","request_id":"` + parsed.RequestID + `","checkout_url":"https://checkout.infini.money/pay/ord_live_123","client_reference":"tr_20261201ABCD1234","token":"tok_1"}}`))
	}))
	defer srv.Close()

	targetURL, err := url.Parse(srv.URL)
	require.NoError(t, err)

	adapter, err := NewInfini("15", map[string]string{
		"apiBase":       "https://openapi-sandbox.infini.money",
		"keyId":         infiniTestKeyID,
		"privateKey":    edPEM,
		"webhookSecret": "whsec_1",
		"currency":      "USD",
		"payMethods":    "2,1",
		"merchantAlias": "TokenRouter Store",
	})
	require.NoError(t, err)
	adapter.now = func() time.Time { return fixedNow }
	adapter.httpClient = &http.Client{
		Transport: &infiniRewriteTransport{target: targetURL, base: srv.Client().Transport},
	}

	longResumeToken := strings.Repeat("a", 240) + "." + strings.Repeat("b", 43)
	resp, err := adapter.CreatePayment(context.Background(), payment.CreatePaymentRequest{
		OrderID:   "tr_20261201ABCD1234",
		Amount:    "25.00",
		Subject:   "Recharge\n25 USD",
		ReturnURL: "https://app.example.com/payment/result?order_id=5&out_trade_no=tr_20261201ABCD1234&resume_token=" + longResumeToken + "&status=success",
		ExpiresAt: fixedNow.Add(15 * time.Second),
		UserEmail: "buyer@example.com",
	})
	require.NoError(t, err)
	require.Equal(t, int32(2), attempts.Load())
	require.Equal(t, "ord_live_123", resp.TradeNo)
	require.Equal(t, "https://checkout.infini.money/pay/ord_live_123", resp.PayURL)
	require.Equal(t, "USD", resp.Currency)

	require.Equal(t, "buyer@example.com", sanitizeInfiniBuyerEmail("  buyer@example.com "))
	require.Empty(t, sanitizeInfiniBuyerEmail("linuxdo-123@linuxdo-connect.invalid"))
	require.Empty(t, sanitizeInfiniBuyerEmail("wechat-1@wechat-connect.invalid"))
	require.Empty(t, sanitizeInfiniBuyerEmail("dev@test.local"))
	require.Empty(t, sanitizeInfiniBuyerEmail("Buyer <buyer@example.com>"))
	require.Empty(t, sanitizeInfiniBuyerEmail("not-an-email"))

	// Each subcase simulates one upstream HTTP status and JSON body to verify
	// definite pre-creation rejections against unconfirmed fallback preservation.
	t.Run("definite_rejection_vs_unconfirmed", func(t *testing.T) {
		cases := []struct {
			name        string // upstream error scenario
			status      int    // HTTP status returned by server
			body        string // JSON payload returned by server
			unconfirmed bool   // whether CodePaymentCreateUnconfirmed is expected
		}{
			{"http_401", http.StatusUnauthorized, `{"code":40101,"message":"invalid signature"}`, false},
			{"http_200_validation_code", http.StatusOK, `{"code":40002,"message":"invalid currency"}`, false},
			{"http_409_conflict_uncertain", http.StatusConflict, `{"code":40900,"message":"duplicate request"}`, true},
			{"http_503_unavailable", http.StatusServiceUnavailable, `{"code":503,"message":"unavailable"}`, true},
			{"http_200_insecure_url", http.StatusOK, `{"code":0,"data":{"order_id":"ord_2","checkout_url":"http://checkout.infini.money/pay"}}`, true},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				errSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
				}))
				defer errSrv.Close()
				errTarget, parseErr := url.Parse(errSrv.URL)
				require.NoError(t, parseErr)
				adapter.httpClient = &http.Client{
					Transport: &infiniRewriteTransport{target: errTarget, base: errSrv.Client().Transport},
				}

				_, createErr := adapter.CreatePayment(context.Background(), payment.CreatePaymentRequest{
					OrderID:   "tr_20261201ABCD5678",
					Amount:    "10.00",
					Subject:   "Test",
					ReturnURL: "http://localhost:5173/payment/result",
				})
				require.Error(t, createErr)
				if tc.unconfirmed {
					require.Equal(t, payment.CodePaymentCreateUnconfirmed, apperror.Reason(createErr))
				} else {
					require.Empty(t, apperror.Reason(createErr))
				}
			})
		}
	})
}

// TestInfiniQueryOrderStatusesAndOverpayment verifies signed GET queries,
// missing-order classification, minor overpayment clamping, and underpayment
// rejection. Expired and topped-up partial_paid orders recover only when
// acceptLatePayment is enabled and confirmed funds cover the billed amount.
func TestInfiniQueryOrderStatusesAndOverpayment(t *testing.T) {
	pub, edPEM := generateInfiniTestKeyPair(t)
	fixedNow := time.Unix(1760000100, 0).UTC()

	var responseStatus int
	var responseBody string

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, http.MethodGet, r.Method)
		body, err := io.ReadAll(r.Body)
		require.NoError(t, err)
		require.Empty(t, body)
		verifyReceivedInfiniSignature(t, r, nil, pub, "1760000100")
		w.WriteHeader(responseStatus)
		_, _ = w.Write([]byte(responseBody))
	}))
	defer srv.Close()

	targetURL, err := url.Parse(srv.URL)
	require.NoError(t, err)

	newTestAdapter := func(acceptLate string) *Infini {
		inst, createErr := NewInfini("20", map[string]string{
			"apiBase":           "https://openapi-sandbox.infini.money",
			"keyId":             infiniTestKeyID,
			"privateKey":        edPEM,
			"webhookSecret":     "whsec_query",
			"currency":          "USD",
			"acceptLatePayment": acceptLate,
		})
		require.NoError(t, createErr)
		inst.now = func() time.Time { return fixedNow }
		inst.httpClient = &http.Client{
			Transport: &infiniRewriteTransport{target: targetURL, base: srv.Client().Transport},
		}
		return inst
	}

	adapter := newTestAdapter("true")

	_, err = adapter.QueryOrder(context.Background(), "tr_20261201ABCD1234")
	require.Error(t, err)
	require.NotErrorIs(t, err, payment.ErrProviderOrderNotFound)

	responseStatus = http.StatusNotFound
	responseBody = `{"code":404,"message":"not found"}`
	_, err = adapter.QueryOrder(context.Background(), "ord_missing_1")
	require.ErrorIs(t, err, payment.ErrProviderOrderNotFound)

	responseStatus = http.StatusOK
	responseBody = `{"code":40401,"message":"order does not exist"}`
	_, err = adapter.QueryOrder(context.Background(), "ord_missing_2")
	require.ErrorIs(t, err, payment.ErrProviderOrderNotFound)

	responseStatus = http.StatusOK
	responseBody = `{"code":0,"data":{"order_id":"ord_overpaid","status":"paid","order_amount":"20.00","order_currency":"USD","amount_confirmed":"20.42"}}`
	queried, err := adapter.QueryOrder(context.Background(), "ord_overpaid")
	require.NoError(t, err)
	require.Equal(t, payment.ProviderStatusPaid, queried.Status)
	require.InDelta(t, 20.0, queried.Amount, 1e-9)
	require.Equal(t, map[string]string{"key_id": infiniTestKeyID, "currency": "USD"}, queried.Metadata)

	responseBody = `{"code":0,"data":{"order_id":"ord_underpaid","amount":"20.00","currency":"USD","status":"paid","amount_confirmed":"19.50"}}`
	_, err = adapter.QueryOrder(context.Background(), "ord_underpaid")
	require.Error(t, err)

	responseBody = `{"code":0,"data":{"order_id":"ord_missing_ccy","amount":"20.00","currency":"","status":"paid","amount_confirmed":"20.00"}}`
	_, err = adapter.QueryOrder(context.Background(), "ord_missing_ccy")
	require.ErrorContains(t, err, "infini currency is missing")

	responseBody = `{"code":0,"data":{"order_id":"ord_late","status":"expired","order_amount":"30.00","order_currency":"USD","amount_confirmed":"30.00"}}`
	lateEnabled, err := adapter.QueryOrder(context.Background(), "ord_late")
	require.NoError(t, err)
	require.Equal(t, payment.ProviderStatusPaid, lateEnabled.Status)
	require.InDelta(t, 30.0, lateEnabled.Amount, 1e-9)

	strictAdapter := newTestAdapter("false")
	lateDisabled, err := strictAdapter.QueryOrder(context.Background(), "ord_late")
	require.NoError(t, err)
	require.Equal(t, payment.ProviderStatusFailed, lateDisabled.Status)

	responseBody = `{"code":0,"data":{"order_id":"ord_partial_topup","status":"partial_paid","order_amount":"30.00","order_currency":"USD","amount_confirmed":"30.15"}}`
	partialRecovered, err := adapter.QueryOrder(context.Background(), "ord_partial_topup")
	require.NoError(t, err)
	require.Equal(t, payment.ProviderStatusPaid, partialRecovered.Status)
	require.InDelta(t, 30.0, partialRecovered.Amount, 1e-9)

	partialDisabled, err := strictAdapter.QueryOrder(context.Background(), "ord_partial_topup")
	require.NoError(t, err)
	require.Equal(t, payment.ProviderStatusFailed, partialDisabled.Status)

	responseBody = `{"code":0,"data":{"order_id":"ord_partial_short","status":"partial_paid","order_amount":"30.00","order_currency":"USD","amount_confirmed":"12.00"}}`
	partialShort, err := adapter.QueryOrder(context.Background(), "ord_partial_short")
	require.NoError(t, err)
	require.Equal(t, payment.ProviderStatusFailed, partialShort.Status)

	responseBody = `{"code":0,"data":{"order_id":"ord_proc","status":"processing","order_amount":"15.00","order_currency":"USD","amount_confirmed":""}}`
	procResp, err := adapter.QueryOrder(context.Background(), "ord_proc")
	require.NoError(t, err)
	require.Equal(t, payment.ProviderStatusProcessing, procResp.Status)

	responseBody = `{"code":0,"data":{"order_id":"ord_pend","status":"pending","order_amount":"15.00","order_currency":"USD","amount_confirmed":null}}`
	pendResp, err := adapter.QueryOrder(context.Background(), "ord_pend")
	require.NoError(t, err)
	require.Equal(t, payment.ProviderStatusPending, pendResp.Status)
}

// TestInfiniVerifyNotificationAndRefund verifies HMAC-SHA256 webhook signatures,
// five-minute replay bounds, order completion, and late-payment recovery rules.
// Non-order account events acknowledge cleanly while programmatic refunds return
// REFUND_UNSUPPORTED.
func TestInfiniVerifyNotificationAndRefund(t *testing.T) {
	_, edPEM := generateInfiniTestKeyPair(t)
	fixedNow := time.Unix(1760000500, 0).UTC()
	secret := "whsec_infini_verify"

	newWebhookAdapter := func(acceptLate string) *Infini {
		inst, err := NewInfini("25", map[string]string{
			"keyId":             infiniTestKeyID,
			"privateKey":        edPEM,
			"webhookSecret":     secret,
			"currency":          "USD",
			"acceptLatePayment": acceptLate,
		})
		require.NoError(t, err)
		inst.now = func() time.Time { return fixedNow }
		return inst
	}

	adapter := newWebhookAdapter("true")
	ts := strconv.FormatInt(fixedNow.Unix(), 10)

	completedBody := `{"event":"order.completed","order_id":"ord_wh_1","client_reference":"tr_20261201WH0001","amount":"50.00","currency":"USD","status":"paid","amount_confirmed":"50.15"}`
	notif, err := adapter.VerifyNotification(context.Background(), completedBody, signInfiniWebhook(secret, ts, "evt_1", completedBody))
	require.NoError(t, err)
	require.NotNil(t, notif)
	require.Equal(t, "ord_wh_1", notif.TradeNo)
	require.Equal(t, "tr_20261201WH0001", notif.OrderID)
	require.InDelta(t, 50.0, notif.Amount, 1e-9)
	require.Equal(t, payment.NotificationStatusSuccess, notif.Status)
	require.Equal(t, map[string]string{"key_id": infiniTestKeyID, "currency": "USD"}, notif.Metadata)

	staleTS := strconv.FormatInt(fixedNow.Add(-6*time.Minute).Unix(), 10)
	_, err = adapter.VerifyNotification(context.Background(), completedBody, signInfiniWebhook(secret, staleTS, "evt_stale", completedBody))
	require.ErrorContains(t, err, "tolerance")

	_, err = adapter.VerifyNotification(context.Background(), completedBody, signInfiniWebhook("wrong_secret", ts, "evt_bad", completedBody))
	require.ErrorContains(t, err, "mismatch")

	lateBody := `{"event":"order.late_payment","order_id":"ord_wh_2","client_reference":"tr_20261201WH0002","amount":"40.00","currency":"USD","status":"expired","amount_confirmed":"40.00"}`
	lateAccepted, err := adapter.VerifyNotification(context.Background(), lateBody, signInfiniWebhook(secret, ts, "evt_late_ok", lateBody))
	require.NoError(t, err)
	require.NotNil(t, lateAccepted)
	require.Equal(t, payment.NotificationStatusSuccess, lateAccepted.Status)
	require.InDelta(t, 40.0, lateAccepted.Amount, 1e-9)

	strictAdapter := newWebhookAdapter("false")
	lateIgnored, err := strictAdapter.VerifyNotification(context.Background(), lateBody, signInfiniWebhook(secret, ts, "evt_late_off", lateBody))
	require.NoError(t, err)
	require.Nil(t, lateIgnored)

	underpaidLateBody := `{"event":"order.late_payment","order_id":"ord_wh_3","client_reference":"tr_20261201WH0003","amount":"40.00","currency":"USD","status":"expired","amount_confirmed":"12.00"}`
	underpaidIgnored, err := adapter.VerifyNotification(context.Background(), underpaidLateBody, signInfiniWebhook(secret, ts, "evt_late_short", underpaidLateBody))
	require.NoError(t, err)
	require.Nil(t, underpaidIgnored)

	processingBody := `{"event":"order.processing","order_id":"ord_wh_4","client_reference":"tr_20261201WH0004","amount":"20.00","currency":"USD","status":"processing","amount_confirming":"20.00"}`
	procNotif, err := adapter.VerifyNotification(context.Background(), processingBody, signInfiniWebhook(secret, ts, "evt_proc", processingBody))
	require.NoError(t, err)
	require.NotNil(t, procNotif)
	require.Equal(t, payment.ProviderStatusProcessing, procNotif.Status)

	for _, ignoredEvent := range []string{"order.created", "order.expired", "auto_refund.completed", "card.transaction"} {
		body := `{"event":"` + ignoredEvent + `","order_id":"ord_wh_x"}`
		ignored, verifyErr := adapter.VerifyNotification(context.Background(), body, signInfiniWebhook(secret, ts, "evt_"+ignoredEvent, body))
		require.NoError(t, verifyErr)
		require.Nil(t, ignored)
	}

	for _, externalEvent := range []string{"order.processing", "order.completed", "order.late_payment"} {
		body := `{"event":"` + externalEvent + `","order_id":"ord_console_link","client_reference":"","amount":"25.00","currency":"USD","status":"paid","amount_confirmed":"25.00"}`
		ignored, verifyErr := adapter.VerifyNotification(context.Background(), body, signInfiniWebhook(secret, ts, "evt_ext_"+externalEvent, body))
		require.NoError(t, verifyErr)
		require.Nil(t, ignored)
	}

	badRefBody := `{"event":"order.completed","order_id":"ord_wh_bad","client_reference":"tr_bad/ref","amount":"25.00","currency":"USD","status":"paid","amount_confirmed":"25.00"}`
	_, err = adapter.VerifyNotification(context.Background(), badRefBody, signInfiniWebhook(secret, ts, "evt_bad_ref", badRefBody))
	require.ErrorContains(t, err, "client_reference is invalid")

	_, err = adapter.Refund(context.Background(), payment.RefundRequest{TradeNo: "ord_wh_1", Amount: "50.00"})
	require.Equal(t, "REFUND_UNSUPPORTED", apperror.Reason(err))
}

// TestNormalizeInfiniReturnURL checks that Infini success_url and failure_url
// normalization respects Binance Pay's 256-byte limit and single-parameter
// restriction across resume-token, fallback, boundary, and rejected URLs.
// Oversized or non-HTTPS URLs degrade cleanly without leaving multi-parameter
// queries that trigger Binance Pay error 400101.
func TestNormalizeInfiniReturnURL(t *testing.T) {
	longResumeToken := strings.Repeat("r", 235) + "." + strings.Repeat("s", 43)
	basePrefix := "https://app.example.com/payment/result"
	exactFitPath := "/p/" + strings.Repeat("x", infiniMaxReturnURLLength-len("https://app.example.com/p/")-len("?order_id=42"))
	exactFitBase := "https://app.example.com" + exactFitPath
	overByOneBase := exactFitBase + "y"
	tooLongBase := "https://app.example.com/" + strings.Repeat("z", infiniMaxReturnURLLength)

	cases := []struct {
		name string // return URL normalization scenario
		raw  string // raw return URL from checkout orchestration
		want string // expected Binance-Pay-safe redirect URL
	}{
		{
			name: "prefers_order_id_and_drops_resume_token_and_status",
			raw:  basePrefix + "?order_id=12841&out_trade_no=tr_20261208Q8qntOLp&resume_token=" + longResumeToken + "&status=success",
			want: basePrefix + "?order_id=12841",
		},
		{
			name: "falls_back_to_out_trade_no_without_order_id",
			raw:  basePrefix + "?out_trade_no=tr_20261208Q8qntOLp&resume_token=" + longResumeToken + "&status=success",
			want: basePrefix + "?out_trade_no=tr_20261208Q8qntOLp",
		},
		{
			name: "strips_unrecognized_query_params_to_bare_url",
			raw:  basePrefix + "?status=success&foo=bar",
			want: basePrefix,
		},
		{
			name: "keeps_query_at_exact_256_byte_limit",
			raw:  exactFitBase + "?order_id=42&status=success",
			want: exactFitBase + "?order_id=42",
		},
		{
			name: "falls_back_to_bare_url_when_query_exceeds_256_bytes",
			raw:  overByOneBase + "?order_id=42&status=success",
			want: overByOneBase,
		},
		{
			name: "omits_url_when_bare_base_exceeds_256_bytes",
			raw:  tooLongBase + "?order_id=42",
			want: "",
		},
		{
			name: "omits_non_https_and_malformed_urls",
			raw:  "http://localhost:5173/payment/result?order_id=42",
			want: "",
		},
		{
			name: "omits_userinfo_url",
			raw:  "https://user:pass@app.example.com/payment/result?order_id=42",
			want: "",
		},
		{
			name: "omits_fragment_url",
			raw:  basePrefix + "?order_id=42#done",
			want: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := normalizeInfiniReturnURL(tc.raw)
			require.Equal(t, tc.want, got)
			require.LessOrEqual(t, len(got), infiniMaxReturnURLLength)
			require.NotContains(t, got, "&")
		})
	}
}
