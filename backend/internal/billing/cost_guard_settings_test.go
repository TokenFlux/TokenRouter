package billing

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/settings"
)

// cost_guard_settings_test.go tests guard settings, unit resolution and publication.

// costGuardSettingsReaderStub simulates persisted settings reads for
// CostGuardSettingsRuntime unit tests.
type costGuardSettingsReaderStub struct {
	values map[string]string // stored key-value settings
	err    error             // optional injected read error
	calls  atomic.Int64      // observed GetMultiple invocations
}

// GetMultiple returns a snapshot of the stubbed settings map or its injected error.
func (s *costGuardSettingsReaderStub) GetMultiple(_ context.Context, keys []string) (map[string]string, error) {
	s.calls.Add(1)
	if s.err != nil {
		return nil, s.err
	}
	out := make(map[string]string, len(s.values))
	for _, key := range keys {
		if value, ok := s.values[key]; ok {
			out[key] = value
		}
	}
	return out, nil
}

// TestParseAndValidateChatCostGuardSettings checks default fallback for missing
// or malformed entries and boundary enforcement on validation.
func TestParseAndValidateChatCostGuardSettings(t *testing.T) {
	def := ParseChatCostGuardSettings(nil)
	require.Equal(t, DefaultChatCostGuardSettings(), def)

	parsed := ParseChatCostGuardSettings(map[string]string{
		SettingKeyChatCostGuardEnabled:            "false",
		SettingKeyChatCostGuardMaxRequestCost:     "200.5",
		SettingKeyChatCostGuardOverdraftTolerance: "15",
		SettingKeyChatCostGuardEstimateMultiplier: "0.75",
	})
	require.False(t, parsed.Enabled)
	require.InDelta(t, 200.5, parsed.MaxRequestCost, 1e-8)
	require.InDelta(t, 15.0, parsed.OverdraftTolerance, 1e-8)
	require.InDelta(t, 0.75, parsed.EstimateMultiplier, 1e-8)

	// Out-of-range stored values fall back to their individual defaults.
	malformed := ParseChatCostGuardSettings(map[string]string{
		SettingKeyChatCostGuardMaxRequestCost:     "-5",
		SettingKeyChatCostGuardOverdraftTolerance: "not-a-number",
		SettingKeyChatCostGuardEstimateMultiplier: "99",
	})
	require.True(t, malformed.Enabled)
	require.Equal(t, 0.0, malformed.MaxRequestCost)
	require.Equal(t, DefaultChatCostGuardOverdraftTolerance, malformed.OverdraftTolerance)
	require.Equal(t, 1.0, malformed.EstimateMultiplier)

	require.NoError(t, ValidateChatCostGuardSettings(parsed))
	require.Error(t, ValidateChatCostGuardSettings(ChatCostGuardSettings{MaxRequestCost: -1, EstimateMultiplier: 1}))
	require.Error(t, ValidateChatCostGuardSettings(ChatCostGuardSettings{OverdraftTolerance: -0.1, EstimateMultiplier: 1}))
	require.Error(t, ValidateChatCostGuardSettings(ChatCostGuardSettings{EstimateMultiplier: 0.05}))
	require.Error(t, ValidateChatCostGuardSettings(ChatCostGuardSettings{EstimateMultiplier: 5.5}))
}

// TestCostGuardSettingsRuntimeCacheAndPublish verifies TTL caching, error
// fallback to defaults, and immediate visibility of administrative Publish calls.
func TestCostGuardSettingsRuntimeCacheAndPublish(t *testing.T) {
	reader := &costGuardSettingsReaderStub{
		values: map[string]string{
			SettingKeyChatCostGuardEnabled:            "true",
			SettingKeyChatCostGuardOverdraftTolerance: "10",
			SettingKeyChatCostGuardEstimateMultiplier: "1.2",
			settings.SettingKeyBalanceUnitName:        "积分",
			"balance_unit_name_localized":             `{"source":"积分","source_locale":"zh-Hans","translations":{"en":{"value":"Credits","source_revision":1}},"source_revision":1}`,
		},
	}
	rt := NewCostGuardSettingsRuntime(reader, nil)
	ctx := context.Background()

	got1 := rt.Get(ctx)
	got2 := rt.Get(ctx)
	require.Equal(t, int64(1), reader.calls.Load())
	require.InDelta(t, 10.0, got1.OverdraftTolerance, 1e-8)
	require.Equal(t, "Credits", got1.BalanceUnitName)
	require.Equal(t, got1, got2)

	published := ChatCostGuardSettings{
		BalanceUnitName:    "Points",
		Enabled:            false,
		MaxRequestCost:     50,
		OverdraftTolerance: 20,
		EstimateMultiplier: 0.8,
	}
	rt.Publish(published)
	require.Equal(t, published, rt.Get(ctx))
	require.Equal(t, int64(1), reader.calls.Load())

	// Storage error falls back to defaults and calls the warning hook.
	var warned atomic.Int64
	errReader := &costGuardSettingsReaderStub{err: errors.New("db unavailable")}
	errRt := NewCostGuardSettingsRuntime(errReader, func(string, ...any) { warned.Add(1) })
	require.Equal(t, DefaultChatCostGuardSettings(), errRt.Get(ctx))
	require.Equal(t, int64(1), warned.Load())
}

// TestSettingsParticipantPartialCostGuardUpdate verifies that updating an
// unrelated billing field does not trip cost guard validation and updating a
// cost guard field encodes only the submitted keys.
func TestSettingsParticipantPartialCostGuardUpdate(t *testing.T) {
	p := SettingsParticipant()

	prepared, err := p.Prepare(context.Background(), settings.Fields{
		"default_balance": json.RawMessage(`25.0`),
	}, nil)
	require.NoError(t, err)
	require.Contains(t, prepared.Values, SettingKeyDefaultBalance)
	require.NotContains(t, prepared.Values, SettingKeyChatCostGuardEnabled)
	require.NotContains(t, prepared.Values, SettingKeyChatCostGuardEstimateMultiplier)

	prepared, err = p.Prepare(context.Background(), settings.Fields{
		"chat_cost_guard_overdraft_tolerance": json.RawMessage(`12.5`),
	}, nil)
	require.NoError(t, err)
	require.Equal(t, map[string]string{
		SettingKeyChatCostGuardOverdraftTolerance: "12.50000000",
	}, prepared.Values)

	_, err = p.Prepare(context.Background(), settings.Fields{
		"chat_cost_guard_estimate_multiplier": json.RawMessage(`0.0`),
	}, nil)
	require.Error(t, err)
}
