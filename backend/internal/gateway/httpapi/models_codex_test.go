package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/accessview"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// models_codex_test.go verifies the public catalog and the actual encoder
// capabilities required to select a model through a particular Key.

// subscribedCatalog binds an authoritative plan to the ordinary model fixture.
type subscribedCatalog struct {
	*modelsBackendStub
	subscription *billing.UserSubscription // requested subscription, possibly revoked
}

// PreferredSubscription returns only the plan available for this Key.
func (p subscribedCatalog) PreferredSubscription(*gin.Context) (*billing.UserSubscription, bool) {
	return p.subscription, p.subscription != nil
}

// codingTarget supplies a final service identity independently of the public ID.
func codingTarget(model string) modelrules.Target {
	return modelrules.Target{Model: model, Platform: "openai", ProviderType: "apikey", ClientProtocol: "openai_responses", UpstreamProtocol: "openai_responses"}
}

// codingAttributes supplies positive capabilities plus a modality which must
// not escape into the Codex enum.
func codingAttributes(_ string) modelcatalog.Attributes {
	return modelcatalog.Attributes{
		DisplayName: new("Coding"), Context: new(64000), InputLimit: new(60000),
		InputModalities: new([]string{"text", "pdf", "image", "audio"}), OutputModalities: new([]string{"text"}),
		Reasoning: new(true), ToolCall: new(true), DefaultReasoningEffort: new("medium"),
		ReasoningOptions: new([]modelcatalog.ReasoningOption{{Type: "effort", Values: []*string{new("low"), new("medium"), new("high"), new("max")}}}),
	}
}

// codingListRequest exercises the public handler without an upstream reader.
func codingListRequest(p *modelsBackendStub, service *routing.ModelAttributeService, path, ua, originator string) *httptest.ResponseRecorder {
	c, w := modelsContext()
	c.Request = httptest.NewRequest(http.MethodGet, path, nil)
	c.Request.Header.Set("User-Agent", ua)
	c.Request.Header.Set("Originator", originator)
	NewModelsHandler(p, gatewayprovider.ModelDisplayCatalogue{}, service).Models(c)
	return w
}

// TestCodexCatalogWire checks negotiation, visibility, field allowlisting,
// filtered capabilities, public aliases, and branch-local request counts.
func TestCodexCatalogWire(t *testing.T) {
	key := prefaceKey()
	key.ModelMapping = map[string]string{"review": "alias", "missing": "hidden", "a*": "hidden", "al*": "real"}
	key.Group.ModelsListConfig = accessview.GroupModelsListConfig{Enabled: true, Models: []string{"real", "alias", "real"}}
	key.Group.MaxReasoningEffort = "high"
	key.Group.ReasoningEffortMappings = []accessview.ReasoningEffortMapping{{From: "low", To: "medium", Model: "real"}}
	p := &modelsBackendStub{key: key, result: routing.RequestableModelsResult{Models: []routing.RequestableModel{
		{ID: "alias", Routes: []routing.RequestableRoute{{Target: codingTarget("unrelated")}}},
		{ID: "hidden", Routes: []routing.RequestableRoute{{Target: codingTarget("hidden")}}},
		{ID: "real", GroupMappedModel: "real", Routes: []routing.RequestableRoute{{Target: codingTarget("gpt-5.5")}}},
	}}}
	service := &routing.ModelAttributeService{Catalog: routing.ModelAttributeCatalog{Lookup: codingAttributes}}
	for _, tc := range []struct {
		path, ua, origin string
		standard, codex  bool
	}{
		{"/v1/models", "codex_exec/0.177.4", "", true, false},
		{"/models?client_version=0.177.4", "other", "", true, false},
		{"/models?client_version=bad", "codex_exec/0.177.4", "", true, false},
		{"/v1/models?client_version=0.177.4", "tr_lab/0.178.0", "tr_lab", true, false},
		{"/v1/models?client_version=0.177.4", "tr_lab/0.177.4 (Linux)", "tr_lab", true, true},
		{"/models?client_version=0.177.4", "codex_exec/0.177.4", "", true, true},
		{"/v1/models?format=codex", "", "", false, true},
		{"/models?format=codex&client_version=0.172.0", "", "", false, true},
	} {
		p.resolveCalls = 0
		w := codingListRequest(p, service, tc.path, tc.ua, tc.origin)
		require.Equal(t, http.StatusOK, w.Code)
		require.Equal(t, "private, no-store", w.Header().Get("Cache-Control"))
		require.Equal(t, 1, p.resolveCalls)
		body := gjson.Parse(w.Body.String())
		require.Equal(t, tc.standard, body.Get("data").Exists())
		require.Equal(t, tc.codex, body.Get("models").Exists(), tc.path)
		if tc.standard {
			require.JSONEq(t, `["real","alias","review"]`, body.Get("data.#.id").Raw)
		}
		if !tc.codex {
			continue
		}
		require.JSONEq(t, `["real","alias","review"]`, body.Get("models.#.slug").Raw)
		require.JSONEq(t, `["Coding","alias","review"]`, body.Get("models.#.display_name").Raw)
		require.JSONEq(t, `[0,1,2]`, body.Get("models.#.priority").Raw)
		entry := body.Get("models.0")
		require.Len(t, entry.Map(), 15)
		for _, name := range []string{"slug", "display_name", "priority", "visibility", "supported_in_api", "shell_type", "supported_reasoning_levels", "support_verbosity", "truncation_policy", "experimental_supported_tools", "model_messages", "apply_patch_tool_type", "input_modalities", "context_window", "default_reasoning_level"} {
			require.True(t, entry.Get(name).Exists(), name)
		}
		require.Equal(t, "medium", entry.Get("default_reasoning_level").String())
		require.JSONEq(t, `["medium","high"]`, entry.Get("supported_reasoning_levels.#.effort").Raw)
		require.JSONEq(t, `["text","image","audio"]`, entry.Get("input_modalities").Raw)
		require.Equal(t, int64(60000), entry.Get("context_window").Int())
		require.Equal(t, "freeform", entry.Get("apply_patch_tool_type").String())
		require.Equal(t, "[]", entry.Get("experimental_supported_tools").Raw)
		require.Len(t, entry.Get("model_messages").Map(), 1)
		prompt := entry.Get("model_messages.instructions_template").String()
		require.NotEmpty(t, prompt)
		require.Equal(t, openai.CodexBaseInstructionsForModel("gpt-5.5"), prompt)
		require.Equal(t, prompt, body.Get("models.1.model_messages.instructions_template").String())
		require.Equal(t, openai.NeutralCodingInstructions, body.Get("models.2.model_messages.instructions_template").String())
	}
}

// TestCodexCatalogEligibility covers converted routes, unknown critical
// attributes, conflicting targets and conditional tools.
func TestCodexCatalogEligibility(t *testing.T) {
	service := &routing.ModelAttributeService{Catalog: routing.ModelAttributeCatalog{Lookup: func(name string) modelcatalog.Attributes {
		attrs := codingAttributes(name)
		switch name {
		case "nocontext":
			attrs.Context = nil
		case "notools":
			attrs.ToolCall = nil
		case "image":
			attrs.OutputModalities = new([]string{"image"})
		case "unknown":
			attrs.InputModalities = nil
		case "converted":
			attrs.Context = new(16000)
			attrs.DefaultReasoningEffort = new("high")
			attrs.Conditions = new(modelcatalog.ParameterConditions{"tool_call": {Efforts: []string{"medium", "high"}}})
		case "budget":
			attrs.DefaultReasoningEffort = nil
			attrs.ReasoningOptions = new([]modelcatalog.ReasoningOption{{Type: "budget_tokens", Min: new(1), Max: new(8192)}})
		}
		return attrs
	}}}
	ctx := routing.WithModelAttributes(t.Context(), service)
	group := prefaceKey().Group
	converted := codingTarget("converted")
	converted.Platform, converted.UpstreamProtocol = "anthropic", "anthropic_messages"
	ignored := codingTarget("notools")
	ignored.ClientProtocol = "openai_responses_compact"
	model := routing.RequestableModel{ID: "multi", Routes: []routing.RequestableRoute{{Target: codingTarget("gpt-5.5")}, {Target: converted}, {Target: ignored}}}
	entry, ok, err := codexModelForRequest(ctx, group, "multi", model)
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, 16000, entry.Context)
	require.Equal(t, []string{"text", "image"}, entry.Modalities)
	require.Equal(t, openai.NeutralCodingInstructions, entry.ModelMessages.Instructions)
	require.Empty(t, entry.DefaultEffort)
	require.Len(t, entry.Levels, 2)
	require.Equal(t, "medium", entry.Levels[0].Effort)
	require.Equal(t, "high", entry.Levels[1].Effort)
	for _, name := range []string{"image", "notools", "unknown", "nocontext"} {
		model.Routes[1].Target = codingTarget(name)
		_, ok, err = codexModelForRequest(ctx, group, "multi", model)
		require.NoError(t, err)
		require.False(t, ok, name)
	}
	model.Routes = []routing.RequestableRoute{{Target: codingTarget("budget")}}
	entry, ok, err = codexModelForRequest(ctx, group, "multi", model)
	require.NoError(t, err)
	require.True(t, ok)
	body, err := json.Marshal(entry)
	require.NoError(t, err)
	require.Equal(t, "[]", gjson.GetBytes(body, "supported_reasoning_levels").Raw)
	require.False(t, gjson.GetBytes(body, "default_reasoning_level").Exists())
}

// TestCodexCatalogComposite checks per-binding feature selection and
// separation of standard and native catalogs across Key changes.
func TestCodexCatalogComposite(t *testing.T) {
	first, second, revoked := prefaceKey().Group, prefaceKey().Group, prefaceKey().Group
	first.Status, second.Status, revoked.Status = "active", "active", "disabled"
	first.ID, second.ID, revoked.ID = 1, 2, 3
	first.RoutingPolicy.FeaturesConfig = map[string]any{"codex_model_catalog": false}
	key := &apikey.APIKey{IsComposite: true, User: &identity.User{ID: 1}, ModelMapping: map[string]string{"review": "m"}, CompositeGroups: []apikey.APIKeyCompositeGroup{
		{GroupID: 1, Prefix: "off", Group: first}, {GroupID: 2, Prefix: "on", Group: second}, {GroupID: 3, Prefix: "revoked", Group: revoked},
	}}
	p := &modelsBackendStub{key: key, result: routing.RequestableModelsResult{Models: []routing.RequestableModel{{ID: "m", Routes: []routing.RequestableRoute{{Target: codingTarget("gpt-5.5")}}}}}}
	service := &routing.ModelAttributeService{Catalog: routing.ModelAttributeCatalog{Lookup: codingAttributes}}
	auto := func() *httptest.ResponseRecorder {
		return codingListRequest(p, service, "/models?client_version=0.178.0", "codex_exec/0.178.0", "")
	}
	explicit := func() *httptest.ResponseRecorder {
		return codingListRequest(p, service, "/v1/models?format=codex", "", "")
	}
	body := gjson.Parse(auto().Body.String())
	require.JSONEq(t, `["off/m","off/review","on/m","on/review"]`, body.Get("data.#.id").Raw)
	require.JSONEq(t, `["on/m","on/review"]`, body.Get("models.#.slug").Raw)
	require.JSONEq(t, `["on/m","on/review"]`, body.Get("models.#.display_name").Raw)
	require.Equal(t, 2, p.resolveCalls)
	key.BillingMode = billing.APIKeyBillingModeSubscription
	for _, plan := range []*billing.UserSubscription{nil, {Plan: &billing.SubscriptionPlan{GroupIDs: []int64{first.ID}}}} {
		c, w := modelsContext()
		c.Request.URL.RawQuery = "client_version=0.177.4"
		c.Request.Header.Set("Originator", "codex_cli_rs")
		NewModelsHandler(subscribedCatalog{p, plan}, gatewayprovider.ModelDisplayCatalogue{}, service).Models(c)
		require.Equal(t, http.StatusOK, w.Code)
		require.False(t, gjson.Get(w.Body.String(), "models").Exists())
		require.NotContains(t, w.Body.String(), "on/m")
	}
	key.BillingMode = billing.APIKeyBillingModeBalance
	second.RoutingPolicy.FeaturesConfig = first.RoutingPolicy.FeaturesConfig
	require.Equal(t, http.StatusForbidden, explicit().Code)
	require.False(t, gjson.Get(auto().Body.String(), "models").Exists())
	p.key = prefaceKey()
	require.Equal(t, "m", gjson.Get(explicit().Body.String(), "models.0.slug").String())
	p.key.Group.AllowedProtocols = []protocol.ProtocolID{protocol.ProtocolAnthropicMessages}
	require.JSONEq(t, `{"models":[]}`, explicit().Body.String())
	require.False(t, gjson.Get(auto().Body.String(), "models").Exists())
	p.result.Err = errors.New("catalog unavailable")
	require.Equal(t, http.StatusServiceUnavailable, explicit().Code)
	p.result.Err = nil
	p.key = prefaceKey()
	service.Repo = unavailableAttributeRepo{}
	require.Equal(t, http.StatusServiceUnavailable, explicit().Code)
	require.Equal(t, http.StatusServiceUnavailable, auto().Code)
}

// TestCodexCatalogSize uses repeated public names for the same instruction
// template to verify bounded automatic metadata and full explicit output.
func TestCodexCatalogSize(t *testing.T) {
	p := &modelsBackendStub{key: prefaceKey()}
	for i := range 60 {
		p.result.Models = append(p.result.Models, routing.RequestableModel{ID: fmt.Sprintf("alias-%d", i), Routes: []routing.RequestableRoute{{Target: codingTarget("gpt-5.5")}}})
	}
	service := &routing.ModelAttributeService{Catalog: routing.ModelAttributeCatalog{Lookup: codingAttributes}}
	standard := codingListRequest(p, service, "/models?client_version=0.178.0", "codex-tui/0.178.0", "")
	require.False(t, gjson.GetBytes(standard.Body.Bytes(), "models").Exists())
	require.Equal(t, int64(60), gjson.GetBytes(standard.Body.Bytes(), "data.#").Int())
	full := codingListRequest(p, service, "/models?format=codex", "", "")
	require.Greater(t, full.Body.Len(), codexDiscoveryLimit)
	require.Equal(t, int64(60), gjson.GetBytes(full.Body.Bytes(), "models.#").Int())
}

// TestCatalogOneHopMetadata exercises a target that is also a redirect source.
// Permuting the original list must not change the attributes inherited by a.
func TestCatalogOneHopMetadata(t *testing.T) {
	key := prefaceKey()
	key.ModelMapping = map[string]string{"a": "b", "b": "c"}
	service := &routing.ModelAttributeService{Catalog: routing.ModelAttributeCatalog{Lookup: func(name string) modelcatalog.Attributes {
		value := codingAttributes(name)
		value.DisplayName = &name
		if name == "b" {
			value.Context = new(16000)
		}
		return value
	}}}
	for _, ids := range [][]string{{"b", "c"}, {"a", "b", "c"}, {"b", "a", "c"}} {
		p := &modelsBackendStub{key: key}
		for _, id := range ids {
			p.result.Models = append(p.result.Models, routing.RequestableModel{ID: id, Routes: []routing.RequestableRoute{{Target: codingTarget(id)}}})
		}
		resp := codingListRequest(p, service, "/v1/models?client_version=0.177.4", "codex_exec/0.177.4", "")
		data := gjson.Parse(resp.Body.String())
		require.Equal(t, "b", data.Get(`data.#(id=="a").display_name`).String())
		require.Equal(t, int64(16000), data.Get(`models.#(slug=="a").context_window`).Int())
	}
}

// TestCodexLiteralAlias keeps URL restrictions out of JSON model IDs.
func TestCodexLiteralAlias(t *testing.T) {
	key := prefaceKey()
	key.ModelMapping = map[string]string{"work?low": "coding"}
	p := &modelsBackendStub{key: key, result: routing.RequestableModelsResult{Models: []routing.RequestableModel{{ID: "coding", Routes: []routing.RequestableRoute{{Target: codingTarget("code")}}}}}}
	w := codingListRequest(p, &routing.ModelAttributeService{Catalog: routing.ModelAttributeCatalog{Lookup: codingAttributes}}, "/models?client_version=0.177.4", "codex-tui/0.177.4", "")
	require.JSONEq(t, `["coding","work?low"]`, gjson.Get(w.Body.String(), "data.#.id").Raw)
	require.JSONEq(t, `["coding","work?low"]`, gjson.Get(w.Body.String(), "models.#.slug").Raw)
}

// TestCodexToolThinking compares explicit effort, stripped effort and
// default reasoning against the same conditional capability used for execution.
func TestCodexToolThinking(t *testing.T) {
	for _, thinking := range []bool{true, false} {
		attrs := codingAttributes("code")
		attrs.Conditions = new(modelcatalog.ParameterConditions{"tool_call": {Thinking: &thinking}})
		attrs.ReasoningOptions = new([]modelcatalog.ReasoningOption{{Type: "effort", Values: []*string{new("none"), new("high")}}})
		target := codingTarget("code")
		target.Platform = "anthropic"
		target.UpstreamProtocol = "anthropic_messages"
		mode := "budget"
		want := "none"
		if thinking {
			mode = "adaptive"
			want = "high"
		}
		route := codexRoute{resolution: modelrules.Resolution{Target: target, Attributes: attrs, Rules: modelrules.ExecutionRules{SignatureMode: "anthropic", ThinkingMode: mode}}}
		require.True(t, codexRoutesAllow([]codexRoute{route}, ""))
		for _, effort := range []string{"none", "high"} {
			state := gatewayprovider.ModelRequestState([]byte(`{"reasoning":{"effort":"` + effort + `"}}`))
			require.Equal(t, effort == want, *route.resolution.ForRequest(state).Attributes.ToolCall)
			require.Equal(t, effort == want, codexRoutesAllow([]codexRoute{route}, effort))
			stripped := route
			stripped.scope = &routing.CatalogueEffortScope{Overrides: []string{effort}, Matched: []string{effort}, Strip: true}
			require.True(t, codexRoutesAllow([]codexRoute{stripped}, effort))
		}
	}
}
