//go:build integration

package payment_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/ent/paymentorder"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	billingpostgres "github.com/TokenFlux/TokenRouter/internal/billing/postgres"
	"github.com/TokenFlux/TokenRouter/internal/payment"
	paymentpostgres "github.com/TokenFlux/TokenRouter/internal/payment/postgres"
	paymentadapter "github.com/TokenFlux/TokenRouter/internal/payment/provider"
	paymenttestkit "github.com/TokenFlux/TokenRouter/internal/payment/testkit"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/settings"
)

// infini_scenario_integration_test.go exercises Infini Acquiring v2 checkout
// failure classification, pending-order configuration locks, reconciliation
// selection, and concurrent webhook/query fulfillment against real PostgreSQL
// orders and billing redemption records.
//
// Uncertain creation results retain the committed pending row and block
// credential or currency mutations, while definite rejections mark the draft
// failed and release capacity. Competing webhook and query observations race on
// the database fulfillment lease so balances credit exactly once, including
// late-payment recovery from EXPIRED orders.

// infiniCreateErrorProvider simulates one submitted Infini checkout returning a
// classified failure after local draft persistence.
type infiniCreateErrorProvider struct {
	payment.Provider       // unused provider methods
	calls            int   // recorded CreatePayment invocations
	failure          error // configured checkout failure
}

// infiniCaptureCreateProvider records the exact CreatePaymentRequest sent to
// Infini and returns a deterministic hosted-checkout session response.
type infiniCaptureCreateProvider struct {
	payment.Provider                              // unused provider methods
	captured         payment.CreatePaymentRequest // last captured initiation payload
	tradeNo          string                       // synthetic upstream order ID
}

// CreatePayment counts one invocation and returns the configured failure.
func (p *infiniCreateErrorProvider) CreatePayment(context.Context, payment.CreatePaymentRequest) (*payment.CreatePaymentResponse, error) {
	p.calls++
	return nil, p.failure
}

// infiniIntegrationConfig builds a valid Infini configuration map with a freshly
// generated PKCS#8 Ed25519 private key for integration test instances.
func infiniIntegrationConfig(t *testing.T) map[string]string {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	require.NoError(t, err)
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	return map[string]string{
		"apiBase":           "https://openapi-sandbox.infini.money",
		"keyId":             "123456789ABCDEFGHJKLMNPQRSTUVWXY",
		"privateKey":        string(pemBytes),
		"webhookSecret":     "whsec_integration_fixture",
		"currency":          "USD",
		"acceptLatePayment": "true",
	}
}

// TestInfiniCreationFailureLifecycle verifies that unconfirmed Infini checkout
// errors preserve pending orders and credential locks, whereas definite
// rejections transition the order to FAILED and unblock configuration edits.
func TestInfiniCreationFailureLifecycle(t *testing.T) {
	cases := []struct {
		name    string // creation failure scenario name
		failure error  // simulated adapter error
		status  string // expected persisted order status
	}{
		{
			name:    "unconfirmed",
			failure: apperror.ServiceUnavailable(payment.CodePaymentCreateUnconfirmed, "unconfirmed infini checkout"),
			status:  payment.OrderStatusPending,
		},
		{
			name:    "rejected",
			failure: errors.New("infini checkout request was rejected (HTTP 401)"),
			status:  payment.OrderStatusFailed,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			client, _, existing := refundOrderFixture(t, payment.OrderStatusCompleted)
			instanceID, err := strconv.ParseInt(*existing.ProviderInstanceID, 10, 64)
			require.NoError(t, err)

			baseCfg := infiniIntegrationConfig(t)
			rawCfg, err := json.Marshal(baseCfg)
			require.NoError(t, err)

			_, err = client.PaymentProviderInstance.UpdateOneID(instanceID).
				SetProviderKey(payment.TypeInfini).
				SetSupportedTypes(payment.TypeInfini).
				SetPaymentMode("popup").
				SetRefundEnabled(false).
				SetConfig(string(rawCfg)).
				Save(ctx)
			require.NoError(t, err)

			config := paymenttestkit.Configuration(client, &paymentFulfillmentSettingRepoStub{values: map[string]string{
				settings.SettingKeyPaymentEnabled:   "true",
				payment.SettingEnabledPaymentTypes:  payment.TypeInfini,
				payment.SettingPaymentBaseCurrency:  "CNY",
				payment.SettingPaymentExchangeRates: `{"USD":7.25}`,
			}}, nil)
			provider := &infiniCreateErrorProvider{failure: tc.failure}
			checkout := payment.NewCheckout(
				paymentpostgres.NewOrderStore(client),
				config,
				payment.NewDefaultLoadBalancer(paymentpostgres.NewInstanceStore(client), nil),
				nil,
				payment.CheckoutRuntime{
					User: func(context.Context, int64) (*payment.Buyer, error) {
						return &payment.Buyer{ID: existing.UserID, Status: "active", Email: existing.UserEmail}, nil
					},
					CreateProvider: func(string, string, map[string]string) (payment.Provider, error) {
						return provider, nil
					},
				},
			)

			_, createErr := checkout.CreateOrder(ctx, payment.CreateOrderRequest{
				UserID:      existing.UserID,
				Amount:      20,
				PaymentType: payment.TypeInfini,
				ReturnURL:   "https://site.example/payment/result",
				SrcHost:     "site.example",
			})
			var appErr *apperror.ApplicationError
			require.ErrorAs(t, createErr, &appErr)

			current, err := client.PaymentOrder.Query().Where(
				paymentorder.UserIDEQ(existing.UserID),
				paymentorder.IDNEQ(existing.ID),
			).Only(ctx)
			require.NoError(t, err)
			// Delete the newly created order before outer fixture cleanup removes its
			// owning user and provider instance records.
			t.Cleanup(func() {
				cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				require.NoError(t, client.PaymentOrder.DeleteOneID(current.ID).Exec(cleanupCtx))
			})

			require.Equal(t, tc.status, current.Status)
			require.Empty(t, current.PaymentTradeNo)
			require.Equal(t, 1, provider.calls)

			pendingCount, err := config.ConfigCountPendingOrders(ctx, instanceID)
			require.NoError(t, err)
			_, updateErr := config.UpdateProviderInstance(ctx, instanceID, payment.UpdateProviderInstanceRequest{
				Config: map[string]string{"webhookSecret": "rotated-webhook-secret"},
			})
			if tc.status == payment.OrderStatusPending {
				require.Equal(t, payment.CodePaymentCreateUnconfirmed, appErr.Reason)
				require.Equal(t, strconv.FormatInt(current.ID, 10), appErr.Metadata["order_id"])
				require.Equal(t, current.OutTradeNo, appErr.Metadata["out_trade_no"])
				require.Equal(t, 1, pendingCount)
				require.Equal(t, "PENDING_ORDERS", apperror.Reason(updateErr))
				reconcileCandidates, recErr := paymentpostgres.NewOrderStore(client).PendingReconciliation(ctx, time.Now(), 20)
				require.NoError(t, recErr)
				require.Empty(t, reconcileCandidates)
			} else {
				require.Equal(t, "PAYMENT_GATEWAY_ERROR", appErr.Reason)
				require.Zero(t, pendingCount)
				require.NoError(t, updateErr)
			}

			_, err = config.UpdateProviderInstance(ctx, instanceID, payment.UpdateProviderInstanceRequest{
				SupportedTypes: []string{},
			})
			require.Equal(t, "VALIDATION_ERROR", apperror.Reason(err))

			refundEnabled := true
			_, err = config.UpdateProviderInstance(ctx, instanceID, payment.UpdateProviderInstanceRequest{
				RefundEnabled: &refundEnabled,
			})
			require.Equal(t, "REFUND_UNSUPPORTED", apperror.Reason(err))
		})
	}
}

// TestInfiniConcurrentAndLatePaymentCreditsOnce runs competing Infini webhook
// and Paid query observations against PostgreSQL for PENDING and EXPIRED orders.
// PendingReconciliation selects unexpired Infini rows, fulfillment credits the
// buyer balance once, and conflicting upstream order IDs are rejected.
func TestInfiniConcurrentAndLatePaymentCreditsOnce(t *testing.T) {
	for _, initialStatus := range []string{payment.OrderStatusPending, payment.OrderStatusExpired} {
		t.Run(initialStatus, func(t *testing.T) {
			ctx := context.Background()
			client, _, order := refundOrderFixture(t, initialStatus)
			instanceID, err := strconv.ParseInt(*order.ProviderInstanceID, 10, 64)
			require.NoError(t, err)

			cfg := infiniIntegrationConfig(t)
			encoded, err := json.Marshal(cfg)
			require.NoError(t, err)

			_, err = client.PaymentProviderInstance.UpdateOneID(instanceID).
				SetProviderKey(payment.TypeInfini).
				SetSupportedTypes(payment.TypeInfini).
				SetConfig(string(encoded)).
				SetRefundEnabled(false).
				Save(ctx)
			require.NoError(t, err)

			snapshot := payment.BuildPaymentOrderProviderSnapshot(&payment.InstanceSelection{
				ProviderKey: payment.TypeInfini,
				InstanceID:  *order.ProviderInstanceID,
				PaymentMode: "popup",
				Config:      cfg,
			}, payment.CreateOrderRequest{})
			order, err = client.PaymentOrder.UpdateOneID(order.ID).
				SetProviderKey(payment.TypeInfini).
				SetPaymentType(payment.TypeInfini).
				SetPaymentTradeNo("ord_infini_settled").
				SetProviderSnapshot(snapshot).
				ClearPaidAt().
				Save(ctx)
			require.NoError(t, err)

			adapter, err := paymentadapter.NewInfini(*order.ProviderInstanceID, cfg)
			require.NoError(t, err)

			notification := &payment.PaymentNotification{
				OrderID:  order.OutTradeNo,
				TradeNo:  "ord_infini_settled",
				Amount:   50,
				Status:   payment.NotificationStatusSuccess,
				Metadata: adapter.MerchantIdentityMetadata(),
			}
			repo := billingpostgres.NewRedeemCodeRepository(client)
			reader := &fulfillmentBalance{getByIDUser: &billing.UserSummary{ID: order.UserID}}
			mutations := billingpostgres.NewRedeemMutations(client, billingpostgres.RedeemWriters{Balances: billingpostgres.NewBalanceStore(client)})
			redeemer := billing.NewRedeemService(repo, reader, nil, nil, nil, mutations, nil, nil, billing.RedeemRuntime{})
			core := paymenttestkit.Fulfillment(client, redeemer, nil, nil)
			lifecycle := payment.NewOrderLifecycle(core, nil, nil)

			candidates, err := paymentpostgres.NewOrderStore(client).PendingReconciliation(ctx, time.Now(), 20)
			require.NoError(t, err)
			if initialStatus == payment.OrderStatusPending {
				require.Len(t, candidates, 1)
				require.Equal(t, order.ID, candidates[0].ID)
			}

			start := make(chan struct{})
			results := make(chan error, 2)
			// Race a verified webhook notification against a ProviderStatusPaid query
			// observation so both paths contend for the same PostgreSQL fulfillment lease.
			go func() {
				<-start
				results <- core.HandlePaymentNotification(ctx, notification, payment.TypeInfini)
			}()
			go func() {
				<-start
				_, queryApplyErr := lifecycle.ApplyQueriedPaymentStatus(
					ctx,
					paymentpostgres.OrderFromEntity(order),
					adapter,
					"ord_infini_settled",
					&payment.QueryOrderResponse{
						TradeNo:  "ord_infini_settled",
						Status:   payment.ProviderStatusPaid,
						Amount:   50,
						Metadata: adapter.MerchantIdentityMetadata(),
					},
				)
				results <- queryApplyErr
			}()
			close(start)

			for range 2 {
				if raceErr := <-results; raceErr != nil {
					require.Equal(t, "CONFLICT", apperror.Reason(raceErr))
				}
			}

			require.NoError(t, core.HandlePaymentNotification(ctx, notification, payment.TypeInfini))
			currentUser, err := client.User.Get(ctx, order.UserID)
			require.NoError(t, err)
			require.Equal(t, 150.0, currentUser.Balance)

			current, err := client.PaymentOrder.Get(ctx, order.ID)
			require.NoError(t, err)
			require.Equal(t, payment.OrderStatusCompleted, current.Status)

			notification.TradeNo = "ord_infini_conflict"
			require.ErrorContains(t, core.HandlePaymentNotification(ctx, notification, payment.TypeInfini), "conflicts")
		})
	}
}

// CreatePayment records req and returns a ready hosted cashier URL.
func (p *infiniCaptureCreateProvider) CreatePayment(_ context.Context, req payment.CreatePaymentRequest) (*payment.CreatePaymentResponse, error) {
	p.captured = req
	return &payment.CreatePaymentResponse{
		TradeNo: p.tradeNo,
		PayURL:  "https://checkout-sandbox.infini.money/pay/" + p.tradeNo,
	}, nil
}

// TestInfiniCrossCurrencyCheckoutAndFulfillment exercises a CNY-priced site
// initiating and fulfilling Infini USD orders through the payment runtime. It
// verifies missing-rate rejection before order creation, USD charge conversion,
// full CNY entitlement crediting, and CNY daily-limit enforcement after setting
// the USD exchange rate.
func TestInfiniCrossCurrencyCheckoutAndFulfillment(t *testing.T) {
	ctx := t.Context()
	client, _, existing := refundOrderFixture(t, payment.OrderStatusCompleted)
	instanceID, err := strconv.ParseInt(*existing.ProviderInstanceID, 10, 64)
	require.NoError(t, err)
	// Isolate today's daily-limit check from the completed seed order created by refundOrderFixture.
	_, err = client.PaymentOrder.UpdateOneID(existing.ID).
		SetPaidAt(time.Now().Add(-48 * time.Hour)).
		Save(ctx)
	require.NoError(t, err)

	baseCfg := infiniIntegrationConfig(t)
	rawCfg, err := json.Marshal(baseCfg)
	require.NoError(t, err)
	_, err = client.PaymentProviderInstance.UpdateOneID(instanceID).
		SetProviderKey(payment.TypeInfini).
		SetSupportedTypes(payment.TypeInfini).
		SetPaymentMode("popup").
		SetRefundEnabled(false).
		SetConfig(string(rawCfg)).
		Save(ctx)
	require.NoError(t, err)

	settingValues := map[string]string{
		settings.SettingKeyPaymentEnabled:  "true",
		payment.SettingEnabledPaymentTypes: payment.TypeInfini,
		payment.SettingPaymentBaseCurrency: "CNY",
		payment.SettingBalanceRechargeMult: "2",
		payment.SettingDailyRechargeLimit:  "150",
		payment.SettingPaymentMethodFees:   `{"infini":{"enabled":true,"fixed_fee":0.30,"fee_rate":2.9}}`,
	}
	config := paymenttestkit.Configuration(client, &paymentFulfillmentSettingRepoStub{values: settingValues}, nil)
	capture := &infiniCaptureCreateProvider{tradeNo: "ord_infini_fx_001"}
	checkout := payment.NewCheckout(
		paymentpostgres.NewOrderStore(client),
		config,
		payment.NewDefaultLoadBalancer(paymentpostgres.NewInstanceStore(client), nil),
		nil,
		payment.CheckoutRuntime{
			User: func(context.Context, int64) (*payment.Buyer, error) {
				return &payment.Buyer{ID: existing.UserID, Status: "active", Email: existing.UserEmail}, nil
			},
			CreateProvider: func(string, string, map[string]string) (payment.Provider, error) {
				return capture, nil
			},
		},
	)

	// 1. Missing USD rate fails closed before any local order or upstream call.
	_, missingErr := checkout.CreateOrder(ctx, payment.CreateOrderRequest{
		UserID:      existing.UserID,
		Amount:      100,
		PaymentType: payment.TypeInfini,
		ReturnURL:   "https://site.example/payment/result",
		SrcHost:     "site.example",
	})
	require.Equal(t, payment.CodePaymentCurrencyRateMissing, apperror.Reason(missingErr))
	require.Empty(t, capture.captured.Amount)

	// 2. Configure 1 USD = 7.25 CNY: 100 CNY -> 13.79 USD base + 0.30 fixed + 0.40 (2.9%) = 14.49 USD.
	settingValues[payment.SettingPaymentExchangeRates] = `{"USD":7.25}`
	before, err := client.PaymentOrder.Query().Count(ctx)
	require.NoError(t, err)
	expected := 14.48
	_, err = checkout.CreateOrder(ctx, payment.CreateOrderRequest{
		UserID: existing.UserID, Amount: 100, PaymentType: payment.TypeInfini, ExpectedPayAmount: &expected, ExpectedCurrency: "USD",
	})
	require.Equal(t, "PAYMENT_QUOTE_CHANGED", apperror.Reason(err))
	after, err := client.PaymentOrder.Query().Count(ctx)
	require.NoError(t, err)
	require.Equal(t, before, after)
	require.Empty(t, capture.captured.Amount)
	expected = 14.49
	created, err := checkout.CreateOrder(ctx, payment.CreateOrderRequest{
		ExpectedPayAmount: &expected, ExpectedCurrency: "USD",
		UserID:      existing.UserID,
		Amount:      100,
		PaymentType: payment.TypeInfini,
		ReturnURL:   "https://site.example/payment/result",
		SrcHost:     "site.example",
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = client.PaymentOrder.DeleteOneID(created.OrderID).Exec(cleanupCtx)
	})
	require.Equal(t, 200.0, created.Amount)
	require.Equal(t, "USD", created.Currency)
	require.Equal(t, 14.49, created.PayAmount)
	require.Equal(t, "14.49", capture.captured.Amount)
	require.Equal(t, "TokenRouter 13.79 USD", capture.captured.Subject)

	settingValues[payment.SettingPaymentExchangeRates] = `{"USD":6.66}`
	// 3. Fulfill via signed webhook metadata and verify 200 balance credit + CNY daily limit enforcement.
	adapter, err := paymentadapter.NewInfini(*existing.ProviderInstanceID, baseCfg)
	require.NoError(t, err)
	persisted, err := client.PaymentOrder.Get(ctx, created.OrderID)
	require.NoError(t, err)
	repo := billingpostgres.NewRedeemCodeRepository(client)
	reader := &fulfillmentBalance{getByIDUser: &billing.UserSummary{ID: existing.UserID}}
	mutations := billingpostgres.NewRedeemMutations(client, billingpostgres.RedeemWriters{Balances: billingpostgres.NewBalanceStore(client)})
	redeemer := billing.NewRedeemService(repo, reader, nil, nil, nil, mutations, nil, nil, billing.RedeemRuntime{})
	core := paymenttestkit.Fulfillment(client, redeemer, nil, nil)

	require.NoError(t, core.HandlePaymentNotification(ctx, &payment.PaymentNotification{
		OrderID:  persisted.OutTradeNo,
		TradeNo:  "ord_infini_fx_001",
		Amount:   14.49,
		Status:   payment.NotificationStatusSuccess,
		Metadata: adapter.MerchantIdentityMetadata(),
	}, payment.TypeInfini))

	updatedUser, err := client.User.Get(ctx, existing.UserID)
	require.NoError(t, err)
	// refundOrderFixture initializes user balance at 100; 100 CNY * 2 multiplier adds 200 -> 300.
	require.Equal(t, 300.0, updatedUser.Balance)

	// Daily limit is 150 CNY and 100 CNY was just spent (even though PayAmount was 14.49 USD),
	// so another 60 CNY order must hit DAILY_LIMIT_EXCEEDED with 50.00 remaining!
	_, limitErr := checkout.CreateOrder(ctx, payment.CreateOrderRequest{
		UserID:      existing.UserID,
		Amount:      60,
		PaymentType: payment.TypeInfini,
		ReturnURL:   "https://site.example/payment/result",
		SrcHost:     "site.example",
	})
	require.Equal(t, "DAILY_LIMIT_EXCEEDED", apperror.Reason(limitErr))
	require.Equal(t, "50.00", apperror.FromError(limitErr).Metadata["remaining"])
}
