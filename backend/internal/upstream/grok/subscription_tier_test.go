package grok

import (
	"encoding/base64"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/upstream/usageview"
)

// TestMapJWTSubscriptionTierNumber enumerates the locally mapped numeric
// tiers and an unknown ID. It asserts each recognized label and the unknown
// ID's decimal representation, covering metadata interpretation without token
// verification.
func TestMapJWTSubscriptionTierNumber(t *testing.T) {
	t.Parallel()

	require.Equal(t, "free", MapJWTSubscriptionTier(0))
	require.Equal(t, "supergrok", MapJWTSubscriptionTier(1))
	require.Equal(t, "x_basic", MapJWTSubscriptionTier(2))
	require.Equal(t, "x_premium", MapJWTSubscriptionTier(3))
	require.Equal(t, "x_premium_plus", MapJWTSubscriptionTier(4))
	require.Equal(t, "supergrok_heavy", MapJWTSubscriptionTier(5))
	require.Equal(t, "supergrok_lite", MapJWTSubscriptionTier(6))
	require.Equal(t, "supergrok_plus", MapJWTSubscriptionTier(7))
	require.Equal(t, "9", MapJWTSubscriptionTier(9))
}

// TestNormalizeSubscriptionTierAliases supplies case, whitespace, hyphen,
// compact-name, and display-name variants. It asserts each listed alias
// resolves to its local canonical tier label, including ambiguous Pro and
// clear Lite signals.
func TestNormalizeSubscriptionTierAliases(t *testing.T) {
	t.Parallel()

	require.Equal(t, "free", NormalizeSubscriptionTier("Free"))
	require.Equal(t, "free", NormalizeSubscriptionTier(" FREE "))
	require.Equal(t, "supergrok", NormalizeSubscriptionTier("SuperGrok"))
	require.Equal(t, "supergrok_heavy", NormalizeSubscriptionTier("SuperGrok Heavy"))
	require.Equal(t, "supergrok_pro", NormalizeSubscriptionTier("SuperGrokPro"))
	require.Equal(t, "supergrok_lite", NormalizeSubscriptionTier("SuperGrok Lite"))
	require.Equal(t, "supergrok_lite", NormalizeSubscriptionTier("SuperGrokLite"))
	require.Equal(t, "x_basic", NormalizeSubscriptionTier("X Basic"))
	require.Equal(t, "free", NormalizeSubscriptionTier("free-tier"))
	require.Equal(t, "free", NormalizeSubscriptionTier("free_tier"))
	require.Equal(t, "free", NormalizeSubscriptionTier("grok-basic"))
	require.Equal(t, "free", NormalizeSubscriptionTier("grok_basic"))
	require.Equal(t, "supergrok_lite", NormalizeSubscriptionTier("supergrok_lite"))
}

// TestSubscriptionTierFromJWTUsesNumericClaim constructs unverified JWT-
// shaped fixtures with numeric tiers and missing claims. It asserts known
// numeric labels, missing-tier emptiness, and malformed-token emptiness for
// the metadata reader.
func TestSubscriptionTierFromJWTUsesNumericClaim(t *testing.T) {
	t.Parallel()

	require.Equal(t, "supergrok_heavy", SubscriptionTierFromJWT(jwtWithClaims(t, map[string]any{"tier": 5})))
	require.Equal(t, "free", SubscriptionTierFromJWT(jwtWithClaims(t, map[string]any{"tier": 0})))
	require.Equal(t, "supergrok_lite", SubscriptionTierFromJWT(jwtWithClaims(t, map[string]any{"tier": 6})))
	require.Empty(t, SubscriptionTierFromJWT(jwtWithClaims(t, map[string]any{"sub": "user"})))
	require.Empty(t, SubscriptionTierFromJWT("not-a-jwt"))
}

// TestCanonicalGrokPlanUsesOnlyGrok45ResponsesWindow combines tier labels,
// billing limits, model windows, and freshness times. It asserts Heavy
// inference uses qualifying current or carried evidence, clear Free stays
// Free, and stale or other-model windows cannot upgrade ambiguous tiers.
func TestCanonicalGrokPlanUsesOnlyGrok45ResponsesWindow(t *testing.T) {
	t.Parallel()

	zero := float64(0)
	heavyReq, heavyTok := int64(8300), int64(53_000_000)
	superReq, superTok := int64(900), int64(15_000_000)
	fresh := time.Now().UTC().Format(time.RFC3339)
	stale := time.Now().Add(-GrokQuotaSignalMaxAge - time.Hour).UTC().Format(time.RFC3339)

	require.Equal(t, "supergrok", CanonicalGrokPlan(&zero, "SuperGrokPro", nil))
	require.Equal(t, "supergrok", CanonicalGrokPlan(&zero, "SuperGrok", nil))
	require.Equal(t, "supergrok_heavy", CanonicalGrokPlan(&zero, "SuperGrok Heavy", nil))
	require.Empty(t, CanonicalGrokPlan(&zero, "", nil))
	require.Equal(t, "free", CanonicalGrokPlan(&zero, "free", nil))

	require.Equal(t, "supergrok_heavy", CanonicalGrokPlan(&zero, "SuperGrokPro", &usageview.QuotaSnapshot{
		Model: "grok-4.5",

		Requests: &usageview.QuotaWindow{Limit: &heavyReq},

		Tokens: &usageview.QuotaWindow{Limit: &heavyTok},

		LastHeadersSeenAt: fresh,
	}))
	require.Equal(t, "supergrok", CanonicalGrokPlan(&zero, "SuperGrokPro", &usageview.QuotaSnapshot{
		Model: "grok-4.6",

		Requests: &usageview.QuotaWindow{Limit: &heavyReq},

		Tokens: &usageview.QuotaWindow{Limit: &heavyTok},

		LastHeadersSeenAt: fresh,
	}))
	require.Equal(t, "supergrok", CanonicalGrokPlan(&zero, "SuperGrokPro", &usageview.QuotaSnapshot{
		Requests:          &usageview.QuotaWindow{Limit: &heavyReq},
		Tokens:            &usageview.QuotaWindow{Limit: &heavyTok},
		LastHeadersSeenAt: fresh,
	}))
	require.Equal(t, "supergrok", CanonicalGrokPlan(&zero, "SuperGrokPro", &usageview.QuotaSnapshot{
		Model: "grok-4.5",

		Requests: &usageview.QuotaWindow{Limit: &superReq},

		Tokens: &usageview.QuotaWindow{Limit: &superTok},

		LastHeadersSeenAt: fresh,
	}))
	require.Equal(t, "supergrok", CanonicalGrokPlan(&zero, "SuperGrokPro", &usageview.QuotaSnapshot{
		Model:             "grok-4.5",
		Requests:          &usageview.QuotaWindow{Limit: &heavyReq},
		LastHeadersSeenAt: stale,
	}))
	require.Equal(t, "supergrok_heavy", CanonicalGrokPlan(&zero, "SuperGrokPro", &usageview.QuotaSnapshot{
		Model: "grok-4.6",

		Requests: &usageview.QuotaWindow{Limit: &superReq},

		PlanFrom45Responses: "supergrok_heavy",

		PlanFrom45ResponsesAt: fresh,
	}))
	require.Equal(t, "free", CanonicalGrokPlan(&zero, "free", &usageview.QuotaSnapshot{
		Model:             "grok-4.5",
		Requests:          &usageview.QuotaWindow{Limit: &heavyReq},
		LastHeadersSeenAt: fresh,
	}))
	heavyCents := float64(SuperGrokHeavyLimitCents)
	require.Equal(t, "supergrok_heavy", CanonicalGrokPlan(&heavyCents, "SuperGrokPro", nil))
}

// TestApplyGrok45ResponsesPlanSignalCarriesHint records a Heavy-sized Grok
// 4.5 window, then observes another model. It asserts the inferred Heavy
// label and its originating timestamp are carried into the later snapshot.
func TestApplyGrok45ResponsesPlanSignalCarriesHint(t *testing.T) {
	t.Parallel()

	heavyReq := int64(8300)
	fresh := time.Now().UTC().Format(time.RFC3339)
	prev := &usageview.QuotaSnapshot{
		Model:             "grok-4.5",
		Requests:          &usageview.QuotaWindow{Limit: &heavyReq},
		LastHeadersSeenAt: fresh,
	}
	ApplyGrok45ResponsesPlanSignal(prev, nil)
	require.Equal(t, "supergrok_heavy", prev.PlanFrom45Responses)

	next := &usageview.QuotaSnapshot{
		Model:             "grok-4.6",
		Requests:          &usageview.QuotaWindow{Limit: int64Ptr(100)},
		LastHeadersSeenAt: fresh,
	}
	ApplyGrok45ResponsesPlanSignal(next, prev)
	require.Equal(t, "supergrok_heavy", next.PlanFrom45Responses)
	require.Equal(t, prev.PlanFrom45ResponsesAt, next.PlanFrom45ResponsesAt)
}

// int64Ptr returns a pointer to one integer for quota-limit test fixtures.
func int64Ptr(v int64) *int64 { return &v }

// jwtWithClaims encodes fixture claims as a JWT-shaped string with fixed
// header and signature text. It fails the test on marshal error and supplies
// no real signature, matching the metadata decoder's unverified input scope.
func jwtWithClaims(t *testing.T, claims map[string]any) string {
	t.Helper()
	payload, err := json.Marshal(claims)
	require.NoError(t, err)
	return "header." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"
}
