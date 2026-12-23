package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	stripe "github.com/stripe/stripe-go/v85"

	"github.com/TokenFlux/TokenRouter/internal/payment"
	testassert "github.com/TokenFlux/TokenRouter/internal/testutil/assertion"
)

// Stripe refund fixtures capture SDK parameter pointers and synthesize a
// successful response for each call. Three submissions verify amount-specific
// request keys while retaining three observations, so those assertions
// describe encoded requests rather than remote deduplication. Pure checkout,
// invoice and event fixtures inspect state selection, identifier translation
// and document metadata after bypassing webhook signature verification.

// stripeRefundBackend captures typed refund requests and fills synthetic SDK
// success responses for local assertions.
type stripeRefundBackend struct {
	// params retains the original request pointers in call order; the synchronous
	// fixture inspects them afterward and provides no concurrent-access
	// synchronization.
	params []*stripe.RefundCreateParams
}

// Call retains the supplied RefundCreateParams pointer and writes a fixed
// succeeded Refund result. Type assertions require those exact SDK fixture
// objects, and the sequential test invokes this backend for each submission
// without simulating upstream deduplication.
func (b *stripeRefundBackend) Call(_ string, _ string, _ string, params stripe.ParamsContainer, v stripe.LastResponseSetter) error {
	b.params = append(b.params, testassert.MustType[*stripe.RefundCreateParams](params))
	refund := testassert.MustType[*stripe.Refund](v)
	refund.ID = "re_123"
	refund.Status = stripe.RefundStatusSucceeded
	return nil
}

// CallStreaming returns nil to satisfy the SDK backend interface and leaves
// result objects untouched. The refund parameter test uses Call, so invoking
// this unused operation would provide no synthetic response data.
func (*stripeRefundBackend) CallStreaming(string, string, string, stripe.ParamsContainer, stripe.StreamingLastResponseSetter) error {
	return nil
}

// CallRaw returns nil to satisfy the SDK backend interface and leaves result
// objects untouched. The refund parameter test uses Call, so invoking this
// unused operation would provide no synthetic response data.
func (*stripeRefundBackend) CallRaw(string, string, string, []byte, *stripe.Params, stripe.LastResponseSetter) error {
	return nil
}

// CallMultipart returns nil to satisfy the SDK backend interface and leaves
// result objects untouched. The refund parameter test uses Call, so invoking
// this unused operation would provide no synthetic response data.
func (*stripeRefundBackend) CallMultipart(string, string, string, string, *bytes.Buffer, *stripe.Params, stripe.LastResponseSetter) error {
	return nil
}

// SetMaxNetworkRetries ignores SDK retry configuration because this backend
// responds from synchronous in-memory fixture calls.
func (*stripeRefundBackend) SetMaxNetworkRetries(int64) {}

// TestStripeRefundUsesStableAmountSpecificIdempotencyKey submits two equal
// amounts and one different amount to the capture backend. It checks three
// recorded minor-unit amounts and corresponding equal or different
// order-derived request keys.
func TestStripeRefundUsesStableAmountSpecificIdempotencyKey(t *testing.T) {
	backend := &stripeRefundBackend{}
	client := stripe.NewClient("sk_test", stripe.WithBackends(&stripe.Backends{API: backend}))
	provider := &Stripe{
		config:      map[string]string{"currency": "CNY"},
		initialized: true,
		sc:          client,
	}

	refund := func(amount string) {
		_, err := provider.Refund(context.Background(), payment.RefundRequest{
			TradeNo: "pi_123",
			OrderID: "sub2_order_456",
			Amount:  amount,
		})
		require.NoError(t, err)
	}

	refund("12.34")
	refund("12.34")
	refund("12.35")

	require.Len(t, backend.params, 3)
	require.Equal(t, int64(1234), *backend.params[0].Amount)
	require.Equal(t, "re-sub2_order_456-1234", *backend.params[0].IdempotencyKey)
	require.Equal(t, backend.params[0].IdempotencyKey, backend.params[1].IdempotencyKey)
	require.Equal(t, int64(1235), *backend.params[2].Amount)
	require.Equal(t, "re-sub2_order_456-1235", *backend.params[2].IdempotencyKey)
	require.NotEqual(t, *backend.params[0].IdempotencyKey, *backend.params[2].IdempotencyKey)

	_, err := provider.Refund(context.Background(), payment.RefundRequest{
		TradeNo:     "pi_123",
		OrderID:     "sub2_order_456",
		Amount:      "12.34",
		OperationID: "op-1",
	})
	require.NoError(t, err)
	_, err = provider.Refund(context.Background(), payment.RefundRequest{
		TradeNo:     "pi_123",
		OrderID:     "sub2_order_456",
		Amount:      "12.34",
		OperationID: "op-2",
	})
	require.NoError(t, err)
	require.Equal(t, "re-sub2_order_456-1234-op-1", *backend.params[3].IdempotencyKey)
	require.Equal(t, "re-sub2_order_456-1234-op-2", *backend.params[4].IdempotencyKey)
}

// TestStripeCreatePaymentInvoiceSetting checks the SDK's encoded Checkout
// request, including the independent receipt email and order references.
func TestStripeCreatePaymentInvoiceSetting(t *testing.T) {
	for _, tc := range []struct {
		name    string
		options map[string]string
		enabled bool
	}{
		{name: "legacy", enabled: true},
		{name: "empty", options: map[string]string{"autoCreateInvoice": ""}, enabled: true},
		{name: "enabled", options: map[string]string{"autoCreateInvoice": "true"}, enabled: true},
		{name: "disabled", options: map[string]string{"autoCreateInvoice": "false"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("POST /v1/customers", func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "payer@example.com", r.PostFormValue("email"))
				_, _ = io.WriteString(w, `{"id":"cus_test"}`)
			})
			mux.HandleFunc("POST /v1/checkout/sessions", func(w http.ResponseWriter, r *http.Request) {
				assert.NoError(t, r.ParseForm())
				form := r.PostForm
				assert.Equal(t, "cus_test", form.Get("customer"))
				assert.Equal(t, "tr_test", form.Get("payment_intent_data[metadata][orderId]"))
				assert.Equal(t, "payer@example.com", form.Get("payment_intent_data[receipt_email]"))
				if tc.enabled {
					assert.Equal(t, "true", form.Get("invoice_creation[enabled]"))
					assert.Equal(t, "Balance", form.Get("invoice_creation[invoice_data][description]"))
					assert.Equal(t, "tr_test", form.Get("invoice_creation[invoice_data][metadata][orderId]"))
					assert.Equal(t, "42", form.Get("invoice_creation[invoice_data][metadata][providerInstanceId]"))
				} else {
					for key, values := range form {
						assert.NotContains(t, key, "invoice_creation")
						if strings.HasPrefix(key, "expand") {
							assert.NotContains(t, values, "invoice")
						}
					}
				}
				_, _ = io.WriteString(w, `{"id":"cs_test","url":"https://checkout.stripe.test/pay"}`)
			})
			server := httptest.NewServer(mux)
			defer server.Close()
			adapter := stripeHTTPFixture(t, server, tc.options)
			result, err := adapter.CreatePayment(t.Context(), payment.CreatePaymentRequest{
				OrderID: "tr_test", Subject: "Balance", Amount: "12.34",
				ReturnURL:   "https://app.example.com/payment/result",
				UserEmail:   "wechat-123@wechat-connect.invalid",
				BillingInfo: &payment.BillingInfo{Name: "Buyer", Email: "payer@example.com"},
			})
			require.NoError(t, err)
			require.Equal(t, "cs_test", result.TradeNo)
			require.Empty(t, result.InvoiceID)
		})
	}
}

// TestStripeDocumentsWithInvoicingDisabled verifies both historical invoice
// access and receipt fallback for a Checkout session without an invoice.
func TestStripeDocumentsWithInvoicingDisabled(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/invoices/in_old", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"id":"in_old","hosted_invoice_url":"https://invoice.stripe.test/old"}`)
	})
	mux.HandleFunc("GET /v1/checkout/sessions/cs_new", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"id":"cs_new","payment_intent":"pi_new","invoice":null}`)
	})
	mux.HandleFunc("GET /v1/payment_intents/pi_new", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"id":"pi_new","latest_charge":{"id":"ch_new","receipt_url":"https://pay.stripe.test/receipt"}}`)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	adapter := stripeHTTPFixture(t, server, map[string]string{"autoCreateInvoice": "false"})
	invoice, err := adapter.GetPaymentDocument(t.Context(), "in_old", "")
	require.NoError(t, err)
	require.Equal(t, "https://invoice.stripe.test/old", invoice.URL)
	receipt, err := adapter.GetPaymentDocument(t.Context(), "", "cs_new")
	require.NoError(t, err)
	require.Equal(t, "receipt", receipt.Type)
	require.Equal(t, "https://pay.stripe.test/receipt", receipt.URL)
}

// TestStripeCheckoutSessionUsesDashboardPaymentMethods builds
// a hosted session with local customer, email, order and expiry data. It
// checks absent method and customer-update instructions plus invoice, intent,
// URL, line-item and expansion parameters.
func TestStripeCheckoutSessionUsesDashboardPaymentMethods(t *testing.T) {
	t.Parallel()

	// Use whole-second fixture precision to match the Unix-second session
	// parameter.
	expiresAt := time.Now().Add(2 * time.Hour).UTC().Truncate(time.Second)
	adapter := &Stripe{instanceID: "42"}
	params := adapter.buildCheckoutSessionCreateParams("cus_123", payment.CreatePaymentRequest{
		OrderID:   "sub2_order_123",
		Subject:   "TokenRouter Balance",
		ReturnURL: "https://app.example.com/payment/result?order_id=101",
		ExpiresAt: expiresAt,
	}, 1292, "CNY", "payer@example.com")

	if params.Customer == nil || *params.Customer != "cus_123" {
		t.Fatalf("customer = %#v, want cus_123", params.Customer)
	}
	if params.Mode == nil || *params.Mode != string(stripe.CheckoutSessionModePayment) {
		t.Fatalf("mode = %#v, want payment", params.Mode)
	}
	if params.ClientReferenceID == nil || *params.ClientReferenceID != "sub2_order_123" {
		t.Fatalf("client_reference_id = %#v", params.ClientReferenceID)
	}
	if params.SuccessURL == nil || *params.SuccessURL != "https://app.example.com/payment/result?order_id=101&status=success" {
		t.Fatalf("success_url = %#v", params.SuccessURL)
	}
	if params.CancelURL == nil || *params.CancelURL != "https://app.example.com/payment/result?order_id=101&status=cancelled" {
		t.Fatalf("cancel_url = %#v", params.CancelURL)
	}
	if params.PaymentMethodTypes != nil {
		t.Fatalf("payment method types = %#v, want nil so Stripe Dashboard can decide", params.PaymentMethodTypes)
	}
	if params.CustomerUpdate != nil {
		t.Fatalf("customer update = %#v, want nil so Checkout cannot overwrite invoice billing details", params.CustomerUpdate)
	}
	if params.BillingAddressCollection == nil || *params.BillingAddressCollection != string(stripe.CheckoutSessionBillingAddressCollectionAuto) {
		t.Fatalf("billing address collection = %#v, want auto", params.BillingAddressCollection)
	}
	if params.InvoiceCreation == nil || params.InvoiceCreation.Enabled == nil || !*params.InvoiceCreation.Enabled {
		t.Fatalf("invoice_creation should be enabled")
	}
	if params.PaymentIntentData == nil || params.PaymentIntentData.ReceiptEmail == nil || *params.PaymentIntentData.ReceiptEmail != "payer@example.com" {
		t.Fatalf("receipt email = %#v", params.PaymentIntentData)
	}
	if params.Metadata["orderId"] != "sub2_order_123" || params.PaymentIntentData.Metadata["providerInstanceId"] != "42" {
		t.Fatalf("metadata not propagated: checkout=%#v payment_intent=%#v", params.Metadata, params.PaymentIntentData.Metadata)
	}
	if len(params.LineItems) != 1 || params.LineItems[0].PriceData == nil {
		t.Fatalf("line items = %#v, want one inline price", params.LineItems)
	}
	lineItem := params.LineItems[0]
	if lineItem.Quantity == nil || *lineItem.Quantity != 1 {
		t.Fatalf("quantity = %#v, want 1", lineItem.Quantity)
	}
	if lineItem.PriceData.Currency == nil || *lineItem.PriceData.Currency != "cny" {
		t.Fatalf("currency = %#v, want cny", lineItem.PriceData.Currency)
	}
	if lineItem.PriceData.UnitAmount == nil || *lineItem.PriceData.UnitAmount != 1292 {
		t.Fatalf("unit_amount = %#v, want 1292", lineItem.PriceData.UnitAmount)
	}
	if lineItem.PriceData.ProductData == nil || lineItem.PriceData.ProductData.Name == nil || *lineItem.PriceData.ProductData.Name != "TokenRouter Balance" {
		t.Fatalf("product data = %#v", lineItem.PriceData.ProductData)
	}
	if params.ExpiresAt == nil || *params.ExpiresAt != expiresAt.Unix() {
		t.Fatalf("expires_at = %#v, want %d", params.ExpiresAt, expiresAt.Unix())
	}
	gotExpand := strings.Join(stripeStringValues(params.Expand), ",")
	if !strings.Contains(gotExpand, "invoice") || !strings.Contains(gotExpand, "payment_intent") {
		t.Fatalf("expand = %q, want invoice and payment_intent", gotExpand)
	}
}

// TestStripeCheckoutExpiresAtClampsSupportedWindow uses a fixed now and
// requests zero, thirty minutes, boundary times and an oversized expiry. It
// expects the adapter thirty-one-minute minimum and twenty-four-hour cap in
// Unix seconds.
func TestStripeCheckoutExpiresAtClampsSupportedWindow(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name string // named expiry boundary case
		// requested can be zero to exercise the lower-bound default; want is
		// compared after conversion to Unix seconds against the fixed now fixture.
		requested time.Time // supplied expiry time instant
		want      time.Time // expected bounded expiry instant
	}{
		{name: "zero uses safe minimum", want: now.Add(31 * time.Minute)},
		{name: "thirty minutes uses safe minimum", requested: now.Add(30 * time.Minute), want: now.Add(31 * time.Minute)},
		{name: "thirty one minutes is preserved", requested: now.Add(31 * time.Minute), want: now.Add(31 * time.Minute)},
		{name: "twenty four hours is preserved", requested: now.Add(24 * time.Hour), want: now.Add(24 * time.Hour)},
		{name: "over twenty four hours is capped", requested: now.Add(25 * time.Hour), want: now.Add(24 * time.Hour)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := stripeCheckoutExpiresAtAt(tt.requested, now); got != tt.want.Unix() {
				t.Fatalf("expires_at = %d, want %d", got, tt.want.Unix())
			}
		})
	}
}

// TestStripeCheckoutProviderStatus combines session and payment status
// observations in parallel cases. It checks pending, processing and failed
// outputs plus paid payment status winning over an expired session.
func TestStripeCheckoutProviderStatus(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string // named combined status case
		// status and paymentStatus supply separate channel observations; want
		// records their combined classification, including payment paid taking
		// precedence over the session expiry label.
		// observed session lifecycle state.
		status stripe.CheckoutSessionStatus
		// observed session payment state.
		paymentStatus stripe.CheckoutSessionPaymentStatus
		want          string // expected core query status
	}{
		{name: "open unpaid", status: stripe.CheckoutSessionStatusOpen, paymentStatus: stripe.CheckoutSessionPaymentStatusUnpaid, want: payment.ProviderStatusPending},
		{name: "complete unpaid", status: stripe.CheckoutSessionStatusComplete, paymentStatus: stripe.CheckoutSessionPaymentStatusUnpaid, want: payment.ProviderStatusProcessing},
		{name: "complete no payment required", status: stripe.CheckoutSessionStatusComplete, paymentStatus: stripe.CheckoutSessionPaymentStatusNoPaymentRequired, want: payment.ProviderStatusPending},
		{name: "paid wins over session status", status: stripe.CheckoutSessionStatusExpired, paymentStatus: stripe.CheckoutSessionPaymentStatusPaid, want: payment.ProviderStatusPaid},
		{name: "expired unpaid", status: stripe.CheckoutSessionStatusExpired, paymentStatus: stripe.CheckoutSessionPaymentStatusUnpaid, want: payment.ProviderStatusFailed},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := stripeCheckoutProviderStatus(&stripe.CheckoutSession{Status: tt.status, PaymentStatus: tt.paymentStatus})
			if got != tt.want {
				t.Fatalf("provider status = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestStripeCheckoutProviderStatusUsesExpandedTerminalState supplies intent or
// invoice expansions for completed and open unpaid sessions. It checks
// terminal failures, an open-session retry condition and succeeded expanded
// intent overriding unpaid status.
func TestStripeCheckoutProviderStatusUsesExpandedTerminalState(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string                  // named expanded status case
		session *stripe.CheckoutSession // immutable expanded session observation
		want    string                  // expected core query status
	}{
		{
			name: "completed payment intent requires new method",
			session: &stripe.CheckoutSession{
				Status:        stripe.CheckoutSessionStatusComplete,
				PaymentStatus: stripe.CheckoutSessionPaymentStatusUnpaid,
				PaymentIntent: &stripe.PaymentIntent{Status: stripe.PaymentIntentStatusRequiresPaymentMethod},
			},
			want: payment.ProviderStatusFailed,
		},
		{
			name: "open checkout still allows another payment attempt",
			session: &stripe.CheckoutSession{
				Status:        stripe.CheckoutSessionStatusOpen,
				PaymentStatus: stripe.CheckoutSessionPaymentStatusUnpaid,
				PaymentIntent: &stripe.PaymentIntent{Status: stripe.PaymentIntentStatusRequiresPaymentMethod},
			},
			want: payment.ProviderStatusPending,
		},
		{
			name: "completed canceled payment intent",
			session: &stripe.CheckoutSession{
				Status:        stripe.CheckoutSessionStatusComplete,
				PaymentStatus: stripe.CheckoutSessionPaymentStatusUnpaid,
				PaymentIntent: &stripe.PaymentIntent{Status: stripe.PaymentIntentStatusCanceled},
			},
			want: payment.ProviderStatusFailed,
		},
		{
			name: "completed uncollectible invoice",
			session: &stripe.CheckoutSession{
				Status:        stripe.CheckoutSessionStatusComplete,
				PaymentStatus: stripe.CheckoutSessionPaymentStatusUnpaid,
				Invoice:       &stripe.Invoice{Status: stripe.InvoiceStatusUncollectible},
			},
			want: payment.ProviderStatusFailed,
		},
		{
			name: "expanded successful payment intent wins",
			session: &stripe.CheckoutSession{
				Status:        stripe.CheckoutSessionStatusComplete,
				PaymentStatus: stripe.CheckoutSessionPaymentStatusUnpaid,
				PaymentIntent: &stripe.PaymentIntent{Status: stripe.PaymentIntentStatusSucceeded},
			},
			want: payment.ProviderStatusPaid,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := stripeCheckoutProviderStatus(tt.session); got != tt.want {
				t.Fatalf("provider status = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestStripeCheckoutSessionExpiresAtUsesProviderValue supplies a positive
// channel Unix-second expiry and a nil session. It expects the matching time
// instant and an unavailable zero time for the nil observation.
func TestStripeCheckoutSessionExpiresAtUsesProviderValue(t *testing.T) {
	t.Parallel()

	want := time.Date(2026, 7, 18, 14, 0, 0, 0, time.UTC)
	if got := stripeCheckoutSessionExpiresAt(&stripe.CheckoutSession{ExpiresAt: want.Unix()}); !got.Equal(want) {
		t.Fatalf("expires at = %s, want %s", got, want)
	}
	if got := stripeCheckoutSessionExpiresAt(nil); !got.IsZero() {
		t.Fatalf("nil session expires at = %s, want zero", got)
	}
}

// TestBuildStripeCustomerCreateParamsPreservesApplicationBillingDetails
// normalizes supplied company contact and address text before parameter
// construction. It checks trimmed name, billing email and address plus absence
// of the empty optional fields.
func TestBuildStripeCustomerCreateParamsPreservesApplicationBillingDetails(t *testing.T) {
	t.Parallel()

	req := payment.CreatePaymentRequest{
		OrderID:   "sub2_order_hk_company",
		Subject:   "TokenRouter Subscription",
		UserEmail: "account@example.com",
		BillingInfo: &payment.BillingInfo{
			Name:  " HK SYC Limited ",
			Email: " billing@example.com ",
			Address: &payment.BillingAddress{
				Country: " hk ",
				Line1:   " 新界葵涌大连排道 36-40 号桂盛工业大厦 1-2 楼 B534 ",
				City:    " 葵涌 ",
			},
		},
	}
	billing := normalizeStripeBillingInfo(req)
	params := buildStripeCustomerCreateParams(req, billing, "42")

	if params.Name == nil || *params.Name != "HK SYC Limited" {
		t.Fatalf("customer name = %#v, want application billing name", params.Name)
	}
	if params.Email == nil || *params.Email != "billing@example.com" {
		t.Fatalf("customer email = %#v, want application billing email", params.Email)
	}
	if params.Address == nil {
		t.Fatal("customer address should be populated from application billing details")
	}
	if params.Address.Country == nil || *params.Address.Country != "HK" {
		t.Fatalf("customer country = %#v, want HK", params.Address.Country)
	}
	if params.Address.Line1 == nil || *params.Address.Line1 != "新界葵涌大连排道 36-40 号桂盛工业大厦 1-2 楼 B534" {
		t.Fatalf("customer line1 = %#v, want application billing address", params.Address.Line1)
	}
	if params.Address.City == nil || *params.Address.City != "葵涌" {
		t.Fatalf("customer city = %#v, want application billing city", params.Address.City)
	}
	if params.Address.State != nil || params.Address.PostalCode != nil {
		t.Fatalf("optional address fields should stay empty: state=%#v postal_code=%#v", params.Address.State, params.Address.PostalCode)
	}
}

// TestStripeCheckoutReturnURLRequiresBaseURL tests empty destination, empty
// status and replacing an existing status query value. It expects those
// decoration results while retaining the supplied order query parameter.
func TestStripeCheckoutReturnURLRequiresBaseURL(t *testing.T) {
	t.Parallel()

	if got := stripeCheckoutReturnURL("", "success"); got != "" {
		t.Fatalf("return URL = %q, want empty fallback", got)
	}
	if got := stripeCheckoutReturnURL("https://app.example.com/payment/result", ""); got != "https://app.example.com/payment/result" {
		t.Fatalf("return URL = %q, want unchanged base URL", got)
	}
	if got := stripeCheckoutReturnURL("https://app.example.com/payment/result?order_id=101&status=success", "cancelled"); got != "https://app.example.com/payment/result?order_id=101&status=cancelled" {
		t.Fatalf("return URL = %q, want status overwritten", got)
	}
}

// TestStripePaymentIntentIDFromClientSecret compares valid,
// whitespace-decorated, non-intent and missing-separator secret text. It
// expects extracted pi_ prefixes for usable fixtures and empty results for the
// other supplied formats.
func TestStripePaymentIntentIDFromClientSecret(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string // named secret extraction case
		secret string // supplied client secret text
		want   string // expected payment intent label
	}{
		{
			name:   "extracts payment intent id",
			secret: "pi_123_secret_abc",
			want:   "pi_123",
		},
		{
			name:   "trims whitespace before extracting",
			secret: "  pi_456_secret_def  ",
			want:   "pi_456",
		},
		{
			name:   "rejects non payment intent secret",
			secret: "seti_123_secret_abc",
			want:   "",
		},
		{
			name:   "requires secret marker",
			secret: "pi_123",
			want:   "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := stripePaymentIntentIDFromClientSecret(tt.secret); got != tt.want {
				t.Fatalf("payment intent id = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestParseStripeInvoiceUsesInvoicePaymentIntent supplies a decoded paid
// invoice with an expanded intent and document metadata. It expects intent
// trade identity, order association, converted amount and retained raw
// event/document fields.
func TestParseStripeInvoiceUsesInvoicePaymentIntent(t *testing.T) {
	t.Parallel()

	rawBody := `{"id":"evt_invoice_paid"}`
	invoiceRaw := stripeInvoiceEventRaw(t, map[string]any{
		"id":                 "in_123",
		"object":             "invoice",
		"amount_paid":        1234,
		"amount_due":         1234,
		"status":             "paid",
		"hosted_invoice_url": "https://stripe.example/invoice/in_123",
		"invoice_pdf":        "https://stripe.example/invoice/in_123.pdf",
		"metadata": map[string]string{
			"orderId": "sub2_order_123",
		},
		"payments": map[string]any{
			"object": "list",
			"data": []any{
				map[string]any{
					"id":     "inpay_123",
					"object": "invoice_payment",
					"payment": map[string]any{
						"type": "payment_intent",
						"payment_intent": map[string]any{
							"id":     "pi_123",
							"object": "payment_intent",
						},
					},
				},
			},
		},
	})

	notification, err := parseStripeInvoice(&stripe.Event{
		Data: &stripe.EventData{Raw: invoiceRaw},
	}, payment.ProviderStatusSuccess, rawBody)
	if err != nil {
		t.Fatalf("parse invoice: %v", err)
	}

	if notification.TradeNo != "pi_123" {
		t.Fatalf("trade no = %q, want %q", notification.TradeNo, "pi_123")
	}
	if notification.OrderID != "sub2_order_123" {
		t.Fatalf("order id = %q, want %q", notification.OrderID, "sub2_order_123")
	}
	if notification.Amount != 12.34 {
		t.Fatalf("amount = %.2f, want 12.34", notification.Amount)
	}
	if notification.Status != payment.ProviderStatusSuccess {
		t.Fatalf("status = %q, want %q", notification.Status, payment.ProviderStatusSuccess)
	}
	if notification.RawData != rawBody {
		t.Fatalf("raw body = %q, want %q", notification.RawData, rawBody)
	}
	if notification.Metadata["invoice_id"] != "in_123" {
		t.Fatalf("invoice_id metadata = %q", notification.Metadata["invoice_id"])
	}
	if notification.Metadata["invoice_status"] != "paid" {
		t.Fatalf("invoice_status metadata = %q", notification.Metadata["invoice_status"])
	}
	if notification.Metadata["invoice_url"] != "https://stripe.example/invoice/in_123" {
		t.Fatalf("invoice_url metadata = %q", notification.Metadata["invoice_url"])
	}
	if notification.Metadata["invoice_pdf"] != "https://stripe.example/invoice/in_123.pdf" {
		t.Fatalf("invoice_pdf metadata = %q", notification.Metadata["invoice_pdf"])
	}
}

// TestParseStripeCheckoutSessionUsesPaymentIntentAndInvoiceMetadata supplies
// paid session JSON with expanded intent and invoice objects directly to the
// parser. It checks primary intent identity plus separate session, invoice,
// currency and raw-body metadata.
func TestParseStripeCheckoutSessionUsesPaymentIntentAndInvoiceMetadata(t *testing.T) {
	t.Parallel()

	rawBody := `{"id":"evt_checkout_completed"}`
	checkoutRaw := stripeCheckoutSessionEventRaw(t, map[string]any{
		"id":             "cs_test_123",
		"object":         "checkout.session",
		"amount_total":   1292,
		"currency":       "cny",
		"payment_status": "paid",
		"metadata": map[string]string{
			"orderId": "sub2_order_123",
		},
		"payment_intent": map[string]any{
			"id":     "pi_123",
			"object": "payment_intent",
		},
		"invoice": map[string]any{
			"id":                 "in_123",
			"object":             "invoice",
			"status":             "paid",
			"hosted_invoice_url": "https://stripe.example/invoice/in_123",
			"invoice_pdf":        "https://stripe.example/invoice/in_123.pdf",
		},
	})

	notification, err := parseStripeCheckoutSession(&stripe.Event{
		Data: &stripe.EventData{Raw: checkoutRaw},
	}, payment.ProviderStatusSuccess, rawBody)
	if err != nil {
		t.Fatalf("parse checkout session: %v", err)
	}

	if notification.TradeNo != "pi_123" {
		t.Fatalf("trade no = %q, want pi_123", notification.TradeNo)
	}
	if notification.OrderID != "sub2_order_123" {
		t.Fatalf("order id = %q, want sub2_order_123", notification.OrderID)
	}
	if notification.Amount != 12.92 {
		t.Fatalf("amount = %.2f, want 12.92", notification.Amount)
	}
	if notification.Metadata["currency"] != "CNY" {
		t.Fatalf("currency metadata = %q", notification.Metadata["currency"])
	}
	if notification.Metadata["checkout_session_id"] != "cs_test_123" {
		t.Fatalf("checkout_session_id metadata = %q", notification.Metadata["checkout_session_id"])
	}
	if notification.Metadata["invoice_id"] != "in_123" {
		t.Fatalf("invoice_id metadata = %q", notification.Metadata["invoice_id"])
	}
	if notification.Metadata["invoice_url"] != "https://stripe.example/invoice/in_123" {
		t.Fatalf("invoice_url metadata = %q", notification.Metadata["invoice_url"])
	}
	if notification.RawData != rawBody {
		t.Fatalf("raw body = %q, want %q", notification.RawData, rawBody)
	}
}

// TestParseStripeCheckoutSessionIgnoresUnpaidCompletedSession supplies unpaid
// session JSON with a requested success observation. It expects nil
// notification, protecting the session parser paid-status condition before
// local success handling.
func TestParseStripeCheckoutSessionIgnoresUnpaidCompletedSession(t *testing.T) {
	t.Parallel()

	checkoutRaw := stripeCheckoutSessionEventRaw(t, map[string]any{
		"id":             "cs_async_pending",
		"object":         "checkout.session",
		"amount_total":   1292,
		"currency":       "cny",
		"payment_status": "unpaid",
		"metadata": map[string]string{
			"orderId": "sub2_async_pending",
		},
	})

	notification, err := parseStripeCheckoutSession(&stripe.Event{
		Data: &stripe.EventData{Raw: checkoutRaw},
	}, payment.ProviderStatusSuccess, "{}")
	if err != nil {
		t.Fatalf("parse checkout session: %v", err)
	}
	if notification != nil {
		t.Fatalf("notification = %#v, want nil before async payment succeeds", notification)
	}
}

// TestParseStripeCheckoutSessionMarksUnpaidCompletedSessionProcessing supplies
// a complete unpaid session with processing as the input observation. It
// expects a retained processing notification so later asynchronous channel
// progress can be observed.
func TestParseStripeCheckoutSessionMarksUnpaidCompletedSessionProcessing(t *testing.T) {
	t.Parallel()

	checkoutRaw := stripeCheckoutSessionEventRaw(t, map[string]any{
		"id":             "cs_async_processing",
		"object":         "checkout.session",
		"status":         "complete",
		"amount_total":   1292,
		"currency":       "cny",
		"payment_status": "unpaid",
		"metadata": map[string]string{
			"orderId": "sub2_async_processing",
		},
	})

	notification, err := parseStripeCheckoutSession(&stripe.Event{
		Data: &stripe.EventData{Raw: checkoutRaw},
	}, payment.ProviderStatusProcessing, "{}")
	if err != nil {
		t.Fatalf("parse checkout session: %v", err)
	}
	if notification == nil || notification.Status != payment.ProviderStatusProcessing {
		t.Fatalf("notification = %#v, want processing", notification)
	}
}

// TestParseStripeCheckoutSessionIgnoresCompletedWithoutExplicitPaymentStatus
// supplies complete state and no_payment_required under the processing input
// path. It expects no notification because that payment status is outside the
// actionable paid/unpaid cases.
func TestParseStripeCheckoutSessionIgnoresCompletedWithoutExplicitPaymentStatus(t *testing.T) {
	t.Parallel()

	checkoutRaw := stripeCheckoutSessionEventRaw(t, map[string]any{
		"id":             "cs_no_payment_required",
		"object":         "checkout.session",
		"status":         "complete",
		"payment_status": "no_payment_required",
	})
	notification, err := parseStripeCheckoutSession(&stripe.Event{
		Data: &stripe.EventData{Raw: checkoutRaw},
	}, payment.ProviderStatusProcessing, "{}")
	if err != nil {
		t.Fatalf("parse checkout session: %v", err)
	}
	if notification != nil {
		t.Fatalf("notification = %#v, want nil", notification)
	}
}

// TestParseStripeCheckoutSessionKeepsAsyncFailureNotification supplies unpaid
// session JSON with a failure input observation. It expects a retained failed
// notification using the session ID when no expanded intent is present.
func TestParseStripeCheckoutSessionKeepsAsyncFailureNotification(t *testing.T) {
	t.Parallel()

	checkoutRaw := stripeCheckoutSessionEventRaw(t, map[string]any{
		"id":             "cs_async_failed",
		"object":         "checkout.session",
		"amount_total":   1292,
		"currency":       "cny",
		"payment_status": "unpaid",
		"metadata": map[string]string{
			"orderId": "sub2_async_failed",
		},
	})

	notification, err := parseStripeCheckoutSession(&stripe.Event{
		Data: &stripe.EventData{Raw: checkoutRaw},
	}, payment.ProviderStatusFailed, "{}")
	if err != nil {
		t.Fatalf("parse checkout session: %v", err)
	}
	if notification == nil {
		t.Fatal("notification should be present for async failure")
	}
	if notification.Status != payment.ProviderStatusFailed {
		t.Fatalf("status = %q, want failed", notification.Status)
	}
	if notification.TradeNo != "cs_async_failed" {
		t.Fatalf("trade no = %q, want checkout session id fallback", notification.TradeNo)
	}
}

// TestParseStripeEventOnlyTreatsTerminalCheckoutFailuresAsFailed supplies
// retryable intent and invoice failures, then an asynchronous checkout
// failure. It expects ignored attempt events and a failed notification for the
// closing checkout event.
func TestParseStripeEventOnlyTreatsTerminalCheckoutFailuresAsFailed(t *testing.T) {
	t.Parallel()

	for _, eventType := range []stripe.EventType{
		stripe.EventType(stripeEventPaymentFailed),
		stripe.EventType(stripeEventInvoiceFailed),
	} {
		notification, err := parseStripeEvent(&stripe.Event{Type: eventType}, "{}")
		if err != nil {
			t.Fatalf("parse retryable event %q: %v", eventType, err)
		}
		if notification != nil {
			t.Fatalf("retryable event %q notification = %#v, want nil", eventType, notification)
		}
	}

	checkoutRaw := stripeCheckoutSessionEventRaw(t, map[string]any{
		"id":             "cs_terminal_async_failure",
		"object":         "checkout.session",
		"amount_total":   1292,
		"currency":       "cny",
		"payment_status": "unpaid",
		"metadata": map[string]string{
			"orderId": "sub2_terminal_async_failure",
		},
	})
	notification, err := parseStripeEvent(&stripe.Event{
		Type: stripe.EventType(stripeEventCheckoutAsyncFailed),
		Data: &stripe.EventData{Raw: checkoutRaw},
	}, "{}")
	if err != nil {
		t.Fatalf("parse terminal checkout failure: %v", err)
	}
	if notification == nil || notification.Status != payment.ProviderStatusFailed {
		t.Fatalf("terminal checkout failure notification = %#v, want failed", notification)
	}
}

// TestStripeCheckoutInvoiceDocument supplies a session with paid expanded
// invoice and both links. It expects invoice document type, hosted destination
// and retained invoice identity and status from that expansion.
func TestStripeCheckoutInvoiceDocument(t *testing.T) {
	t.Parallel()

	doc := stripeCheckoutInvoiceDocument(&stripe.CheckoutSession{
		ID: "cs_123",
		Invoice: &stripe.Invoice{
			ID:               "in_123",
			Status:           stripe.InvoiceStatusPaid,
			HostedInvoiceURL: "https://stripe.example/invoice/in_123",
			InvoicePDF:       "https://stripe.example/invoice/in_123.pdf",
		},
	})

	if doc.Type != "invoice" {
		t.Fatalf("type = %q, want invoice", doc.Type)
	}
	if doc.URL != "https://stripe.example/invoice/in_123" {
		t.Fatalf("url = %q, want hosted invoice url", doc.URL)
	}
	if doc.InvoiceID != "in_123" || doc.InvoiceStatus != string(stripe.InvoiceStatusPaid) {
		t.Fatalf("invoice metadata = %#v", doc)
	}
}

// TestParseStripeInvoiceFallsBackToInvoiceIDAndAmountDue supplies an invoice
// with zero paid amount and no expanded intent. It expects due-money
// conversion, invoice trade identity and the failure observation passed into
// the parser.
func TestParseStripeInvoiceFallsBackToInvoiceIDAndAmountDue(t *testing.T) {
	t.Parallel()

	invoiceRaw := stripeInvoiceEventRaw(t, map[string]any{
		"id":          "in_due",
		"object":      "invoice",
		"amount_paid": 0,
		"amount_due":  8800,
		"status":      "open",
		"metadata": map[string]string{
			"orderId": "sub2_due",
		},
	})

	notification, err := parseStripeInvoice(&stripe.Event{
		Data: &stripe.EventData{Raw: invoiceRaw},
	}, payment.ProviderStatusFailed, "{}")
	if err != nil {
		t.Fatalf("parse invoice: %v", err)
	}

	if notification.TradeNo != "in_due" {
		t.Fatalf("trade no = %q, want %q", notification.TradeNo, "in_due")
	}
	if notification.Amount != 88 {
		t.Fatalf("amount = %.2f, want 88.00", notification.Amount)
	}
	if notification.Status != payment.ProviderStatusFailed {
		t.Fatalf("status = %q, want %q", notification.Status, payment.ProviderStatusFailed)
	}
}

// TestStripeInvoiceDocumentResponse compares hosted-plus-PDF, PDF-only and nil
// invoice fixtures. It checks trimmed selected destinations, raw individual
// link text, saved identity/status and the nil invoice response shape.
func TestStripeInvoiceDocumentResponse(t *testing.T) {
	t.Parallel()

	withHosted := stripeInvoiceDocumentResponse(&stripe.Invoice{
		ID:               "in_hosted",
		Status:           stripe.InvoiceStatusPaid,
		HostedInvoiceURL: " https://stripe.example/invoice/hosted ",
		InvoicePDF:       "https://stripe.example/invoice/hosted.pdf",
	})
	if withHosted.Type != "invoice" {
		t.Fatalf("type = %q, want invoice", withHosted.Type)
	}
	if withHosted.URL != "https://stripe.example/invoice/hosted" {
		t.Fatalf("url = %q, want hosted invoice url", withHosted.URL)
	}
	if withHosted.HostedInvoiceURL != " https://stripe.example/invoice/hosted " {
		t.Fatalf("hosted invoice url should preserve provider value")
	}
	if withHosted.InvoicePDF != "https://stripe.example/invoice/hosted.pdf" {
		t.Fatalf("invoice pdf = %q", withHosted.InvoicePDF)
	}
	if withHosted.InvoiceID != "in_hosted" {
		t.Fatalf("invoice id = %q", withHosted.InvoiceID)
	}
	if withHosted.InvoiceStatus != string(stripe.InvoiceStatusPaid) {
		t.Fatalf("invoice status = %q", withHosted.InvoiceStatus)
	}

	withPDF := stripeInvoiceDocumentResponse(&stripe.Invoice{
		ID:         "in_pdf",
		InvoicePDF: " https://stripe.example/invoice/pdf.pdf ",
	})
	if withPDF.URL != "https://stripe.example/invoice/pdf.pdf" {
		t.Fatalf("url = %q, want pdf fallback", withPDF.URL)
	}

	empty := stripeInvoiceDocumentResponse(nil)
	if empty == nil || empty.Type != "invoice" {
		t.Fatalf("nil invoice response = %#v", empty)
	}
}

// stripeInvoiceEventRaw marshals the supplied invoice object into fresh JSON
// fixture bytes and fails the test on encoding error. Parser cases provide
// these bytes directly and bypass signature verification.
func stripeInvoiceEventRaw(t *testing.T, invoice map[string]any) json.RawMessage {
	t.Helper()

	raw, err := json.Marshal(invoice)
	if err != nil {
		t.Fatalf("marshal invoice fixture: %v", err)
	}
	return raw
}

// stripeCheckoutSessionEventRaw marshals the supplied session object into
// fresh JSON fixture bytes and fails the test on encoding error. Parser cases
// provide these bytes directly and bypass signature verification.
func stripeCheckoutSessionEventRaw(t *testing.T, session map[string]any) json.RawMessage {
	t.Helper()

	raw, err := json.Marshal(session)
	if err != nil {
		t.Fatalf("marshal checkout session fixture: %v", err)
	}
	return raw
}

// stripeStringValues returns a fresh string slice preserving input order and
// replacing nil pointers with empty values. Parameter assertions use it to
// inspect expansions without modifying the original SDK pointer slice.
func stripeStringValues(values []*string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value == nil {
			out = append(out, "")
			continue
		}
		out = append(out, *value)
	}
	return out
}

// TestStripeRefundRetainsUnknownOutcome covers a lost response and an internal
// Stripe error after submission. Both leave refund preparation recoverable,
// while a definite pre-execution parameter rejection remains compensatable.
func TestStripeRefundRetainsUnknownOutcome(t *testing.T) {
	for _, tc := range []struct {
		name        string // scenario name
		status      int    // Stripe HTTP status
		code        string // Stripe error code
		wantUnknown bool   // outcome may already have been accepted
	}{
		{name: "lost reply", wantUnknown: true},
		{name: "internal error", status: 500, wantUnknown: true},
		{name: "already refunded", status: 400, code: "charge_already_refunded", wantUnknown: true},
		{name: "validation rejection", status: 400, code: "parameter_missing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method != http.MethodPost || req.URL.Path != "/v1/refunds" {
					http.NotFound(w, req)
					return
				}
				if tc.status == 0 {
					// Abort the connection after receiving the POST to reproduce
					// a transport failure with no authoritative Stripe result.
					panic(http.ErrAbortHandler)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error": map[string]string{"type": "invalid_request_error", "code": tc.code, "message": "refund fixture"},
				})
			}))
			defer server.Close()
			adapter := stripeHTTPFixture(t, server, nil)
			_, err := adapter.Refund(t.Context(), payment.RefundRequest{TradeNo: "pi_fixture", OrderID: "fixture", Amount: "42.60"})
			require.Error(t, err)
			require.Equal(t, tc.wantUnknown, errors.Is(err, payment.ErrRefundOutcomeUnknown))
		})
	}
}

// TestStripeQueryRefundMatchesExactOperation checks that recovery can find a
// unique success behind a newer unrelated refund. Ambiguous discovery and an
// exact reference with the wrong amount or time leave the result unverified.
// An exact reference can verify failure even though discovery only finds success.
func TestStripeQueryRefundMatchesExactOperation(t *testing.T) {
	const correct = `{"id":"re_match","created":1000,"amount":4260,"currency":"cny","payment_intent":"pi_fixture","status":"succeeded"}`
	const other = `{"id":"re_other","created":1001,"amount":100,"currency":"cny","payment_intent":"pi_fixture","status":"succeeded"}`
	const duplicate = `{"id":"re_duplicate","created":1001,"amount":4260,"currency":"cny","payment_intent":"pi_fixture","status":"succeeded"}`
	failed := strings.ReplaceAll(correct, "succeeded", "failed")
	older := strings.ReplaceAll(correct, "1000", "999")
	for _, tc := range []struct {
		name       string // scenario name
		response   string // Stripe response JSON
		refundID   string // saved refund identity, if known
		wantID     string // expected unique verified refund
		wantFailed bool   // terminal failure returned
	}{
		{name: "one matching success", response: `{"data":[` + other + `,` + correct + `],"has_more":false}`, wantID: "re_match"},
		{name: "multiple matches", response: `{"data":[` + duplicate + `,` + correct + `],"has_more":false}`},
		{name: "saved reference mismatch", response: other, refundID: "re_other"},
		{name: "reference matches", response: correct, refundID: "re_match", wantID: "re_match"},
		{name: "reference predates preparation", response: older, refundID: "re_match"},
		{name: "discovery excludes failed refund", response: `{"data":[` + failed + `],"has_more":false}`},
		{name: "exact reference confirms failure", response: failed, refundID: "re_match", wantID: "re_match", wantFailed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				expectedPath := "/v1/refunds"
				if tc.refundID != "" {
					expectedPath += "/" + tc.refundID
				} else if req.URL.Query().Get("payment_intent") != "pi_fixture" ||
					req.URL.Query().Get("created[gte]") != "1000" {
					http.Error(w, "missing discovery filters", http.StatusBadRequest)
					return
				}
				if req.Method != http.MethodGet || req.URL.Path != expectedPath {
					http.NotFound(w, req)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, tc.response)
			}))
			defer server.Close()
			adapter := stripeHTTPFixture(t, server, nil)
			response, err := adapter.QueryRefund(t.Context(), payment.RefundQueryRequest{
				TradeNo: "pi_fixture", Currency: "CNY", Amount: "42.60",
				RefundID: tc.refundID, EarliestCreatedAt: time.Unix(1000, 500),
			})
			if tc.wantID == "" {
				require.Error(t, err)
				require.Nil(t, response)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.wantID, response.RefundID)
			wantStatus := payment.ProviderStatusSuccess
			if tc.wantFailed {
				wantStatus = payment.ProviderStatusFailed
			}
			require.Equal(t, wantStatus, response.Status)
		})
	}
}

// stripeHTTPFixture routes Stripe SDK requests to the local test server.
func stripeHTTPFixture(t *testing.T, server *httptest.Server, options map[string]string) *Stripe {
	t.Helper()
	config := map[string]string{"currency": "CNY", "secretKey": "sk_test_fixture"}
	maps.Copy(config, options)
	adapter, err := NewStripe("42", config)
	require.NoError(t, err)
	backend := stripe.GetBackendWithConfig(stripe.APIBackend, &stripe.BackendConfig{
		HTTPClient:        server.Client(),
		URL:               stripe.String(server.URL),
		MaxNetworkRetries: stripe.Int64(0),
	})
	adapter.sc = stripe.NewClient(config["secretKey"], stripe.WithBackends(&stripe.Backends{API: backend}))
	adapter.initialized = true
	return adapter
}
