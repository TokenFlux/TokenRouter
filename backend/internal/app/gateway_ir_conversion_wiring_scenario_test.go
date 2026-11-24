package app

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/app/lifecycle"
	"github.com/TokenFlux/TokenRouter/internal/config"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/googleforward"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/selection"
	"github.com/TokenFlux/TokenRouter/internal/gateway/session"
	gatewaytestkit "github.com/TokenFlux/TokenRouter/internal/gateway/testkit"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	providerpostgres "github.com/TokenFlux/TokenRouter/internal/provider/postgres"
	provideradapter "github.com/TokenFlux/TokenRouter/internal/provider/provider"
	openaiws "github.com/TokenFlux/TokenRouter/internal/upstream/openai/ws"
	"github.com/TokenFlux/TokenRouter/internal/upstream/qoder"
)

// gateway_ir_conversion_wiring_scenario_test.go verifies that production
// gateway constructors across gateway_openai_text_execution.go,
// gateway_response_output.go, gateway_ws_connections.go,
// gateway_grok_execution.go, gateway_messages_execution.go,
// gateway_message_attempts.go, gateway_google.go, gateway_count_tokens.go, and
// qoder_runtime.go keep UseIRConversion disabled.
// Production traffic continues on the legacy conversion paths until the Stage 8
// switchover deletes the assembly switch, while newProtocolLabRouter enables it
// only for test-lab verification.

// TestProductionGatewayProvidersKeepUseIRConversionDisabled invokes the
// production option builders and Wire providers with both populated and nil
// startup configurations without PostgreSQL or Redis. Every assembled executor
// and runtime must report UseIRConversion as false so routine main-branch
// releases cannot activate unfinished IR conversion routes.
func TestProductionGatewayProvidersKeepUseIRConversionDisabled(t *testing.T) {
	cfg := &config.Config{}
	cfg.Gateway.MaxSSELineBytes = 1 << 20
	cfg.Gateway.UpstreamResponseMaxBytes = 8 << 20
	cfg.Gateway.Streaming.DataIdleTimeoutSeconds = 30
	cfg.Gateway.UpstreamErrorBodyLog.Enabled = true
	cfg.Gateway.UpstreamErrorBodyLog.MaxBytes = 4096
	cfg.Gateway.Anthropic.InjectBetaForAPIKey = true
	cfg.Gateway.Failover.MessagesOn400 = true
	cfg.Gateway.Gemini.DebugResponseHeaders = true
	cfg.Gateway.OpenAI.Codex.ForceCLI = true
	cfg.Security.URLAllowlist.Enabled = true
	cfg.Security.URLAllowlist.UpstreamHosts = []string{"api.example.com"}

	providerStore := &protocolLabProviderStore{}
	cache := newProtocolLabGatewayCache()
	readers := gatewaytestkit.RuntimeReaders(nil)
	health := newAppHealthObserverFixture(providerStore, cfg)
	blocks := providercore.NewRuntimeBlockState(time.Now)
	modelTransient := provideSelectionModelTransient()
	deferred := &providercore.DeferredService{}
	proxyCircuit := provideSelectionProxyCircuit(cfg)
	stateStore := provideOpenAIResponseState(cache)
	compatChoices := selection.NewCompatible(selection.CompatibleDependencies{}, selectionOptions(cfg))
	turns := provideCodexTurnStateHeaders(compatChoices)
	activity := &gatewayRequestActivity{Operations: lifecycle.NewOperations("production-wiring-check")}
	tasks := lifecycle.NewTasks()

	connections := openaiws.NewOpenAIWSConnections(openAIWSPoolOptions(cfg), nil)
	t.Cleanup(connections.Close)
	agentIdentity := gatewayprovider.NewExecutionAgentIdentity(&providercore.OpenAITaskCoordinator{}, providerStore, nil, connections.InvalidateProvider)

	grokHealth := provideGrokHealth(&providerpostgres.ProviderStore{}, health, blocks, modelTransient)
	responseHealth := provideOpenAIResponseHealth(health, blocks, modelTransient, deferred)
	headerFilter := provideResponseHeaderFilter(cfg)
	reasoningHistory := provideReasoningHistory(cache)

	output := provideOpenAIResponseOutput(cfg, responseHealth, grokHealth, health, headerFilter, turns, proxyCircuit, stateStore, compatChoices, reasoningHistory, agentIdentity)
	require.False(t, output.Options.UseIRConversion)

	nilCfgOutput := provideOpenAIResponseOutput(nil, responseHealth, grokHealth, health, nil, turns, proxyCircuit, stateStore, compatChoices, reasoningHistory, agentIdentity)
	require.False(t, nilCfgOutput.Options.UseIRConversion)

	credRuntime := gatewaytestkit.RequestCredentials(providerStore, nil, nil, blocks)
	grokExec := provideGrokExecutor(cfg, credRuntime, nil, output, grokHealth, nil, readers, blocks, deferred, providerStore, activity, nil, connections)
	require.False(t, grokExec.UseIRConversion)

	textExec := provideOpenAITextExecutor(cfg, providerStore, agentIdentity, credRuntime.Source, nil, nil, nil, readers, grokExec, output, provideAnthropicPromptCache(), compatChoices, provideCompactExecutor(cfg), tasks)
	require.False(t, textExec.UseIRConversion)

	nilCfgTextExec := openAITextExecution(nil, providerStore, agentIdentity, credRuntime.Source, nil, nil, nil, readers, grokExec, nilCfgOutput, provideAnthropicPromptCache(), compatChoices.OpenAIHTTPResponseStickyTTL, provideCompactExecutor(nil))
	require.False(t, nilCfgTextExec.UseIRConversion)

	lineage := provideOpenAIEncryptedLineage(stateStore, compatChoices)
	imagePolicy := provideOpenAIImageBridgePolicy(cfg)
	responsesExec := provideOpenAIResponses(textExec, compatChoices, lineage, imagePolicy)
	require.False(t, responsesExec.Text.UseIRConversion)
	require.False(t, responsesExec.Output.Options.UseIRConversion)
	require.False(t, responsesExec.Grok.UseIRConversion)

	auxiliaryExec := provideOpenAIAuxiliary(textExec, nil, activity)
	require.False(t, auxiliaryExec.Output.Options.UseIRConversion)

	wsManager := lifecycle.New()
	wsRuntime := provideResponsesWSRuntime(cfg, nil, wsManager)
	wsExec := provideOpenAIWebSockets(wsRuntime, cfg, connections, textExec, nil, compatChoices, lineage, imagePolicy, cache)
	require.False(t, wsExec.UseIRConversion)

	nilCfgWSExec := provideOpenAIWebSockets(nil, nil, connections, nilCfgTextExec, nil, compatChoices, lineage, imagePolicy, cache)
	require.False(t, nilCfgWSExec.UseIRConversion)

	msgOpts := messageExecutionOptions(cfg)
	require.False(t, msgOpts.UseIRConversion)
	nilMsgOpts := messageExecutionOptions(nil)
	require.False(t, nilMsgOpts.UseIRConversion)

	messagesExec := provideMessagesExecution(&providercore.MessageCredentialSource{}, nil, nil, health, nil, readers, nil, nil, activity, nil, providerStore, deferred, cfg, headerFilter, nil)
	require.False(t, messagesExec.UseIRConversion())

	googleOpts := googleForwardOptions(cfg)
	require.False(t, googleOpts.UseIRConversion)

	toolCalls := provideGeminiToolCalls()
	require.NotNil(t, toolCalls)

	geminiRuntime := provideGeminiForward(providerStore, &providercore.GeminiTokenSource{}, health, nil, nil, headerFilter, cfg, activity, readers.Attributes, toolCalls)
	require.False(t, geminiRuntime.Options.UseIRConversion)
	require.False(t, geminiRuntime.UseIRConversion())
	require.Same(t, toolCalls, geminiRuntime.ToolCalls)
	geminiExec := provideGeminiExecutor(geminiRuntime)
	require.False(t, geminiExec.Runtime.Options.UseIRConversion)
	require.False(t, geminiExec.UseIRConversion())

	antigravityRuntime := provideAntigravityForward(providerStore, &providercore.AntigravityTokenSource{}, nil, nil, nil, readers, cache, cfg, activity, toolCalls)
	require.False(t, antigravityRuntime.Options.UseIRConversion)
	require.False(t, antigravityRuntime.UseIRConversion())
	require.Same(t, toolCalls, antigravityRuntime.ToolCalls)
	antigravityScope := session.GeminiToolScope{APIKeyID: 11, ProviderID: 22, Model: "claude-sonnet-4-5-thinking"}
	require.NotNil(t, antigravityRuntime.CallMemory(antigravityScope))
	antigravityExec := provideAntigravityExecutor(antigravityRuntime)
	require.False(t, antigravityExec.Runtime.Options.UseIRConversion)
	require.False(t, antigravityExec.UseIRConversion())

	labRouter := newProtocolLabRouter(t, labOptions{
		Providers: []labProvider{{
			ID:       91,
			Platform: "antigravity",
			Type:     "oauth",
			BaseURL:  "http://127.0.0.1:18080",
			Model:    "claude-sonnet-4-5",
		}},
	})
	require.NotNil(t, labRouter.unified.Gemini.Runtime.ToolCalls)
	require.Same(t, labRouter.unified.Gemini.Runtime.ToolCalls, labRouter.unified.Antigravity.Runtime.ToolCalls)
	require.False(t, labRouter.unified.Antigravity.UseIRConversion())
	require.False(t, labRouter.unified.OpenAI.Text.UseIRConversion)
	require.False(t, labRouter.unified.OpenAI.Output.Options.UseIRConversion)
	require.False(t, labRouter.unified.OpenAI.Grok.UseIRConversion)
	require.False(t, labRouter.wsExecutor.UseIRConversion)

	irLabRouter := newProtocolLabRouter(t, labOptions{
		UseIRConversion: true,
		Providers: []labProvider{{
			ID:       92,
			Platform: "antigravity",
			Type:     "oauth",
			BaseURL:  "http://127.0.0.1:18080",
			Model:    "claude-sonnet-4-5",
		}},
	})
	require.True(t, irLabRouter.unified.Antigravity.UseIRConversion())
	require.True(t, irLabRouter.unified.OpenAI.Text.UseIRConversion)
	require.True(t, irLabRouter.unified.OpenAI.Output.Options.UseIRConversion)
	require.True(t, irLabRouter.unified.OpenAI.Grok.UseIRConversion)
	require.True(t, irLabRouter.wsExecutor.UseIRConversion)
	require.NotNil(t, irLabRouter.unified.Antigravity.Runtime.ToolCalls)
	require.Same(t, irLabRouter.unified.Gemini.Runtime.ToolCalls, irLabRouter.unified.Antigravity.Runtime.ToolCalls)

	qoderTokens := provideradapter.NewQoderTokenProvider(qoder.SessionBuilder{})
	qoderRuntime := provideQoderRuntime(qoderTokens, nil, nil, &providerpostgres.ProviderStore{}, readers.Attributes)
	require.False(t, qoderRuntime.UseIRConversion())
	require.False(t, qoderRuntime.Executor().UseIRConversion())

	unifiedExec := provideUnifiedTextExecutor(responsesExec, messagesExec, geminiExec, antigravityExec, qoderRuntime, nil, nil, nil, cfg, nil)
	require.False(t, unifiedExec.UseIRConversion)

	countTokensHTTP := provideCountTokensHTTP(nil, messagesExec, nil, nil, nil, cfg, activity, nil, nil, nil, nil, auxiliaryExec, geminiExec, nil)
	require.False(t, countTokensHTTP.UseIRConversion)
	nilCfgCountTokensHTTP := provideCountTokensHTTP(nil, messagesExec, nil, nil, nil, nil, activity, nil, nil, nil, nil, auxiliaryExec, geminiExec, nil)
	require.False(t, nilCfgCountTokensHTTP.UseIRConversion)

	msgAttempt := messageAttemptBindings(nil, nil, messagesExec, antigravityExec, geminiExec, nil, nil, GatewayCompletionRecorders{}, &messageHTTPBindings{}, nil, nil, nil, cfg, nil, nil, nil, cache, nil)
	require.NotNil(t, msgAttempt.Forward.UseGeminiIRConversion)
	require.False(t, msgAttempt.Forward.UseGeminiIRConversion())

	var nilMessagesExec *gatewayhttp.MessagesExecutor
	var nilGeminiRuntime *googleforward.Gemini
	var nilAntigravityRuntime *googleforward.Antigravity
	var nilGeminiExec *gatewayhttp.GeminiExecutor
	var nilAntigravityExec *gatewayhttp.AntigravityExecutor
	var nilQoderRuntime *gatewayprovider.QoderRuntime
	require.False(t, nilMessagesExec.UseIRConversion())
	require.False(t, nilGeminiRuntime.UseIRConversion())
	require.False(t, nilAntigravityRuntime.UseIRConversion())
	require.Nil(t, nilGeminiRuntime.CallMemory(antigravityScope))
	require.Nil(t, nilAntigravityRuntime.CallMemory(antigravityScope))
	require.False(t, nilGeminiExec.UseIRConversion())
	require.False(t, nilAntigravityExec.UseIRConversion())
	require.False(t, nilQoderRuntime.UseIRConversion())
}
