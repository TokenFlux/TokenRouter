package adminapi

import (
	"encoding/json"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/require"
)

// schema_test.go checks the public argument rules derived from HTTP input
// types. Tests preserve partial updates, explicit null, dynamic maps, and
// required-field validation while also preventing undocumented administrative
// routes or invalid aliases from becoming available through the catalogue.

// schemaFixtureInput models the omission and binding rules used by management handlers.
type schemaFixtureInput struct {
	Name     string         `json:"name" binding:"required"` // required display label
	Enabled  *bool          `json:"enabled"`                 // optional admission switch
	Settings map[string]any `json:"settings"`                // dynamic provider settings
	IDs      []int64        `json:"ids"`                     // optional linked resource identifiers
}

// enumBindingInput mirrors optional HTTP string enums used by partial updates.
type enumBindingInput struct {
	Mode        string  `json:"mode" binding:"omitempty,oneof=none direct"`         // optional fallback selection
	Ordered     string  `json:"ordered" binding:"oneof=none direct,omitempty"`      // validation before empty omission
	PointerMode *string `json:"pointer_mode" binding:"omitempty,oneof=none direct"` // nullable patch selection
}

// customPatchFixture simulates a custom JSON unmarshaler supplying its own wire schema.
type customPatchFixture struct {
	Set   bool     // tracks explicit JSON presence
	Value *float64 // parsed optional numeric value
}

// knownMapFixture simulates a named map type with documented keys and open extensions.
type knownMapFixture map[string]any

// customSchemaContainer exercises both custom unmarshaler and known-key map schemas.
type customSchemaContainer struct {
	Patch  customPatchFixture `json:"patch"`  // nullable numeric custom unmarshaler
	Config knownMapFixture    `json:"config"` // map with known keys and open extensions
}

// UnmarshalJSON satisfies json.Unmarshaler for schema-fallback verification.
func (f *customPatchFixture) UnmarshalJSON(data []byte) error {
	f.Set = true
	return json.Unmarshal(data, &f.Value)
}

// JSONSchemaDefinition returns the nullable numeric wire schema consumed by adminapi.
func (customPatchFixture) JSONSchemaDefinition() map[string]any {
	return map[string]any{
		"type":        []string{"number", "null"},
		"description": "Optional numeric patch value.",
	}
}

// JSONSchemaDefinition describes known keys while permitting arbitrary compatibility keys.
func (knownMapFixture) JSONSchemaDefinition() map[string]any {
	return map[string]any{
		"type": []string{"object", "null"},
		"properties": map[string]any{
			"enabled": map[string]any{"type": "boolean"},
		},
		"additionalProperties": true,
	}
}

// TestArgumentsRetainHTTPBindingRules checks omission, null, scalar types, and extra
// fields against a registered input shape. Required Go JSON output fields do not
// accidentally become required partial-update inputs.
func TestArgumentsRetainHTTPBindingRules(t *testing.T) {
	op := &Operation{ID: "fixture.update", Input: Arguments("/api/v1/admin/fixture/:id", []string{"search"}, (*schemaFixtureInput)(nil))}
	for _, body := range []map[string]any{
		{"name": "one"},
		{"name": "one", "enabled": nil},
		{"name": "one", "settings": nil, "ids": nil},
		{"name": "one", "settings": map[string]any{}, "ids": []any{}},
		{"name": "one", "enabled": false, "settings": map[string]any{"custom": []any{float64(1), "value"}}},
	} {
		require.NoError(t, op.Validate(map[string]any{"path": map[string]any{"id": "1"}, "body": body}))
	}
	for _, arguments := range []map[string]any{
		{"path": map[string]any{"id": "1"}, "body": map[string]any{"enabled": true}},
		{"path": map[string]any{"id": "1"}, "body": map[string]any{"name": float64(1)}},
		{"path": map[string]any{"id": "1"}, "body": map[string]any{"name": "one", "unexpected": true}},
		{"path": map[string]any{"id": "1"}, "query": map[string]any{"unknown": "value"}},
	} {
		require.Error(t, op.Validate(arguments))
	}
}

// TestCatalogRejectsMissingRoutesAndInvalidAliases introduces an undocumented route,
// duplicate identity, and alias to a mutation. Each fails catalogue validation
// before any MCP tool can expose the inconsistent operation.
func TestCatalogRejectsMissingRoutesAndInvalidAliases(t *testing.T) {
	_, err := FromRoutes(gin.RoutesInfo{{Method: "POST", Path: "/api/v1/admin/unregistered-feature"}})
	require.ErrorContains(t, err, "missing management operation")
	_, err = NewCatalog([]*Operation{{ID: "same"}, {ID: "same"}})
	require.ErrorContains(t, err, "duplicate")
	_, err = NewCatalog([]*Operation{{ID: "read", ReadOnly: true, Alias: "write"}, {ID: "write"}})
	require.ErrorContains(t, err, "invalid management alias")
	for _, operation := range []*Operation{
		{ID: "stream", Response: ResponseSSE},
		{ID: "browser", Response: ResponseBrowser, BrowserPath: "https://external.invalid"},
		{ID: "unknown", Response: "custom"},
	} {
		_, err = NewCatalog([]*Operation{operation})
		require.Error(t, err)
	}
}

// TestOptionalEnumsMatchHTTPBinding compares actual Gin validation with catalogue admission.
// Empty optional values stay valid, while invalid nonempty values and later omitempty rules retain HTTP rejection.
func TestOptionalEnumsMatchHTTPBinding(t *testing.T) {
	op := &Operation{ID: "enum.update", Input: Arguments("/api/v1/admin/enum", nil, (*enumBindingInput)(nil))}
	for _, value := range []string{"", "none", "direct", "invalid"} {
		input := enumBindingInput{Mode: value, Ordered: "none"}
		httpErr := binding.Validator.ValidateStruct(input)
		mcpErr := op.Validate(map[string]any{"body": map[string]any{"mode": value, "ordered": "none"}})
		require.Equal(t, httpErr == nil, mcpErr == nil, value)
		ptrValue := value
		ptrInput := enumBindingInput{Ordered: "none", PointerMode: &ptrValue}
		ptrHTTPErr := binding.Validator.ValidateStruct(ptrInput)
		ptrMCPErr := op.Validate(map[string]any{"body": map[string]any{"ordered": "none", "pointer_mode": value}})
		require.Equal(t, ptrHTTPErr == nil, ptrMCPErr == nil, "pointer:"+value)
	}
	require.NoError(t, op.Validate(map[string]any{"body": map[string]any{"ordered": "none", "pointer_mode": nil}}))
	require.Error(t, op.Validate(map[string]any{"body": map[string]any{"mode": "none", "ordered": ""}}))
	require.NoError(t, op.Validate(map[string]any{"body": map[string]any{"ordered": "direct"}}))
}

// TestCustomSchemaDescriberAndQueryPatterns verifies that custom wire schemas
// override the generic unmarshaler fallback and query pattern properties accept
// matching dynamic parameter names while rejecting unrelated keys.
func TestCustomSchemaDescriberAndQueryPatterns(t *testing.T) {
	op := &Operation{
		ID: "fixture.custom",
		Input: ArgumentsWithQueryPatterns(
			"/api/v1/admin/fixture",
			[]string{"search"},
			map[string]*jsonschema.Schema{`^attr\[[1-9][0-9]*\]$`: {Type: "string"}},
			(*customSchemaContainer)(nil),
		),
	}
	require.NoError(t, op.Validate(map[string]any{
		"query": map[string]any{"search": "alice", "attr[12]": "vip"},
		"body":  map[string]any{"patch": float64(1.5), "config": map[string]any{"enabled": true, "extra_key": "ok"}},
	}))
	require.NoError(t, op.Validate(map[string]any{
		"body": map[string]any{"patch": nil, "config": nil},
	}))
	require.Error(t, op.Validate(map[string]any{
		"query": map[string]any{"attr[0]": "zero-not-allowed"},
	}))
	require.Error(t, op.Validate(map[string]any{
		"query": map[string]any{"unexpected": "1"},
	}))
	require.Error(t, op.Validate(map[string]any{
		"body": map[string]any{"patch": "not-a-number"},
	}))
	require.Error(t, op.Validate(map[string]any{
		"body": map[string]any{"config": map[string]any{"enabled": "not-a-bool"}},
	}))
}

// TestConditionalStepUpAndUpgradeDescription verifies input-sensitive requirements and original HTTP upgrade documentation.
// MCP aliases retain their ordinary query target without describing the WebSocket route as a JSON response.
func TestConditionalStepUpAndUpgradeDescription(t *testing.T) {
	condition := &jsonschema.Schema{Type: "object", Required: []string{"body"}, Properties: map[string]*jsonschema.Schema{
		"body": {Type: "object", Required: []string{"role"}, Properties: map[string]*jsonschema.Schema{"role": {Enum: []any{"admin"}}}},
	}}
	op := &Operation{ID: "users.change", Input: Arguments("/api/v1/admin/users", nil, nil), StepUpWhen: condition}
	require.True(t, op.RequiresStepUp(nil))
	require.False(t, op.RequiresStepUp(map[string]any{}))
	require.False(t, op.RequiresStepUp(map[string]any{"body": map[string]any{"role": "user"}}))
	require.True(t, op.RequiresStepUp(map[string]any{"body": map[string]any{"role": "admin"}}))
	target := &Operation{ID: "stats.get", Method: "GET", Path: "/api/v1/admin/stats", ReadOnly: true, Input: Arguments("/api/v1/admin/stats", nil, nil), Output: JSONResponse(nil)}
	upgrade := &Operation{ID: "stats.ws", Method: "GET", Path: "/api/v1/admin/stats/ws", ReadOnly: true, Alias: target.ID, HTTPUpgrade: "websocket", Input: Arguments("/api/v1/admin/stats/ws", nil, nil), Output: JSONResponse(nil)}
	catalogue, err := NewCatalog([]*Operation{target, upgrade})
	require.NoError(t, err)
	paths, ok := catalogue.OpenAPI()["paths"].(map[string]any)
	require.True(t, ok)
	route, ok := paths[upgrade.Path].(map[string]any)
	require.True(t, ok)
	entry, ok := route["get"].(map[string]any)
	require.True(t, ok)
	require.Equal(t, target.ID, entry["x-tokenrouter-mcp-alias"])
	require.Contains(t, entry["responses"], "101")
	require.NotContains(t, entry["responses"], "200")
}

// TestJSONNumberUsesNumericManagementSchema preserves decimal JSON input rather than exposing its Go string representation.
// Numeric limits pass management validation, while strings fail before reaching handlers expecting numeric configuration.
func TestJSONNumberUsesNumericManagementSchema(t *testing.T) {
	input := struct {
		Amount json.Number `json:"amount"` // exact decimal numeric limit
	}{}
	operation := &Operation{ID: "fixture.numeric", Input: Arguments("/api/v1/admin/numeric", nil, input)}
	require.NoError(t, operation.Validate(map[string]any{"body": map[string]any{"amount": float64(0.12345678)}}))
	require.Error(t, operation.Validate(map[string]any{"body": map[string]any{"amount": "0.12345678"}}))
}
