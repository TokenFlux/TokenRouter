package provider

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/TokenFlux/TokenRouter/internal/payment"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
)

// infini.go implements Infini Acquiring v2 hosted checkout creation, order
// status queries, and HMAC-SHA256 webhook verification. Outbound requests sign
// canonical seven-line payloads with merchant Ed25519 PKCS#8 keys, while
// inbound callbacks verify timestamped raw JSON bodies before order lookup.
//
// Creation derives a deterministic UUID request identifier per order draft so
// one immediate retry after transport or 5xx failure reuses the same upstream
// idempotency key; unresolved creation returns PAYMENT_CREATE_UNCONFIRMED while
// definite pre-creation validation errors release the draft. Paid queries and
// webhooks verify confirmed decimal amounts at or above the order total and
// report the exact order amount for local tolerance checks, honoring each
// instance's acceptLatePayment policy on expired or topped-up partial_paid
// orders.

// Infini API origins, protocol headers, bounds, and event names govern Ed25519
// acquiring requests, webhook replay checks, and status classification.
const (
	infiniProdAPIBase          = "https://openapi.infini.money"         // production OpenAPI v2 origin
	infiniSandboxAPIBase       = "https://openapi-sandbox.infini.money" // sandbox OpenAPI v2 origin
	infiniOrderEndpointPath    = "/v2/acquiring/order"                  // acquiring order resource path
	infiniSignVersion          = "INFINI-OPENAPI-V2"                    // canonical Ed25519 signing prefix
	infiniKeyIDLength          = 32                                     // required Base58 API key identifier length
	infiniNonceSize            = 16                                     // random bytes per outbound request nonce
	infiniHTTPTimeout          = 15 * time.Second                       // single outbound HTTP attempt timeout
	infiniMaxResponseBytes     = 1 << 20                                // maximum upstream response payload bytes
	infiniWebhookTolerance     = 5 * time.Minute                        // maximum absolute webhook timestamp skew
	infiniDefaultExpiresInSecs = 1800                                   // fallback checkout lifetime in seconds
	infiniMinExpiresInSecs     = 60                                     // minimum upstream checkout lifetime in seconds
	infiniMaxOrderRefLength    = 64                                     // maximum accepted order reference length
	infiniMaxMerchantAliasLen  = 128                                    // maximum optional merchant alias length
	infiniMaxReturnURLLength   = 256                                    // maximum Binance Pay redirect URL length

	infiniEventOrderCreated     = "order.created"      // non-actionable order creation webhook
	infiniEventOrderCreateAlias = "order.create"       // compatibility order creation webhook alias
	infiniEventOrderProcessing  = "order.processing"   // buyer payment confirming webhook
	infiniEventOrderCompleted   = "order.completed"    // settled order completion webhook
	infiniEventOrderExpired     = "order.expired"      // unpaid order expiration webhook
	infiniEventOrderLatePayment = "order.late_payment" // post-expiry payment settlement webhook
)

// Compile-time interface assertions verify that Infini satisfies checkout and
// merchant-snapshot contracts expected by payment orchestration.
var (
	_ payment.Provider                 = (*Infini)(nil)
	_ payment.MerchantIdentityProvider = (*Infini)(nil)
)

// Infini implements hosted checkout and payment confirmation for one configured
// Infini merchant account.
type Infini struct {
	instanceID    string             // persisted provider instance identifier
	baseURL       string             // validated HTTPS OpenAPI origin
	keyID         string             // validated 32-character Base58 key identifier
	privateKey    ed25519.PrivateKey // parsed Ed25519 signing key
	webhookSecret string             // configured HMAC-SHA256 webhook secret
	currency      string             // normalized checkout fiat currency
	payMethods    []int              // optional restricted acquiring method codes
	merchantAlias string             // optional checkout merchant display alias
	// acceptLatePayment controls whether confirmed post-expiry or topped-up
	// partial_paid settlements recover orders during webhook handling and queries.
	acceptLatePayment bool
	// httpClient executes signed outbound requests; tests replace its transport
	// while nil falls back to a bounded default client.
	httpClient *http.Client
	// now supplies current wall time for request signing and webhook replay
	// windows; nil defaults to time.Now.
	now func() time.Time
}

// infiniFlexibleText decodes JSON strings, raw numeric tokens, and nulls into
// trimmed text without failing on empty string quantities.
type infiniFlexibleText string

// infiniEnvelope decodes the standard Infini OpenAPI v2 response wrapper while
// distinguishing absent business codes on flat mock payloads.
type infiniEnvelope struct {
	Code    *int            `json:"code"`    // optional upstream business status code
	Message string          `json:"message"` // upstream status summary text
	Detail  string          `json:"detail"`  // upstream diagnostic detail text
	Data    json.RawMessage `json:"data"`    // nested business response payload
}

// infiniCreateOrderRequest encodes the JSON body sent to POST /v2/acquiring/order.
type infiniCreateOrderRequest struct {
	RequestID       string `json:"request_id"`               // deterministic idempotency UUID
	Amount          string `json:"amount"`                   // formatted fiat order amount
	Currency        string `json:"currency"`                 // three-letter ISO currency code
	ClientReference string `json:"client_reference"`         // local merchant out_trade_no
	OrderDesc       string `json:"order_desc"`               // sanitized checkout description
	ExpiresIn       int64  `json:"expires_in"`               // checkout expiration window in seconds
	PayMethods      []int  `json:"pay_methods,omitempty"`    // optional allowed payment method codes
	MerchantAlias   string `json:"merchant_alias,omitempty"` // optional merchant display name
	Email           string `json:"email,omitempty"`          // optional buyer contact email
	SuccessURL      string `json:"success_url,omitempty"`    // optional HTTPS completion redirect URL
	FailureURL      string `json:"failure_url,omitempty"`    // optional HTTPS cancellation redirect URL
}

// infiniCreateOrderData decodes checkout session identifiers returned on order creation.
type infiniCreateOrderData struct {
	OrderID         string `json:"order_id"`         // upstream acquiring order identifier
	RequestID       string `json:"request_id"`       // echoed idempotency request UUID
	CheckoutURL     string `json:"checkout_url"`     // hosted HTTPS cashier destination
	ClientReference string `json:"client_reference"` // echoed merchant order reference
	Token           string `json:"token"`            // checkout session token text
}

// infiniQueryOrderData decodes upstream order status and both documented and
// protobuf-aliased amount and currency fields.
type infiniQueryOrderData struct {
	OrderID          string             `json:"order_id"`          // upstream acquiring order identifier
	ClientReference  string             `json:"client_reference"`  // merchant order reference text
	Status           string             `json:"status"`            // upstream order lifecycle state
	OrderAmount      infiniFlexibleText `json:"order_amount"`      // documented order fiat amount
	Amount           infiniFlexibleText `json:"amount"`            // protobuf-aliased order fiat amount
	OrderCurrency    string             `json:"order_currency"`    // documented order fiat currency
	Currency         string             `json:"currency"`          // protobuf-aliased order fiat currency
	AmountConfirmed  infiniFlexibleText `json:"amount_confirmed"`  // settled fiat amount confirmed upstream
	AmountConfirming infiniFlexibleText `json:"amount_confirming"` // in-flight fiat amount awaiting confirmation
	PaidAt           infiniFlexibleText `json:"paid_at"`           // optional payment completion timestamp
}

// infiniWebhookEvent decodes flat JSON webhook deliveries emitted by Infini Acquiring.
type infiniWebhookEvent struct {
	Event            string             `json:"event"`             // webhook event type identifier
	OrderID          string             `json:"order_id"`          // upstream acquiring order identifier
	ClientReference  string             `json:"client_reference"`  // merchant out_trade_no reference
	Amount           infiniFlexibleText `json:"amount"`            // order fiat amount text
	Currency         string             `json:"currency"`          // order fiat currency code
	Status           string             `json:"status"`            // reported order status label
	AmountConfirmed  infiniFlexibleText `json:"amount_confirmed"`  // confirmed paid amount text
	AmountConfirming infiniFlexibleText `json:"amount_confirming"` // confirming paid amount text
}

// NewInfini validates Infini merchant credentials and acquiring options,
// returning a ready adapter with a bounded HTTPS client. Blank apiBase selects
// the production OpenAPI origin, blank currency defaults to USD, and blank
// acceptLatePayment enables late-payment recovery by default.
func NewInfini(instanceID string, config map[string]string) (*Infini, error) {
	baseURL, err := normalizeInfiniAPIBase(config["apiBase"])
	if err != nil {
		return nil, err
	}
	keyID := strings.TrimSpace(config["keyId"])
	if !isValidInfiniKeyID(keyID) {
		return nil, fmt.Errorf("infini keyId must be a 32-character Base58 identifier")
	}
	privateKey, err := parseInfiniPrivateKey(config["privateKey"])
	if err != nil {
		return nil, err
	}
	webhookSecret := strings.TrimSpace(config["webhookSecret"])
	if webhookSecret == "" {
		return nil, fmt.Errorf("infini webhookSecret is required")
	}
	currency, err := normalizeInfiniCurrency(config["currency"])
	if err != nil {
		return nil, err
	}
	if err := payment.ConfigValidateInfiniOptions(config); err != nil {
		return nil, err
	}
	payMethods, err := payment.ParseInfiniPayMethods(config["payMethods"])
	if err != nil {
		return nil, err
	}
	merchantAlias := sanitizeInfiniText(config["merchantAlias"])
	if len([]rune(merchantAlias)) > infiniMaxMerchantAliasLen {
		return nil, fmt.Errorf("infini merchantAlias exceeds %d characters", infiniMaxMerchantAliasLen)
	}
	return &Infini{
		instanceID:        strings.TrimSpace(instanceID),
		baseURL:           baseURL,
		keyID:             keyID,
		privateKey:        privateKey,
		webhookSecret:     webhookSecret,
		currency:          currency,
		payMethods:        payMethods,
		merchantAlias:     merchantAlias,
		acceptLatePayment: config[payment.ConfigInfiniAcceptLatePayment] != "false",
		httpClient:        newInfiniHTTPClient(),
		now:               time.Now,
	}, nil
}

// Name returns the administrator-facing product name for Infini Hosted Checkout.
func (p *Infini) Name() string { return "Infini" }

// ProviderKey returns the canonical provider key registered for Infini instances.
func (p *Infini) ProviderKey() string { return payment.TypeInfini }

// SupportedTypes returns a fresh slice containing the standalone Infini method.
func (p *Infini) SupportedTypes() []payment.PaymentType {
	return []payment.PaymentType{payment.TypeInfini}
}

// MerchantIdentityMetadata returns a newly allocated map containing the
// configured Base58 key ID and currency for order snapshot cross-verification.
// A nil adapter returns nil so snapshot callers skip comparison safely.
func (p *Infini) MerchantIdentityMetadata() map[string]string {
	if p == nil {
		return nil
	}
	return map[string]string{
		"key_id":   p.keyID,
		"currency": p.currency,
	}
}

// CreatePayment submits a signed Hosted Checkout creation request to Infini
// Acquiring v2 and returns the upstream order_id and HTTPS checkout URL.
// Synthetic OAuth placeholder buyer emails are omitted, and HTTPS return URLs
// are reduced to at most one compact identifier parameter within Binance Pay's
// 256-byte limit (omitting non-HTTPS or oversized URLs) before marshaling.
//
// When the first attempt fails due to a transport error or HTTP 5xx while the
// caller context remains active, CreatePayment retries once with the same
// deterministic request_id and a fresh Ed25519 timestamp and nonce. Definite
// pre-creation authentication or validation rejections return ordinary errors so
// checkout marks the local draft failed; ambiguous responses return
// CodePaymentCreateUnconfirmed so signed webhooks can still recover the order.
func (p *Infini) CreatePayment(ctx context.Context, req payment.CreatePaymentRequest) (*payment.CreatePaymentResponse, error) {
	orderRef := strings.TrimSpace(req.OrderID)
	if !isSafeInfiniOrderRef(orderRef) {
		return nil, fmt.Errorf("infini checkout order reference is invalid")
	}
	amountText, err := validateInfiniRequestAmount(req.Amount, p.currency)
	if err != nil {
		return nil, err
	}

	expiresIn := int64(infiniDefaultExpiresInSecs)
	if !req.ExpiresAt.IsZero() {
		// Infini rejects checkout expirations shorter than 60 seconds, so clamp
		// near-deadline local drafts to the minimum accepted upstream window.
		expiresIn = max(int64(req.ExpiresAt.Sub(p.currentTime()).Seconds()), infiniMinExpiresInSecs)
	}

	subject := sanitizeInfiniText(req.Subject)
	if subject == "" {
		subject = "Order " + orderRef
	}

	returnURL := normalizeInfiniReturnURL(req.ReturnURL)
	createBody := infiniCreateOrderRequest{
		RequestID:       infiniCreateRequestID(p.instanceID, p.keyID, orderRef, amountText, p.currency),
		Amount:          amountText,
		Currency:        p.currency,
		ClientReference: orderRef,
		OrderDesc:       subject,
		ExpiresIn:       expiresIn,
		PayMethods:      p.payMethods,
		MerchantAlias:   p.merchantAlias,
		Email:           sanitizeInfiniBuyerEmail(req.UserEmail),
		SuccessURL:      returnURL,
		FailureURL:      returnURL,
	}
	rawReq, err := json.Marshal(createBody)
	if err != nil {
		return nil, fmt.Errorf("marshal infini create order request: %w", err)
	}

	statusCode, rawResp, reqErr := p.doSignedRequest(ctx, http.MethodPost, p.baseURL+infiniOrderEndpointPath, rawReq)
	// Retry once with the identical request_id when transport or upstream 5xx
	// leaves order creation uncertain and the caller has not cancelled.
	if (reqErr != nil || statusCode >= http.StatusInternalServerError) && ctx.Err() == nil {
		statusCode, rawResp, reqErr = p.doSignedRequest(ctx, http.MethodPost, p.baseURL+infiniOrderEndpointPath, rawReq)
	}
	if reqErr != nil {
		return nil, apperror.ServiceUnavailable(payment.CodePaymentCreateUnconfirmed, "Infini checkout creation could not be confirmed")
	}

	payload, rejected, unconfirmed := inspectInfiniCreateResponse(statusCode, rawResp)
	if rejected {
		return nil, fmt.Errorf("infini checkout request was rejected (HTTP %d)", statusCode)
	}
	if unconfirmed {
		return nil, apperror.ServiceUnavailable(payment.CodePaymentCreateUnconfirmed, "Infini checkout creation returned an unconfirmed response")
	}

	var created infiniCreateOrderData
	if err := json.Unmarshal(payload, &created); err != nil {
		return nil, apperror.ServiceUnavailable(payment.CodePaymentCreateUnconfirmed, "Infini checkout response could not be decoded")
	}
	upstreamOrderID := strings.TrimSpace(created.OrderID)
	if !isSafeInfiniOrderRef(upstreamOrderID) {
		return nil, apperror.ServiceUnavailable(payment.CodePaymentCreateUnconfirmed, "Infini checkout order_id is missing or invalid")
	}
	if echoedRef := strings.TrimSpace(created.ClientReference); echoedRef != "" && echoedRef != orderRef {
		return nil, apperror.ServiceUnavailable(payment.CodePaymentCreateUnconfirmed, "Infini checkout client_reference did not match")
	}
	checkoutURL, err := validateInfiniCheckoutURL(created.CheckoutURL)
	if err != nil {
		return nil, apperror.ServiceUnavailable(payment.CodePaymentCreateUnconfirmed, "Infini checkout_url is invalid")
	}
	return &payment.CreatePaymentResponse{
		TradeNo:  upstreamOrderID,
		PayURL:   checkoutURL,
		Currency: p.currency,
	}, nil
}

// QueryOrder queries GET /v2/acquiring/order by upstream order_id and maps
// Infini progress to local provider statuses. Local merchant numbers (tr_ or
// sub2_) are rejected because Infini indexes orders by its own order_id; HTTP
// 404 or not-found business codes return ErrProviderOrderNotFound.
//
// Paid observations and late-completed expired or partial_paid observations
// (when acceptLatePayment is enabled) require confirmed decimal funds at or
// above the upstream order amount and report the order amount so minor on-chain
// overpayments satisfy local fulfillment tolerance checks.
func (p *Infini) QueryOrder(ctx context.Context, tradeNo string) (*payment.QueryOrderResponse, error) {
	orderID := strings.TrimSpace(tradeNo)
	if !isSafeInfiniOrderRef(orderID) || strings.HasPrefix(orderID, "tr_") || strings.HasPrefix(orderID, "sub2_") {
		return nil, fmt.Errorf("infini query requires a valid upstream order_id")
	}

	endpoint := p.baseURL + infiniOrderEndpointPath + "?order_id=" + url.QueryEscape(orderID)
	statusCode, rawResp, err := p.doSignedRequest(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	if statusCode == http.StatusNotFound {
		return nil, payment.ErrProviderOrderNotFound
	}

	var env infiniEnvelope
	if err := json.Unmarshal(rawResp, &env); err != nil {
		return nil, fmt.Errorf("decode infini order query response (HTTP %d): %w", statusCode, err)
	}
	// Accept flat mock payloads when code is omitted on HTTP 2xx, while enforcing
	// explicit business status codes whenever the standard v2 envelope is present.
	payload := rawResp
	if env.Code != nil {
		if isInfiniNotFoundCode(*env.Code) {
			return nil, payment.ErrProviderOrderNotFound
		}
		if statusCode < http.StatusOK || statusCode >= http.StatusMultipleChoices || *env.Code != 0 {
			return nil, fmt.Errorf("infini order query failed (HTTP %d, code %d)", statusCode, *env.Code)
		}
		payload = env.Data
	} else if statusCode < http.StatusOK || statusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("infini order query failed (HTTP %d)", statusCode)
	}

	var data infiniQueryOrderData
	if err := json.Unmarshal(payload, &data); err != nil {
		return nil, fmt.Errorf("decode infini order query data: %w", err)
	}
	resolvedOrderID := firstNonEmptyInfiniText(data.OrderID, orderID)
	if resolvedOrderID != orderID {
		return nil, fmt.Errorf("infini order query returned mismatched order_id")
	}

	rawCurrency := firstNonEmptyInfiniText(data.OrderCurrency, data.Currency)
	rawAmount := firstNonEmptyInfiniText(string(data.OrderAmount), string(data.Amount))
	status := strings.ToLower(strings.TrimSpace(data.Status))

	switch status {
	case "paid":
		currency, normErr := parseRequiredInfiniCurrency(rawCurrency)
		if normErr != nil {
			return nil, fmt.Errorf("infini paid order missing valid currency: %w", normErr)
		}
		orderAmount, amtErr := resolveInfiniConfirmedOrderAmount(rawAmount, string(data.AmountConfirmed), currency)
		if amtErr != nil {
			return nil, amtErr
		}
		return &payment.QueryOrderResponse{
			TradeNo:  resolvedOrderID,
			Status:   payment.ProviderStatusPaid,
			Amount:   orderAmount,
			PaidAt:   string(data.PaidAt),
			Metadata: map[string]string{"key_id": p.keyID, "currency": currency},
		}, nil

	case "expired", "partial_paid":
		// Recover expired or topped-up partial_paid orders only when the instance
		// permits late payment and upstream confirmed funds cover the full order
		// amount; otherwise report failed so unpaid checkouts can close cleanly.
		if p.acceptLatePayment && strings.TrimSpace(rawCurrency) != "" {
			if currency, normErr := payment.NormalizePaymentCurrency(rawCurrency); normErr == nil {
				if orderAmount, amtErr := resolveInfiniConfirmedOrderAmount(rawAmount, string(data.AmountConfirmed), currency); amtErr == nil {
					return &payment.QueryOrderResponse{
						TradeNo:  resolvedOrderID,
						Status:   payment.ProviderStatusPaid,
						Amount:   orderAmount,
						PaidAt:   string(data.PaidAt),
						Metadata: map[string]string{"key_id": p.keyID, "currency": currency},
					}, nil
				}
			}
		}
		currency, normErr := resolveInfiniNonPaidCurrency(rawCurrency, p.currency)
		if normErr != nil {
			return nil, normErr
		}
		return &payment.QueryOrderResponse{
			TradeNo:  resolvedOrderID,
			Status:   payment.ProviderStatusFailed,
			Metadata: map[string]string{"key_id": p.keyID, "currency": currency},
		}, nil

	case "processing":
		currency, normErr := resolveInfiniNonPaidCurrency(rawCurrency, p.currency)
		if normErr != nil {
			return nil, normErr
		}
		return &payment.QueryOrderResponse{
			TradeNo:  resolvedOrderID,
			Status:   payment.ProviderStatusProcessing,
			Metadata: map[string]string{"key_id": p.keyID, "currency": currency},
		}, nil

	case "pending":
		currency, normErr := resolveInfiniNonPaidCurrency(rawCurrency, p.currency)
		if normErr != nil {
			return nil, normErr
		}
		return &payment.QueryOrderResponse{
			TradeNo:  resolvedOrderID,
			Status:   payment.ProviderStatusPending,
			Metadata: map[string]string{"key_id": p.keyID, "currency": currency},
		}, nil

	default:
		return nil, fmt.Errorf("infini order query returned unrecognized status %q", data.Status)
	}
}

// VerifyNotification authenticates an Infini webhook delivery using its
// X-Webhook-Timestamp, X-Webhook-Event-ID, and HMAC-SHA256 X-Webhook-Signature
// headers over the exact raw request body before interpreting order events.
//
// Timestamp skew beyond five minutes or invalid signatures return errors so
// HTTP handling responds with 400. Verified non-payment events, external
// console orders with an empty client_reference, underpaid late payments, and
// late payments when acceptLatePayment is disabled return nil notification with
// nil error so Infini receives HTTP 200 without granting entitlements.
// @project-doc docs/domains/payments_and_entitlements.md#infini_payments
func (p *Infini) VerifyNotification(_ context.Context, rawBody string, headers map[string]string) (*payment.PaymentNotification, error) {
	if err := verifyInfiniWebhookSignature(rawBody, headers, p.webhookSecret, p.currentTime()); err != nil {
		return nil, err
	}

	var event infiniWebhookEvent
	if err := json.Unmarshal([]byte(rawBody), &event); err != nil {
		return nil, fmt.Errorf("decode infini webhook payload: %w", err)
	}
	eventType := strings.TrimSpace(event.Event)
	if eventType == "" {
		return nil, fmt.Errorf("infini webhook event type is missing")
	}

	switch eventType {
	case infiniEventOrderCompleted:
		if !strings.EqualFold(strings.TrimSpace(event.Status), "paid") {
			return nil, fmt.Errorf("infini order.completed requires paid status, got %q", event.Status)
		}
		orderID, clientRef, externalOrder, err := extractInfiniWebhookOrderRefs(event)
		if err != nil || externalOrder {
			return nil, err
		}
		currency, err := parseRequiredInfiniCurrency(event.Currency)
		if err != nil {
			return nil, fmt.Errorf("infini webhook currency is invalid: %w", err)
		}
		orderAmount, err := resolveInfiniConfirmedOrderAmount(string(event.Amount), string(event.AmountConfirmed), currency)
		if err != nil {
			return nil, err
		}
		return &payment.PaymentNotification{
			TradeNo:  orderID,
			OrderID:  clientRef,
			Amount:   orderAmount,
			Status:   payment.NotificationStatusSuccess,
			RawData:  rawBody,
			Metadata: map[string]string{"key_id": p.keyID, "currency": currency},
		}, nil

	case infiniEventOrderLatePayment:
		orderID, clientRef, externalOrder, err := extractInfiniWebhookOrderRefs(event)
		if err != nil || externalOrder {
			return nil, err
		}
		currency, err := parseRequiredInfiniCurrency(event.Currency)
		if err != nil {
			return nil, fmt.Errorf("infini webhook currency is invalid: %w", err)
		}
		// Acknowledge late-payment webhooks with nil notification when recovery is
		// disabled so Infini stops retrying without crediting an auto-refunded order.
		if !p.acceptLatePayment {
			return nil, nil
		}
		orderDec, confirmedDec, err := parseInfiniOrderAndConfirmedDecimals(string(event.Amount), string(event.AmountConfirmed), currency)
		if err != nil {
			return nil, err
		}
		// Underpaid post-expiry transfers cannot fulfill the order; acknowledge the
		// verified event without mutating local payment state.
		if confirmedDec.LessThan(orderDec) {
			return nil, nil
		}
		return &payment.PaymentNotification{
			TradeNo:  orderID,
			OrderID:  clientRef,
			Amount:   orderDec.InexactFloat64(),
			Status:   payment.NotificationStatusSuccess,
			RawData:  rawBody,
			Metadata: map[string]string{"key_id": p.keyID, "currency": currency},
		}, nil

	case infiniEventOrderProcessing:
		orderID, clientRef, externalOrder, err := extractInfiniWebhookOrderRefs(event)
		if err != nil || externalOrder {
			return nil, err
		}
		currency, err := resolveInfiniNonPaidCurrency(event.Currency, p.currency)
		if err != nil {
			return nil, err
		}
		return &payment.PaymentNotification{
			TradeNo:  orderID,
			OrderID:  clientRef,
			Status:   payment.ProviderStatusProcessing,
			RawData:  rawBody,
			Metadata: map[string]string{"key_id": p.keyID, "currency": currency},
		}, nil

	case infiniEventOrderCreated, infiniEventOrderCreateAlias, infiniEventOrderExpired:
		return nil, nil

	default:
		// Other authenticated Infini account events (such as auto_refund, card, or
		// deposit notifications) share the merchant webhook endpoint and are
		// acknowledged without order mutations.
		return nil, nil
	}
}

// Refund rejects automated refund requests because Infini Acquiring v2 exposes
// no programmatic refund API.
func (p *Infini) Refund(_ context.Context, _ payment.RefundRequest) (*payment.RefundResponse, error) {
	return nil, apperror.BadRequest("REFUND_UNSUPPORTED", "infini automatic refunds are not supported")
}

// currentTime returns the injected clock instant or time.Now when unset.
func (p *Infini) currentTime() time.Time {
	if p != nil && p.now != nil {
		return p.now()
	}
	return time.Now()
}

// doSignedRequest signs, sends, and reads one bounded Infini HTTP request
// within the one-MiB response limit. A nil client uses the default timeout,
// and transport failures redact raw net/http errors while preserving caller
// context cancellation causes.
func (p *Infini) doSignedRequest(ctx context.Context, method, endpoint string, body []byte) (int, []byte, error) {
	var reader io.Reader
	if len(body) > 0 {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, reader)
	if err != nil {
		return 0, nil, fmt.Errorf("build infini %s request", method)
	}
	if err := p.signRequest(req, body); err != nil {
		return 0, nil, err
	}
	client := p.httpClient
	if client == nil {
		client = newInfiniHTTPClient()
	}
	resp, err := client.Do(req)
	if err != nil {
		// Redact underlying net/http error text while preserving context cancellation
		// causes for caller retry and shutdown decisions.
		if ctxErr := ctx.Err(); ctxErr != nil {
			return 0, nil, fmt.Errorf("infini %s request cancelled: %w", method, ctxErr)
		}
		return 0, nil, fmt.Errorf("infini %s transport request failed", method)
	}
	// Drain and close the response body within the one-MiB bound so underlying
	// TLS connections remain reusable across acquiring queries.
	defer func() { _ = resp.Body.Close() }()

	data, err := io.ReadAll(io.LimitReader(resp.Body, infiniMaxResponseBytes+1))
	if err != nil || len(data) > infiniMaxResponseBytes {
		return resp.StatusCode, nil, fmt.Errorf("read infini %s response body", method)
	}
	return resp.StatusCode, data, nil
}

// signRequest populates Infini OpenAPI v2 authentication headers and signs the
// canonical seven-line payload with the merchant's Ed25519 private key. Random
// nonce generation failure aborts before mutating request headers.
func (p *Infini) signRequest(req *http.Request, body []byte) error {
	sum := sha256.Sum256(body)
	digest := "SHA-256=" + base64.StdEncoding.EncodeToString(sum[:])

	var nonceBytes [infiniNonceSize]byte
	if _, err := rand.Read(nonceBytes[:]); err != nil {
		return fmt.Errorf("generate infini request nonce: %w", err)
	}
	nonce := base64.RawURLEncoding.EncodeToString(nonceBytes[:])
	timestamp := strconv.FormatInt(p.currentTime().Unix(), 10)

	canonical := strings.Join([]string{
		infiniSignVersion,
		p.keyID,
		strings.ToUpper(req.Method),
		req.URL.RequestURI(),
		timestamp,
		nonce,
		digest,
	}, "\n") + "\n"

	signature := base64.StdEncoding.EncodeToString(ed25519.Sign(p.privateKey, []byte(canonical)))
	req.Header.Set("X-API-Key-ID", p.keyID)
	req.Header.Set("X-API-Timestamp", timestamp)
	req.Header.Set("X-API-Nonce", nonce)
	req.Header.Set("Digest", digest)
	req.Header.Set("Authorization", fmt.Sprintf(`Ed25519 signature="%s"`, signature))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	return nil
}

// UnmarshalJSON decodes quoted JSON strings, raw numeric tokens, and null
// values into trimmed text. Empty inputs and JSON null produce an empty string
// so omitted upstream amounts do not fail envelope decoding.
func (t *infiniFlexibleText) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		*t = ""
		return nil
	}
	if trimmed[0] == '"' {
		var text string
		if err := json.Unmarshal(trimmed, &text); err != nil {
			return err
		}
		*t = infiniFlexibleText(strings.TrimSpace(text))
		return nil
	}
	*t = infiniFlexibleText(trimmed)
	return nil
}

// normalizeInfiniAPIBase validates the configured Infini OpenAPI HTTPS origin
// and strips trailing slashes. Blank input selects the production endpoint,
// while paths, query parameters, credentials, or unrecognized hosts return an error.
func normalizeInfiniAPIBase(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return infiniProdAPIBase, nil
	}
	parsed, err := url.Parse(strings.TrimRight(trimmed, "/"))
	if err != nil || parsed.Scheme != "https" || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", fmt.Errorf("infini apiBase must be a clean HTTPS origin URL")
	}
	if strings.TrimRight(parsed.Path, "/") != "" {
		return "", fmt.Errorf("infini apiBase must not include a URL path")
	}
	switch strings.ToLower(parsed.Host) {
	case "openapi.infini.money":
		return infiniProdAPIBase, nil
	case "openapi-sandbox.infini.money":
		return infiniSandboxAPIBase, nil
	default:
		return "", fmt.Errorf("infini apiBase host must be openapi.infini.money or openapi-sandbox.infini.money")
	}
}

// isValidInfiniKeyID reports whether raw is an exact 32-character Base58 API
// key identifier. Characters outside the Bitcoin Base58 alphabet, such as zero
// or capital O, return false.
func isValidInfiniKeyID(raw string) bool {
	if len(raw) != infiniKeyIDLength {
		return false
	}
	for i := range len(raw) {
		ch := raw[i]
		isDigit := ch >= '1' && ch <= '9'
		isUpper := (ch >= 'A' && ch <= 'H') || (ch >= 'J' && ch <= 'N') || (ch >= 'P' && ch <= 'Z')
		isLower := (ch >= 'a' && ch <= 'k') || (ch >= 'm' && ch <= 'z')
		if !isDigit && !isUpper && !isLower {
			return false
		}
	}
	return true
}

// parseInfiniPrivateKey decodes a single unencrypted PKCS#8 Ed25519 PRIVATE KEY
// PEM block for request signing. Blank input, PEM headers, trailing bytes, or
// non-Ed25519 key material return a descriptive error.
func parseInfiniPrivateKey(raw string) (ed25519.PrivateKey, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, fmt.Errorf("infini privateKey is required")
	}
	block, rest := pem.Decode([]byte(trimmed))
	if block == nil || strings.TrimSpace(string(rest)) != "" || block.Type != "PRIVATE KEY" || len(block.Headers) != 0 {
		return nil, fmt.Errorf("infini privateKey must be a single unencrypted PKCS#8 PRIVATE KEY PEM block")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("infini privateKey could not be parsed as PKCS#8")
	}
	edKey, ok := parsed.(ed25519.PrivateKey)
	if !ok || len(edKey) != ed25519.PrivateKeySize {
		return nil, fmt.Errorf("infini privateKey must be an Ed25519 private key")
	}
	return edKey, nil
}

// normalizeInfiniCurrency validates one of Infini's nine supported acquiring
// fiat currency codes. Blank input defaults to USD, while malformed or
// unsupported ISO codes return a configuration error.
func normalizeInfiniCurrency(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return payment.DefaultInfiniPaymentCurrency, nil
	}
	currency, err := payment.NormalizePaymentCurrency(raw)
	if err != nil {
		return "", fmt.Errorf("infini currency is invalid: %w", err)
	}
	switch currency {
	case "USD", "EUR", "GBP", "CAD", "SGD", "AUD", "HKD", "JPY", "KRW":
		return currency, nil
	default:
		return "", fmt.Errorf("infini currency %s is not supported", currency)
	}
}

// sanitizeInfiniText replaces ASCII and Unicode control characters with spaces
// and trims surrounding whitespace. Callers use the cleaned text for checkout
// descriptions and optional merchant aliases.
func sanitizeInfiniText(raw string) string {
	return strings.TrimSpace(strings.Map(func(ch rune) rune {
		if unicode.IsControl(ch) {
			return ' '
		}
		return ch
	}, raw))
}

// sanitizeInfiniBuyerEmail returns a deliverable bare email address for
// optional Infini checkout prefill. Malformed addresses and synthetic OAuth
// placeholder domains such as .invalid or .local return empty text so the
// optional field is omitted.
func sanitizeInfiniBuyerEmail(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsFunc(trimmed, unicode.IsSpace) {
		return ""
	}
	parsed, err := mail.ParseAddress(trimmed)
	if err != nil || parsed.Name != "" || parsed.Address != trimmed {
		return ""
	}
	atIdx := strings.LastIndexByte(trimmed, '@')
	if atIdx <= 0 || atIdx == len(trimmed)-1 {
		return ""
	}
	domain := strings.ToLower(trimmed[atIdx+1:])
	// Suppress RFC 2606 and local placeholder domains assigned to OAuth accounts
	// without real mailboxes so Infini checkout creation does not reject them.
	if !strings.Contains(domain, ".") ||
		strings.HasSuffix(domain, ".invalid") ||
		strings.HasSuffix(domain, ".local") ||
		strings.HasSuffix(domain, ".localhost") {
		return ""
	}
	return trimmed
}

// isSafeInfiniOrderRef reports whether raw is a non-empty printable ASCII
// identifier up to 64 bytes without URL or query delimiters. Whitespace,
// slashes, and percent signs return false before outbound query construction.
func isSafeInfiniOrderRef(raw string) bool {
	if raw == "" || len(raw) > infiniMaxOrderRefLength {
		return false
	}
	for i := range len(raw) {
		ch := raw[i]
		if ch <= ' ' || ch > '~' || ch == '/' || ch == '?' || ch == '#' || ch == '&' || ch == '=' || ch == '%' || ch == '\\' {
			return false
		}
	}
	return true
}

// validateInfiniRequestAmount checks that raw parses as a positive decimal
// within the configured currency's maximum fraction digits. Whole-unit
// currencies such as JPY and KRW reject fractional amounts.
func validateInfiniRequestAmount(raw, currency string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	dec, err := decimal.NewFromString(trimmed)
	if err != nil || !dec.GreaterThan(decimal.Zero) {
		return "", fmt.Errorf("infini checkout amount must be a positive decimal")
	}
	scale := int32(payment.CurrencyMaxFractionDigits(currency))
	if !dec.Equal(dec.Truncate(scale)) {
		return "", fmt.Errorf("infini checkout amount exceeds %d decimal places for %s", scale, currency)
	}
	return trimmed, nil
}

// infiniCreateRequestID derives a deterministic SHA-1 v5 UUID from the
// instance, merchant key, local order reference, amount, and currency. Retrying
// an uncertain checkout creation reuses this identifier for upstream idempotency.
func infiniCreateRequestID(instanceID, keyID, orderRef, amount, currency string) string {
	seed := strings.Join([]string{"infini-create-v2", instanceID, keyID, orderRef, amount, currency}, "|")
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(seed)).String()
}

// normalizeInfiniReturnURL builds a clean HTTPS redirect URL for Infini's
// success_url and failure_url fields that satisfies downstream Binance Pay
// validation. Plain HTTP origins, embedded credentials, fragments, malformed
// URLs, and base URLs longer than 256 bytes return empty text so order creation
// omits them.
//
// Binance Pay rejects returnUrl and cancelUrl values longer than 256 characters
// or containing multiple query parameters with code 400101. This helper retains
// at most one order-lookup parameter (preferring order_id, then out_trade_no)
// when the resulting URL fits within 256 bytes, drops resume_token and status,
// and falls back to the query-free HTTPS URL when adding that parameter would
// exceed the limit.
func normalizeInfiniReturnURL(rawURL string) string {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	// Omit non-HTTPS return URLs (such as localhost HTTP in development) so Infini
	// does not reject order creation while webhook and polling remain active.
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" {
		return ""
	}
	origQuery := parsed.Query()
	parsed.RawQuery = ""
	parsed.ForceQuery = false
	bare := parsed.String()
	// Omit redirect URLs whose base already exceeds Binance Pay's 256-byte limit
	// so hosted checkout does not fail when buyers choose Binance Pay.
	if len(bare) > infiniMaxReturnURLLength {
		return ""
	}
	// Binance Pay rejects multi-parameter and >256-byte redirect URLs with code
	// 400101, so keep only one compact identifier parameter for PaymentResultView.
	var paramKey, paramVal string
	if orderID := strings.TrimSpace(origQuery.Get("order_id")); orderID != "" {
		paramKey = "order_id"
		paramVal = orderID
	} else if outTradeNo := strings.TrimSpace(origQuery.Get("out_trade_no")); outTradeNo != "" {
		paramKey = "out_trade_no"
		paramVal = outTradeNo
	}
	if paramKey == "" {
		return bare
	}
	singleQuery := url.Values{}
	singleQuery.Set(paramKey, paramVal)
	parsed.RawQuery = singleQuery.Encode()
	candidate := parsed.String()
	// Drop the single query parameter when adding it exceeds the 256-byte cap,
	// preserving the bare HTTPS return destination instead of triggering 400101.
	if len(candidate) > infiniMaxReturnURLLength {
		return bare
	}
	return candidate
}

// inspectInfiniCreateResponse classifies an upstream order-creation reply into
// a decoded data payload, a definite pre-creation rejection, or an unconfirmed
// outcome. Definite rejections require a validation or authentication error
// status with no returned order_id so checkout can mark the local draft failed.
//
// Any HTTP 5xx, 409 conflict, 429 throttle, malformed non-rejection body, or
// response carrying an order_id alongside an error reports unconfirmed instead.
// Preserving unconfirmed drafts lets later signed webhooks complete orders that
// Infini already created upstream.
func inspectInfiniCreateResponse(statusCode int, rawResp []byte) (json.RawMessage, bool, bool) {
	var env infiniEnvelope
	if err := json.Unmarshal(rawResp, &env); err != nil {
		if isInfiniDefiniteRejectionHTTPStatus(statusCode) {
			return nil, true, false
		}
		return nil, false, true
	}

	var partialData struct {
		OrderID string `json:"order_id"` // potential created upstream order ID
	}
	// Probe nested or flat response JSON for an upstream order_id while ignoring
	// decode errors so any partially created order stays unconfirmed rather than failed.
	if len(env.Data) > 0 {
		_ = json.Unmarshal(env.Data, &partialData)
	} else if env.Code == nil {
		_ = json.Unmarshal(rawResp, &partialData)
	}
	hasOrderID := strings.TrimSpace(partialData.OrderID) != ""

	if isInfiniDefiniteRejectionHTTPStatus(statusCode) && !hasOrderID {
		return nil, true, false
	}
	if statusCode < http.StatusOK || statusCode >= http.StatusMultipleChoices {
		return nil, false, true
	}
	if env.Code != nil {
		if *env.Code == 0 {
			if len(bytes.TrimSpace(env.Data)) == 0 || bytes.Equal(bytes.TrimSpace(env.Data), []byte("null")) {
				return nil, false, true
			}
			return env.Data, false, false
		}
		if !hasOrderID && isInfiniDefiniteRejectionCode(*env.Code) {
			return nil, true, false
		}
		return nil, false, true
	}
	return rawResp, false, false
}

// isInfiniDefiniteRejectionHTTPStatus reports whether statusCode indicates a
// client authentication or validation rejection before order creation. HTTP 409
// and 429 return false because an earlier attempt may already exist upstream.
func isInfiniDefiniteRejectionHTTPStatus(statusCode int) bool {
	switch statusCode {
	case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusUnprocessableEntity:
		return true
	default:
		return false
	}
}

// isInfiniDefiniteRejectionCode reports whether an Infini envelope code
// represents pre-creation authentication or parameter validation failure.
// Conflict, rate-limit, and server codes return false so callers retain the
// pending order as unconfirmed.
func isInfiniDefiniteRejectionCode(code int) bool {
	switch {
	case code == 400 || code == 401 || code == 403 || code == 404 || code == 422:
		return true
	case code >= 40000 && code < 40500:
		return true
	case code >= 42200 && code < 42300:
		return true
	default:
		return false
	}
}

// validateInfiniCheckoutURL verifies that raw is an absolute HTTPS URL without
// embedded credentials or fragments. Malformed or non-HTTPS cashier links
// return an error before checkout exposes them to the browser.
func validateInfiniCheckoutURL(raw string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" {
		return "", fmt.Errorf("invalid infini checkout url")
	}
	return parsed.String(), nil
}

// isInfiniNotFoundCode reports whether an Infini business status code indicates
// an absent order identifier.
func isInfiniNotFoundCode(code int) bool {
	return code == 404 || code == 40400 || code == 40401
}

// firstNonEmptyInfiniText returns the first candidate string that remains
// non-empty after trimming surrounding whitespace. When all supplied candidates
// are empty or whitespace-only, it returns an empty string.
func firstNonEmptyInfiniText(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// resolveInfiniConfirmedOrderAmount verifies that the billed order amount is
// positive and that confirmed upstream funds cover at least that decimal total.
// It returns the billed order amount as float64 so minor on-chain overpayments
// satisfy local PayAmount tolerance checks.
func resolveInfiniConfirmedOrderAmount(rawOrderAmount, rawConfirmedAmount, currency string) (float64, error) {
	orderDec, confirmedDec, err := parseInfiniOrderAndConfirmedDecimals(rawOrderAmount, rawConfirmedAmount, currency)
	if err != nil {
		return 0, err
	}
	// On-chain transfers can exceed the billed total slightly; require confirmed
	// funds at or above the order total and report the billed order amount to core.
	if confirmedDec.LessThan(orderDec) {
		return 0, fmt.Errorf("infini confirmed amount %s is less than order amount %s", confirmedDec.String(), orderDec.String())
	}
	return orderDec.InexactFloat64(), nil
}

// parseInfiniOrderAndConfirmedDecimals validates a supported Infini currency
// and parses the billed and confirmed decimal quantities. Nonpositive order
// totals, missing confirmed amounts, or negative confirmed values return an error.
func parseInfiniOrderAndConfirmedDecimals(rawOrderAmount, rawConfirmedAmount, currency string) (decimal.Decimal, decimal.Decimal, error) {
	if _, err := normalizeInfiniCurrency(currency); err != nil {
		return decimal.Zero, decimal.Zero, err
	}
	orderDec, err := decimal.NewFromString(strings.TrimSpace(rawOrderAmount))
	if err != nil || !orderDec.GreaterThan(decimal.Zero) {
		return decimal.Zero, decimal.Zero, fmt.Errorf("infini order amount is invalid")
	}
	confirmedText := strings.TrimSpace(rawConfirmedAmount)
	if confirmedText == "" {
		return decimal.Zero, decimal.Zero, fmt.Errorf("infini amount_confirmed is missing")
	}
	confirmedDec, err := decimal.NewFromString(confirmedText)
	if err != nil || confirmedDec.IsNegative() {
		return decimal.Zero, decimal.Zero, fmt.Errorf("infini amount_confirmed is invalid")
	}
	return orderDec, confirmedDec, nil
}

// resolveInfiniNonPaidCurrency normalizes an upstream currency code when
// supplied on non-paid progress observations. Blank upstream currency text
// falls back to the configured instance currency, while malformed codes fail.
func resolveInfiniNonPaidCurrency(rawCurrency, fallback string) (string, error) {
	if strings.TrimSpace(rawCurrency) == "" {
		return fallback, nil
	}
	currency, err := payment.NormalizePaymentCurrency(rawCurrency)
	if err != nil {
		return "", fmt.Errorf("infini upstream currency is invalid: %w", err)
	}
	return currency, nil
}

// verifyInfiniWebhookSignature checks required Infini webhook headers, enforces
// the five-minute timestamp tolerance around now, and compares the hex
// HMAC-SHA256 digest in constant time. Missing headers, stale timestamps, or
// mismatched signatures return an error before JSON decoding.
func verifyInfiniWebhookSignature(rawBody string, headers map[string]string, secret string, now time.Time) error {
	sigHex := infiniHeaderValue(headers, "x-webhook-signature")
	tsText := infiniHeaderValue(headers, "x-webhook-timestamp")
	eventID := infiniHeaderValue(headers, "x-webhook-event-id")
	if sigHex == "" || tsText == "" || eventID == "" {
		return fmt.Errorf("infini webhook headers are incomplete")
	}
	tsSec, err := strconv.ParseInt(tsText, 10, 64)
	if err != nil {
		return fmt.Errorf("infini webhook timestamp is invalid")
	}
	// Reject replayed or far-future callbacks outside the five-minute window before
	// computing or trusting payload fields.
	skew := now.Sub(time.Unix(tsSec, 0))
	if skew < -infiniWebhookTolerance || skew > infiniWebhookTolerance {
		return fmt.Errorf("infini webhook timestamp is outside tolerance")
	}
	gotMAC, err := hex.DecodeString(sigHex)
	if err != nil || len(gotMAC) != sha256.Size {
		return fmt.Errorf("infini webhook signature is not valid hex")
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write([]byte(tsText))
	_, _ = mac.Write([]byte("."))
	_, _ = mac.Write([]byte(eventID))
	_, _ = mac.Write([]byte("."))
	_, _ = mac.Write([]byte(rawBody))
	if !hmac.Equal(gotMAC, mac.Sum(nil)) {
		return fmt.Errorf("infini webhook signature mismatch")
	}
	return nil
}

// infiniHeaderValue looks up a trimmed header value by exact lowercase key
// first and then by case-insensitive key scan. Empty maps or absent headers
// return an empty string.
func infiniHeaderValue(headers map[string]string, lowerKey string) string {
	if len(headers) == 0 {
		return ""
	}
	if val, ok := headers[lowerKey]; ok {
		return strings.TrimSpace(val)
	}
	for k, v := range headers {
		if strings.EqualFold(k, lowerKey) {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// newInfiniHTTPClient returns an HTTP client bounded by infiniHTTPTimeout that
// refuses automatic redirects across origins.
func newInfiniHTTPClient() *http.Client {
	return &http.Client{
		Timeout: infiniHTTPTimeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// parseRequiredInfiniCurrency requires a non-empty currency code belonging to
// Infini's supported acquiring currencies. Blank input returns an error instead
// of falling back to USD or CNY.
func parseRequiredInfiniCurrency(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", fmt.Errorf("infini currency is missing")
	}
	return normalizeInfiniCurrency(raw)
}

// extractInfiniWebhookOrderRefs validates order_id and classifies empty
// client_reference values on authenticated Infini order webhooks. Console-created
// manual Payment Links omit client_reference and return externalOrder true so
// callers acknowledge them with HTTP 200 without mutating local orders.
func extractInfiniWebhookOrderRefs(event infiniWebhookEvent) (string, string, bool, error) {
	orderID := strings.TrimSpace(event.OrderID)
	if !isSafeInfiniOrderRef(orderID) {
		return "", "", false, fmt.Errorf("infini webhook missing valid order_id")
	}
	clientRef := strings.TrimSpace(event.ClientReference)
	// Manual Payment Links created directly in the Infini merchant console omit
	// client_reference; acknowledge those signed callbacks instead of forcing 400 retries.
	if clientRef == "" {
		return orderID, "", true, nil
	}
	if !isSafeInfiniOrderRef(clientRef) {
		return "", "", false, fmt.Errorf("infini webhook client_reference is invalid")
	}
	return orderID, clientRef, false, nil
}
