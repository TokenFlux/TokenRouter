package httpapi

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/gateway/modeldisplay"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/accessview"
)

// models_gemini_test.go compares the list and detail paths for projected
// single and composite Key model names.

// geminiCompositeAttrRepoStub records ForGroups batch calls during Gemini
// composite-key model listing tests.
type geminiCompositeAttrRepoStub struct {
	routing.ModelAttributeRepository
	batchedGroupIDs [][]int64 // recorded groupIDs slices passed to ForGroups
}

// targetDescriptionCatalog exposes the lookup identity in test metadata.
type targetDescriptionCatalog struct{ modeldisplay.Catalog }

// ForGroups records the requested group ID slice and returns an empty map.
func (r *geminiCompositeAttrRepoStub) ForGroups(_ context.Context, groupIDs []int64) (map[int64]*routing.ModelAttributeConfig, error) {
	r.batchedGroupIDs = append(r.batchedGroupIDs, append([]int64(nil), groupIDs...))
	return map[int64]*routing.ModelAttributeConfig{}, nil
}

// GeminiModel retains the target identity when the public name is rewritten.
func (targetDescriptionCatalog) GeminiModel(id string, _ bool) modeldisplay.GeminiModel {
	return modeldisplay.GeminiModel{Name: "models/" + id, Description: id, DisplayName: id}
}

// TestGeminiCatalogSingleHop tests the actual list and resource handlers.
// An exact source can also be a target. Wildcards only rewrite concrete names.
func TestGeminiCatalogSingleHop(t *testing.T) {
	key := prefaceKey()
	key.ModelMapping = map[string]string{"review": "b", "b": "c", "wild-*": "b", "missing": "absent"}
	backend := &modelsBackendStub{key: key}
	for _, id := range []string{"b", "c", "wild-one"} {
		backend.result.Models = append(backend.result.Models, routing.RequestableModel{ID: id, Protocols: []protocol.ProtocolID{protocol.ProtocolGeminiGenerateContent}})
	}
	handler := NewHandler(backend.sources(), targetDescriptionCatalog{})
	c, w := modelsContext()
	handler.GeminiV1BetaListModels(c)
	require.Equal(t, http.StatusOK, w.Code)
	require.JSONEq(t, `["models/b","models/c","models/wild-one","models/review"]`, gjson.Get(w.Body.String(), "models.#.name").Raw)
	for _, entry := range gjson.Get(w.Body.String(), "models").Array() {
		name := entry.Get("name").String()
		want := map[string]string{"models/b": "c", "models/c": "c", "models/wild-one": "b", "models/review": "b"}[name]
		require.Equal(t, want, entry.Get("description").String())
		c, one := modelsContext()
		c.Params = gin.Params{{Key: "model", Value: name[len("models/"):]}}
		c.Request = httptest.NewRequest(http.MethodGet, "/v1beta/models/"+c.Param("model"), nil)
		gatewayhttp.ApplyAPIKeyModelRedirect(c, key)
		handler.GeminiV1BetaGetModel(c)
		require.Equal(t, http.StatusOK, one.Code)
		require.JSONEq(t, entry.Raw, one.Body.String())
	}
	c, w = modelsContext()
	c.Params = gin.Params{{Key: "model", Value: "REVIEW"}}
	c.Request = httptest.NewRequest(http.MethodGet, "/v1beta/models/REVIEW", nil)
	gatewayhttp.ApplyAPIKeyModelRedirect(c, key)
	handler.GeminiV1BetaGetModel(c)
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, "b", gjson.Get(w.Body.String(), "description").String())
	c, w = modelsContext()
	c.Params = gin.Params{{Key: "model", Value: "wild-unlisted"}}
	c.Request = httptest.NewRequest(http.MethodGet, "/v1beta/models/"+c.Param("model"), nil)
	gatewayhttp.ApplyAPIKeyModelRedirect(c, key)
	handler.GeminiV1BetaGetModel(c)
	require.Equal(t, http.StatusNotFound, w.Code)
}

// TestGeminiSingleModelSelectsOnlyBoundTarget queries a composite alias,
// hidden custom-list model and missing prefix. Only the chosen binding's
// requested name and exact target reach selected resolution; full catalogue
// resolution stays unused.
func TestGeminiSingleModelSelectsOnlyBoundTarget(t *testing.T) {
	group := &routing.Group{ID: 7, Status: "active", AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolGeminiGenerateContent}, ModelsListConfig: accessview.GroupModelsListConfig{Enabled: true, Models: []string{"known"}}}
	other := &routing.Group{ID: 8, Status: "active", AllowedProtocols: group.AllowedProtocols}
	p := &modelsBackendStub{key: &apikey.APIKey{IsComposite: true, User: &identity.User{ID: 1}, ModelMapping: map[string]string{"alias": "known"}, CompositeGroups: []apikey.APIKeyCompositeGroup{{GroupID: 7, Prefix: "chosen", NormalizedPrefix: "chosen", Group: group}, {GroupID: 8, Prefix: "other", NormalizedPrefix: "other", Group: other}}}, byGroup: map[int64]routing.RequestableModelsResult{
		7: {Models: []routing.RequestableModel{{ID: "known", Protocols: group.AllowedProtocols}, {ID: "hidden", Protocols: group.AllowedProtocols}}},
	}}
	for _, tc := range []struct {
		name   string // requested public resource name
		status int    // expected HTTP response status
	}{{"chosen/alias", http.StatusOK}, {"chosen/hidden", http.StatusNotFound}, {"missing/known", http.StatusBadRequest}} {
		p.selectedModels = nil
		p.resolvedPlatforms = nil
		c, recorder := modelsContext()
		c.Params = gin.Params{{Key: "model", Value: "/" + tc.name}}
		c.Request = httptest.NewRequest(http.MethodGet, "/v1beta/models/"+tc.name, nil)
		selected, err := gatewayhttp.ResolveCompositeAPIKeyRequest(c, &apikey.APIKeyService{}, p.key)
		if err != nil {
			gatewayhttp.AbortCompositeKeyGoogleError(c, err)
		} else {
			gatewayhttp.ApplyAPIKeyModelRedirect(c, selected)
			p.key = selected
			NewHandler(p.sources(), &modelsCatalogStub{}).GeminiV1BetaGetModel(c)
		}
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
	NewHandler(openAIOnlyBackend.sources(), &modelsCatalogStub{}, attrSvc).GeminiV1BetaListModels(c)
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
	NewHandler(mixedBackend.sources(), &modelsCatalogStub{}, attrSvc).GeminiV1BetaListModels(cMixed)
	require.Equal(t, http.StatusOK, recorderMixed.Code)
	require.Equal(t, [][]int64{{20}}, attrRepo.batchedGroupIDs)
	require.Contains(t, recorderMixed.Body.String(), "models/gm/gemini-2.5-pro")
}
