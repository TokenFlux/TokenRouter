package payment

import (
	"context"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// infini_scenario_test.go exercises Infini snapshot recording, configuration
// masking, option validation, and draft connection probes across
// order_snapshot.go, fulfillment.go, currency.go, configuration.go, and
// configuration_providers.go. Snapshot comparisons reject missing or mismatched
// merchant identifiers, while configuration checks enforce secret redaction,
// pending-order locks, and UUID probe routing.

// infiniDraftProbeStub simulates an Infini adapter during administrative
// connection tests without opening external network sockets.
type infiniDraftProbeStub struct {
	Provider        // unused adapter interface methods
	queried  string // received QueryOrder reference
	err      error  // configured QueryOrder result error
}

// QueryOrder records the probe reference and returns the configured error.
func (s *infiniDraftProbeStub) QueryOrder(_ context.Context, tradeNo string) (*QueryOrderResponse, error) {
	s.queried = tradeNo
	return nil, s.err
}

// TestInfiniOrderBinding verifies snapshot identity fields, currency defaults,
// and immutable upstream trade-reference enforcement on Infini orders.
// Conflicting merchant key_id, currency, or trade numbers are rejected before
// payment confirmation can mutate local order state.
func TestInfiniOrderBinding(t *testing.T) {
	selection := &InstanceSelection{
		ProviderKey: TypeInfini,
		InstanceID:  "27",
		PaymentMode: "popup",
		Config: map[string]string{
			"keyId":         "123456789ABCDEFGHJKLMNPQRSTUVWXY",
			"privateKey":    "pem-secret",
			"webhookSecret": "wh-secret",
		},
	}
	order := &Order{
		OutTradeNo:       "tr_20261201ABCD1234",
		ProviderSnapshot: BuildPaymentOrderProviderSnapshot(selection, CreateOrderRequest{}),
		PaymentTradeNo:   "ord_infini_001",
	}

	require.Equal(t, "123456789ABCDEFGHJKLMNPQRSTUVWXY", order.ProviderSnapshot["merchant_id"])
	require.Equal(t, DefaultInfiniPaymentCurrency, order.ProviderSnapshot["currency"])
	require.NotContains(t, order.ProviderSnapshot, "privateKey")
	require.NotContains(t, order.ProviderSnapshot, "webhookSecret")

	require.NoError(t, ValidateProviderSnapshotMetadata(order, TypeInfini, map[string]string{
		"key_id":   "123456789ABCDEFGHJKLMNPQRSTUVWXY",
		"currency": "usd",
	}))
	require.Error(t, ValidateProviderSnapshotMetadata(order, TypeInfini, map[string]string{
		"key_id":   "999999999ABCDEFGHJKLMNPQRSTUVWXY",
		"currency": "USD",
	}))
	require.Error(t, ValidateProviderSnapshotMetadata(order, TypeInfini, map[string]string{
		"key_id":   "123456789ABCDEFGHJKLMNPQRSTUVWXY",
		"currency": "EUR",
	}))
	missingKeyOrder := &Order{
		OutTradeNo: "tr_20261201ABCD1235",
		ProviderSnapshot: map[string]any{
			"schema_version": 2,
			"provider_key":   TypeInfini,
			"currency":       "USD",
		},
	}
	require.Error(t, ValidateProviderSnapshotMetadata(missingKeyOrder, TypeInfini, map[string]string{
		"key_id":   "123456789ABCDEFGHJKLMNPQRSTUVWXY",
		"currency": "USD",
	}))

	require.NoError(t, validatePaymentTradeNumber(order, TypeInfini, "ord_infini_001", nil))
	require.Error(t, validatePaymentTradeNumber(order, TypeInfini, "ord_infini_002", nil))
	require.Equal(t, "ord_infini_001", PaymentOrderQueryReference(order, nil))

	unconfirmed := &Order{
		OutTradeNo:       "tr_20261201ABCD9999",
		ProviderKey:      configPointer(TypeInfini),
		ProviderSnapshot: order.ProviderSnapshot,
	}
	require.Equal(t, "tr_20261201ABCD9999", PaymentOrderQueryReference(unconfirmed, nil))
}

// TestInfiniConfigurationAndDraftProbe verifies secret masking, pending-order
// field locks, option parsing, refund rejection, and synthetic UUID probing.
// Administrators never receive private signing secrets, and an upstream
// missing-order response confirms draft reachability.
func TestInfiniConfigurationAndDraftProbe(t *testing.T) {
	probe := &infiniDraftProbeStub{err: ErrProviderOrderNotFound}
	svc := NewConfigService(nil, nil, nil, nil, ConfigurationRuntime{
		CreateProvider: func(providerKey, _ string, _ map[string]string) (Provider, error) {
			require.Equal(t, TypeInfini, providerKey)
			return probe, nil
		},
	})

	masked := svc.ConfigDecryptAndMaskConfig(
		TypeInfini,
		`{"keyId":"123456789ABCDEFGHJKLMNPQRSTUVWXY","privateKey":"secret-pem","webhookSecret":"whsec","currency":"EUR","payMethods":"2,1","acceptLatePayment":"false"}`,
	)
	require.Equal(t, "123456789ABCDEFGHJKLMNPQRSTUVWXY", masked["keyId"])
	require.Equal(t, "EUR", masked["currency"])
	require.Equal(t, "2,1", masked["payMethods"])
	require.Equal(t, "false", masked["acceptLatePayment"])
	require.NotContains(t, masked, "privateKey")
	require.NotContains(t, masked, "webhookSecret")

	for _, protectedField := range []string{"keyId", "privateKey", "webhookSecret", "apiBase", "currency"} {
		require.True(t, ConfigHasPendingOrderProtectedConfigChange(
			TypeInfini,
			map[string]string{protectedField: "old-val"},
			map[string]string{protectedField: "new-val"},
		), "expected field %s to be protected while orders are in progress", protectedField)
	}
	require.False(t, ConfigHasPendingOrderProtectedConfigChange(
		TypeInfini,
		map[string]string{"merchantAlias": "Old Name", "payMethods": "1"},
		map[string]string{"merchantAlias": "New Name", "payMethods": "1,2"},
	))

	methods, err := ParseInfiniPayMethods("6, 1, 2, 1")
	require.NoError(t, err)
	require.Equal(t, []int{1, 2, 6}, methods)
	_, err = ParseInfiniPayMethods("1,4")
	require.Error(t, err)

	require.NoError(t, ConfigValidateInfiniOptions(map[string]string{"acceptLatePayment": "true", "payMethods": "1,3,5"}))
	require.Error(t, ConfigValidateInfiniOptions(map[string]string{"acceptLatePayment": "yes"}))

	require.NoError(t, ConfigValidateProviderRequest(TypeInfini, "Infini Prod", TypeInfini))
	require.Error(t, ConfigValidateProviderRequest(TypeInfini, "Infini Prod", TypeStripe))
	require.True(t, ConfigIsSupportedMethodFeeMethod(TypeInfini))
	require.Equal(t, "USD", ProviderConfigCurrency(TypeInfini, map[string]string{}))
	require.Equal(t, "JPY", ProviderConfigCurrency(TypeInfini, map[string]string{"currency": "jpy"}))

	_, err = svc.CreateProviderInstance(context.Background(), CreateProviderInstanceRequest{
		ProviderKey:    TypeInfini,
		Name:           "Infini",
		SupportedTypes: []string{TypeInfini},
		RefundEnabled:  true,
	})
	require.ErrorContains(t, err, "REFUND_UNSUPPORTED")

	res, err := svc.TestProviderDraft(context.Background(), TestProviderDraftRequest{
		ProviderKey: TypeInfini,
		Config:      map[string]string{"keyId": "123456789ABCDEFGHJKLMNPQRSTUVWXY"},
	})
	require.NoError(t, err)
	require.True(t, res.Reachable)
	_, uuidErr := uuid.Parse(probe.queried)
	require.NoError(t, uuidErr)
}
