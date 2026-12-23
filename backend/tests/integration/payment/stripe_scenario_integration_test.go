//go:build integration

package payment_test

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/payment"
	paymentpostgres "github.com/TokenFlux/TokenRouter/internal/payment/postgres"
	paymentadapter "github.com/TokenFlux/TokenRouter/internal/payment/provider"
	paymenttestkit "github.com/TokenFlux/TokenRouter/internal/payment/testkit"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/settings"
)

// stripe_scenario_integration_test.go checks billing requirements across
// configuration_limits.go, checkout.go and provider/stripe.go using PostgreSQL
// and the Stripe SDK pointed at a local HTTP fixture.

// TestStripeCheckoutBilling checks that a buyer can pay without an invoice
// even when the account has no usable email address.
func TestStripeCheckoutBilling(t *testing.T) {
	for _, tc := range []struct {
		name    string
		account string
		want    string
	}{
		{"real mailbox", "buyer@example.com", "buyer@example.com"},
		{"OAuth placeholder", "wechat-123@wechat-connect.invalid", ""},
		{"malformed address", "not-an-email", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testStripeCheckoutBilling(t, tc.account, tc.want)
		})
	}
}

// testStripeCheckoutBilling checks actual SDK fields for both missing and
// stale billing details. Empty email parameters must be omitted entirely.
func testStripeCheckoutBilling(t *testing.T, accountEmail, wantEmail string) {
	t.Helper()
	ctx := t.Context()
	client, _, existing := refundOrderFixture(t, payment.OrderStatusCompleted)
	instanceID, err := strconv.ParseInt(*existing.ProviderInstanceID, 10, 64)
	require.NoError(t, err)
	config := paymenttestkit.Configuration(client, &paymentFulfillmentSettingRepoStub{values: map[string]string{
		settings.SettingKeyPaymentEnabled:  "true",
		payment.SettingPaymentBaseCurrency: "USD",
	}}, nil)
	checkout := payment.NewCheckout(paymentpostgres.NewOrderStore(client), config,
		payment.NewDefaultLoadBalancer(paymentpostgres.NewInstanceStore(client), nil), nil,
		payment.CheckoutRuntime{
			User: func(context.Context, int64) (*payment.Buyer, error) {
				return &payment.Buyer{ID: existing.UserID, Status: payment.EntityStatusActive, Email: accountEmail}, nil
			},
			CreateProvider: paymentadapter.CreateProvider,
		})
	stripeAPIFixture(t, func(w http.ResponseWriter, r *http.Request) {
		assert.NoError(t, r.ParseForm())
		checkEmail := func(key string) {
			if wantEmail == "" {
				assert.NotContains(t, r.PostForm, key)
			} else {
				assert.Equal(t, wantEmail, r.PostForm.Get(key))
			}
		}
		switch r.URL.Path {
		case "/v1/customers":
			checkEmail("email")
			assert.NotContains(t, r.PostForm, "name")
			assert.NotContains(t, r.PostForm, "address[line1]")
			_, _ = io.WriteString(w, `{"id":"cus_test"}`)
		case "/v1/checkout/sessions":
			checkEmail("payment_intent_data[receipt_email]")
			assert.NotContains(t, r.PostForm, "invoice_creation[enabled]")
			_, _ = io.WriteString(w, `{"id":"cs_test","url":"https://checkout.stripe.test/pay"}`)
		default:
			http.NotFound(w, r)
		}
	})

	request := payment.CreateOrderRequest{
		UserID: existing.UserID, Amount: 20, PaymentType: payment.TypeStripe,
		ReturnURL: "https://site.example/payment/result", SrcHost: "site.example",
	}
	limits, err := config.GetAvailableMethodLimits(ctx)
	require.NoError(t, err)
	require.True(t, limits.Methods[payment.TypeStripe].BillingInfoRequired)
	_, err = checkout.CreateOrder(ctx, request)
	require.Equal(t, "BILLING_INFO_REQUIRED", apperror.Reason(err))

	_, err = config.UpdateProviderInstance(ctx, instanceID, payment.UpdateProviderInstanceRequest{
		Config: map[string]string{"autoCreateInvoice": "false"},
	})
	require.NoError(t, err)
	limits, err = config.GetAvailableMethodLimits(ctx)
	require.NoError(t, err)
	require.Contains(t, limits.Methods, payment.TypeStripe)
	require.False(t, limits.Methods[payment.TypeStripe].BillingInfoRequired)

	for _, info := range []*payment.BillingInfo{nil, {
		Name: "Old billing name", Email: "invalid", Address: &payment.BillingAddress{Line1: "Old address"},
	}} {
		request.BillingInfo = info
		created, err := checkout.CreateOrder(ctx, request)
		require.NoError(t, err)
		t.Cleanup(func() {
			require.NoError(t, client.PaymentOrder.DeleteOneID(created.OrderID).Exec(context.Background()))
		})
		order, err := client.PaymentOrder.Get(ctx, created.OrderID)
		require.NoError(t, err)
		require.Equal(t, accountEmail, order.UserEmail)
		require.Empty(t, order.BillingSnapshot)
		require.Equal(t, "cs_test", order.PaymentTradeNo)
	}
}
