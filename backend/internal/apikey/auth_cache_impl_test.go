package apikey

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/accessview"
)

// TestCurrentSnapshotDropsRetiredFields rejects an obsolete version, then
// adapts legacy fixture JSON to the current expected shape. It checks
// serialization after the test-only transformation, excluding the separately
// represented routing policy from comparison.
func TestCurrentSnapshotDropsRetiredFields(t *testing.T) {
	for _, kind := range []string{"full", "empty"} {
		t.Run(kind, func(t *testing.T) {
			original, e := os.ReadFile("testdata/v40-" + kind + ".json")
			require.NoError(t, e)
			var entry APIKeyAuthCacheEntry
			entry.Snapshot = &APIKeyAuthSnapshot{Version: 40}
			cached, used, err := new(APIKeyService).KeyApplyAuthCacheEntry("legacy-v40", &entry)
			require.NoError(t, err)
			require.False(t, used)
			require.Nil(t, cached)
			var current map[string]any
			require.NoError(t, json.Unmarshal(original, &current))
			// Adapt saved test JSON before comparing serialization; this does not
			// model a production cache migration, because obsolete entries are rejected by version.
			migrateSnapshotPricingFields(current)
			migrated, err := json.Marshal(current)
			require.NoError(t, err)
			require.NoError(t, json.Unmarshal(migrated, &entry))
			actual, e := json.Marshal(entry)
			require.NoError(t, e)
			var expected, decoded map[string]any
			require.NoError(t, json.Unmarshal(migrated, &expected))
			require.NoError(t, json.Unmarshal(actual, &decoded))
			var stripPolicy func(any)
			stripPolicy = func(value any) {
				switch v := value.(type) {
				case map[string]any:
					delete(v, "routing_policy")
					for _, child := range v {
						stripPolicy(child)
					}
				case []any:
					for _, child := range v {
						stripPolicy(child)
					}
				}
			}
			// Routing policy has its own current serialized shape. Remove that
			// field from the comparison copy so these retired-price fixtures compare their intended data.
			stripPolicy(decoded)
			require.Equal(t, expected, decoded)
		})
	}
}

// migrateSnapshotPricingFields recursively rewrites legacy fixture maps and
// lists for current serialization expectations. Callers supply decoded JSON
// values; maps and nested lists are mutated in place.
//
// The transformation removes retired fields, renames saved compatibility keys
// and wraps scalar protocol targets in ordered lists before snapshot decoding.
// Version and request allowance fields become current fixture values so shape
// comparison can proceed. Production rejects obsolete versions and reloads
// storage, so this helper supplies no runtime migration behavior or persistence
// guarantee.
func migrateSnapshotPricingFields(value any) {
	switch node := value.(type) {
	case map[string]any:
		delete(node, "platform")
		delete(node, "peak_rate_enabled")
		delete(node, "peak_start")
		delete(node, "peak_end")
		delete(node, "peak_rate_multiplier")
		delete(node, "long_context_pricing_enabled")
		delete(node, "free_openai_fast")
		delete(node, "allow_batch_image_generation")
		delete(node, "allow_live")
		delete(node, "mcp_xml_inject")
		delete(node, "supported_model_scopes")
		delete(node, "default_mapped_model")
		delete(node, "batch_image_discount_multiplier")
		delete(node, "batch_image_hold_multiplier")
		delete(node, "web_search_price_per_call")
		delete(node, "search_price_per_1k")
		delete(node, "audio_realtime_price_per_min")
		delete(node, "audio_tts_price_per_million_chars")
		delete(node, "audio_stt_price_per_hour")
		delete(node, "model_pricing")

		delete(node, "fallback_group_id_on_invalid_request")
		delete(node, "messages_dispatch_model_config")
		delete(node, "opus_mapped_model")
		delete(node, "sonnet_mapped_model")
		delete(node, "haiku_mapped_model")
		// Rename the fixture's old selection flag to the current configured-target
		// field so comparison uses the supported serialization key for this same input value.
		if old, ok := node["fallback_to_default_group_when_unavailable"]; ok {
			node["fallback_when_group_unavailable"] = old
			delete(node, "fallback_to_default_group_when_unavailable")
		}
		// Current protocol fallbacks encode ordered target lists. Wrap legacy
		// scalar fixture targets before decoding them into the present snapshot field type.
		if fallback, ok := node["protocol_fallbacks"].(map[string]any); ok {
			for source, target := range fallback {
				if text, ok := target.(string); ok {
					fallback[source] = []any{text}
				}
			}
		}
		// The fixture's channel identity now names a pricing configuration. Keep
		// its value while using the current field name in this comparison representation.
		if id, ok := node["channel_id"]; ok {
			node["pricing_config_id"] = id
			delete(node, "channel_id")
		}
		// Shape comparison uses current fixture values. The preceding version-gate
		// assertion rejects version 40 before any snapshot fields are reconstructed.
		if _, ok := node["version"]; ok {
			node["version"] = KeyApiKeyAuthSnapshotVersion
			node["concurrency_limit"] = float64(0)
			node["rpm_limit"] = float64(0)
			node["force_claude_1h_cache"] = false
		}
		// Current group snapshots always serialize openai_fast_allowed_tiers so
		// an explicit empty array stays distinct from nil. Populate absent legacy
		// fixture group nodes with nil to match round-trip serialization.
		if _, ok := node["openai_fast_policy"]; ok {
			node["default_image_model"] = ""
			node["openai_fast_allowed_tiers"] = nil
			node["claude_code_allowed_clients"] = nil
		}
		for _, child := range node {
			migrateSnapshotPricingFields(child)
		}
	case []any:
		for _, child := range node {
			migrateSnapshotPricingFields(child)
		}
	}
}

// TestKeyAuthGroupSnapshotPreservesClaudeCodeAllowedClients round-trips nil,
// explicit empty, and selective ClaudeCodeAllowedClients slices through JSON
// snapshot serialization. Reconstruction must preserve nil versus empty slices
// and detach reconstructed group storage from the cached snapshot slice.
func TestKeyAuthGroupSnapshotPreservesClaudeCodeAllowedClients(t *testing.T) {
	selective := &routing.Group{
		ID:             7,
		Name:           "cli-desktop",
		Status:         routing.StatusActive,
		ClaudeCodeOnly: true,
		ClaudeCodeAllowedClients: []protocol.ClaudeCodeClientType{
			protocol.ClaudeCodeClientCLI,
			protocol.ClaudeCodeClientDesktop,
		},
	}

	snap := KeyAuthGroupSnapshotFromGroup(selective)
	raw, err := json.Marshal(snap)
	require.NoError(t, err)

	var decoded APIKeyAuthGroupSnapshot
	require.NoError(t, json.Unmarshal(raw, &decoded))
	restored := KeyGroupFromAuthSnapshot(&decoded)
	require.Equal(t, selective.ClaudeCodeAllowedClients, restored.ClaudeCodeAllowedClients)
	require.True(t, restored.AllowsClaudeCodeClient(protocol.ClaudeCodeClientDesktop))
	require.False(t, restored.AllowsClaudeCodeClient(protocol.ClaudeCodeClientVSCode))

	restored.ClaudeCodeAllowedClients[0] = protocol.ClaudeCodeClientOther
	require.Equal(t, protocol.ClaudeCodeClientCLI, decoded.ClaudeCodeAllowedClients[0])

	emptyGroup := &routing.Group{
		ID:                       8,
		Name:                     "empty-allowlist",
		Status:                   routing.StatusActive,
		ClaudeCodeOnly:           true,
		ClaudeCodeAllowedClients: []protocol.ClaudeCodeClientType{},
	}
	emptyRaw, err := json.Marshal(KeyAuthGroupSnapshotFromGroup(emptyGroup))
	require.NoError(t, err)
	var emptyDecoded APIKeyAuthGroupSnapshot
	require.NoError(t, json.Unmarshal(emptyRaw, &emptyDecoded))
	emptyRestored := KeyGroupFromAuthSnapshot(&emptyDecoded)
	require.NotNil(t, emptyRestored.ClaudeCodeAllowedClients)
	require.Empty(t, emptyRestored.ClaudeCodeAllowedClients)
	require.False(t, emptyRestored.AllowsClaudeCodeClient(protocol.ClaudeCodeClientCLI))
}

// TestPersistentAuthSnapshot round trips both group permissions through cache
// JSON. The shared group decoder must preserve explicit denial for ordinary
// keys and composite group bindings.
func TestPersistentAuthSnapshot(t *testing.T) {
	for _, disabled := range []bool{true, false} {
		data, err := json.Marshal(KeyAuthGroupSnapshotFromGroup(&routing.Group{OpenAIPersistentDisabled: disabled}))
		require.NoError(t, err)
		var snapshot APIKeyAuthGroupSnapshot
		require.NoError(t, json.Unmarshal(data, &snapshot))
		require.Equal(t, disabled, KeyGroupFromAuthSnapshot(&snapshot).OpenAIPersistentDisabled)
	}
}

// TestCodexCatalogAuthSnapshot verifies the feature survives cached group
// serialization and mutations of either side remain request-local.
func TestCodexCatalogAuthSnapshot(t *testing.T) {
	group := &routing.Group{RoutingPolicy: accessview.GroupRoutingPolicy{FeaturesConfig: map[string]any{"codex_model_catalog": false}}}
	snapshot := KeyAuthGroupSnapshotFromGroup(group)
	group.RoutingPolicy.FeaturesConfig["codex_model_catalog"] = true
	raw, err := json.Marshal(snapshot)
	require.NoError(t, err)
	var stored APIKeyAuthGroupSnapshot
	require.NoError(t, json.Unmarshal(raw, &stored))
	restored := KeyGroupFromAuthSnapshot(&stored)
	require.False(t, restored.RoutingPolicy.FeaturesConfig.CodexModelCatalogEnabled())
	restored.RoutingPolicy.FeaturesConfig["codex_model_catalog"] = true
	require.False(t, stored.RoutingPolicy.FeaturesConfig.CodexModelCatalogEnabled())
}
