package httpapi

import (
	"context"
	"net/http"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// geminiCompositeAttrRepoStub records ForGroups batch calls during Gemini
// composite-key model listing tests.
type geminiCompositeAttrRepoStub struct {
	routing.ModelAttributeRepository
	batchedGroupIDs [][]int64 // recorded groupIDs slices passed to ForGroups
}

// ForGroups records the requested group ID slice and returns an empty map.
func (r *geminiCompositeAttrRepoStub) ForGroups(_ context.Context, groupIDs []int64) (map[int64]*routing.ModelAttributeConfig, error) {
	r.batchedGroupIDs = append(r.batchedGroupIDs, append([]int64(nil), groupIDs...))
	return map[int64]*routing.ModelAttributeConfig{}, nil
}

// TestAppendAPIKeyAliasesToGeminiModelsJSON augments a resource with
// eligible, missing-target and wildcard mappings. The exact eligible alias
// inherits target description, and envelope pagination metadata survives the
// augmentation.
func TestAppendAPIKeyAliasesToGeminiModelsJSON(t *testing.T) {
	body := (&ModelsHandler{}).AppendAPIKeyAliasesToGeminiModelsJSON([]byte(`{
		"models":[{"name":"models/gemini-3.1-pro-preview","displayName":"Gemini Pro","description":"keep"}],
		"nextPageToken":"next"
	}`), map[string]string{
		"gemini-review": "gemini-3.1-pro-preview",
		"missing":       "gemini-missing",
		"wild-*":        "gemini-3.1-pro-preview",
	})

	require.Equal(t, int64(2), gjson.GetBytes(body, "models.#").Int())
	require.Equal(t, "models/gemini-review", gjson.GetBytes(body, "models.1.name").String())
	require.Equal(t, "gemini-review", gjson.GetBytes(body, "models.1.displayName").String())
	require.Equal(t, "keep", gjson.GetBytes(body, "models.1.description").String())
	require.Equal(t, "next", gjson.GetBytes(body, "nextPageToken").String())
}

// TestGeminiSingleModelSelectsOnlyBoundTarget queries a composite alias,
// hidden custom-list model and missing prefix. Only the chosen binding's
// requested name and exact target reach selected resolution; full catalogue
// resolution stays unused.
func TestGeminiSingleModelSelectsOnlyBoundTarget(t *testing.T) {
	group := &routing.Group{ID: 7, Status: "active", AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolGeminiGenerateContent}, ModelsListConfig: routing.GroupModelsListConfig{Enabled: true, Models: []string{"known"}}}
	other := &routing.Group{ID: 8, Status: "active", AllowedProtocols: group.AllowedProtocols}
	p := &modelsBackendStub{key: &apikey.APIKey{IsComposite: true, User: &identity.User{ID: 1}, ModelMapping: map[string]string{"alias": "known"}, CompositeGroups: []apikey.APIKeyCompositeGroup{{GroupID: 7, Prefix: "chosen", Group: group}, {GroupID: 8, Prefix: "other", Group: other}}}, byGroup: map[int64]routing.RequestableModelsResult{
		7: {Models: []routing.RequestableModel{{ID: "known", Protocols: group.AllowedProtocols}, {ID: "hidden", Protocols: group.AllowedProtocols}}},
	}}
	for _, tc := range []struct {
		name   string // requested public resource name
		status int    // expected HTTP response status
	}{{"chosen/alias", http.StatusOK}, {"chosen/hidden", http.StatusNotFound}, {"missing/known", http.StatusNotFound}} {
		p.selectedModels = nil
		p.resolvedPlatforms = nil
		c, recorder := modelsContext()
		c.Params = gin.Params{{Key: "model", Value: "/" + tc.name}}
		NewModelsHandler(p, &modelsCatalogStub{}).GeminiV1BetaGetModel(c)
		require.Equal(t, tc.status, recorder.Code)
		require.Zero(t, p.resolveCalls)
		if tc.name == "chosen/alias" {
			require.Equal(t, []string{"alias", "known"}, p.selectedModels)
			require.Len(t, p.resolvedPlatforms, 1)
			require.Contains(t, recorder.Body.String(), "models/chosen/alias")
		}
		if tc.name == "missing/known" {
			require.Empty(t, p.selectedModels)
		}
	}
}

// TestGeminiListModelsSkipsAttributePrimingForNonGeminiCompositeBindings
// verifies /v1beta/models skips ForGroups completely when composite bindings
// only allow OpenAI, and primes only Gemini-eligible bindings when mixed.
func TestGeminiListModelsSkipsAttributePrimingForNonGeminiCompositeBindings(t *testing.T) {
	openAIGroup := &routing.Group{
		ID:               10,
		Status:           "active",
		AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolOpenAIResponses},
	}
	geminiGroup := &routing.Group{
		ID:               20,
		Status:           "active",
		AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolGeminiGenerateContent},
	}

	attrRepo := &geminiCompositeAttrRepoStub{}
	attrSvc := &routing.ModelAttributeService{Repo: attrRepo}

	openAIOnlyBackend := &modelsBackendStub{
		key: &apikey.APIKey{
			IsComposite: true,
			User:        &identity.User{ID: 1},
			CompositeGroups: []apikey.APIKeyCompositeGroup{
				{GroupID: 10, Prefix: "oa", Group: openAIGroup},
			},
		},
	}
	c, recorder := modelsContext()
	NewModelsHandler(openAIOnlyBackend, &modelsCatalogStub{}, attrSvc).GeminiV1BetaListModels(c)
	require.Equal(t, http.StatusOK, recorder.Code)
	require.Empty(t, attrRepo.batchedGroupIDs, "OpenAI-only composite bindings must not trigger ForGroups on /v1beta/models")

	mixedBackend := &modelsBackendStub{
		key: &apikey.APIKey{
			IsComposite: true,
			User:        &identity.User{ID: 1},
			CompositeGroups: []apikey.APIKeyCompositeGroup{
				{GroupID: 10, Prefix: "oa", Group: openAIGroup},
				{GroupID: 20, Prefix: "gm", Group: geminiGroup},
			},
		},
		byGroup: map[int64]routing.RequestableModelsResult{
			20: {Models: []routing.RequestableModel{{ID: "gemini-2.5-pro", Protocols: geminiGroup.AllowedProtocols}}},
		},
	}
	cMixed, recorderMixed := modelsContext()
	NewModelsHandler(mixedBackend, &modelsCatalogStub{}, attrSvc).GeminiV1BetaListModels(cMixed)
	require.Equal(t, http.StatusOK, recorderMixed.Code)
	require.Equal(t, [][]int64{{20}}, attrRepo.batchedGroupIDs)
	require.Contains(t, recorderMixed.Body.String(), "models/gm/gemini-2.5-pro")
}
