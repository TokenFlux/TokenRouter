package modelrules

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/modelcatalog"
)

// Route metadata changes with authentication, endpoint, site, and protocol
// even when a model name stays the same. The fixtures exercise platform
// patches, conditional request state, administrator overrides, converter
// restrictions, complete identity lookup, and cache key inputs together.

// TestViewResolvePlatformCapabilities resolves known models across service
// variants and one unknown model. Each route must return its asserted controls,
// limits, and encoding flags from the retained catalog and platform rules.
func TestViewResolvePlatformCapabilities(t *testing.T) {
	body, err := modelcatalog.Offline()
	require.NoError(t, err)
	catalog, err := modelcatalog.Parse(body)
	require.NoError(t, err)
	view := NewView(catalog.Publication())
	tests := []struct {
		name   string                       // named service capability scenario
		target Target                       // input model route fields
		check  func(*testing.T, Resolution) // scenario specific attribute assertions
	}{
		{"openai max", Target{Platform: "openai", ProviderType: "apikey", Model: "gpt-5.6-sol"}, func(t *testing.T, result Resolution) {
			require.Equal(t, new(true), result.Attributes.EffortSupport("max"))
		}},
		{"compact", Target{Platform: "openai", ProviderType: "oauth", Model: "gpt-5.6-sol", Endpoint: "compact"}, func(t *testing.T, result Resolution) {
			require.Equal(t, new(false), result.Attributes.EffortSupport("max"))
			require.Equal(t, "xhigh", result.Rules.EffortAliases["max"])
		}},
		{"spark", Target{Platform: "openai", ProviderType: "oauth", Model: "gpt-5.3-codex-spark"}, func(t *testing.T, result Resolution) {
			require.Equal(t, []string{"text"}, *result.Attributes.InputModalities)
			require.Equal(t, new(false), result.Rules.ImageGenerationTool)
			require.Equal(t, 32000, *result.Attributes.OutputLimit)
		}},
		{"astra chat", Target{Platform: "openai", Model: "gpt-6-astra", UpstreamProtocol: "openai_chat_completions"}, func(t *testing.T, result Resolution) {
			require.Equal(t, new(false), result.Attributes.ToolCall)
		}},
		{"astra responses", Target{Platform: "openai", Model: "gpt-6-astra", UpstreamProtocol: "openai_responses"}, func(t *testing.T, result Resolution) {
			require.Equal(t, new(true), result.Attributes.ToolCall)
		}},
		{"grok 4.7", Target{Platform: "grok", Model: "grok-4.7"}, func(t *testing.T, result Resolution) {
			require.Equal(t, new(true), result.Attributes.EffortSupport("xhigh"))
		}},
		{"grok build", Target{Platform: "grok", Model: "grok-build-0.1"}, func(t *testing.T, result Resolution) {
			require.Equal(t, new(true), result.Attributes.Reasoning)
			require.NotNil(t, result.Attributes.ReasoningOptions)
			require.Empty(t, *result.Attributes.ReasoningOptions)
		}},
		{"glm toggle", Target{Platform: "zhipu", Model: "glm-4.5"}, func(t *testing.T, result Resolution) {
			require.Equal(t, new(false), result.Attributes.EffortSupport("max"))
			require.True(t, result.Attributes.HasReasoningOption("toggle"))
		}},
		{"glm53", Target{Platform: "zhipu", Model: "glm-5.3"}, func(t *testing.T, result Resolution) {
			require.Equal(t, []string{"low", "high", "max"}, result.Attributes.Efforts())
		}},
		{"kimi256", Target{Platform: "kimi", ProviderMode: "coding", Model: "k3-256k"}, func(t *testing.T, result Resolution) {
			require.Equal(t, 262144, *result.Attributes.Context)
			require.Equal(t, []string{"text", "image"}, *result.Attributes.InputModalities)
		}},
		{"kimi1m", Target{Platform: "kimi", ProviderMode: "coding", Model: "k3"}, func(t *testing.T, result Resolution) {
			require.Equal(t, 1048576, *result.Attributes.Context)
			require.Contains(t, *result.Attributes.InputModalities, "video")
		}},
		{"minimax cn mplan", Target{Platform: "minimax", ProviderMode: "coding", Model: "MiniMax-M3.1-Flash", UpstreamProtocol: "anthropic_messages"}, func(t *testing.T, result Resolution) {
			require.Equal(t, "minimax-cn-coding-plan", result.Target.CatalogProvider)
			require.Equal(t, "cn", result.Target.Site)
			require.Equal(t, "passback", result.Rules.SignatureMode)
			require.Equal(t, "adaptive", result.Rules.ThinkingMode)
		}},
		{"minimax global compat", Target{Platform: "openai", ProviderType: "apikey", BaseURL: "https://api.minimax.io/v1", Model: "MiniMax-M3"}, func(t *testing.T, result Resolution) {
			require.Equal(t, "minimax", result.Target.CatalogProvider)
			require.Equal(t, "global", result.Target.Site)
			require.Equal(t, "payg", result.Target.ProviderMode)
			require.Equal(t, "passback", result.Rules.SignatureMode)
		}},
		{"bedrock", Target{Platform: "anthropic", ProviderType: "bedrock", Model: "us.anthropic.claude-opus-4-7"}, func(t *testing.T, result Resolution) {
			require.Equal(t, 1000000, *result.Attributes.Context)
			require.True(t, result.Attributes.HasReasoningOption("toggle"))
			require.Equal(t, "adaptive", result.Rules.ThinkingMode)
		}},
		{"vertex", Target{Platform: "anthropic", ProviderType: "service_account", Model: "claude-opus-4-7@default"}, func(t *testing.T, result Resolution) {
			require.Equal(t, 1000000, *result.Attributes.Context)
			require.Equal(t, "adaptive", result.Rules.ThinkingMode)
		}},
		{"google budget", Target{Platform: "gemini", Model: "gemini-2.5-flash"}, func(t *testing.T, result Resolution) {
			_, max := result.Attributes.ReasoningBudget()
			require.Equal(t, 24576, *max)
		}},
		{"antigravity output", Target{Platform: "antigravity", Model: "claude-opus-4-6", ClientProtocol: "anthropic_messages"}, func(t *testing.T, result Resolution) {
			require.Equal(t, 64000, *result.Attributes.OutputLimit)
			require.Equal(t, 24576, result.Rules.AdaptiveThinkingBudget)
		}},
		{"antigravity native", Target{Platform: "antigravity", Model: "gemini-2.5-flash", ClientProtocol: "gemini_generate_content"}, func(t *testing.T, result Resolution) { require.Equal(t, 65536, *result.Attributes.OutputLimit) }},
		{"antigravity unknown", Target{Platform: "antigravity", Model: "gemini-pro-agent", ClientProtocol: "anthropic_messages"}, func(t *testing.T, result Resolution) {
			require.Nil(t, result.Attributes.Context)
			require.Equal(t, 65000, *result.Attributes.OutputLimit)
		}},
		{"jev", Target{Platform: "jev", Model: "jev-latest"}, func(t *testing.T, result Resolution) {
			require.Equal(t, []string{"text", "image"}, *result.Attributes.InputModalities)
			require.Equal(t, new(true), result.Attributes.Attachment)
			require.Equal(t, 64000, *result.Attributes.Context)
		}},
		{"unknown", Target{Platform: "openai", Model: "gpt-99-my-alias"}, func(t *testing.T, result Resolution) {
			require.Nil(t, result.Attributes.EffortSupport("max"))
			require.Nil(t, result.Attributes.Temperature)
		}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) { test.check(t, view.Resolve(test.target, modelcatalog.Attributes{})) })
	}
}

// TestViewResolveConditionsAndOverride changes request effort and then clears
// the condition through administrator attributes. Display attributes remain
// reusable, configured output limits retain their source, and later default
// resolutions retain the catalog value.
func TestViewResolveConditionsAndOverride(t *testing.T) {
	body, err := modelcatalog.Offline()
	require.NoError(t, err)
	catalog, err := modelcatalog.Parse(body)
	require.NoError(t, err)
	target := Target{Platform: "openai", Model: "gpt-5.4"}
	result := NewView(catalog.Publication()).Resolve(target, modelcatalog.Attributes{})
	require.Equal(t, new(true), result.ForRequest(RequestState{Effort: new("none")}).Attributes.Temperature)
	require.Equal(t, new(false), result.ForRequest(RequestState{Effort: new("high")}).Attributes.Temperature)
	require.Equal(t, new(true), result.Attributes.Temperature)
	emptyConditions := modelcatalog.ParameterConditions{}
	result = NewView(catalog.Publication()).Resolve(target, modelcatalog.Attributes{Temperature: new(true), Conditions: &emptyConditions, OutputLimit: new(12000)})
	require.Equal(t, new(true), result.ForRequest(RequestState{Effort: new("high")}).Attributes.Temperature)
	require.Equal(t, 12000, *result.Attributes.OutputLimit)
	require.Equal(t, "config", result.Sources["output_limit"])
	require.Equal(t, 128000, *NewView(catalog.Publication()).Resolve(target, modelcatalog.Attributes{}).Attributes.OutputLimit)
}

// TestViewServiceIdentityAndPublicSupplements uses Google resource paths and
// supplemented public TypeSafe metadata. Vertex service limits and outbound
// spellings must remain intact, while a returned context mutation leaves
// subsequent context lookups unchanged.
func TestViewServiceIdentityAndPublicSupplements(t *testing.T) {
	catalog, err := modelcatalog.Parse([]byte(`{"providers":{"google":{"models":{"gemini-sample":{"limit":{"context":100},"reasoning_options":[]}}},"google-vertex":{"models":{"gemini-sample":{"limit":{"context":50}}}},"relay":{"models":{"typesafe/jev-latest":{"limit":{"context":2},"structured_output":false}}}},"models":{"typesafe/jev-latest":{"limit":{"context":64},"structured_output":true}}}`))
	require.NoError(t, err)
	require.NoError(t, catalog.ApplyAttributeSupplement("typesafe/jev-latest", []byte(`{"provider":"typesafe","attributes":{"output_limit":10,"context":999}}`)))
	view := NewView(catalog.Publication())
	for _, id := range []string{"gemini-sample", "models/gemini-sample", "publishers/google/models/gemini-sample", "projects/test/locations/global/publishers/google/models/gemini-sample"} {
		resolved := view.Resolve(Target{Platform: "gemini", ProviderType: "service_account", Model: id}, modelcatalog.Attributes{})
		require.Equal(t, 50, *resolved.Attributes.Context)
		require.Equal(t, id, resolved.Target.Model)
	}
	public := view.Resolve(Target{Platform: "jev", Model: "jev-latest"}, modelcatalog.Attributes{})
	require.Equal(t, 64, *public.Attributes.Context)
	require.Equal(t, 10, *public.Attributes.OutputLimit)
	require.Equal(t, "local_supplement", public.Sources["output_limit"])
	public.Sources["output_limit"] = "changed"
	*public.Attributes.Context = 1
	require.Equal(t, 64, *view.Resolve(Target{Platform: "jev", Model: "jev-latest"}, modelcatalog.Attributes{}).Attributes.Context)
	require.Nil(t, view.Resolve(Target{Platform: "gemini", Model: "custom/models/gemini-sample"}, modelcatalog.Attributes{}).Attributes.Context)
}

// TestViewPlatformRulesDoNotInferFutureModels resolves unregistered future
// names from a fixed embedded catalog version. Context, reasoning, media, cache,
// and tool search declarations must remain unknown despite recognizable model
// family prefixes.
func TestViewPlatformRulesDoNotInferFutureModels(t *testing.T) {
	body, err := modelcatalog.Offline()
	require.NoError(t, err)
	catalog, err := modelcatalog.Parse(body)
	require.NoError(t, err)
	require.Equal(t, "abe5847269329231c65dd9eeca7e6d4eb059830cb8e7d61e70ded591bd13b59c", catalog.Version)
	for _, target := range []Target{
		{Platform: "openai", Model: "gpt-6.8-sol"},
		{Platform: "grok", Model: "grok-latest"},
		{Platform: "grok", Model: "grok-build-latest"},
		{Platform: "zhipu", Model: "glm-9"},
		{Platform: "gemini", Model: "gemini-3-pro-image-someday"},
		{Platform: "anthropic", ProviderType: "bedrock", Model: "us.anthropic.claude-opus-8"},
	} {
		t.Run(target.Model, func(t *testing.T) {
			result := NewView(catalog.Publication()).Resolve(target, modelcatalog.Attributes{})
			require.Nil(t, result.Attributes.Context)
			require.Nil(t, result.Attributes.ReasoningOptions)
			require.Nil(t, result.Attributes.Media)
			require.Empty(t, result.Rules.CacheTTL)
			require.Nil(t, result.Rules.ToolSearch)
		})
	}
}

// TestViewAdapterLimitsIntersectOverrides supplies broad or cleared modalities
// before selecting converter routes. Text and image restrictions must narrow
// those values, and OAuth image input fidelity remains disabled after an
// administrator override.
func TestViewAdapterLimitsIntersectOverrides(t *testing.T) {
	view := View{}
	modalities := []string{"text", "image", "audio", "video", "pdf"}
	bridge := view.Resolve(Target{Platform: "gemini", Model: "custom", ClientProtocol: "anthropic_messages", UpstreamProtocol: "gemini_generate_content"}, modelcatalog.Attributes{InputModalities: &modalities, OutputModalities: &modalities})
	require.Equal(t, []string{"text", "image"}, *bridge.Attributes.InputModalities)
	require.Equal(t, []string{"text", "image"}, *bridge.Attributes.OutputModalities)
	image := view.Resolve(Target{Platform: "gemini", Model: "custom", ClientProtocol: "openai_images_generations", UpstreamProtocol: "gemini_generate_content"}, modelcatalog.Attributes{OutputModalities: &modalities})
	require.Equal(t, []string{"image"}, *image.Attributes.OutputModalities)
	oauthImage := view.Resolve(Target{Platform: "openai", ProviderType: "oauth", Model: "gpt-image-1.5", ClientProtocol: "openai_images_edits"}, modelcatalog.Attributes{Media: &modelcatalog.MediaCapabilities{InputFidelity: new(true)}})
	require.Equal(t, new(false), oauthImage.Attributes.Media.InputFidelity)
}

// TestViewRecognizesOfficialCompatibleServices presents official endpoints
// through the OpenAI API-compatible platform. Resolved service identities, sites,
// limits, and modalities must match their own catalog entries, while a custom
// Kimi relay has no recognized service.
func TestViewRecognizesOfficialCompatibleServices(t *testing.T) {
	body, err := modelcatalog.Offline()
	require.NoError(t, err)
	catalog, err := modelcatalog.Parse(body)
	require.NoError(t, err)
	for _, tc := range []struct {
		url, mode, model, service, site string /* configured endpoint URL, configured provider mode, complete outbound model, expected catalog service, expected service site */
	}{
		{"https://api.kimi.com/coding/v1", "", "k3-256k", "kimi-code-plan-cn", "cn"},
		{"https://api.kimi.ai/coding/v1", "", "kimi-for-coding-highspeed", "kimi-code-plan-global", "global"},
		{"https://api.moonshot.ai/v1", "", "kimi-k3", "moonshotai", "global"},
		{"https://open.bigmodel.cn/api/coding/paas/v4", "", "glm-5.3", "zhipuai-coding-plan", "cn"},
		{"https://api.z.ai/api/paas/v4", "", "glm-5.2", "zai", "global"},
		{"https://api.deepseek.com/v1", "", "deepseek-v4-pro", "deepseek", ""},
		{"https://api.x.ai/v1", "", "grok-4.7", "xai", ""},
	} {
		t.Run(tc.service, func(t *testing.T) {
			target := Target{Platform: "openai", ProviderType: "apikey", Model: tc.model, BaseURL: tc.url, ProviderMode: tc.mode}
			resolved := NewView(catalog.Publication()).Resolve(target, modelcatalog.Attributes{})
			expected, exists := catalog.Lookup([]string{tc.service + "/" + tc.model})
			require.True(t, exists)
			require.Equal(t, tc.service, resolved.Target.CatalogProvider)
			require.Equal(t, tc.site, resolved.Target.Site)
			require.Equal(t, expected.Attributes.Context, resolved.Attributes.Context)
			require.Equal(t, expected.Attributes.OutputLimit, resolved.Attributes.OutputLimit)
			require.Equal(t, expected.Attributes.InputModalities, resolved.Attributes.InputModalities)
		})
	}
	custom := Target{Platform: "kimi", ProviderType: "apikey", ProviderMode: "coding", Site: "global", BaseURL: "https://relay.example/v1", Model: "k3"}
	require.Empty(t, custom.ServiceID())
	legacy := NewView(catalog.Publication()).Resolve(Target{Platform: "deepseek", Model: "deepseek-chat"}, modelcatalog.Attributes{})
	require.Nil(t, legacy.Attributes.Conditions)
}

// TestTargetAttributeKeyPreservesServiceAndExecutionRules changes route fields
// after comparing two unknown relay addresses. Attribute keys can share unknown
// relay metadata, while service recognition and every asserted execution input
// keep distinct attribute resolutions separate.
func TestTargetAttributeKeyPreservesServiceAndExecutionRules(t *testing.T) {
	base := Target{Platform: "openai", ProviderType: "apikey", Model: "model", BaseURL: "https://relay-a.example/v1"}
	otherRelay := base
	otherRelay.BaseURL = "https://relay-b.example/custom/v1"
	require.NotEqual(t, base.Key(), otherRelay.Key())
	require.Equal(t, base.Key().ForAttributes(), otherRelay.Key().ForAttributes())
	for _, mutate := range []func(*Target){
		func(v *Target) { v.Model = "other" },
		func(v *Target) { v.Platform = "grok" },
		func(v *Target) { v.ProviderType = "oauth" },
		func(v *Target) { v.ProviderMode = "coding" },
		func(v *Target) { v.Site = "cn" },
		func(v *Target) { v.ClientProtocol = "anthropic_messages" },
		func(v *Target) { v.UpstreamProtocol = "openai_responses" },
		func(v *Target) { v.Endpoint = "compact" },
		func(v *Target) { v.CatalogProvider = "openai" },
		func(v *Target) { v.Ollama = true },
		func(v *Target) { v.OllamaOutputCap = new(100) },
		func(v *Target) { v.BaseURL = "" },
		func(v *Target) { v.BaseURL = "https://api.openai.com/v1" },
	} {
		changed := base
		mutate(&changed)
		require.NotEqual(t, base.Key().ForAttributes(), changed.Key().ForAttributes(), "%+v", changed)
	}
	payg, coding := base, base
	payg.BaseURL = "https://api.z.ai/api/paas/v4"
	coding.BaseURL = "https://api.z.ai/api/coding/paas/v4"
	require.NotEqual(t, payg.Key().ForAttributes(), coding.Key().ForAttributes())
}

// TestOpenCodeCanonicalMetadataKeepsOfferingAndPriceIdentities resolves a service
// alias whose author has public metadata. Limits and encoding come from their
// respective identities while the service offering stays excluded from prices.
func TestOpenCodeCanonicalMetadataKeepsOfferingAndPriceIdentities(t *testing.T) {
	body, err := modelcatalog.Offline()
	require.NoError(t, err)
	catalog, err := modelcatalog.Parse(body)
	require.NoError(t, err)
	var supplements map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(modelcatalog.Supplements(), &supplements))
	const author = "nvidia/nemotron-3.5-lightning"
	require.NoError(t, catalog.ApplyAttributeSupplement(author, supplements[author]))
	model := "nemotron-3.5-lightning-free"
	resolved := NewView(catalog.Publication()).Resolve(Target{Platform: "opencode", ProviderType: "apikey", ProviderMode: "payg", Model: model, UpstreamProtocol: "openai_chat_completions"}, modelcatalog.Attributes{})
	require.Equal(t, model, resolved.Target.Model)
	require.Equal(t, "nvidia/nemotron-3.5-lightning", resolved.Target.AttributeModel)
	require.NotNil(t, resolved.Attributes.Context)
	require.Equal(t, 262144, *resolved.Attributes.Context)
	_, priced := catalog.Lookup([]string{"opencode/" + model})
	require.False(t, priced)
	require.Equal(t, "openai_chat_completions", OpenCodeProtocols("payg")[model])
}

// TestOpenCodeClaudeEncodingUsesModelRules resolves the same Claude Messages
// model through an intermediary and its author. Adaptive thinking and conditional
// temperature follow the model while provider identity remains OpenCode.
func TestOpenCodeClaudeEncodingUsesModelRules(t *testing.T) {
	body, err := modelcatalog.Offline()
	require.NoError(t, err)
	catalog, err := modelcatalog.Parse(body)
	require.NoError(t, err)
	for _, platform := range []string{"anthropic", "opencode"} {
		resolved := NewView(catalog.Publication()).Resolve(Target{Platform: platform, ProviderType: "apikey", Model: "claude-opus-4-7", UpstreamProtocol: "anthropic_messages"}, modelcatalog.Attributes{})
		require.Equal(t, platform, resolved.Target.Platform)
		if platform == "opencode" {
			require.Equal(t, "anthropic/claude-opus-4-7", resolved.Target.AttributeModel)
			_, priced := catalog.Lookup([]string{"opencode/claude-opus-4-7"})
			require.False(t, priced)
		}
		require.Equal(t, "adaptive", resolved.Rules.ThinkingMode)
		require.Equal(t, "anthropic", resolved.Rules.SignatureMode)
		require.NotNil(t, resolved.ForRequest(RequestState{}).Attributes.Temperature)
		require.False(t, *resolved.ForRequest(RequestState{}).Attributes.Temperature)
		require.Empty(t, resolved.Rules.DropFields)
	}
}

// TestOpenCodeLiveCanonicalMetadataResolvesUnbundledOffering parses a publication
// containing a new service alias. Its declared canonical metadata is usable
// even when no embedded offering or price entry exists for that alias.
func TestOpenCodeLiveCanonicalMetadataResolvesUnbundledOffering(t *testing.T) {
	catalog, err := modelcatalog.Parse([]byte(`{"models":{"author/new":{"limit":{"context":12345}}},"providers":{"opencode":{"npm":"@ai-sdk/openai-compatible","models":{"new-offering":{"canonical_model_id":"author/new","cost":{"input":99,"output":99}}}}}}`))
	require.NoError(t, err)
	resolved := NewView(catalog.Publication()).Resolve(Target{Platform: "opencode", Model: "new-offering"}, modelcatalog.Attributes{})
	require.Equal(t, "author/new", resolved.Target.AttributeModel)
	require.NotNil(t, resolved.Attributes.Context)
	require.Equal(t, 12345, *resolved.Attributes.Context)
	_, priced := catalog.Lookup([]string{"new-offering"})
	require.False(t, priced)
}

// TestConfiguredAttributesExposeAdapterConflicts resolves profile overrides on
// ordinary provider routes without an account model source. Effective values
// keep wire restrictions and the preview retains the conflicting configuration.
func TestConfiguredAttributesExposeAdapterConflicts(t *testing.T) {
	target := Target{Platform: "openai", ProviderType: "oauth", Model: "gpt-image-2", ClientProtocol: "openai_images_edits", UpstreamProtocol: "openai_images_edits"}
	for _, enabled := range []bool{false, true} {
		result := View{}.Resolve(target, modelcatalog.Attributes{Media: &modelcatalog.MediaCapabilities{InputFidelity: new(enabled)}})
		require.Equal(t, new(false), result.Attributes.Media.InputFidelity)
		if enabled {
			require.NotNil(t, result.ConfiguredAttributes)
			require.Equal(t, new(true), result.ConfiguredAttributes.Media.InputFidelity)
			copy := result.Clone()
			*copy.ConfiguredAttributes.Media.InputFidelity = false
			require.Equal(t, new(true), result.ConfiguredAttributes.Media.InputFidelity)
		} else {
			require.Nil(t, result.ConfiguredAttributes)
		}
	}
	cross := View{}.Resolve(Target{Platform: "gemini", ClientProtocol: "anthropic_messages", UpstreamProtocol: "gemini_generate_content"}, modelcatalog.Attributes{InputModalities: new([]string{"text", "audio"})})
	require.NotNil(t, cross.ConfiguredAttributes)
	require.Equal(t, new([]string{"text", "audio"}), cross.ConfiguredAttributes.InputModalities)
	require.Equal(t, new([]string{"text"}), cross.Attributes.InputModalities)
	// The group explicitly borrowed all capabilities of the referenced model.
	reader := ViewFromLookup(func(string) modelcatalog.Attributes {
		return modelcatalog.Attributes{InputModalities: new([]string{"text", "audio"})}
	})
	ref := reader.ResolveReference(Target{Model: "alias", ClientProtocol: "anthropic_messages", UpstreamProtocol: "gemini_generate_content"}, "source", modelcatalog.Attributes{})
	require.NotNil(t, ref.ConfiguredAttributes)
	require.Equal(t, new([]string{"text", "audio"}), ref.ConfiguredAttributes.InputModalities)
	require.Equal(t, new([]string{"text"}), ref.Attributes.InputModalities)
	require.Equal(t, "alias", ref.Target.Model)
}

// TestCatalogMediaPrecedenceAndCrossProtocolReference resolves supplemented
// media attributes across OpenAI, Gemini, and Grok adapters. It verifies that
// catalog and supplement media declarations override platform defaults, cross-
// protocol OpenAI relays inherit public Gemini author capabilities, and native
// Gemini or Grok wire routes strip unsupported inpaint and output_format fields.
func TestCatalogMediaPrecedenceAndCrossProtocolReference(t *testing.T) {
	body, err := modelcatalog.Offline()
	require.NoError(t, err)
	catalog, err := modelcatalog.ParseV2(body)
	require.NoError(t, err)
	// Apply a custom catalog supplement narrowing gpt-image-2 presets before
	// builtin supplements (matching buildModelsCatalog layering) to confirm
	// supplement values prevail over openaiMedia platform fallbacks.
	require.NoError(t, catalog.ApplyAttributeSupplement("openai/gpt-image-2", []byte(`{"provider":"openai","attributes":{"media":{"image_sizes":["auto","1024x1024"]}}}`)))
	var supplements map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(modelcatalog.Supplements(), &supplements))
	for model, raw := range supplements {
		if model == "_billing_defaults" {
			continue
		}
		require.NoError(t, catalog.ApplyAttributeSupplement(model, raw))
	}
	view := NewView(catalog.Publication())

	gpt2 := view.Resolve(Target{Platform: "openai", ProviderType: "apikey", Model: "gpt-image-2"}, modelcatalog.Attributes{})
	require.NotNil(t, gpt2.Attributes.Media)
	require.Equal(t, []string{"png", "jpeg", "webp"}, gpt2.Attributes.Media.OutputFormats)
	require.Equal(t, []string{"auto", "1024x1024"}, gpt2.Attributes.Media.ImageSizes)
	require.Equal(t, "models.dev", gpt2.Sources["media.output_formats"])

	banana21 := view.Resolve(Target{Platform: "gemini", ProviderType: "apikey", Model: "gemini-nano-banana-2.1"}, modelcatalog.Attributes{})
	require.Equal(t, "medium", banana21.Attributes.DefaultEffort())
	require.Equal(t, []string{"1K", "2K", "4K"}, banana21.Attributes.Media.ImageSizes)
	require.Equal(t, "local_supplement", banana21.Sources["media.image_sizes"])

	banana3 := view.Resolve(Target{Platform: "gemini", ProviderType: "apikey", Model: "gemini-nano-banana-3"}, modelcatalog.Attributes{})
	require.Equal(t, "Nano Banana 3", *banana3.Attributes.DisplayName)
	require.Equal(t, "medium", banana3.Attributes.DefaultEffort())
	require.Equal(t, []string{"minimal", "medium", "high"}, banana3.Attributes.Efforts())
	require.Equal(t, []string{"1K", "2K", "4K", "8K"}, banana3.Attributes.Media.ImageSizes)
	require.Equal(t, []string{"auto", "opaque", "transparent"}, banana3.Attributes.Media.BackgroundOptions)
	require.Equal(t, 14, *banana3.Attributes.Media.MaxReferenceImages)

	// Cross-protocol OpenAI relay referencing a Gemini image model inherits its
	// public author capabilities without manual media duplication.
	relayRef := view.ResolveReference(
		Target{Platform: "openai", ProviderType: "apikey", BaseURL: "https://relay.example/v1", Model: "nano-banana-2", ClientProtocol: "openai_images_generations", UpstreamProtocol: "openai_images_generations"},
		"gemini-3.1-flash-image",
		modelcatalog.Attributes{},
	)
	require.NotNil(t, relayRef.Attributes.Media)
	require.Equal(t, []string{"512", "1K", "2K", "4K"}, relayRef.Attributes.Media.ImageSizes)
	require.Equal(t, 14, *relayRef.Attributes.Media.MaxReferenceImages)

	// Native Gemini image routes reject inpaint, output_format, and OpenAI
	// complexity overrides at the adapter layer while retaining
	// ConfiguredAttributes for preview.
	nativeGemini := view.Resolve(
		Target{Platform: "gemini", ProviderType: "apikey", Model: "gemini-3.1-flash-image", ClientProtocol: "gemini_generate_content", UpstreamProtocol: "gemini_generate_content"},
		modelcatalog.Attributes{Media: &modelcatalog.MediaCapabilities{
			ImageOperations:   []string{"generate", "edit", "inpaint"},
			Complexities:      []string{"low", "medium", "high"},
			OutputFormats:     []string{"png", "webp"},
			OutputCompression: new(true),
		}},
	)
	require.Equal(t, []string{"generate", "edit"}, nativeGemini.Attributes.Media.ImageOperations)
	require.Empty(t, nativeGemini.Attributes.Media.Complexities)
	require.Empty(t, nativeGemini.Attributes.Media.OutputFormats)
	require.Equal(t, new(false), nativeGemini.Attributes.Media.OutputCompression)
	require.NotNil(t, nativeGemini.ConfiguredAttributes)
}

// TestResponsesCapabilitiesSeedingPrecedenceAndAdapterClipping resolves native
// Responses runtime flags across platform defaults, local catalog supplements,
// non-Responses protocols, and disabled outer tool_call or reasoning flags. It
// verifies source labels, runtime support helpers, and preview conflict capture.
func TestResponsesCapabilitiesSeedingPrecedenceAndAdapterClipping(t *testing.T) {
	body, err := modelcatalog.Offline()
	require.NoError(t, err)
	catalog, err := modelcatalog.ParseV2(body)
	require.NoError(t, err)
	view := NewView(catalog.Publication())

	astra := view.Resolve(Target{
		Platform:         "openai",
		ProviderType:     "apikey",
		Model:            "gpt-6.3-astra",
		ClientProtocol:   "openai_responses",
		UpstreamProtocol: "openai_responses",
	}, modelcatalog.Attributes{})
	require.NotNil(t, astra.Attributes.Responses)
	require.Equal(t, new(true), astra.Attributes.Responses.PersistentReasoning)
	require.Equal(t, new(true), astra.Attributes.Responses.HostedClock)
	require.Equal(t, new(true), astra.Attributes.Responses.VideoRead)
	require.Equal(t, "platform", astra.Sources["responses.persistent_reasoning"])
	require.Equal(t, "platform", astra.Sources["responses.hosted_clock"])
	require.Equal(t, "platform", astra.Sources["responses.video_read"])
	require.True(t, astra.SupportsResponsesPersistent())
	require.True(t, astra.SupportsResponsesHostedClock())
	require.True(t, astra.SupportsResponsesVideoRead())
	require.True(t, astra.AdvertisesResponsesVideoRead())
	require.Nil(t, astra.ConfiguredAttributes)

	nonResponses := view.Resolve(Target{
		Platform:         "openai",
		ProviderType:     "apikey",
		Model:            "gpt-6.3-astra",
		ClientProtocol:   "openai_chat_completions",
		UpstreamProtocol: "openai_chat_completions",
	}, modelcatalog.Attributes{})
	require.Equal(t, new(false), nonResponses.Attributes.Responses.PersistentReasoning)
	require.Equal(t, new(false), nonResponses.Attributes.Responses.HostedClock)
	require.Equal(t, new(false), nonResponses.Attributes.Responses.VideoRead)
	require.Equal(t, "adapter", nonResponses.Sources["responses.persistent_reasoning"])
	require.Equal(t, "adapter", nonResponses.Sources["responses.hosted_clock"])
	require.Equal(t, "adapter", nonResponses.Sources["responses.video_read"])
	require.False(t, nonResponses.AdvertisesResponsesVideoRead())
	require.Nil(t, nonResponses.ConfiguredAttributes)

	nonResponsesOverride := view.Resolve(Target{
		Platform:         "openai",
		ProviderType:     "apikey",
		Model:            "gpt-5.4",
		ClientProtocol:   "openai_chat_completions",
		UpstreamProtocol: "openai_chat_completions",
	}, modelcatalog.Attributes{Responses: &modelcatalog.ResponsesCapabilities{VideoRead: new(true)}})
	require.Equal(t, new(false), nonResponsesOverride.Attributes.Responses.VideoRead)
	require.NotNil(t, nonResponsesOverride.ConfiguredAttributes)
	require.Equal(t, new(true), nonResponsesOverride.ConfiguredAttributes.Responses.VideoRead)

	noTools := view.Resolve(Target{
		Platform:         "openai",
		ProviderType:     "apikey",
		Model:            "gpt-6.3-astra",
		ClientProtocol:   "openai_responses",
		UpstreamProtocol: "openai_responses",
	}, modelcatalog.Attributes{ToolCall: new(false), Responses: &modelcatalog.ResponsesCapabilities{HostedClock: new(true), VideoRead: new(true)}})
	require.True(t, noTools.SupportsResponsesPersistent())
	require.False(t, noTools.SupportsResponsesHostedClock())
	require.False(t, noTools.SupportsResponsesVideoRead())
	require.Equal(t, "adapter", noTools.Sources["responses.hosted_clock"])
	require.Equal(t, "adapter", noTools.Sources["responses.video_read"])
	require.NotNil(t, noTools.ConfiguredAttributes)
	require.Equal(t, new(true), noTools.ConfiguredAttributes.Responses.HostedClock)

	noReasoning := view.Resolve(Target{
		Platform:         "openai",
		ProviderType:     "apikey",
		Model:            "gpt-6.3-astra",
		ClientProtocol:   "openai_responses",
		UpstreamProtocol: "openai_responses",
	}, modelcatalog.Attributes{Reasoning: new(false), Responses: &modelcatalog.ResponsesCapabilities{PersistentReasoning: new(true)}})
	require.False(t, noReasoning.SupportsResponsesPersistent())
	require.True(t, noReasoning.SupportsResponsesHostedClock())
	require.True(t, noReasoning.SupportsResponsesVideoRead())
	require.Equal(t, "adapter", noReasoning.Sources["responses.persistent_reasoning"])
	require.NotNil(t, noReasoning.ConfiguredAttributes)
	require.Equal(t, new(true), noReasoning.ConfiguredAttributes.Responses.PersistentReasoning)

	require.NoError(t, catalog.ApplyAttributeSupplement("openai/gpt-6.3-astra", []byte(`{"provider":"openai","attributes":{"responses":{"hosted_clock":false}}}`)))
	supplemented := NewView(catalog.Publication()).Resolve(Target{
		Platform:         "openai",
		ProviderType:     "apikey",
		Model:            "gpt-6.3-astra",
		ClientProtocol:   "openai_responses",
		UpstreamProtocol: "openai_responses",
	}, modelcatalog.Attributes{})
	require.False(t, supplemented.SupportsResponsesHostedClock())
	require.Equal(t, "local_supplement", supplemented.Sources["responses.hosted_clock"])
	require.True(t, supplemented.SupportsResponsesPersistent())
	require.Equal(t, "platform", supplemented.Sources["responses.persistent_reasoning"])
}

// TestForRequestUsesDefaultReasoningEffortAndDerivedClaudeThinking evaluates
// omitted request effort against configured DefaultReasoningEffort and resolves
// uncatalogued Claude models declaring toggle or effort controls. Configured
// defaults must govern conditional parameters, and control-driven adaptive
// thinking must update when profiles override reasoning options.
func TestForRequestUsesDefaultReasoningEffortAndDerivedClaudeThinking(t *testing.T) {
	custom := View{}.Resolve(
		Target{Platform: "openai", ProviderType: "apikey", BaseURL: "https://relay.example/v1", Model: "custom-reasoner"},
		modelcatalog.Attributes{
			Temperature:            new(true),
			DefaultReasoningEffort: new("none"),
			Conditions: &modelcatalog.ParameterConditions{
				"temperature": {Efforts: []string{"none"}},
			},
		},
	)
	require.Equal(t, new(true), custom.ForRequest(RequestState{}).Attributes.Temperature)
	require.Equal(t, new(false), custom.ForRequest(RequestState{Effort: new("high")}).Attributes.Temperature)

	body, err := modelcatalog.Offline()
	require.NoError(t, err)
	catalog, err := modelcatalog.Parse(body)
	require.NoError(t, err)
	view := NewView(catalog.Publication())
	highDefault := view.Resolve(
		Target{Platform: "openai", Model: "gpt-5.4"},
		modelcatalog.Attributes{DefaultReasoningEffort: new("high")},
	)
	require.Equal(t, new(false), highDefault.ForRequest(RequestState{}).Attributes.Temperature)

	adaptiveControls := []modelcatalog.ReasoningOption{
		{Type: "toggle"},
		{Type: "effort", Values: []*string{new("low"), new("high")}},
	}
	for _, model := range []string{"claude-opus-4-9", "us.anthropic.claude-opus-4-9", "claude-sonnet-6@default"} {
		resolved := view.Resolve(
			Target{Platform: "anthropic", ProviderType: "apikey", Model: model, UpstreamProtocol: "anthropic_messages"},
			modelcatalog.Attributes{Reasoning: new(true), ReasoningOptions: &adaptiveControls},
		)
		require.Equal(t, "adaptive", resolved.Rules.ThinkingMode, model)
	}
	budgetControls := []modelcatalog.ReasoningOption{{Type: "budget_tokens", Min: new(1024), Max: new(8192)}}
	budgetClaude := view.Resolve(
		Target{Platform: "anthropic", ProviderType: "apikey", Model: "claude-opus-4-9", UpstreamProtocol: "anthropic_messages"},
		modelcatalog.Attributes{Reasoning: new(true), ReasoningOptions: &budgetControls},
	)
	require.Equal(t, "budget", budgetClaude.Rules.ThinkingMode)

	disabledClaude := view.Resolve(
		Target{Platform: "anthropic", ProviderType: "apikey", Model: "claude-opus-4-7", UpstreamProtocol: "anthropic_messages"},
		modelcatalog.Attributes{Reasoning: new(false)},
	)
	require.Empty(t, disabledClaude.Rules.ThinkingMode)

	sonnet55 := view.Resolve(
		Target{Platform: "anthropic", ProviderType: "apikey", Model: "claude-sonnet-5-5@20260901", UpstreamProtocol: "anthropic_messages"},
		modelcatalog.Attributes{Reasoning: new(true), ReasoningOptions: &adaptiveControls},
	)
	require.Equal(t, "adaptive_between_tools", sonnet55.Rules.ThinkingMode)
}

// TestAntigravityResourcePathNormalization resolves Antigravity Claude and
// Gemini models spelled with Google resource prefixes. Normalized identities
// must classify adaptive Claude variants and apply non-Claude converted output
// ceilings identically to bare model names.
func TestAntigravityResourcePathNormalization(t *testing.T) {
	require.Equal(t, "claude-opus-4-7", NormalizeAntigravityModel("models/claude-opus-4-7"))
	require.Equal(t, "gemini-3-pro-high", NormalizeAntigravityModel("publishers/google/models/gemini-3-pro-high"))
	require.True(t, IsAntigravityAdaptiveClaudeModel("models/claude-opus-4-6-thinking"))
	require.True(t, IsAntigravityGeminiThinkingModel("publishers/google/models/gemini-3-pro-high"))

	body, err := modelcatalog.Offline()
	require.NoError(t, err)
	catalog, err := modelcatalog.Parse(body)
	require.NoError(t, err)
	view := NewView(catalog.Publication())
	claude := view.Resolve(Target{
		Platform:       "antigravity",
		Model:          "models/claude-opus-4-6",
		ClientProtocol: "anthropic_messages",
	}, modelcatalog.Attributes{})
	require.Equal(t, 64000, *claude.Attributes.OutputLimit)
	require.Equal(t, 24576, claude.Rules.AdaptiveThinkingBudget)

	gemini := view.Resolve(Target{
		Platform:       "antigravity",
		Model:          "publishers/google/models/gemini-2.5-flash",
		ClientProtocol: "anthropic_messages",
	}, modelcatalog.Attributes{})
	require.Equal(t, AntigravityNonClaudeOutputLimit, *gemini.Attributes.OutputLimit)
}

// TestViewResolvesSupplementedMediaTopPBedrockCatalogAndReferenceAuthors
// verifies catalog-projected top_p sources, Bedrock 4.0 versus 4.5+ explicit
// cache TTL rules, supplemented media lookups across platforms, and author-level
// encoding inheritance for profile reference models.
func TestViewResolvesSupplementedMediaTopPBedrockCatalogAndReferenceAuthors(t *testing.T) {
	body, err := modelcatalog.Offline()
	require.NoError(t, err)
	catalog, err := modelcatalog.ParseV2(body)
	require.NoError(t, err)
	var supplements map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(modelcatalog.Supplements(), &supplements))
	for model, raw := range supplements {
		if model == "_billing_defaults" {
			continue
		}
		require.NoError(t, catalog.ApplyAttributeSupplement(model, raw))
	}
	for model, raw := range supplements {
		if model == "_billing_defaults" {
			continue
		}
		for _, alias := range catalog.FirstPartyAliases(model) {
			require.NoError(t, catalog.ApplyAttributeSupplement(alias, raw))
		}
	}
	view := NewView(catalog.Publication())

	// Catalog top_p declarations retain models.dev provenance instead of being
	// overwritten by platform patches, while temperature=false models preserve
	// catalog top_p=false directly.
	gpt55 := view.Resolve(Target{Platform: "openai", ProviderType: "apikey", Model: "gpt-5.5"}, modelcatalog.Attributes{})
	require.Equal(t, new(true), gpt55.Attributes.TopP)
	require.Equal(t, "models.dev", gpt55.Sources["top_p"])
	require.Equal(t, "openai", gpt55.CanonicalAuthor)

	dsPro := view.Resolve(Target{Platform: "deepseek", ProviderType: "apikey", Model: "deepseek-v4-pro"}, modelcatalog.Attributes{})
	require.Equal(t, new(true), dsPro.Attributes.TopP)
	require.Equal(t, "models.dev", dsPro.Sources["top_p"])
	require.Equal(t, "deepseek", dsPro.CanonicalAuthor)

	gpt6 := view.Resolve(Target{Platform: "openai", ProviderType: "apikey", Model: "gpt-6-astra"}, modelcatalog.Attributes{})
	require.Equal(t, new(false), gpt6.Attributes.TopP)
	require.Equal(t, "models.dev", gpt6.Sources["top_p"])

	// Bedrock catalog derivation activates explicit 1h CacheTTL on 4.5+ entries
	// (including claude-fable-5-2 and in.anthropic.*), while keeping pre-4.5
	// 5m-only entries free of explicit wire ttl labels.
	fable52 := view.Resolve(Target{Platform: "anthropic", ProviderType: "bedrock", Model: "us.anthropic.claude-fable-5-2"}, modelcatalog.Attributes{})
	require.Equal(t, "adaptive", fable52.Rules.ThinkingMode)
	require.Equal(t, []string{"5m", "1h"}, fable52.Rules.CacheTTL)
	require.Equal(t, new(false), fable52.Rules.ToolSearch)
	require.Equal(t, "anthropic", fable52.CanonicalAuthor)

	indiaOpus := view.Resolve(Target{Platform: "anthropic", ProviderType: "bedrock", Model: "in.anthropic.claude-opus-5"}, modelcatalog.Attributes{})
	require.Equal(t, "adaptive", indiaOpus.Rules.ThinkingMode)
	require.Equal(t, []string{"5m", "1h"}, indiaOpus.Rules.CacheTTL)
	require.Equal(t, new(true), indiaOpus.Rules.ToolSearch)

	pre45 := view.Resolve(Target{Platform: "anthropic", ProviderType: "bedrock", Model: "us.anthropic.claude-sonnet-4-20250514-v1:0"}, modelcatalog.Attributes{})
	require.Equal(t, "budget", pre45.Rules.ThinkingMode)
	require.Empty(t, pre45.Rules.CacheTTL)
	require.Nil(t, pre45.Rules.ToolSearch)

	// Custom relay aliases referencing public author models inherit CanonicalAuthor
	// and author-specific encoding rules across bare and qualified references.
	claudeRelay := view.ResolveReference(
		Target{Platform: "anthropic", ProviderType: "apikey", BaseURL: "https://relay.example", Model: "relay-opus", UpstreamProtocol: "anthropic_messages"},
		"anthropic/claude-opus-4-7",
		modelcatalog.Attributes{},
	)
	require.Equal(t, "anthropic", claudeRelay.CanonicalAuthor)
	require.Equal(t, "anthropic", claudeRelay.Rules.SignatureMode)
	require.Equal(t, "adaptive", claudeRelay.Rules.ThinkingMode)

	dsRelay := view.ResolveReference(
		Target{Platform: "openai", ProviderType: "apikey", BaseURL: "https://relay.example/v1", Model: "relay-ds", UpstreamProtocol: "openai_chat_completions"},
		"deepseek-v4-pro",
		modelcatalog.Attributes{},
	)
	require.Equal(t, "deepseek", dsRelay.CanonicalAuthor)
	require.Equal(t, new(false), dsRelay.ForRequest(RequestState{}).Attributes.Temperature)
	require.Equal(t, new(true), dsRelay.ForRequest(RequestState{}).Attributes.TopP)

	// Supplement-backed media registrations cover every supported OpenAI, Grok,
	// Gemini, Vertex, and cross-platform OpenAI-compatible image/video route.
	gptImage1Presets := []string{"auto", "1024x1024", "1536x1024", "1024x1536"}
	gptImage2Presets := []string{
		"auto", "1024x1024", "1536x1024", "1024x1536",
		"2048x2048", "2048x1152", "1152x2048", "3840x2160", "2160x3840",
	}
	for _, tc := range []struct {
		target     Target   // route inputs for media capability lookup
		mode       string   // expected image geometry selection mode
		sizes      []string // expected supported image sizes or pixel presets
		references int      // expected reference image limit
	}{
		{Target{Platform: "openai", Model: "gpt-image-1"}, "pixel_presets", gptImage1Presets, 16},
		{Target{Platform: "openai", Model: "gpt-image-1-mini"}, "pixel_presets", gptImage1Presets, 16},
		{Target{Platform: "openai", Model: "gpt-image-1.5"}, "pixel_presets", gptImage1Presets, 16},
		{Target{Platform: "openai", Model: "chatgpt-image-latest"}, "pixel_presets", gptImage1Presets, 16},
		{Target{Platform: "openai", Model: "dall-e-2"}, "pixel_presets", []string{"256x256", "512x512", "1024x1024"}, 1},
		{Target{Platform: "openai", Model: "dall-e-3"}, "pixel_presets", []string{"1024x1024", "1792x1024", "1024x1792"}, 0},
		{Target{Platform: "openai", Model: "gpt-image-2"}, "custom_dimensions", gptImage2Presets, 16},
		{Target{Platform: "openai", Model: "gpt-image-2.6"}, "custom_dimensions", gptImage2Presets, 16},
		{Target{Platform: "grok", Model: "grok-imagine-image"}, "resolution_and_aspect", []string{"1K", "2K"}, 3},
		{Target{Platform: "grok", Model: "grok-imagine-image-quality"}, "resolution_and_aspect", []string{"1K", "2K"}, 3},
		{Target{Platform: "grok", Model: "grok-imagine-image-2.0"}, "resolution_and_aspect", []string{"1K", "2K"}, 3},
		{Target{Platform: "gemini", Model: "gemini-2.5-flash-image"}, "resolution_and_aspect", []string{"1K"}, 3},
		{Target{Platform: "gemini", ProviderType: "service_account", Model: "gemini-2.5-flash-image"}, "resolution_and_aspect", []string{"1K"}, 3},
		{Target{Platform: "gemini", Model: "gemini-3.1-flash-lite-image"}, "resolution_and_aspect", []string{"1K"}, 14},
		{Target{Platform: "gemini", Model: "gemini-3.1-flash-image"}, "resolution_and_aspect", []string{"512", "1K", "2K", "4K"}, 14},
		{Target{Platform: "gemini", Model: "gemini-3.1-flash-image-preview"}, "resolution_and_aspect", []string{"512", "1K", "2K", "4K"}, 14},
		{Target{Platform: "gemini", Model: "gemini-nano-banana-2.1"}, "resolution_and_aspect", []string{"1K", "2K", "4K"}, 14},
		{Target{Platform: "gemini", Model: "gemini-nano-banana-3"}, "resolution_and_aspect", []string{"1K", "2K", "4K", "8K"}, 14},
		{Target{Platform: "gemini", Model: "gemini-3-pro-image"}, "resolution_and_aspect", []string{"1K", "2K", "4K"}, 14},
		{Target{Platform: "gemini", Model: "gemini-3-pro-image-preview"}, "resolution_and_aspect", []string{"1K", "2K", "4K"}, 14},
		{Target{Platform: "gemini", Model: "gemini-2.0-flash-exp-image-generation"}, "resolution_and_aspect", []string{"1K"}, 1},
		{Target{Platform: "openai", Model: "gemini-3.1-flash-image"}, "resolution_and_aspect", []string{"512", "1K", "2K", "4K"}, 14},
	} {
		t.Run(tc.target.Platform+"_"+tc.target.ProviderType+"_"+tc.target.Model, func(t *testing.T) {
			media := view.Resolve(tc.target, modelcatalog.Attributes{}).Attributes.Media
			require.NotNil(t, media)
			require.NotNil(t, media.ImageSizeMode)
			require.Equal(t, tc.mode, *media.ImageSizeMode)
			require.Equal(t, tc.sizes, media.ImageSizes)
			require.Equal(t, tc.references, *media.MaxReferenceImages)
		})
	}
	require.Equal(t, []string{"low", "medium"}, view.Resolve(Target{Platform: "grok", Model: "grok-imagine-image-2.0"}, modelcatalog.Attributes{}).Attributes.Media.Qualities)
	require.Equal(t, []string{"auto", "low", "medium", "high", "xhigh", "max"}, view.Resolve(Target{Platform: "openai", Model: "gpt-image-2.6"}, modelcatalog.Attributes{}).Attributes.Media.Qualities)
	require.Equal(t, []string{"low", "medium", "high"}, view.Resolve(Target{Platform: "openai", Model: "gpt-image-2.6"}, modelcatalog.Attributes{}).Attributes.Media.Complexities)
	require.Equal(t, []string{"low", "medium", "high"}, view.Resolve(Target{Platform: "openai", Model: "gpt-image-2.6-sunburst"}, modelcatalog.Attributes{}).Attributes.Media.Complexities)
	require.Equal(t, []string{"low", "medium", "high"}, view.Resolve(Target{Platform: "openai", Model: "gpt-image-2.6-flare"}, modelcatalog.Attributes{}).Attributes.Media.Complexities)
	require.Equal(t, []string{}, view.Resolve(Target{Platform: "openai", Model: "gpt-image-2.5"}, modelcatalog.Attributes{}).Attributes.Media.Complexities)
	require.Equal(t, []string{}, view.Resolve(Target{Platform: "openai", Model: "gpt-image-1.5"}, modelcatalog.Attributes{}).Attributes.Media.Complexities)
	require.Equal(t, []string{"png", "jpeg", "webp", "gif"}, view.Resolve(Target{Platform: "openai", Model: "gpt-image-2.6"}, modelcatalog.Attributes{}).Attributes.Media.OutputFormats)
	require.Equal(t, new(false), view.Resolve(Target{Platform: "openai", Model: "gpt-image-2"}, modelcatalog.Attributes{}).Attributes.Media.InputFidelity)
	require.Equal(t, 16, view.Resolve(Target{Platform: "openai", Model: "gpt-image-2"}, modelcatalog.Attributes{}).Attributes.Media.CustomSize.Step)
	require.Equal(t, []string{"vivid", "natural"}, view.Resolve(Target{Platform: "openai", Model: "dall-e-3"}, modelcatalog.Attributes{}).Attributes.Media.Styles)
	require.Equal(t, []string{"auto", "opaque", "transparent"}, view.Resolve(Target{Platform: "gemini", Model: "gemini-nano-banana-3"}, modelcatalog.Attributes{}).Attributes.Media.BackgroundOptions)
	require.Equal(t, []string{"generate", "edit", "extend"}, view.Resolve(Target{Platform: "grok", Model: "grok-imagine-video-1.5"}, modelcatalog.Attributes{}).Attributes.Media.VideoOperations)
	require.Nil(t, view.Resolve(Target{Platform: "gemini", Model: "gemini-3-pro-image-future"}, modelcatalog.Attributes{}).Attributes.Media)
	require.Nil(t, view.Resolve(Target{Platform: "grok", Model: "grok-imagine-image-future"}, modelcatalog.Attributes{}).Attributes.Media)
}
