package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit/mockupstream"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// protocol_lab_stage5_scenario_test.go exercises Stage 5 same-protocol OpenAI
// Responses client-tool lowering and response restoration across
// http_routes.go, gateway_middleware.go, gateway_selection.go,
// gateway_openai_text_http.go, gateway_openai_text_execution.go,
// gateway_openai_attempts.go, gateway_response_output.go,
// gateway_grok_execution.go, gateway_openai_ws_http.go, and
// gateway_ws_connections.go. Function-only Responses upstreams (OpenAI API Key
// passthrough, DeepSeek API Key Responses, Grok OAuth and API Key, and the
// Responses WebSocket HTTP bridge) reject freeform custom tools, scoped
// namespaces, and client tool_search declarations unless the gateway lowers
// them on egress and reconstructs client identities on streaming and buffered
// responses.
//
// Paired side-by-side evaluations run both UseIRConversion=false (legacy
// protocol/bridge) and UseIRConversion=true (protocol/convert lightweight
// adaptation) across canonical wire scenarios, hosted-tool intermediate stream
// events, Grok Compact turns, Codex alias reversal, multi-turn WebSocket
// warmup continuations, and local 400/1008 collision gates, locking item-by-item
// defect reconciliation inside testdata/golden/stage5_responses_tools_legacy_vs_ir.json.

const (
	// Stage 5 T5 law identifiers classify HTTP client-tool restoration and
	// Responses WebSocket HTTP bridge multi-turn cells in the Stage 5 golden report.
	lawT5ClientTools = "T5_CLIENT_TOOLS" // HTTP streaming/buffered client-tool adaptation law
	lawT5WSBridge    = "T5_WS_BRIDGE"    // Responses WebSocket HTTP bridge client-tool law

	// Stage 5 synthetic scenario slugs identify targeted client-tool, hosted
	// event, collision, and WebSocket warmup/continuation cells.
	scenarioStage5BufferedTools        = "buffered_custom_namespace_search"        // buffered JSON custom + search + namespace + scoped custom
	scenarioStage5ScopedCustom         = "scoped_custom_in_namespace"              // custom child tool nested inside namespace declaration
	scenarioStage5OmittedArgsDone      = "custom_stream_omitted_args_done"         // lowered custom stream omitting function_call_arguments.done
	scenarioStage5HostedStreamEvents   = "hosted_intermediate_events_passthrough"  // partial_image + web_search_call.searching + mcp_* interleaved
	scenarioStage5ToolCollision400     = "tool_name_collision_local_400"           // colliding tool names rejected locally with 400 and zero failover/penalty
	scenarioStage5WSWarmupContinuation = "ws_warmup_continuation_custom_namespace" // WS generate=false warmup + omitted tools/model + custom/namespace replay
	scenarioStage5WSExplicitToolsReset = "ws_explicit_tools_empty_reset"           // WS explicit tools:[] clears inherited session LoweredTools
	scenarioStage5WSPrebyteFailover    = "ws_prebyte_failover_toolmap_isolation"   // WS Turn 1 additional_tools and Turn 2 HTTP 429 failover isolation
	scenarioStage5WSScopedCustom       = "ws_scoped_custom_in_namespace"           // WS bridge restoration of custom child inside namespace
	scenarioStage5WSNativeCarrier      = "ws_native_carrier_replay"                // WS bridge PrepareNativeReplay same-account unpack and foreign strip
	scenarioStage5WSToolCollision1008  = "ws_tool_conflict_1008_no_penalty"        // WS bridge collision closes with 1008 and zero upstream/health side effects

	// Stage 5 violation rule codes report un-restored client tools, dropped
	// hosted-tool events, unexpected failover, or schedule health penalties.
	ruleClientToolNotRestored      = "client_tool_not_restored"     // lowered custom, namespace, or tool_search call was not restored
	ruleHostedStreamEventDropped   = "hosted_stream_event_dropped"  // partial_image, web_search_call.searching, or mcp_* event disappeared
	ruleUnexpectedCollisionStatus  = "unexpected_collision_status"  // tool collision did not return local HTTP 400 or WS 1008
	ruleCollisionTriggeredFailover = "collision_triggered_failover" // local tool collision contacted upstream or fallback provider
	ruleCollisionPenalizedHealth   = "collision_penalized_health"   // local tool collision recorded provider error or cooldown penalty
	ruleWSStaleToolsLeaked         = "ws_stale_tools_leaked"        // cleared or duplicate WS session tools leaked to upstream request
)

// stage5ReconciliationSummary aggregates cell counts and legacy-vs-IR defect
// resolution counters for one Stage 5 route or across all Stage 5 routes.
type stage5ReconciliationSummary struct {
	TotalCells                 int `json:"total_cells"`                   // total cells evaluated
	LegacyPassed               int `json:"legacy_passed"`                 // cells passing under UseIRConversion=false
	LegacySkipped              int `json:"legacy_skipped"`                // cells skipped due to inapplicable fixtures
	LegacyFailed               int `json:"legacy_failed"`                 // cells failing under UseIRConversion=false
	IRPassed                   int `json:"ir_passed"`                     // cells passing under UseIRConversion=true
	IRSkipped                  int `json:"ir_skipped"`                    // cells skipped under UseIRConversion=true
	IRFailed                   int `json:"ir_failed"`                     // cells failing under UseIRConversion=true
	Fixed                      int `json:"fixed"`                         // legacy fail cells resolved on Stage 5 IR paths
	StillPresent               int `json:"still_present"`                 // native non-converted SSE framing quirks intentionally unchanged
	Regressed                  int `json:"regressed"`                     // legacy pass cells failing on Stage 5 IR paths (must be 0)
	ClientToolDefectsRemaining int `json:"client_tool_defects_remaining"` // Stage 5 client-tool adaptation failures remaining (must be 0)
}

// stage5RouteReconciliation summarizes legacy-vs-IR cell counts for one Stage 5
// HTTP or WebSocket HTTP bridge same-protocol Responses route.
type stage5RouteReconciliation struct {
	Route        string                      `json:"route"`         // stable route slug
	Client       protocol.ProtocolID         `json:"client"`        // openai_responses or openai_responses_websocket
	Upstream     protocol.ProtocolID         `json:"upstream"`      // openai_responses
	ProviderKind string                      `json:"provider_kind"` // target provider kind identifier
	Model        string                      `json:"model"`         // mapped upstream model identifier
	Summary      stage5ReconciliationSummary `json:"summary"`       // per-route cell and resolution counters
}

// stage5DefectResolution records one failing UseIRConversion=false cell on a
// Stage 5 route together with its verified legacy root cause and Stage 5 outcome.
type stage5DefectResolution struct {
	Route        string              `json:"route"`         // stable Stage 5 route slug
	Client       protocol.ProtocolID `json:"client"`        // inbound client protocol
	Upstream     protocol.ProtocolID `json:"upstream"`      // outbound upstream protocol
	ProviderKind string              `json:"provider_kind"` // provider kind slug
	Scenario     string              `json:"scenario"`      // scenario identifier
	Law          string              `json:"law"`           // evaluated T5 law identifier
	LegacyRules  []string            `json:"legacy_rules"`  // violated rule IDs on UseIRConversion=false
	LegacyReason string              `json:"legacy_reason"` // verified single-line legacy root cause
	Stage5Status string              `json:"stage5_status"` // "fixed" or "still_present"
	// Stage5Rules lists remaining rule IDs only when Stage5Status is
	// "still_present" and omits the field when "fixed".
	Stage5Rules []string `json:"stage5_rules,omitzero"` // remaining native non-converted SSE rules
	Resolution  string   `json:"resolution"`            // verified single-line explanation of Stage 5 outcome
}

// stage5LegacyVsIRReport serializes into
// testdata/golden/stage5_responses_tools_legacy_vs_ir.json to audit all four
// HTTP same-protocol client-tool routes and all three WebSocket HTTP bridge routes.
type stage5LegacyVsIRReport struct {
	Stage   int                         `json:"stage"`   // protocol refactor stage number (5)
	Routes  []stage5RouteReconciliation `json:"routes"`  // per-route summaries across 7 routes
	Overall stage5ReconciliationSummary `json:"overall"` // aggregate counters across all 314 cells
	Defects []stage5DefectResolution    `json:"defects"` // ordered item-by-item legacy defect resolutions
}

// TestProtocolLabIRStage5ResponsesClientToolsMatrix exercises Stage 5's
// same-protocol OpenAI Responses client-tool lowering and restoration with
// UseIRConversion enabled across OpenAI API Key passthrough, DeepSeek API Key
// Responses, Grok OAuth and API Key (including /v1/responses/compact), and the
// Responses WebSocket HTTP bridge. It verifies streaming and buffered tool
// restoration, hosted-tool intermediate event passthrough, DeepSeek field
// preservation, Codex alias reversal, multi-turn WS warmup continuations,
// local 400/1008 collision gates without failover or health penalties, and
// exact client-vs-UsageLog token parity.
func TestProtocolLabIRStage5ResponsesClientToolsMatrix(t *testing.T) {
	corpus := testkit.DefaultCorpus()
	httpSpecs := stage5FunctionOnlyResponsesProviders()
	respClient := protocolLabClients[1]

	t.Run("canonical_wire_scenarios_and_usage_across_http_routes", func(t *testing.T) {
		for _, prov := range httpSpecs {
			combo := labRouteCombo{
				slug:     respClient.slug + "_via_" + prov.kind,
				client:   respClient,
				provider: prov,
			}
			t.Run(combo.slug, func(t *testing.T) {
				for _, scenario := range []string{
					"text_basic",
					"text_unicode_split",
					"system_roles",
					"tool_single",
					"tool_parallel",
					"tool_args_fragmented",
					"tool_args_empty",
					"tool_result_image",
					"tool_result_error",
					"reasoning_summary",
					"reasoning_tool_replay",
					"reasoning_carrier_native",
					"tools_custom",
					"tools_namespace",
					"tools_search",
					"tools_hosted_search",
					"image_input",
					"document_input",
					"structured_output",
					"max_tokens",
					"refusal",
					"usage_cache",
					"empty_response",
				} {
					streamEntry, usageEntry := runStage5ResponsesScenarioCell(t, corpus, combo, scenario, true)
					require.Equal(t, testkit.BaselineStatusPass, streamEntry.Status,
						"%s/%s stream failed: rules=%v", combo.slug, scenario, streamEntry.Rules)
					require.Equal(t, testkit.BaselineStatusPass, usageEntry.Status,
						"%s/%s usage failed: rules=%v", combo.slug, scenario, usageEntry.Rules)
				}

				failoverEntry := runLabPreByteFailoverCell(t, corpus, combo, true)
				require.Equal(t, testkit.BaselineStatusPass, failoverEntry.Status,
					"%s failover failed: rules=%v", combo.slug, failoverEntry.Rules)

				errEntry := runLabErrorFormatCell(t, corpus, combo, true)
				require.True(t, errEntry.Status == testkit.BaselineStatusPass || isStage5NativeNonConvertedBehavior(combo.provider.kind, errEntry),
					"%s error format failed: rules=%v", combo.slug, errEntry.Rules)

				// Client-actionable 429 rate-limit errors format as 4xx client JSON envelopes on all routes.
				rlH := mockupstream.NewWithConfig(mockupstream.Config{
					Script: testkit.Script{
						Name: "s5_rate_limit_envelope",
						Turns: []testkit.Turn{{
							Fault: &testkit.Fault{
								Status:    http.StatusTooManyRequests,
								ErrorBody: formatUpstreamJSONError(protocol.ProtocolOpenAIResponses, http.StatusTooManyRequests, "rate limit reached"),
							},
						}},
					},
					Validation: combo.provider.validation,
				})
				rlSrv := newLabMockServer(combo.provider, rlH)
				defer rlSrv.Close()
				rlLab := newProtocolLabRouter(t, labOptions{
					Providers:       []labProvider{makeLabProviderSpec(1, 0, rlSrv.URL, combo.provider)},
					UseIRConversion: true,
				})
				rlGW := httptest.NewServer(rlLab)
				defer rlGW.Close()
				rlStatus, _, rlBody := sendLabClientRequest(t, rlGW, combo.client, []byte(`{"model":"gpt-5","stream":true,"input":[{"type":"message","role":"user","content":"ping"}]}`))
				require.Equal(t, http.StatusTooManyRequests, rlStatus)
				require.True(t, hasClientErrorEnvelope(protocol.ProtocolOpenAIResponses, rlBody))
				require.Empty(t, rlLab.UsageLogs())
			})
		}
	})

	t.Run("buffered_scoped_custom_and_omitted_args_done_across_http_routes", func(t *testing.T) {
		for _, prov := range httpSpecs {
			combo := labRouteCombo{
				slug:     respClient.slug + "_via_" + prov.kind,
				client:   respClient,
				provider: prov,
			}
			t.Run(combo.slug, func(t *testing.T) {
				bufEntry := runStage5BufferedToolsCell(t, combo, true)
				require.Equal(t, testkit.BaselineStatusPass, bufEntry.Status,
					"%s buffered restoration failed: rules=%v", combo.slug, bufEntry.Rules)

				scopedEntry := runStage5ScopedCustomCell(t, combo, true)
				require.Equal(t, testkit.BaselineStatusPass, scopedEntry.Status,
					"%s scoped custom restoration failed: rules=%v", combo.slug, scopedEntry.Rules)

				omitEntry := runStage5OmittedArgsDoneCell(t, combo, true)
				require.Equal(t, testkit.BaselineStatusPass, omitEntry.Status,
					"%s omitted arguments.done synthesis failed: rules=%v", combo.slug, omitEntry.Rules)

				hostedEntry := runStage5HostedIntermediateEventsCell(t, combo, true)
				require.Equal(t, testkit.BaselineStatusPass, hostedEntry.Status,
					"%s hosted intermediate events failed: rules=%v", combo.slug, hostedEntry.Rules)
			})
		}
	})

	t.Run("deepseek_strips_prompt_cache_options_while_preserving_breakpoints_compaction_and_bare_tokens", func(t *testing.T) {
		foreignCarrier, err := ir.FormatCarrier(ir.Carrier{
			Scheme: ir.SchemeAnthropic,
			Data:   "EqQBForeignAnthropicSig",
			Text:   "Foreign Anthropic thought.",
		})
		require.NoError(t, err)

		reqBody := []byte(fmt.Sprintf(`{
			"model":"gpt-5",
			"stream":false,
			"store":false,
			"prompt_cache_options":{"ttl":"5m"},
			"x_custom_u64":9007199254740993,
			"tools":[
				{"type":"custom","name":"apply_patch","description":"Freeform patch"},
				{"type":"tool_search","execution":"client"},
				{"type":"namespace","name":"db","tools":[{"type":"function","name":"query","parameters":{"type":"object"}}]}
			],
			"input":[
				{"type":"message","role":"user","content":[{"type":"input_text","text":"inspect cache"}],"prompt_cache_breakpoint":true},
				{"type":"compaction","id":"cmp_keep_1","encrypted_content":"cmp_state_blob"},
				{"type":"reasoning","id":"rs_bare_keep","summary":[{"type":"summary_text","text":"bare summary"}],"encrypted_content":"gAAAA_bare_native_token"},
				{"type":"reasoning","id":"rs_foreign_drop","summary":[],"encrypted_content":%q},
				{"type":"message","id":"msg_prev_1","role":"assistant","content":[{"type":"output_text","text":"prior"}],"prompt_cache_breakpoint":true},
				{"type":"custom_tool_call","id":"ctc_h1","call_id":"call_h1","name":"apply_patch","input":"*** Begin Patch\n*** End Patch"},
				{"type":"custom_tool_call_output","id":"ctco_h1","call_id":"call_h1","output":"ok"}
			]
		}`, foreignCarrier))

		bufferedUpstreamJSON := `{
			"id":"resp_ds_preserve",
			"object":"response",
			"created_at":1760000500,
			"status":"completed",
			"model":"deepseek-chat",
			"output":[
				{"id":"fc_out_1","type":"function_call","status":"completed","call_id":"call_out_1","name":"apply_patch","arguments":"{\"input\":\"*** Begin Patch\\n*** Add File: a.txt\\n+ok\\n*** End Patch\"}"},
				{"id":"fc_out_2","type":"function_call","status":"completed","call_id":"call_out_2","name":"db__query","arguments":"{\"sql\":\"select 1\"}"}
			],
			"usage":{"input_tokens":80,"output_tokens":20,"total_tokens":100,"input_tokens_details":{"cached_tokens":30},"output_tokens_details":{"reasoning_tokens":0}}
		}`

		for _, tc := range []struct {
			name                  string              // subtest scenario name
			spec                  labProviderKindSpec // target provider specification under test
			wantPromptCacheOption bool                // whether top-level prompt_cache_options survives upstream
		}{
			{
				name:                  "deepseek_responses_strips_top_level_prompt_cache_options",
				spec:                  stage5DeepSeekResponsesLabSpec(),
				wantPromptCacheOption: false,
			},
			{
				name:                  "openai_apikey_passthrough_keeps_top_level_prompt_cache_options",
				spec:                  stage5OpenAIAPIKeyPassthroughLabSpec(),
				wantPromptCacheOption: true,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var mu sync.Mutex
				var captured [][]byte
				upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					raw, readErr := io.ReadAll(r.Body)
					require.NoError(t, readErr)
					mu.Lock()
					captured = append(captured, raw)
					mu.Unlock()
					violations := testkit.ValidateResponsesRequest(raw, tc.spec.validation)
					require.Empty(t, violations, "function-only violations: %+v", violations)
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					_, _ = io.WriteString(w, bufferedUpstreamJSON)
				}))
				defer upSrv.Close()

				lab := newProtocolLabRouter(t, labOptions{
					Providers:       []labProvider{makeLabProviderSpec(301, 0, upSrv.URL, tc.spec)},
					UseIRConversion: true,
				})
				gwSrv := httptest.NewServer(lab)
				defer gwSrv.Close()

				status, ct, respBytes := sendLabClientRequest(t, gwSrv, respClient, reqBody)
				require.Equal(t, http.StatusOK, status)
				require.Contains(t, strings.ToLower(ct), "application/json")

				mu.Lock()
				require.Len(t, captured, 1)
				wireBody := captured[0]
				mu.Unlock()

				require.Equal(t, tc.wantPromptCacheOption, gjson.GetBytes(wireBody, "prompt_cache_options").Exists())
				require.Equal(t, "9007199254740993", gjson.GetBytes(wireBody, "x_custom_u64").Raw)
				require.True(t, gjson.GetBytes(wireBody, "input.0.prompt_cache_breakpoint").Bool())
				require.Equal(t, "compaction", gjson.GetBytes(wireBody, "input.1.type").String())
				require.Equal(t, "cmp_state_blob", gjson.GetBytes(wireBody, "input.1.encrypted_content").String())
				require.Equal(t, "reasoning", gjson.GetBytes(wireBody, "input.2.type").String())
				require.Equal(t, "gAAAA_bare_native_token", gjson.GetBytes(wireBody, "input.2.encrypted_content").String())
				require.False(t, hasUnstrippedCarrierInTokenPaths(protocol.ProtocolOpenAIResponses, wireBody))
				require.Equal(t, "message", gjson.GetBytes(wireBody, "input.3.type").String())
				require.True(t, gjson.GetBytes(wireBody, "input.3.prompt_cache_breakpoint").Bool())
				require.Equal(t, "function_call", gjson.GetBytes(wireBody, "input.4.type").String())
				require.Equal(t, "function_call_output", gjson.GetBytes(wireBody, "input.5.type").String())

				// Client buffered JSON receives restored custom_tool_call and namespaced function_call.
				require.Equal(t, "custom_tool_call", gjson.GetBytes(respBytes, "output.0.type").String())
				require.Contains(t, gjson.GetBytes(respBytes, "output.0.input").String(), "*** Add File: a.txt")
				require.Equal(t, "function_call", gjson.GetBytes(respBytes, "output.1.type").String())
				require.Equal(t, "db", gjson.GetBytes(respBytes, "output.1.namespace").String())
				require.Equal(t, "query", gjson.GetBytes(respBytes, "output.1.name").String())

				logs := lab.UsageLogs()
				require.Len(t, logs, 1)
				require.Equal(t, 50, logs[0].InputTokens)
				require.Equal(t, 30, logs[0].CacheReadTokens)
				require.Equal(t, 20, logs[0].OutputTokens)
			})
		}
	})

	t.Run("grok_responses_compact_lowers_client_tools_and_wraps_compaction_item", func(t *testing.T) {
		compactReq := []byte(`{
			"model":"gpt-5",
			"tools":[
				{"type":"custom","name":"apply_patch","description":"Edit files"},
				{"type":"tool_search","execution":"client"}
			],
			"input":[
				{"type":"additional_tools","tools":[
					{"type":"namespace","name":"db","tools":[{"type":"function","name":"query","parameters":{"type":"object"}}]}
				]},
				{"type":"message","role":"user","content":"summarize prior patch"},
				{"type":"custom_tool_call","id":"ctc_c1","call_id":"call_c1","name":"apply_patch","input":"*** Begin Patch\n*** End Patch"},
				{"type":"custom_tool_call_output","id":"ctco_c1","call_id":"call_c1","output":"patched"}
			]
		}`)
		grokCompactUpstreamResp := `{
			"id":"resp_grok_cmp",
			"object":"response",
			"model":"grok-4.5",
			"status":"completed",
			"output":[
				{"id":"rs_cmp","type":"reasoning","summary":[],"encrypted_content":"xai_compact_state_blob"},
				{"id":"msg_cmp","type":"message","role":"assistant","content":[{"type":"output_text","text":"<summary>Patched cleanly.</summary>"}]}
			],
			"usage":{"input_tokens":44,"output_tokens":12,"total_tokens":56,"input_tokens_details":{"cached_tokens":14}}
		}`

		for _, grokSpec := range grokLabProviderSpecs() {
			for _, compactPath := range []string{"/v1/responses/compact", "/responses/compact"} {
				t.Run(grokSpec.kind+compactPath, func(t *testing.T) {
					var mu sync.Mutex
					var captured [][]byte
					upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						raw, rErr := io.ReadAll(r.Body)
						require.NoError(t, rErr)
						mu.Lock()
						captured = append(captured, raw)
						mu.Unlock()
						violations := testkit.ValidateResponsesRequest(raw, grokSpec.validation)
						require.Empty(t, violations, "Grok compact function-only violations: %+v", violations)
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusOK)
						_, _ = io.WriteString(w, grokCompactUpstreamResp)
					}))
					defer upSrv.Close()

					lab := newProtocolLabRouter(t, labOptions{
						Providers: []labProvider{makeLabProviderSpec(401, 0, upSrv.URL, grokSpec)},
						AllowedProtocols: []protocol.ProtocolID{
							protocol.ProtocolOpenAIResponses,
							protocol.ProtocolResponsesCompact,
						},
						UseIRConversion: true,
					})
					gwSrv := httptest.NewServer(lab)
					defer gwSrv.Close()

					compactClient := respClient
					compactClient.path = compactPath
					status, _, respBytes := sendLabClientRequest(t, gwSrv, compactClient, compactReq)
					require.Equal(t, http.StatusOK, status, string(respBytes))

					mu.Lock()
					require.Len(t, captured, 1)
					wireBody := captured[0]
					mu.Unlock()

					require.Equal(t, "none", gjson.GetBytes(wireBody, "tool_choice").String())
					require.False(t, gjson.GetBytes(wireBody, "store").Bool())
					require.Equal(t, "function", gjson.GetBytes(wireBody, "tools.0.type").String())
					require.Equal(t, "apply_patch", gjson.GetBytes(wireBody, "tools.0.name").String())
					require.Equal(t, "compaction", gjson.GetBytes(respBytes, "output.0.type").String())
					require.NotEmpty(t, gjson.GetBytes(respBytes, "output.0.encrypted_content").String())

					logs := lab.UsageLogs()
					require.Len(t, logs, 1)
					require.Equal(t, 30, logs[0].InputTokens)
					require.Equal(t, 14, logs[0].CacheReadTokens)
					require.Equal(t, 12, logs[0].OutputTokens)
				})
			}
		}
	})

	t.Run("codex_tool_name_reverse_and_native_namespace_switch_coordination", func(t *testing.T) {
		// OpenAI OAuth with openai_responses_flatten_namespaces=true keeps
		// ToolSupportAllResponses in ConversionDialect so native FlattenOpenAIResponsesNamespaces
		// (exempting image_gen) and AliasOpenAIOAuthReservedToolNames ("python" function ->
		// "python__tokenrouter") compose cleanly without double-flattening.
		oauthSSE := strings.Join([]string{
			`event: response.created`,
			`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_oauth_ns","object":"response","created_at":1760000600,"status":"in_progress","model":"gpt-5.4","output":[]}}`,
			``,
			`event: response.output_item.added`,
			`data: {"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"fc_ns_ws","type":"function_call","status":"in_progress","call_id":"call_ns_ws","name":"nb__python","arguments":""}}`,
			``,
			`event: response.function_call_arguments.done`,
			`data: {"type":"response.function_call_arguments.done","sequence_number":2,"item_id":"fc_ns_ws","output_index":0,"arguments":"{\"code\":\"1+1\"}"}`,
			``,
			`event: response.output_item.done`,
			`data: {"type":"response.output_item.done","sequence_number":3,"output_index":0,"item":{"id":"fc_ns_ws","type":"function_call","status":"completed","call_id":"call_ns_ws","name":"nb__python","arguments":"{\"code\":\"1+1\"}"}}`,
			``,
			`event: response.output_item.added`,
			`data: {"type":"response.output_item.added","sequence_number":4,"output_index":1,"item":{"id":"fc_top_ws","type":"function_call","status":"in_progress","call_id":"call_top_ws","name":"python__tokenrouter","arguments":""}}`,
			``,
			`event: response.function_call_arguments.done`,
			`data: {"type":"response.function_call_arguments.done","sequence_number":5,"item_id":"fc_top_ws","output_index":1,"arguments":"{\"code\":\"2+2\"}"}`,
			``,
			`event: response.output_item.done`,
			`data: {"type":"response.output_item.done","sequence_number":6,"output_index":1,"item":{"id":"fc_top_ws","type":"function_call","status":"completed","call_id":"call_top_ws","name":"python__tokenrouter","arguments":"{\"code\":\"2+2\"}"}}`,
			``,
			`event: response.completed`,
			`data: {"type":"response.completed","sequence_number":7,"response":{"id":"resp_oauth_ns","object":"response","created_at":1760000600,"status":"completed","model":"gpt-5.4","output":[{"id":"fc_ns_ws","type":"function_call","status":"completed","call_id":"call_ns_ws","name":"nb__python","arguments":"{\"code\":\"1+1\"}"},{"id":"fc_top_ws","type":"function_call","status":"completed","call_id":"call_top_ws","name":"python__tokenrouter","arguments":"{\"code\":\"2+2\"}"}],"usage":{"input_tokens":20,"output_tokens":8,"total_tokens":28,"input_tokens_details":{"cached_tokens":0},"output_tokens_details":{"reasoning_tokens":0}}}}`,
			``,
			``,
		}, "\n")

		oauthBufResp := `{"id":"resp_oauth_ns_buf","object":"response","created_at":1760000601,"status":"completed","model":"gpt-5.4","output":[{"id":"fc_ns_b1","type":"function_call","status":"completed","call_id":"call_ns_b1","name":"nb__python","arguments":"{\"code\":\"1+1\"}"},{"id":"fc_top_b1","type":"function_call","status":"completed","call_id":"call_top_b1","name":"python__tokenrouter","arguments":"{\"code\":\"2+2\"}"}],"usage":{"input_tokens":18,"output_tokens":6,"total_tokens":24,"input_tokens_details":{"cached_tokens":0},"output_tokens_details":{"reasoning_tokens":0}}}`

		var mu sync.Mutex
		var captured [][]byte
		upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			raw, rErr := io.ReadAll(r.Body)
			require.NoError(t, rErr)
			mu.Lock()
			captured = append(captured, raw)
			serveSSE := len(captured) == 1
			mu.Unlock()
			if serveSSE {
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				_, _ = io.WriteString(w, oauthSSE)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, oauthBufResp)
		}))
		defer upSrv.Close()

		lab := newProtocolLabRouter(t, labOptions{
			Providers: []labProvider{{
				ID:               601,
				Name:             "openai-oauth-flatten-ns",
				Platform:         capability.PlatformOpenAI,
				Type:             capability.ProviderTypeOAuth,
				BaseURL:          upSrv.URL,
				Models:           []string{"gpt-5.4"},
				ModelMapping:     map[string]string{"gpt-5": "gpt-5.4"},
				EnabledProtocols: []protocol.ProtocolID{protocol.ProtocolOpenAIResponses},
				Credentials: map[string]any{
					"access_token":       "oauth-lab-token",
					"chatgpt_account_id": "acct-lab-601",
				},
				Extra: map[string]any{
					"openai_responses_flatten_namespaces":       true,
					"openai_oauth_responses_websockets_v2_mode": "off",
				},
			}},
			HostOverrides:   map[string]string{"chatgpt.com": upSrv.URL},
			UseIRConversion: true,
		})
		gwSrv := httptest.NewServer(lab)
		defer gwSrv.Close()

		oauthReq := []byte(`{
			"model":"gpt-5",
			"stream":true,
			"instructions":"Coordinate namespace flattening and Codex alias reversal.",
			"tools":[
				{"type":"function","name":"python","parameters":{"type":"object","properties":{"code":{"type":"string"}}}},
				{"type":"namespace","name":"nb","tools":[
					{"type":"function","name":"python","parameters":{"type":"object","properties":{"code":{"type":"string"}}}}
				]},
				{"type":"namespace","name":"image_gen","tools":[
					{"type":"function","name":"render","parameters":{"type":"object"}}
				]}
			],
			"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"run both"}]}]
		}`)

		status, ct, respBytes := sendLabClientRequest(t, gwSrv, respClient, oauthReq)
		require.Equal(t, http.StatusOK, status, string(respBytes))
		require.Contains(t, strings.ToLower(ct), "text/event-stream")

		mu.Lock()
		require.Len(t, captured, 1)
		wireBody := captured[0]
		mu.Unlock()

		// Top-level "python" function is aliased for OAuth, "nb" namespace is flattened, and "image_gen" stays exempted.
		require.Contains(t, string(wireBody), `"python__tokenrouter"`)
		require.Contains(t, string(wireBody), `"name":"image_gen"`)

		frames, fErr := readAllSSEFrames(respBytes)
		require.NoError(t, fErr)
		require.Empty(t, testkit.ValidateStreamGrammar(protocol.ProtocolOpenAIResponses, frames, testkit.GrammarOptions{}))
		require.NotContains(t, string(respBytes), "__tokenrouter")
		require.Contains(t, string(respBytes), `"namespace":"nb"`)
		require.Contains(t, string(respBytes), `"name":"python"`)
		require.Empty(t, compareClientAndSettledUsage(protocol.ProtocolOpenAIResponses, frames, lab.UsageLogs()))

		// Also verify non-streaming (stream=false) OAuth namespace un-flattening and Codex alias reversal
		// (OpenAI OAuth streams SSE upstream and folds the completed response into buffered client JSON).
		oauthBufReq := bytes.Replace(oauthReq, []byte(`"stream":true`), []byte(`"stream":false`), 1)
		bufStatus, bufCT, bufBytes := sendLabClientRequest(t, gwSrv, respClient, oauthBufReq)
		require.Equal(t, http.StatusOK, bufStatus, string(bufBytes))
		require.Contains(t, strings.ToLower(bufCT), "application/json")
		require.NotContains(t, string(bufBytes), "__tokenrouter")
		require.Equal(t, "nb", gjson.GetBytes(bufBytes, "output.0.namespace").String())
		require.Equal(t, "python", gjson.GetBytes(bufBytes, "output.0.name").String())
		require.Equal(t, "python", gjson.GetBytes(bufBytes, "output.1.name").String())
	})

	t.Run("ws_http_bridge_warmup_continuation_reset_failover_and_hosted_events", func(t *testing.T) {
		wsProviders := stage5WSBridgeProviders()
		for _, prov := range wsProviders {
			t.Run(prov.kind, func(t *testing.T) {
				entry1 := runStage5WSWarmupContinuationCell(t, prov, true)
				require.Equal(t, testkit.BaselineStatusPass, entry1.Status,
					"ws warmup continuation failed on %s: rules=%v", prov.kind, entry1.Rules)

				entry2 := runStage5WSExplicitToolsResetCell(t, prov, true)
				require.Equal(t, testkit.BaselineStatusPass, entry2.Status,
					"ws explicit tools:[] reset failed on %s: rules=%v", prov.kind, entry2.Rules)

				entry3 := runStage5WSPrebyteFailoverIsolationCell(t, prov, true)
				require.Equal(t, testkit.BaselineStatusPass, entry3.Status,
					"ws pre-byte failover isolation failed on %s: rules=%v", prov.kind, entry3.Rules)

				entry4 := runStage5WSScopedCustomCell(t, prov, true)
				require.Equal(t, testkit.BaselineStatusPass, entry4.Status,
					"ws scoped custom failed on %s: rules=%v", prov.kind, entry4.Rules)

				entry5 := runStage5WSNativeCarrierCell(t, prov, true)
				require.Equal(t, testkit.BaselineStatusPass, entry5.Status,
					"ws native carrier replay failed on %s: rules=%v", prov.kind, entry5.Rules)
			})
		}
	})

	t.Run("client_tool_collision_returns_local_400_or_ws_1008_without_failover_or_health_penalty", func(t *testing.T) {
		for _, prov := range httpSpecs {
			combo := labRouteCombo{
				slug:     respClient.slug + "_via_" + prov.kind,
				client:   respClient,
				provider: prov,
			}
			t.Run("http_"+combo.slug, func(t *testing.T) {
				entry := runStage5HTTPToolCollisionCell(t, combo, true)
				require.Equal(t, testkit.BaselineStatusPass, entry.Status,
					"HTTP collision gate failed on %s: rules=%v", combo.slug, entry.Rules)
			})
		}
		for _, prov := range stage5WSBridgeProviders() {
			t.Run("ws_"+prov.kind, func(t *testing.T) {
				entry := runStage5WSToolCollisionCell(t, prov, true)
				require.Equal(t, testkit.BaselineStatusPass, entry.Status,
					"WS collision gate failed on %s: rules=%v", prov.kind, entry.Rules)
			})
		}
	})
}

// TestProtocolLabStage5ResponsesToolsLegacyVsIR executes all 314 Stage 5
// same-protocol Responses client-tool lowering cells (296 HTTP cells across
// OpenAI API Key passthrough, DeepSeek Responses, Grok OAuth, and Grok API Key
// plus 18 WebSocket HTTP bridge cells) under both UseIRConversion=false and
// UseIRConversion=true, writing
// testdata/golden/stage5_responses_tools_legacy_vs_ir.json. Every legacy
// client-tool defect must be resolved on Stage 5 IR paths with zero regressions.
func TestProtocolLabStage5ResponsesToolsLegacyVsIR(t *testing.T) {
	corpus := testkit.DefaultCorpus()
	respClient := protocolLabClients[1]

	report := stage5LegacyVsIRReport{Stage: 5}
	var regressedDetails []string
	var unresolvedToolDetails []string

	// 1. Evaluate all four HTTP same-protocol client-tool lowering routes (74 cells each).
	for _, prov := range stage5FunctionOnlyResponsesProviders() {
		combo := labRouteCombo{
			slug:     respClient.slug + "_via_" + prov.kind,
			client:   respClient,
			provider: prov,
		}
		legCells := evaluateStage5HTTPComboCells(t, corpus, combo, false)
		irCells := evaluateStage5HTTPComboCells(t, corpus, combo, true)
		require.Len(t, legCells, len(irCells))

		routeRec := stage5RouteReconciliation{
			Route:        combo.slug,
			Client:       protocol.ProtocolOpenAIResponses,
			Upstream:     protocol.ProtocolOpenAIResponses,
			ProviderKind: prov.kind,
			Model:        prov.upstreamModel,
		}
		for idx := range legCells {
			leg := legCells[idx]
			got := irCells[idx]
			require.Equal(t, leg.Scenario, got.Scenario)
			require.Equal(t, leg.Law, got.Law)
			recordStage5Comparison(
				&routeRec.Summary,
				&report.Defects,
				combo.slug,
				prov.kind,
				leg,
				got,
				&regressedDetails,
				&unresolvedToolDetails,
			)
		}
		report.Routes = append(report.Routes, routeRec)
		report.Overall = addStage5Summaries(report.Overall, routeRec.Summary)
	}

	// 2. Evaluate all three Responses WebSocket HTTP bridge routes (6 cells each).
	for _, prov := range stage5WSBridgeProviders() {
		routeSlug := "responses_ws_via_" + prov.kind
		legCells := evaluateStage5WSBridgeCells(t, routeSlug, prov, false)
		irCells := evaluateStage5WSBridgeCells(t, routeSlug, prov, true)
		require.Len(t, legCells, len(irCells))

		routeRec := stage5RouteReconciliation{
			Route:        routeSlug,
			Client:       protocol.ProtocolResponsesWebSocket,
			Upstream:     protocol.ProtocolOpenAIResponses,
			ProviderKind: prov.kind,
			Model:        prov.upstreamModel,
		}
		for idx := range legCells {
			leg := legCells[idx]
			got := irCells[idx]
			require.Equal(t, leg.Scenario, got.Scenario)
			require.Equal(t, leg.Law, got.Law)
			recordStage5Comparison(
				&routeRec.Summary,
				&report.Defects,
				routeSlug,
				prov.kind,
				leg,
				got,
				&regressedDetails,
				&unresolvedToolDetails,
			)
		}
		report.Routes = append(report.Routes, routeRec)
		report.Overall = addStage5Summaries(report.Overall, routeRec.Summary)
	}

	require.Zero(t, report.Overall.Regressed,
		"Stage 5 IR regressed %d legacy-passing cells:\n  %s",
		report.Overall.Regressed, strings.Join(regressedDetails, "\n  "))
	require.Zero(t, report.Overall.ClientToolDefectsRemaining,
		"Stage 5 IR left %d client-tool defects unresolved:\n  %s",
		report.Overall.ClientToolDefectsRemaining, strings.Join(unresolvedToolDetails, "\n  "))
	require.Equal(t, report.Overall.LegacyFailed, len(report.Defects))
	require.Equal(t, report.Overall.LegacyFailed, report.Overall.Fixed+report.Overall.StillPresent)
	require.Equal(t, report.Overall.IRFailed, report.Overall.StillPresent)

	for i, d := range report.Defects {
		require.NotEmpty(t, strings.TrimSpace(d.LegacyReason),
			"defect[%d] (%s/%s/%s rules=%v) missing legacy_reason", i, d.Route, d.Scenario, d.Law, d.LegacyRules)
		require.False(t, strings.ContainsAny(d.LegacyReason, "\r\n"),
			"defect[%d] legacy_reason must be single-line", i)
		require.NotEmpty(t, strings.TrimSpace(d.Resolution),
			"defect[%d] (%s/%s/%s) missing resolution", i, d.Route, d.Scenario, d.Law)
		require.False(t, strings.ContainsAny(d.Resolution, "\r\n"),
			"defect[%d] resolution must be single-line", i)
	}

	raw, err := testkit.MarshalDeterministicIndent(report)
	require.NoError(t, err)
	testkit.GoldenInDir(t, "testdata/golden", "stage5_responses_tools_legacy_vs_ir.json", raw)
}

// stage5WSBridgeProviders returns the three provider specifications exercised
// over the Responses WebSocket HTTP bridge (OpenAI API Key, Grok OAuth, and Grok API Key).
func stage5WSBridgeProviders() []labProviderKindSpec {
	grokSpecs := grokLabProviderSpecs()
	return []labProviderKindSpec{
		stage5OpenAIAPIKeyPassthroughLabSpec(),
		grokSpecs[0],
		grokSpecs[1],
	}
}

// evaluateStage5HTTPComboCells executes all 74 ordered T5 gateway cells for one
// Stage 5 HTTP function-only Responses route under useIR. Each returned
// LegacyBaselineEntry records pass, skip, or fail status alongside any violated
// request, stream, or usage rule identifiers.
func evaluateStage5HTTPComboCells(
	t *testing.T,
	corpus *testkit.Corpus,
	combo labRouteCombo,
	useIR bool,
) []testkit.LegacyBaselineEntry {
	t.Helper()
	cells := make([]testkit.LegacyBaselineEntry, 0, len(protocolLabScenarios)*2+8)
	for _, scenario := range protocolLabScenarios {
		streamEntry, usageEntry := runStage5ResponsesScenarioCell(t, corpus, combo, scenario, useIR)
		cells = append(cells, streamEntry, usageEntry)
	}
	cells = append(cells,
		runLabPreByteFailoverCell(t, corpus, combo, useIR),
		runLabMidstreamDisconnectCell(t, corpus, combo, useIR),
		runLabErrorFormatCell(t, corpus, combo, useIR),
		runStage5BufferedToolsCell(t, combo, useIR),
		runStage5ScopedCustomCell(t, combo, useIR),
		runStage5OmittedArgsDoneCell(t, combo, useIR),
		runStage5HostedIntermediateEventsCell(t, combo, useIR),
		runStage5HTTPToolCollisionCell(t, combo, useIR),
	)
	return cells
}

// evaluateStage5WSBridgeCells executes all 6 ordered T5 WebSocket HTTP bridge
// cells for prov under useIR and stamps routeSlug onto every returned entry.
// Each entry reports BaselineStatusPass or BaselineStatusFail with deduplicated
// violation rule codes for paired reconciliation.
func evaluateStage5WSBridgeCells(
	t *testing.T,
	routeSlug string,
	prov labProviderKindSpec,
	useIR bool,
) []testkit.LegacyBaselineEntry {
	t.Helper()
	cells := []testkit.LegacyBaselineEntry{
		runStage5WSWarmupContinuationCell(t, prov, useIR),
		runStage5WSExplicitToolsResetCell(t, prov, useIR),
		runStage5WSPrebyteFailoverIsolationCell(t, prov, useIR),
		runStage5WSScopedCustomCell(t, prov, useIR),
		runStage5WSNativeCarrierCell(t, prov, useIR),
		runStage5WSToolCollisionCell(t, prov, useIR),
	}
	for i := range cells {
		cells[i].Route = routeSlug
	}
	return cells
}

// runStage5ResponsesScenarioCell executes one canonical wire scenario over a
// function-only Responses HTTP route, substituting realistic lowered
// function_call upstream streams on tools_custom, tools_namespace, and
// tools_search. Other scenarios delegate directly to runLabScenarioCell, while
// client-tool scenarios return paired T5_STREAM and T5_USAGE baseline entries.
func runStage5ResponsesScenarioCell(
	t *testing.T,
	corpus *testkit.Corpus,
	combo labRouteCombo,
	scenario string,
	useIR bool,
) (testkit.LegacyBaselineEntry, testkit.LegacyBaselineEntry) {
	t.Helper()
	switch scenario {
	case "tools_custom", "tools_namespace", "tools_search":
	default:
		return runLabScenarioCell(t, corpus, combo, scenario, useIR)
	}

	baseStream := testkit.LegacyBaselineEntry{
		Route:    combo.slug,
		Client:   combo.client.protocol,
		Upstream: combo.provider.upstreamProtocol,
		Scenario: scenario,
		Law:      lawT5Stream,
	}
	baseUsage := testkit.LegacyBaselineEntry{
		Route:    combo.slug,
		Client:   combo.client.protocol,
		Upstream: combo.provider.upstreamProtocol,
		Scenario: scenario,
		Law:      lawT5Usage,
	}

	reqMatches, err := corpus.QueryFixtures(testkit.FixtureQuery{
		Source:   testkit.SourceWire,
		Protocol: protocol.ProtocolOpenAIResponses,
		Kind:     testkit.FixtureRequest,
		Scenario: scenario,
	})
	require.NoError(t, err)
	require.NotEmpty(t, reqMatches)

	mockH := mockupstream.NewWithConfig(mockupstream.Config{
		Script: testkit.Script{
			Name:    "stage5_" + scenario,
			Default: testkit.Reply{Raw: stage5LoweredUpstreamStreamForScenario(scenario, combo.provider.upstreamModel)},
		},
		Validation: combo.provider.validation,
	})
	upSrv := newLabMockServer(combo.provider, mockH)
	defer upSrv.Close()

	lab := newProtocolLabRouter(t, labOptions{
		Providers:       []labProvider{makeLabProviderSpec(101, 0, upSrv.URL, combo.provider)},
		UseIRConversion: useIR,
	})
	gwSrv := httptest.NewServer(lab)
	defer gwSrv.Close()

	reqBody := prepareLabStreamRequestBody(combo.client.protocol, reqMatches[0].Data)
	status, contentType, respBody := sendLabClientRequest(t, gwSrv, combo.client, reqBody)

	var streamRules []string
	for _, v := range upSrv.Violations() {
		for _, rv := range v.RuleViolations {
			streamRules = appendUniqueLabRule(streamRules, rv.RuleID)
		}
		for range v.CheckErrors {
			streamRules = appendUniqueLabRule(streamRules, "mockupstream_check_error")
		}
	}

	isValidSSE200 := status == http.StatusOK && strings.Contains(strings.ToLower(contentType), "text/event-stream")
	var frames []sse.Frame
	if !isValidSSE200 {
		if len(streamRules) == 0 {
			streamRules = appendUniqueLabRule(streamRules, fmt.Sprintf("gateway_http_%d", status))
		}
	} else {
		parsedFrames, frameErr := readAllSSEFrames(respBody)
		frames = parsedFrames
		if frameErr != nil {
			streamRules = appendUniqueLabRule(streamRules, "client_sse_read_error")
		}
		for _, gv := range testkit.ValidateStreamGrammar(protocol.ProtocolOpenAIResponses, frames, testkit.GrammarOptions{}) {
			streamRules = appendUniqueLabRule(streamRules, gv.Rule)
		}
		if !stage5ClientStreamRestoredScenario(scenario, respBody) {
			streamRules = appendUniqueLabRule(streamRules, ruleClientToolNotRestored)
		}
	}

	if len(streamRules) > 0 {
		baseStream.Status = testkit.BaselineStatusFail
		baseStream.Rules = streamRules
	} else {
		baseStream.Status = testkit.BaselineStatusPass
	}

	if !isValidSSE200 {
		baseUsage.Status = testkit.BaselineStatusFail
		baseUsage.Rules = []string{ruleRequestRejectedBeforeStream}
		return baseStream, baseUsage
	}

	usageRules := compareClientAndSettledUsage(combo.client.protocol, frames, lab.UsageLogs())
	if len(usageRules) > 0 {
		baseUsage.Status = testkit.BaselineStatusFail
		baseUsage.Rules = usageRules
	} else {
		baseUsage.Status = testkit.BaselineStatusPass
	}
	return baseStream, baseUsage
}

// stage5LoweredUpstreamStreamForScenario returns the lowered function_call
// Responses SSE stream emitted by a function-only upstream for tools_custom,
// tools_namespace, or tools_search. Unrecognized scenario names panic
// immediately so callers cannot evaluate empty synthetic streams.
func stage5LoweredUpstreamStreamForScenario(scenario, model string) string {
	modelJSON, _ := json.Marshal(model)
	switch scenario {
	case "tools_custom":
		return strings.Join([]string{
			"event: response.created",
			fmt.Sprintf(`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_tools_custom","object":"response","created_at":1760000000,"status":"in_progress","model":%s,"output":[]}}`, modelJSON),
			"",
			"event: response.in_progress",
			fmt.Sprintf(`data: {"type":"response.in_progress","sequence_number":1,"response":{"id":"resp_tools_custom","object":"response","created_at":1760000000,"status":"in_progress","model":%s,"output":[]}}`, modelJSON),
			"",
			"event: response.output_item.added",
			`data: {"type":"response.output_item.added","sequence_number":2,"output_index":0,"item":{"id":"fc_patch_2","type":"function_call","status":"in_progress","call_id":"call_patch_2","name":"apply_patch","arguments":""}}`,
			"",
			"event: response.function_call_arguments.delta",
			`data: {"type":"response.function_call_arguments.delta","sequence_number":3,"item_id":"fc_patch_2","output_index":0,"delta":"{\"input\":\"*** Begin Patch\\n*** Update File: README.md\\n@@\\n"}`,
			"",
			"event: response.function_call_arguments.delta",
			`data: {"type":"response.function_call_arguments.delta","sequence_number":4,"item_id":"fc_patch_2","output_index":0,"delta":"-Default timeout: 5s\\n+Default timeout: 15s\\n*** End Patch\\n\"}"}`,
			"",
			"event: response.function_call_arguments.done",
			`data: {"type":"response.function_call_arguments.done","sequence_number":5,"item_id":"fc_patch_2","output_index":0,"arguments":"{\"input\":\"*** Begin Patch\\n*** Update File: README.md\\n@@\\n-Default timeout: 5s\\n+Default timeout: 15s\\n*** End Patch\\n\"}"}`,
			"",
			"event: response.output_item.done",
			`data: {"type":"response.output_item.done","sequence_number":6,"output_index":0,"item":{"id":"fc_patch_2","type":"function_call","status":"completed","call_id":"call_patch_2","name":"apply_patch","arguments":"{\"input\":\"*** Begin Patch\\n*** Update File: README.md\\n@@\\n-Default timeout: 5s\\n+Default timeout: 15s\\n*** End Patch\\n\"}"}}`,
			"",
			"event: response.completed",
			fmt.Sprintf(`data: {"type":"response.completed","sequence_number":7,"response":{"id":"resp_tools_custom","object":"response","created_at":1760000000,"status":"completed","model":%s,"output":[{"id":"fc_patch_2","type":"function_call","status":"completed","call_id":"call_patch_2","name":"apply_patch","arguments":"{\"input\":\"*** Begin Patch\\n*** Update File: README.md\\n@@\\n-Default timeout: 5s\\n+Default timeout: 15s\\n*** End Patch\\n\"}"}],"usage":{"input_tokens":104,"output_tokens":42,"total_tokens":146,"input_tokens_details":{"cached_tokens":0},"output_tokens_details":{"reasoning_tokens":0}}}}`, modelJSON),
			"",
			"",
		}, "\n")

	case "tools_namespace":
		return strings.Join([]string{
			"event: response.created",
			fmt.Sprintf(`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_tools_namespace","object":"response","created_at":1760000000,"status":"in_progress","model":%s,"output":[]}}`, modelJSON),
			"",
			"event: response.in_progress",
			fmt.Sprintf(`data: {"type":"response.in_progress","sequence_number":1,"response":{"id":"resp_tools_namespace","object":"response","created_at":1760000000,"status":"in_progress","model":%s,"output":[]}}`, modelJSON),
			"",
			"event: response.output_item.added",
			`data: {"type":"response.output_item.added","sequence_number":2,"output_index":0,"item":{"id":"fc_ns_trace_2","type":"function_call","status":"in_progress","call_id":"call_ns_trace_2","name":"enterprise_observability_telemetry_connector__query_di__5375327d","arguments":""}}`,
			"",
			"event: response.function_call_arguments.delta",
			`data: {"type":"response.function_call_arguments.delta","sequence_number":3,"item_id":"fc_ns_trace_2","output_index":0,"delta":"{\"service\":\"checkout\","}`,
			"",
			"event: response.function_call_arguments.delta",
			`data: {"type":"response.function_call_arguments.delta","sequence_number":4,"item_id":"fc_ns_trace_2","output_index":0,"delta":"\"limit\":20}"}`,
			"",
			"event: response.function_call_arguments.done",
			`data: {"type":"response.function_call_arguments.done","sequence_number":5,"item_id":"fc_ns_trace_2","output_index":0,"arguments":"{\"service\":\"checkout\",\"limit\":20}"}`,
			"",
			"event: response.output_item.done",
			`data: {"type":"response.output_item.done","sequence_number":6,"output_index":0,"item":{"id":"fc_ns_trace_2","type":"function_call","status":"completed","call_id":"call_ns_trace_2","name":"enterprise_observability_telemetry_connector__query_di__5375327d","arguments":"{\"service\":\"checkout\",\"limit\":20}"}}`,
			"",
			"event: response.output_item.added",
			`data: {"type":"response.output_item.added","sequence_number":7,"output_index":1,"item":{"id":"fc_ns_spawn_2","type":"function_call","status":"in_progress","call_id":"call_ns_spawn_2","name":"collaboration__spawn_agent","arguments":""}}`,
			"",
			"event: response.function_call_arguments.delta",
			`data: {"type":"response.function_call_arguments.delta","sequence_number":8,"item_id":"fc_ns_spawn_2","output_index":1,"delta":"{\"task\":\"summarize slow spans\"}"}`,
			"",
			"event: response.function_call_arguments.done",
			`data: {"type":"response.function_call_arguments.done","sequence_number":9,"item_id":"fc_ns_spawn_2","output_index":1,"arguments":"{\"task\":\"summarize slow spans\"}"}`,
			"",
			"event: response.output_item.done",
			`data: {"type":"response.output_item.done","sequence_number":10,"output_index":1,"item":{"id":"fc_ns_spawn_2","type":"function_call","status":"completed","call_id":"call_ns_spawn_2","name":"collaboration__spawn_agent","arguments":"{\"task\":\"summarize slow spans\"}"}}`,
			"",
			"event: response.completed",
			fmt.Sprintf(`data: {"type":"response.completed","sequence_number":11,"response":{"id":"resp_tools_namespace","object":"response","created_at":1760000000,"status":"completed","model":%s,"output":[{"id":"fc_ns_trace_2","type":"function_call","status":"completed","call_id":"call_ns_trace_2","name":"enterprise_observability_telemetry_connector__query_di__5375327d","arguments":"{\"service\":\"checkout\",\"limit\":20}"},{"id":"fc_ns_spawn_2","type":"function_call","status":"completed","call_id":"call_ns_spawn_2","name":"collaboration__spawn_agent","arguments":"{\"task\":\"summarize slow spans\"}"}],"usage":{"input_tokens":132,"output_tokens":38,"total_tokens":170,"input_tokens_details":{"cached_tokens":0},"output_tokens_details":{"reasoning_tokens":0}}}}`, modelJSON),
			"",
			"",
		}, "\n")

	case "tools_search":
		return strings.Join([]string{
			"event: response.created",
			fmt.Sprintf(`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_tools_search","object":"response","created_at":1760000000,"status":"in_progress","model":%s,"output":[]}}`, modelJSON),
			"",
			"event: response.in_progress",
			fmt.Sprintf(`data: {"type":"response.in_progress","sequence_number":1,"response":{"id":"resp_tools_search","object":"response","created_at":1760000000,"status":"in_progress","model":%s,"output":[]}}`, modelJSON),
			"",
			"event: response.output_item.added",
			`data: {"type":"response.output_item.added","sequence_number":2,"output_index":0,"item":{"id":"fc_slack_2","type":"function_call","status":"in_progress","call_id":"call_search_2","name":"tool_search","arguments":""}}`,
			"",
			"event: response.function_call_arguments.delta",
			`data: {"type":"response.function_call_arguments.delta","sequence_number":3,"item_id":"fc_slack_2","output_index":0,"delta":"{\"query\":\"slack notify\",\"limit\":3}"}`,
			"",
			"event: response.function_call_arguments.done",
			`data: {"type":"response.function_call_arguments.done","sequence_number":4,"item_id":"fc_slack_2","output_index":0,"arguments":"{\"query\":\"slack notify\",\"limit\":3}"}`,
			"",
			"event: response.output_item.done",
			`data: {"type":"response.output_item.done","sequence_number":5,"output_index":0,"item":{"id":"fc_slack_2","type":"function_call","status":"completed","call_id":"call_search_2","name":"tool_search","arguments":"{\"query\":\"slack notify\",\"limit\":3}"}}`,
			"",
			"event: response.output_item.added",
			`data: {"type":"response.output_item.added","sequence_number":6,"output_index":1,"item":{"id":"fc_inc_2","type":"function_call","status":"in_progress","call_id":"call_inc_2","name":"pager__list_incidents","arguments":""}}`,
			"",
			"event: response.function_call_arguments.delta",
			`data: {"type":"response.function_call_arguments.delta","sequence_number":7,"item_id":"fc_inc_2","output_index":1,"delta":"{\"severity\":\"sev2\"}"}`,
			"",
			"event: response.function_call_arguments.done",
			`data: {"type":"response.function_call_arguments.done","sequence_number":8,"item_id":"fc_inc_2","output_index":1,"arguments":"{\"severity\":\"sev2\"}"}`,
			"",
			"event: response.output_item.done",
			`data: {"type":"response.output_item.done","sequence_number":9,"output_index":1,"item":{"id":"fc_inc_2","type":"function_call","status":"completed","call_id":"call_inc_2","name":"pager__list_incidents","arguments":"{\"severity\":\"sev2\"}"}}`,
			"",
			"event: response.completed",
			fmt.Sprintf(`data: {"type":"response.completed","sequence_number":10,"response":{"id":"resp_tools_search","object":"response","created_at":1760000000,"status":"completed","model":%s,"output":[{"id":"fc_slack_2","type":"function_call","status":"completed","call_id":"call_search_2","name":"tool_search","arguments":"{\"query\":\"slack notify\",\"limit\":3}"},{"id":"fc_inc_2","type":"function_call","status":"completed","call_id":"call_inc_2","name":"pager__list_incidents","arguments":"{\"severity\":\"sev2\"}"}],"usage":{"input_tokens":148,"output_tokens":36,"total_tokens":184,"input_tokens_details":{"cached_tokens":0},"output_tokens_details":{"reasoning_tokens":0}}}}`, modelJSON),
			"",
			"",
		}, "\n")

	default:
		panic("unexpected scenario: " + scenario)
	}
}

// stage5ClientStreamRestoredScenario reports whether respBody contains the
// restored client tool items expected for tools_custom, tools_namespace, or
// tools_search. Scenarios outside those three client-tool cases return true so
// callers skip tool-specific marker checks.
func stage5ClientStreamRestoredScenario(scenario string, respBody []byte) bool {
	s := string(respBody)
	switch scenario {
	case "tools_custom":
		return strings.Contains(s, `"type":"custom_tool_call"`) &&
			strings.Contains(s, `"type":"response.custom_tool_call_input.done"`) &&
			strings.Contains(s, "Default timeout: 15s")
	case "tools_namespace":
		return strings.Contains(s, `"namespace":"enterprise_observability_telemetry_connector"`) &&
			strings.Contains(s, `"name":"query_distributed_trace_spans_by_service"`) &&
			strings.Contains(s, `"namespace":"collaboration"`) &&
			strings.Contains(s, `"name":"spawn_agent"`)
	case "tools_search":
		return strings.Contains(s, `"type":"tool_search_call"`) &&
			strings.Contains(s, `"namespace":"pager"`) &&
			strings.Contains(s, `"name":"list_incidents"`)
	default:
		return true
	}
}

// runStage5BufferedToolsCell exercises non-streaming (stream=false) lowering
// and buffered JSON response restoration across custom, tool_search,
// namespace function, and scoped namespace custom tools while preserving large
// 64-bit integer metadata. It returns BaselineStatusPass when all four output
// items, 64-bit integers, and settled UsageLog counts match expectations, or
// BaselineStatusFail with violated rule codes otherwise.
func runStage5BufferedToolsCell(t *testing.T, combo labRouteCombo, useIR bool) testkit.LegacyBaselineEntry {
	t.Helper()
	entry := testkit.LegacyBaselineEntry{
		Route:    combo.slug,
		Client:   protocol.ProtocolOpenAIResponses,
		Upstream: protocol.ProtocolOpenAIResponses,
		Scenario: scenarioStage5BufferedTools,
		Law:      lawT5ClientTools,
	}

	reqBody := []byte(`{
		"model":"gpt-5",
		"stream":false,
		"tools":[
			{"type":"custom","name":"apply_patch","description":"Patch files"},
			{"type":"tool_search","execution":"client"},
			{"type":"namespace","name":"nb","tools":[
				{"type":"function","name":"query","parameters":{"type":"object"}}
			]},
			{"type":"namespace","name":"code","tools":[
				{"type":"custom","name":"exec","description":"Run snippet"}
			]}
		],
		"input":[{"type":"message","role":"user","content":"run buffered tools"}]
	}`)

	upJSON := fmt.Sprintf(`{
		"id":"resp_s5_buf",
		"object":"response",
		"created_at":1760000100,
		"status":"completed",
		"model":%q,
		"x_trace_u64":9007199254740993111,
		"output":[
			{"id":"fc_b1","type":"function_call","status":"completed","call_id":"c_b1","name":"apply_patch","arguments":"{\"input\":\"*** Begin Patch\\n*** End Patch\"}"},
			{"id":"fc_b2","type":"function_call","status":"completed","call_id":"c_b2","name":"tool_search","arguments":"{\"query\":\"nb\"}"},
			{"id":"fc_b3","type":"function_call","status":"completed","call_id":"c_b3","name":"nb__query","arguments":"{}"},
			{"id":"fc_b4","type":"function_call","status":"completed","call_id":"c_b4","name":"code__exec","arguments":"{\"input\":\"pwd\"}"}
		],
		"usage":{"input_tokens":36,"output_tokens":14,"total_tokens":50,"input_tokens_details":{"cached_tokens":6},"output_tokens_details":{"reasoning_tokens":0}}
	}`, combo.provider.upstreamModel)

	mockH := mockupstream.NewWithConfig(mockupstream.Config{
		Script:     testkit.Script{Name: "s5_buffered", Default: testkit.Reply{Raw: upJSON}},
		Validation: combo.provider.validation,
	})
	upSrv := newLabMockServer(combo.provider, mockH)
	defer upSrv.Close()

	lab := newProtocolLabRouter(t, labOptions{
		Providers:       []labProvider{makeLabProviderSpec(101, 0, upSrv.URL, combo.provider)},
		UseIRConversion: useIR,
	})
	gwSrv := httptest.NewServer(lab)
	defer gwSrv.Close()

	status, _, respBytes := sendLabClientRequest(t, gwSrv, combo.client, reqBody)

	var rules []string
	for _, v := range upSrv.Violations() {
		for _, rv := range v.RuleViolations {
			rules = appendUniqueLabRule(rules, rv.RuleID)
		}
	}
	if status != http.StatusOK {
		rules = appendUniqueLabRule(rules, fmt.Sprintf("gateway_http_%d", status))
	} else {
		if gjson.GetBytes(respBytes, "output.0.type").String() != "custom_tool_call" ||
			gjson.GetBytes(respBytes, "output.1.type").String() != "tool_search_call" ||
			gjson.GetBytes(respBytes, "output.2.namespace").String() != "nb" ||
			gjson.GetBytes(respBytes, "output.2.name").String() != "query" ||
			gjson.GetBytes(respBytes, "output.3.type").String() != "custom_tool_call" ||
			gjson.GetBytes(respBytes, "output.3.namespace").String() != "code" ||
			gjson.GetBytes(respBytes, "output.3.name").String() != "exec" ||
			gjson.GetBytes(respBytes, "output.3.input").String() != "pwd" ||
			gjson.GetBytes(respBytes, "x_trace_u64").Raw != "9007199254740993111" {
			rules = appendUniqueLabRule(rules, ruleClientToolNotRestored)
		}
		logs := lab.UsageLogs()
		if len(logs) != 1 || logs[0].InputTokens != 30 || logs[0].CacheReadTokens != 6 || logs[0].OutputTokens != 14 {
			rules = appendUniqueLabRule(rules, ruleUsageInputMismatch)
		}
	}

	if len(rules) > 0 {
		entry.Status = testkit.BaselineStatusFail
		entry.Rules = rules
	} else {
		entry.Status = testkit.BaselineStatusPass
	}
	return entry
}

// runStage5ScopedCustomCell exercises a custom tool nested inside a namespace
// declaration, verifying both function-only lowering and streaming restoration
// of custom_tool_call with its original namespace and name. Upstream rule
// rejections, stream grammar errors, or missing namespace metadata return
// BaselineStatusFail with the offending rule codes.
func runStage5ScopedCustomCell(t *testing.T, combo labRouteCombo, useIR bool) testkit.LegacyBaselineEntry {
	t.Helper()
	entry := testkit.LegacyBaselineEntry{
		Route:    combo.slug,
		Client:   protocol.ProtocolOpenAIResponses,
		Upstream: protocol.ProtocolOpenAIResponses,
		Scenario: scenarioStage5ScopedCustom,
		Law:      lawT5ClientTools,
	}

	reqBody := []byte(`{
		"model":"gpt-5",
		"stream":true,
		"tools":[
			{"type":"namespace","name":"code","tools":[
				{"type":"custom","name":"exec","description":"Run raw code snippet"}
			]}
		],
		"input":[{"type":"message","role":"user","content":"run scoped custom"}]
	}`)
	modelJSON, _ := json.Marshal(combo.provider.upstreamModel)
	upSSE := strings.Join([]string{
		"event: response.created",
		fmt.Sprintf(`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_sc_1","object":"response","created_at":1760000110,"status":"in_progress","model":%s,"output":[]}}`, modelJSON),
		"",
		"event: response.output_item.added",
		`data: {"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"fc_sc_1","type":"function_call","status":"in_progress","call_id":"call_sc_1","name":"code__exec","arguments":""}}`,
		"",
		"event: response.function_call_arguments.done",
		`data: {"type":"response.function_call_arguments.done","sequence_number":2,"item_id":"fc_sc_1","output_index":0,"arguments":"{\"input\":\"print(42)\"}"}`,
		"",
		"event: response.output_item.done",
		`data: {"type":"response.output_item.done","sequence_number":3,"output_index":0,"item":{"id":"fc_sc_1","type":"function_call","status":"completed","call_id":"call_sc_1","name":"code__exec","arguments":"{\"input\":\"print(42)\"}"}}`,
		"",
		"event: response.completed",
		fmt.Sprintf(`data: {"type":"response.completed","sequence_number":4,"response":{"id":"resp_sc_1","object":"response","created_at":1760000110,"status":"completed","model":%s,"output":[{"id":"fc_sc_1","type":"function_call","status":"completed","call_id":"call_sc_1","name":"code__exec","arguments":"{\"input\":\"print(42)\"}"}],"usage":{"input_tokens":18,"output_tokens":7,"total_tokens":25,"input_tokens_details":{"cached_tokens":0},"output_tokens_details":{"reasoning_tokens":0}}}}`, modelJSON),
		"",
		"",
	}, "\n")

	mockH := mockupstream.NewWithConfig(mockupstream.Config{
		Script:     testkit.Script{Name: "s5_scoped_custom", Default: testkit.Reply{Raw: upSSE}},
		Validation: combo.provider.validation,
	})
	upSrv := newLabMockServer(combo.provider, mockH)
	defer upSrv.Close()

	lab := newProtocolLabRouter(t, labOptions{
		Providers:       []labProvider{makeLabProviderSpec(101, 0, upSrv.URL, combo.provider)},
		UseIRConversion: useIR,
	})
	gwSrv := httptest.NewServer(lab)
	defer gwSrv.Close()

	status, _, respBytes := sendLabClientRequest(t, gwSrv, combo.client, reqBody)

	var rules []string
	for _, v := range upSrv.Violations() {
		for _, rv := range v.RuleViolations {
			rules = appendUniqueLabRule(rules, rv.RuleID)
		}
	}
	if status != http.StatusOK {
		rules = appendUniqueLabRule(rules, fmt.Sprintf("gateway_http_%d", status))
	} else {
		frames, fErr := readAllSSEFrames(respBytes)
		if fErr != nil {
			rules = appendUniqueLabRule(rules, "client_sse_read_error")
		}
		for _, gv := range testkit.ValidateStreamGrammar(protocol.ProtocolOpenAIResponses, frames, testkit.GrammarOptions{}) {
			rules = appendUniqueLabRule(rules, gv.Rule)
		}
		s := string(respBytes)
		if !strings.Contains(s, `"type":"custom_tool_call"`) ||
			!strings.Contains(s, `"namespace":"code"`) ||
			!strings.Contains(s, `"name":"exec"`) ||
			!strings.Contains(s, `"input":"print(42)"`) {
			rules = appendUniqueLabRule(rules, ruleClientToolNotRestored)
		}
		rules = append(rules, compareClientAndSettledUsage(protocol.ProtocolOpenAIResponses, frames, lab.UsageLogs())...)
	}

	if len(rules) > 0 {
		entry.Status = testkit.BaselineStatusFail
		entry.Rules = rules
	} else {
		entry.Status = testkit.BaselineStatusPass
	}
	return entry
}

// runStage5OmittedArgsDoneCell exercises a compatible function-only Responses
// stream that emits function_call_arguments.delta followed directly by
// response.output_item.done without response.function_call_arguments.done. The
// returned entry passes only when downstream SSE grammar succeeds and both
// custom_tool_call_input.delta and custom_tool_call_input.done are synthesized.
func runStage5OmittedArgsDoneCell(t *testing.T, combo labRouteCombo, useIR bool) testkit.LegacyBaselineEntry {
	t.Helper()
	entry := testkit.LegacyBaselineEntry{
		Route:    combo.slug,
		Client:   protocol.ProtocolOpenAIResponses,
		Upstream: protocol.ProtocolOpenAIResponses,
		Scenario: scenarioStage5OmittedArgsDone,
		Law:      lawT5ClientTools,
	}

	reqBody := []byte(`{
		"model":"gpt-5",
		"stream":true,
		"tools":[{"type":"custom","name":"apply_patch","description":"Patch"}],
		"input":[{"type":"message","role":"user","content":"patch without args.done"}]
	}`)
	modelJSON, _ := json.Marshal(combo.provider.upstreamModel)
	upSSE := strings.Join([]string{
		"event: response.created",
		fmt.Sprintf(`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_omit_1","object":"response","created_at":1760000120,"status":"in_progress","model":%s,"output":[]}}`, modelJSON),
		"",
		"event: response.output_item.added",
		`data: {"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"fc_om_1","type":"function_call","status":"in_progress","call_id":"call_om_1","name":"apply_patch","arguments":""}}`,
		"",
		"event: response.function_call_arguments.delta",
		`data: {"type":"response.function_call_arguments.delta","sequence_number":2,"item_id":"fc_om_1","output_index":0,"delta":"{\"input\":\"*** Begin Patch\\n*** End Patch\"}"}`,
		"",
		"event: response.output_item.done",
		`data: {"type":"response.output_item.done","sequence_number":3,"output_index":0,"item":{"id":"fc_om_1","type":"function_call","status":"completed","call_id":"call_om_1","name":"apply_patch","arguments":"{\"input\":\"*** Begin Patch\\n*** End Patch\"}"}}`,
		"",
		"event: response.completed",
		fmt.Sprintf(`data: {"type":"response.completed","sequence_number":4,"response":{"id":"resp_omit_1","object":"response","created_at":1760000120,"status":"completed","model":%s,"output":[{"id":"fc_om_1","type":"function_call","status":"completed","call_id":"call_om_1","name":"apply_patch","arguments":"{\"input\":\"*** Begin Patch\\n*** End Patch\"}"}],"usage":{"input_tokens":16,"output_tokens":6,"total_tokens":22,"input_tokens_details":{"cached_tokens":0},"output_tokens_details":{"reasoning_tokens":0}}}}`, modelJSON),
		"",
		"",
	}, "\n")

	mockH := mockupstream.NewWithConfig(mockupstream.Config{
		Script:     testkit.Script{Name: "s5_omitted_args_done", Default: testkit.Reply{Raw: upSSE}},
		Validation: combo.provider.validation,
	})
	upSrv := newLabMockServer(combo.provider, mockH)
	defer upSrv.Close()

	lab := newProtocolLabRouter(t, labOptions{
		Providers:       []labProvider{makeLabProviderSpec(101, 0, upSrv.URL, combo.provider)},
		UseIRConversion: useIR,
	})
	gwSrv := httptest.NewServer(lab)
	defer gwSrv.Close()

	status, _, respBytes := sendLabClientRequest(t, gwSrv, combo.client, reqBody)

	var rules []string
	for _, v := range upSrv.Violations() {
		for _, rv := range v.RuleViolations {
			rules = appendUniqueLabRule(rules, rv.RuleID)
		}
	}
	if status != http.StatusOK {
		rules = appendUniqueLabRule(rules, fmt.Sprintf("gateway_http_%d", status))
	} else {
		frames, fErr := readAllSSEFrames(respBytes)
		if fErr != nil {
			rules = appendUniqueLabRule(rules, "client_sse_read_error")
		}
		for _, gv := range testkit.ValidateStreamGrammar(protocol.ProtocolOpenAIResponses, frames, testkit.GrammarOptions{}) {
			rules = appendUniqueLabRule(rules, gv.Rule)
		}
		s := string(respBytes)
		if !strings.Contains(s, `"type":"response.custom_tool_call_input.delta"`) ||
			!strings.Contains(s, `"type":"response.custom_tool_call_input.done"`) {
			rules = appendUniqueLabRule(rules, ruleClientToolNotRestored)
		}
	}

	if len(rules) > 0 {
		entry.Status = testkit.BaselineStatusFail
		entry.Rules = rules
	} else {
		entry.Status = testkit.BaselineStatusPass
	}
	return entry
}

// runStage5HostedIntermediateEventsCell verifies that partial_image,
// web_search_call.searching, and mcp_* intermediate SSE events pass through
// untouched alongside restored custom_tool_call and namespaced function_call
// items. Dropped intermediate frames, un-restored client tools, or UsageLog
// mismatches record BaselineStatusFail with the corresponding rule identifier.
func runStage5HostedIntermediateEventsCell(t *testing.T, combo labRouteCombo, useIR bool) testkit.LegacyBaselineEntry {
	t.Helper()
	entry := testkit.LegacyBaselineEntry{
		Route:    combo.slug,
		Client:   protocol.ProtocolOpenAIResponses,
		Upstream: protocol.ProtocolOpenAIResponses,
		Scenario: scenarioStage5HostedStreamEvents,
		Law:      lawT5ClientTools,
	}

	reqBody := []byte(`{
		"model":"gpt-5",
		"stream":true,
		"tools":[
			{"type":"custom","name":"apply_patch","description":"Patch"},
			{"type":"namespace","name":"db","tools":[{"type":"function","name":"query","parameters":{"type":"object"}}]}
		],
		"input":[{"type":"message","role":"user","content":"search, render preview, call mcp, and patch"}]
	}`)
	upSSE := buildStage5HostedAndClientToolSSE(combo.provider.upstreamModel)

	mockH := mockupstream.NewWithConfig(mockupstream.Config{
		Script:     testkit.Script{Name: "s5_hosted_events", Default: testkit.Reply{Raw: upSSE}},
		Validation: combo.provider.validation,
	})
	upSrv := newLabMockServer(combo.provider, mockH)
	defer upSrv.Close()

	lab := newProtocolLabRouter(t, labOptions{
		Providers:       []labProvider{makeLabProviderSpec(101, 0, upSrv.URL, combo.provider)},
		UseIRConversion: useIR,
	})
	gwSrv := httptest.NewServer(lab)
	defer gwSrv.Close()

	status, _, respBytes := sendLabClientRequest(t, gwSrv, combo.client, reqBody)

	var rules []string
	for _, v := range upSrv.Violations() {
		for _, rv := range v.RuleViolations {
			rules = appendUniqueLabRule(rules, rv.RuleID)
		}
	}
	if status != http.StatusOK {
		rules = appendUniqueLabRule(rules, fmt.Sprintf("gateway_http_%d", status))
	} else {
		frames, fErr := readAllSSEFrames(respBytes)
		if fErr != nil {
			rules = appendUniqueLabRule(rules, "client_sse_read_error")
		}
		for _, gv := range testkit.ValidateStreamGrammar(protocol.ProtocolOpenAIResponses, frames, testkit.GrammarOptions{}) {
			rules = appendUniqueLabRule(rules, gv.Rule)
		}
		s := string(respBytes)
		wantPartialImg := fmt.Sprintf(`"partial_image_b64":%q`, testkit.SyntheticPNGDataBase64)
		if !strings.Contains(s, `"type":"response.image_generation_call.partial_image"`) ||
			!strings.Contains(s, wantPartialImg) ||
			!strings.Contains(s, `"type":"response.web_search_call.searching"`) ||
			!strings.Contains(s, `"type":"response.mcp_call_arguments.delta"`) ||
			!strings.Contains(s, `"type":"response.mcp_call.completed"`) {
			rules = appendUniqueLabRule(rules, ruleHostedStreamEventDropped)
		}
		if !strings.Contains(s, `"type":"custom_tool_call"`) ||
			!strings.Contains(s, `"namespace":"db"`) {
			rules = appendUniqueLabRule(rules, ruleClientToolNotRestored)
		}
		for _, ur := range compareClientAndSettledUsage(protocol.ProtocolOpenAIResponses, frames, lab.UsageLogs()) {
			rules = appendUniqueLabRule(rules, ur)
		}
	}

	if len(rules) > 0 {
		entry.Status = testkit.BaselineStatusFail
		entry.Rules = rules
	} else {
		entry.Status = testkit.BaselineStatusPass
	}
	return entry
}

// buildStage5HostedAndClientToolSSE constructs a native Responses SSE stream
// interleaving partial_image, web_search_call.searching, and mcp_call events
// with lowered apply_patch and db__query function_call items.
func buildStage5HostedAndClientToolSSE(model string) string {
	modelJSON, _ := json.Marshal(model)
	png1x1 := testkit.SyntheticPNGDataBase64
	return strings.Join([]string{
		"event: response.created",
		fmt.Sprintf(`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_host_mix","object":"response","created_at":1760000130,"status":"in_progress","model":%s,"output":[]}}`, modelJSON),
		"",
		"event: response.in_progress",
		fmt.Sprintf(`data: {"type":"response.in_progress","sequence_number":1,"response":{"id":"resp_host_mix","object":"response","created_at":1760000130,"status":"in_progress","model":%s,"output":[]}}`, modelJSON),
		"",
		"event: response.output_item.added",
		`data: {"type":"response.output_item.added","sequence_number":2,"output_index":0,"item":{"id":"ws_h1","type":"web_search_call","status":"in_progress"}}`,
		"",
		"event: response.web_search_call.in_progress",
		`data: {"type":"response.web_search_call.in_progress","sequence_number":3,"output_index":0,"item_id":"ws_h1"}`,
		"",
		"event: response.web_search_call.searching",
		`data: {"type":"response.web_search_call.searching","sequence_number":4,"output_index":0,"item_id":"ws_h1"}`,
		"",
		"event: response.web_search_call.completed",
		`data: {"type":"response.web_search_call.completed","sequence_number":5,"output_index":0,"item_id":"ws_h1"}`,
		"",
		"event: response.output_item.done",
		`data: {"type":"response.output_item.done","sequence_number":6,"output_index":0,"item":{"id":"ws_h1","type":"web_search_call","status":"completed"}}`,
		"",
		"event: response.output_item.added",
		`data: {"type":"response.output_item.added","sequence_number":7,"output_index":1,"item":{"id":"ig_h1","type":"image_generation_call","status":"in_progress"}}`,
		"",
		"event: response.image_generation_call.partial_image",
		fmt.Sprintf(`data: {"type":"response.image_generation_call.partial_image","sequence_number":8,"output_index":1,"item_id":"ig_h1","partial_image_index":0,"partial_image_b64":%q}`, png1x1),
		"",
		"event: response.output_item.done",
		fmt.Sprintf(`data: {"type":"response.output_item.done","sequence_number":9,"output_index":1,"item":{"id":"ig_h1","type":"image_generation_call","status":"completed","result":%q}}`, png1x1),
		"",
		"event: response.output_item.added",
		`data: {"type":"response.output_item.added","sequence_number":10,"output_index":2,"item":{"id":"mcp_h1","type":"mcp_call","status":"in_progress","server_label":"git","name":"log"}}`,
		"",
		"event: response.mcp_call_arguments.delta",
		`data: {"type":"response.mcp_call_arguments.delta","sequence_number":11,"output_index":2,"item_id":"mcp_h1","delta":"{\"n\":1}"}`,
		"",
		"event: response.mcp_call_arguments.done",
		`data: {"type":"response.mcp_call_arguments.done","sequence_number":12,"output_index":2,"item_id":"mcp_h1","arguments":"{\"n\":1}"}`,
		"",
		"event: response.mcp_call.completed",
		`data: {"type":"response.mcp_call.completed","sequence_number":13,"output_index":2,"item_id":"mcp_h1"}`,
		"",
		"event: response.output_item.done",
		`data: {"type":"response.output_item.done","sequence_number":14,"output_index":2,"item":{"id":"mcp_h1","type":"mcp_call","status":"completed","server_label":"git","name":"log","arguments":"{\"n\":1}","output":"ok"}}`,
		"",
		"event: response.output_item.added",
		`data: {"type":"response.output_item.added","sequence_number":15,"output_index":3,"item":{"id":"fc_hp","type":"function_call","status":"in_progress","call_id":"call_hp","name":"apply_patch","arguments":""}}`,
		"",
		"event: response.function_call_arguments.done",
		`data: {"type":"response.function_call_arguments.done","sequence_number":16,"item_id":"fc_hp","output_index":3,"arguments":"{\"input\":\"*** Begin Patch\\n*** End Patch\"}"}`,
		"",
		"event: response.output_item.done",
		`data: {"type":"response.output_item.done","sequence_number":17,"output_index":3,"item":{"id":"fc_hp","type":"function_call","status":"completed","call_id":"call_hp","name":"apply_patch","arguments":"{\"input\":\"*** Begin Patch\\n*** End Patch\"}"}}`,
		"",
		"event: response.output_item.added",
		`data: {"type":"response.output_item.added","sequence_number":18,"output_index":4,"item":{"id":"fc_hdb","type":"function_call","status":"in_progress","call_id":"call_hdb","name":"db__query","arguments":""}}`,
		"",
		"event: response.function_call_arguments.done",
		`data: {"type":"response.function_call_arguments.done","sequence_number":19,"item_id":"fc_hdb","output_index":4,"arguments":"{\"sql\":\"select 1\"}"}`,
		"",
		"event: response.output_item.done",
		`data: {"type":"response.output_item.done","sequence_number":20,"output_index":4,"item":{"id":"fc_hdb","type":"function_call","status":"completed","call_id":"call_hdb","name":"db__query","arguments":"{\"sql\":\"select 1\"}"}}`,
		"",
		"event: response.completed",
		fmt.Sprintf(`data: {"type":"response.completed","sequence_number":21,"response":{"id":"resp_host_mix","object":"response","created_at":1760000130,"status":"completed","model":%s,"output":[{"id":"ws_h1","type":"web_search_call","status":"completed"},{"id":"ig_h1","type":"image_generation_call","status":"completed","result":%q},{"id":"mcp_h1","type":"mcp_call","status":"completed","server_label":"git","name":"log","arguments":"{\"n\":1}","output":"ok"},{"id":"fc_hp","type":"function_call","status":"completed","call_id":"call_hp","name":"apply_patch","arguments":"{\"input\":\"*** Begin Patch\\n*** End Patch\"}"},{"id":"fc_hdb","type":"function_call","status":"completed","call_id":"call_hdb","name":"db__query","arguments":"{\"sql\":\"select 1\"}"}],"usage":{"input_tokens":60,"output_tokens":25,"total_tokens":85,"input_tokens_details":{"cached_tokens":10},"output_tokens_details":{"reasoning_tokens":0}}}}`, modelJSON, png1x1),
		"",
		"",
	}, "\n")
}

// runStage5HTTPToolCollisionCell sends colliding custom/namespace/function tool
// declarations through a two-provider group and checks for a local HTTP 400
// invalid_request_error with param="tools". Any upstream HTTP call, provider
// failover, schedule health penalty, or settled UsageLog row marks the entry
// BaselineStatusFail.
func runStage5HTTPToolCollisionCell(t *testing.T, combo labRouteCombo, useIR bool) testkit.LegacyBaselineEntry {
	t.Helper()
	entry := testkit.LegacyBaselineEntry{
		Route:    combo.slug,
		Client:   protocol.ProtocolOpenAIResponses,
		Upstream: protocol.ProtocolOpenAIResponses,
		Scenario: scenarioStage5ToolCollision400,
		Law:      lawT5ClientTools,
	}

	// Include a custom tool alongside colliding db__query + namespace db/query so
	// legacy NeedsOpenAIResponsesClientToolAdaptation also enters adaptation.
	conflictBody := []byte(`{
		"model":"gpt-5",
		"stream":false,
		"tools":[
			{"type":"custom","name":"apply_patch"},
			{"type":"function","name":"db__query","parameters":{"type":"object"}},
			{"type":"namespace","name":"db","tools":[{"type":"function","name":"query","parameters":{"type":"object"}}]}
		],
		"input":[{"type":"message","role":"user","content":"collide"}]
	}`)

	primaryH := mockupstream.NewWithConfig(mockupstream.Config{
		Script:     testkit.Script{Name: "unused_primary", Default: testkit.Reply{Raw: `{}`}},
		Validation: combo.provider.validation,
	})
	secondaryH := mockupstream.NewWithConfig(mockupstream.Config{
		Script:     testkit.Script{Name: "unused_secondary", Default: testkit.Reply{Raw: `{}`}},
		Validation: combo.provider.validation,
	})
	primarySrv := newLabMockServer(combo.provider, primaryH)
	defer primarySrv.Close()
	secondarySrv := newLabMockServer(combo.provider, secondaryH)
	defer secondarySrv.Close()

	lab := newProtocolLabRouter(t, labOptions{
		Providers: []labProvider{
			makeLabProviderSpec(1, 0, primarySrv.URL, combo.provider),
			makeLabProviderSpec(2, 1, secondarySrv.URL, combo.provider),
		},
		MaxProviderSwitches: 2,
		UseIRConversion:     useIR,
	})
	gwSrv := httptest.NewServer(lab)
	defer gwSrv.Close()

	status, _, respBytes := sendLabClientRequest(t, gwSrv, combo.client, conflictBody)

	var rules []string
	if status != http.StatusBadRequest ||
		gjson.GetBytes(respBytes, "error.type").String() != "invalid_request_error" ||
		gjson.GetBytes(respBytes, "error.param").String() != "tools" {
		rules = appendUniqueLabRule(rules, ruleUnexpectedCollisionStatus)
	}
	if len(primarySrv.Requests()) > 0 || len(secondarySrv.Requests()) > 0 {
		rules = appendUniqueLabRule(rules, ruleCollisionTriggeredFailover)
	}
	if stage5ProviderWasPenalized(lab, 1) || stage5ProviderWasPenalized(lab, 2) {
		rules = appendUniqueLabRule(rules, ruleCollisionPenalizedHealth)
	}
	if len(lab.UsageLogs()) > 0 {
		rules = appendUniqueLabRule(rules, ruleDuplicateUsageLogs)
	}

	if len(rules) > 0 {
		entry.Status = testkit.BaselineStatusFail
		entry.Rules = rules
	} else {
		entry.Status = testkit.BaselineStatusPass
	}
	return entry
}

// runStage5WSWarmupContinuationCell exercises a three-turn Responses WebSocket
// HTTP bridge session: Turn 1 local generate=false warmup with custom,
// tool_search, namespace, and additional_tools; Turn 2 omitting tools and model
// while streaming hosted intermediate events and lowered custom + namespace
// calls; Turn 3 replaying custom_tool_call_output and function_call_output while
// omitting tools and model. Both legacy and IR runs enforce identical checks
// against duplicate outbound tool names, un-restored calls, and UsageLog drift.
func runStage5WSWarmupContinuationCell(t *testing.T, prov labProviderKindSpec, useIR bool) testkit.LegacyBaselineEntry {
	t.Helper()
	entry := testkit.LegacyBaselineEntry{
		Client:   protocol.ProtocolResponsesWebSocket,
		Upstream: protocol.ProtocolOpenAIResponses,
		Scenario: scenarioStage5WSWarmupContinuation,
		Law:      lawT5WSBridge,
	}

	modelJSON, _ := json.Marshal(prov.upstreamModel)
	turn2SSE := strings.Join([]string{
		"event: response.created",
		fmt.Sprintf(`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_ws_t2","object":"response","created_at":1760000200,"status":"in_progress","model":%s,"output":[]}}`, modelJSON),
		"",
		"event: response.output_item.added",
		`data: {"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"ws_s1","type":"web_search_call","status":"in_progress"}}`,
		"",
		"event: response.web_search_call.searching",
		`data: {"type":"response.web_search_call.searching","sequence_number":2,"output_index":0,"item_id":"ws_s1"}`,
		"",
		"event: response.output_item.done",
		`data: {"type":"response.output_item.done","sequence_number":3,"output_index":0,"item":{"id":"ws_s1","type":"web_search_call","status":"completed"}}`,
		"",
		"event: response.output_item.added",
		`data: {"type":"response.output_item.added","sequence_number":4,"output_index":1,"item":{"id":"fc_wp","type":"function_call","status":"in_progress","call_id":"call_wp","name":"apply_patch","arguments":""}}`,
		"",
		"event: response.function_call_arguments.done",
		`data: {"type":"response.function_call_arguments.done","sequence_number":5,"item_id":"fc_wp","output_index":1,"arguments":"{\"input\":\"*** Begin Patch\\n*** End Patch\"}"}`,
		"",
		"event: response.output_item.done",
		`data: {"type":"response.output_item.done","sequence_number":6,"output_index":1,"item":{"id":"fc_wp","type":"function_call","status":"completed","call_id":"call_wp","name":"apply_patch","arguments":"{\"input\":\"*** Begin Patch\\n*** End Patch\"}"}}`,
		"",
		"event: response.output_item.added",
		`data: {"type":"response.output_item.added","sequence_number":7,"output_index":2,"item":{"id":"fc_wdb","type":"function_call","status":"in_progress","call_id":"call_wdb","name":"db__query","arguments":""}}`,
		"",
		"event: response.function_call_arguments.done",
		`data: {"type":"response.function_call_arguments.done","sequence_number":8,"item_id":"fc_wdb","output_index":2,"arguments":"{\"sql\":\"select 1\"}"}`,
		"",
		"event: response.output_item.done",
		`data: {"type":"response.output_item.done","sequence_number":9,"output_index":2,"item":{"id":"fc_wdb","type":"function_call","status":"completed","call_id":"call_wdb","name":"db__query","arguments":"{\"sql\":\"select 1\"}"}}`,
		"",
		"event: response.completed",
		fmt.Sprintf(`data: {"type":"response.completed","sequence_number":10,"response":{"id":"resp_ws_t2","object":"response","created_at":1760000200,"status":"completed","model":%s,"output":[{"id":"ws_s1","type":"web_search_call","status":"completed"},{"id":"fc_wp","type":"function_call","status":"completed","call_id":"call_wp","name":"apply_patch","arguments":"{\"input\":\"*** Begin Patch\\n*** End Patch\"}"},{"id":"fc_wdb","type":"function_call","status":"completed","call_id":"call_wdb","name":"db__query","arguments":"{\"sql\":\"select 1\"}"}],"usage":{"input_tokens":40,"output_tokens":15,"total_tokens":55,"input_tokens_details":{"cached_tokens":10},"output_tokens_details":{"reasoning_tokens":0}}}}`, modelJSON),
		"",
		"",
	}, "\n")
	turn3SSE := buildUpstreamTextSSE(protocol.ProtocolOpenAIResponses, prov.upstreamModel, "ws_t3", "WS continuation completed")

	zeroResults := 0
	twoResults := 2
	hasTools := true
	mockH := mockupstream.NewWithConfig(mockupstream.Config{
		Script: testkit.Script{
			Name: "ws_warmup_cont",
			Turns: []testkit.Turn{
				{
					Match: testkit.Match{ToolResults: &zeroResults, HasTools: &hasTools},
					Reply: testkit.Reply{Raw: turn2SSE},
				},
				{
					Match: testkit.Match{ToolResults: &twoResults, HasTools: &hasTools},
					Reply: testkit.Reply{Raw: turn3SSE},
				},
			},
		},
		Validation: prov.validation,
	})
	upSrv := httptest.NewServer(mockH)
	defer upSrv.Close()

	lab := newProtocolLabRouter(t, labOptions{
		Providers: []labProvider{makeLabProviderSpec(101, 0, upSrv.URL, prov)},
		AllowedProtocols: []protocol.ProtocolID{
			protocol.ProtocolResponsesWebSocket,
			protocol.ProtocolOpenAIResponses,
		},
		UseIRConversion: useIR,
	})
	gwSrv := httptest.NewServer(lab)
	defer gwSrv.Close()

	conn, dialCancel := dialStage5LabWS(t, gwSrv)
	defer dialCancel()
	defer func() { _ = conn.CloseNow() }()

	// Turn 1: generate=false local warmup with custom, tool_search, namespace, and additional_tools.
	warmFrame := []byte(`{
		"type":"response.create",
		"model":"gpt-5",
		"generate":false,
		"tools":[
			{"type":"custom","name":"apply_patch","description":"Patch"},
			{"type":"tool_search","execution":"client"},
			{"type":"namespace","name":"db","tools":[{"type":"function","name":"query","parameters":{"type":"object"}}]}
		],
		"input":[
			{"type":"additional_tools","tools":[
				{"type":"namespace","name":"collab","tools":[{"type":"function","name":"ping","parameters":{"type":"object"}}]}
			]},
			{"type":"message","role":"developer","content":"Warmup instructions"}
		]
	}`)
	warmEvents, warmErr := sendAndReadStage5WSTurn(t.Context(), conn, warmFrame)
	var rules []string
	if warmErr != nil || len(mockH.Requests()) != 0 || len(lab.UsageLogs()) != 0 {
		rules = appendUniqueLabRule(rules, "ws_warmup_unexpected_side_effect")
	}
	warmRespID := extractStage5WSCompletedID(warmEvents)
	if warmRespID == "" {
		rules = appendUniqueLabRule(rules, "ws_warmup_missing_response_id")
		entry.Status = testkit.BaselineStatusFail
		entry.Rules = rules
		return entry
	}

	// Turn 2: omit BOTH tools and model, referencing previous_response_id from warmup.
	turn2Frame := []byte(fmt.Sprintf(`{
		"type":"response.create",
		"previous_response_id":%q,
		"input":[{"type":"message","role":"user","content":"Execute patch and db query"}]
	}`, warmRespID))
	turn2Events, t2Err := sendAndReadStage5WSTurn(t.Context(), conn, turn2Frame)
	if t2Err != nil {
		rules = appendUniqueLabRule(rules, "ws_turn2_read_error")
	}
	t2Joined := string(bytes.Join(turn2Events, []byte("\n")))
	if !strings.Contains(t2Joined, `"type":"response.web_search_call.searching"`) {
		rules = appendUniqueLabRule(rules, ruleHostedStreamEventDropped)
	}
	if !strings.Contains(t2Joined, `"type":"custom_tool_call"`) ||
		!strings.Contains(t2Joined, `"namespace":"db"`) {
		rules = appendUniqueLabRule(rules, ruleClientToolNotRestored)
	}
	turn2RespID := extractStage5WSCompletedID(turn2Events)

	// Turn 3: send custom_tool_call_output and function_call_output while omitting tools and model.
	turn3Frame := []byte(fmt.Sprintf(`{
		"type":"response.create",
		"previous_response_id":%q,
		"input":[
			{"type":"custom_tool_call_output","call_id":"call_wp","output":"patched"},
			{"type":"function_call_output","call_id":"call_wdb","output":"{\"rows\":1}"}
		]
	}`, turn2RespID))
	turn3Events, t3Err := sendAndReadStage5WSTurn(t.Context(), conn, turn3Frame)
	if t3Err != nil || !strings.Contains(string(bytes.Join(turn3Events, []byte("\n"))), "WS continuation completed") {
		rules = appendUniqueLabRule(rules, "ws_turn3_completion_failed")
	}
	_ = conn.Close(websocket.StatusNormalClosure, "done")

	for _, v := range mockH.Violations() {
		for _, rv := range v.RuleViolations {
			rules = appendUniqueLabRule(rules, rv.RuleID)
		}
	}
	// Verify Turn 2 and Turn 3 outbound requests contain no duplicate lowered tool names
	// across both UseIRConversion=false and UseIRConversion=true runs.
	for _, rec := range mockH.Requests() {
		seenNames := make(map[string]bool)
		for _, tool := range gjson.GetBytes(rec.Body, "tools").Array() {
			name := strings.TrimSpace(tool.Get("name").String())
			if name != "" && seenNames[name] {
				rules = appendUniqueLabRule(rules, ruleWSStaleToolsLeaked)
			}
			seenNames[name] = true
		}
	}
	logs := lab.UsageLogs()
	if len(logs) != 2 {
		rules = appendUniqueLabRule(rules, ruleMissingUsageLog)
	} else if logs[0].InputTokens != 30 || logs[0].CacheReadTokens != 10 || logs[0].OutputTokens != 15 {
		rules = appendUniqueLabRule(rules, ruleUsageInputMismatch)
	}

	if len(rules) > 0 {
		entry.Status = testkit.BaselineStatusFail
		entry.Rules = rules
	} else {
		entry.Status = testkit.BaselineStatusPass
	}
	return entry
}

// runStage5WSExplicitToolsResetCell verifies that sending tools:[] on a later
// WebSocket turn clears inherited LoweredTools so subsequent omitted-tools
// turns do not leak stale lowered declarations. Any reappearance of apply_patch
// or unexpected upstream turn count records BaselineStatusFail.
func runStage5WSExplicitToolsResetCell(t *testing.T, prov labProviderKindSpec, useIR bool) testkit.LegacyBaselineEntry {
	t.Helper()
	entry := testkit.LegacyBaselineEntry{
		Client:   protocol.ProtocolResponsesWebSocket,
		Upstream: protocol.ProtocolOpenAIResponses,
		Scenario: scenarioStage5WSExplicitToolsReset,
		Law:      lawT5WSBridge,
	}

	replySSE := buildUpstreamTextSSE(protocol.ProtocolOpenAIResponses, prov.upstreamModel, "ws_rst", "reset-ok")
	mockH := mockupstream.NewWithConfig(mockupstream.Config{
		Script:     testkit.Script{Name: "ws_reset", Default: testkit.Reply{Raw: replySSE}},
		Validation: prov.validation,
	})
	upSrv := httptest.NewServer(mockH)
	defer upSrv.Close()

	lab := newProtocolLabRouter(t, labOptions{
		Providers: []labProvider{makeLabProviderSpec(101, 0, upSrv.URL, prov)},
		AllowedProtocols: []protocol.ProtocolID{
			protocol.ProtocolResponsesWebSocket,
			protocol.ProtocolOpenAIResponses,
		},
		UseIRConversion: useIR,
	})
	gwSrv := httptest.NewServer(lab)
	defer gwSrv.Close()

	conn, cancel := dialStage5LabWS(t, gwSrv)
	defer cancel()
	defer func() { _ = conn.CloseNow() }()

	// Turn 1 warmup registers apply_patch.
	warmEvents, err := sendAndReadStage5WSTurn(t.Context(), conn, []byte(`{
		"type":"response.create",
		"model":"gpt-5",
		"generate":false,
		"tools":[{"type":"custom","name":"apply_patch"}],
		"input":[{"type":"message","role":"user","content":"warm"}]
	}`))
	var rules []string
	if err != nil {
		rules = appendUniqueLabRule(rules, "ws_warmup_failed")
	}
	warmID := extractStage5WSCompletedID(warmEvents)

	// Turn 2 explicitly resets tools:[].
	t2Events, err := sendAndReadStage5WSTurn(t.Context(), conn, []byte(fmt.Sprintf(`{
		"type":"response.create",
		"previous_response_id":%q,
		"tools":[],
		"input":[{"type":"message","role":"user","content":"reset tools"}]
	}`, warmID)))
	if err != nil {
		rules = appendUniqueLabRule(rules, "ws_reset_turn_failed")
	}
	t2ID := extractStage5WSCompletedID(t2Events)

	// Turn 3 omits tools; apply_patch must NOT reappear on upstream wire.
	_, err = sendAndReadStage5WSTurn(t.Context(), conn, []byte(fmt.Sprintf(`{
		"type":"response.create",
		"previous_response_id":%q,
		"input":[{"type":"message","role":"user","content":"after reset"}]
	}`, t2ID)))
	if err != nil {
		rules = appendUniqueLabRule(rules, "ws_post_reset_turn_failed")
	}
	_ = conn.Close(websocket.StatusNormalClosure, "done")

	for _, v := range mockH.Violations() {
		for _, rv := range v.RuleViolations {
			rules = appendUniqueLabRule(rules, rv.RuleID)
		}
	}
	reqs := mockH.Requests()
	if len(reqs) != 2 {
		rules = appendUniqueLabRule(rules, "ws_unexpected_upstream_count")
	} else {
		for _, rec := range reqs {
			for _, tool := range gjson.GetBytes(rec.Body, "tools").Array() {
				if tool.Get("name").String() == "apply_patch" {
					rules = appendUniqueLabRule(rules, ruleWSStaleToolsLeaked)
				}
			}
		}
	}

	if len(rules) > 0 {
		entry.Status = testkit.BaselineStatusFail
		entry.Rules = rules
	} else {
		entry.Status = testkit.BaselineStatusPass
	}
	return entry
}

// runStage5WSPrebyteFailoverIsolationCell exercises pre-output provider
// failover on the WebSocket HTTP bridge across both Turn 1 additional_tools
// requests (preventing duplicate tool promotion on Provider 2) and Turn 2
// omitted-tools HTTP 429 failovers (preserving Turn 1's inherited ToolMap).
// Leaked primary error text, duplicated declarations, or misattributed UsageLog
// entries mark the returned baseline cell failed.
func runStage5WSPrebyteFailoverIsolationCell(t *testing.T, prov labProviderKindSpec, useIR bool) testkit.LegacyBaselineEntry {
	t.Helper()
	entry := testkit.LegacyBaselineEntry{
		Client:   protocol.ProtocolResponsesWebSocket,
		Upstream: protocol.ProtocolOpenAIResponses,
		Scenario: scenarioStage5WSPrebyteFailover,
		Law:      lawT5WSBridge,
	}

	modelJSON, _ := json.Marshal(prov.upstreamModel)
	patchSSE := strings.Join([]string{
		"event: response.created",
		fmt.Sprintf(`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_ws_fo","object":"response","created_at":1760000220,"status":"in_progress","model":%s,"output":[]}}`, modelJSON),
		"",
		"event: response.output_item.added",
		`data: {"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"fc_fo","type":"function_call","status":"in_progress","call_id":"call_fo","name":"apply_patch","arguments":""}}`,
		"",
		"event: response.function_call_arguments.done",
		`data: {"type":"response.function_call_arguments.done","sequence_number":2,"item_id":"fc_fo","output_index":0,"arguments":"{\"input\":\"*** Begin Patch\\n*** End Patch\"}"}`,
		"",
		"event: response.output_item.done",
		`data: {"type":"response.output_item.done","sequence_number":3,"output_index":0,"item":{"id":"fc_fo","type":"function_call","status":"completed","call_id":"call_fo","name":"apply_patch","arguments":"{\"input\":\"*** Begin Patch\\n*** End Patch\"}"}}`,
		"",
		"event: response.completed",
		fmt.Sprintf(`data: {"type":"response.completed","sequence_number":4,"response":{"id":"resp_ws_fo","object":"response","created_at":1760000220,"status":"completed","model":%s,"output":[{"id":"fc_fo","type":"function_call","status":"completed","call_id":"call_fo","name":"apply_patch","arguments":"{\"input\":\"*** Begin Patch\\n*** End Patch\"}"}],"usage":{"input_tokens":22,"output_tokens":8,"total_tokens":30,"input_tokens_details":{"cached_tokens":0},"output_tokens_details":{"reasoning_tokens":0}}}}`, modelJSON),
		"",
		"",
	}, "\n")

	primaryH := mockupstream.NewWithConfig(mockupstream.Config{
		Script: testkit.Script{
			Name:    "ws_fo_primary",
			Default: testkit.Reply{Raw: patchSSE},
			Turns: []testkit.Turn{{
				Fault: &testkit.Fault{
					Status:    http.StatusTooManyRequests,
					ErrorBody: formatUpstreamJSONError(protocol.ProtocolOpenAIResponses, http.StatusTooManyRequests, "ws-primary-429-sentinel"),
				},
			}},
		},
		Validation: prov.validation,
	})
	secondaryH := mockupstream.NewWithConfig(mockupstream.Config{
		Script:     testkit.Script{Name: "ws_fo_secondary", Default: testkit.Reply{Raw: patchSSE}},
		Validation: prov.validation,
	})
	primarySrv := httptest.NewServer(primaryH)
	defer primarySrv.Close()
	secondarySrv := httptest.NewServer(secondaryH)
	defer secondarySrv.Close()

	lab := newProtocolLabRouter(t, labOptions{
		Providers: []labProvider{
			makeLabProviderSpec(1, 0, primarySrv.URL, prov),
			makeLabProviderSpec(2, 1, secondarySrv.URL, prov),
		},
		AllowedProtocols: []protocol.ProtocolID{
			protocol.ProtocolResponsesWebSocket,
			protocol.ProtocolOpenAIResponses,
		},
		MaxProviderSwitches: 2,
		UseIRConversion:     useIR,
	})
	gwSrv := httptest.NewServer(lab)
	defer gwSrv.Close()

	var rules []string

	// Subcase A: Turn 1 with additional_tools hits 429 on Provider 1 and fails over to Provider 2
	// without duplicating promoted additional_tools declarations.
	connA, cancelA := dialStage5LabWS(t, gwSrv)
	eventsA, errA := sendAndReadStage5WSTurn(t.Context(), connA, []byte(`{
		"type":"response.create",
		"model":"gpt-5",
		"input":[
			{"type":"additional_tools","tools":[{"type":"custom","name":"apply_patch"}]},
			{"type":"message","role":"user","content":"failover turn 1"}
		]
	}`))
	_ = connA.Close(websocket.StatusNormalClosure, "done")
	cancelA()

	if errA != nil {
		rules = appendUniqueLabRule(rules, "ws_failover_turn1_error")
	}
	joinedA := string(bytes.Join(eventsA, []byte("\n")))
	if strings.Contains(joinedA, "ws-primary-429-sentinel") {
		rules = appendUniqueLabRule(rules, "primary_content_leaked")
	}
	if !strings.Contains(joinedA, `"type":"custom_tool_call"`) {
		rules = appendUniqueLabRule(rules, ruleClientToolNotRestored)
	}
	if len(secondaryH.Requests()) != 1 {
		rules = appendUniqueLabRule(rules, "fallback_not_selected")
	} else {
		applyPatchCount := 0
		for _, tool := range gjson.GetBytes(secondaryH.Requests()[0].Body, "tools").Array() {
			if tool.Get("name").String() == "apply_patch" {
				applyPatchCount++
			}
		}
		if applyPatchCount != 1 {
			rules = appendUniqueLabRule(rules, ruleWSStaleToolsLeaked)
		}
	}

	// Subcase B: Turn 1 local warmup on Provider 1, then Turn 2 omits tools and hits 429 on
	// Provider 1 before failing over to Provider 2 while preserving Turn 1's ToolMap.
	primaryB := mockupstream.NewWithConfig(mockupstream.Config{
		Script: testkit.Script{
			Name: "ws_fo_primary_t2",
			Turns: []testkit.Turn{{
				Fault: &testkit.Fault{
					Status:    http.StatusTooManyRequests,
					ErrorBody: formatUpstreamJSONError(protocol.ProtocolOpenAIResponses, http.StatusTooManyRequests, "ws-turn2-429-sentinel"),
				},
			}},
		},
		Validation: prov.validation,
	})
	secondaryB := mockupstream.NewWithConfig(mockupstream.Config{
		Script:     testkit.Script{Name: "ws_fo_secondary_t2", Default: testkit.Reply{Raw: patchSSE}},
		Validation: prov.validation,
	})
	pSrvB := httptest.NewServer(primaryB)
	defer pSrvB.Close()
	sSrvB := httptest.NewServer(secondaryB)
	defer sSrvB.Close()

	lab.SetProviders(t, []labProvider{
		makeLabProviderSpec(11, 0, pSrvB.URL, prov),
		makeLabProviderSpec(12, 1, sSrvB.URL, prov),
	})
	lab.ResetUsageLogs()

	connB, cancelB := dialStage5LabWS(t, gwSrv)
	warmEventsB, wErrB := sendAndReadStage5WSTurn(t.Context(), connB, []byte(`{
		"type":"response.create",
		"model":"gpt-5",
		"generate":false,
		"tools":[{"type":"custom","name":"apply_patch"}],
		"input":[{"type":"message","role":"user","content":"warmup before 429"}]
	}`))
	if wErrB != nil {
		rules = appendUniqueLabRule(rules, "ws_warmup_b_error")
	}
	warmIDB := extractStage5WSCompletedID(warmEventsB)
	eventsB, errB := sendAndReadStage5WSTurn(t.Context(), connB, []byte(fmt.Sprintf(`{
		"type":"response.create",
		"previous_response_id":%q,
		"input":[{"type":"message","role":"user","content":"turn 2 failover"}]
	}`, warmIDB)))
	_ = connB.Close(websocket.StatusNormalClosure, "done")
	cancelB()

	if errB != nil {
		rules = appendUniqueLabRule(rules, "ws_failover_turn2_error")
	}
	joinedB := string(bytes.Join(eventsB, []byte("\n")))
	if !strings.Contains(joinedB, `"type":"custom_tool_call"`) {
		rules = appendUniqueLabRule(rules, ruleClientToolNotRestored)
	}
	for _, h := range []*mockupstream.Handler{primaryH, secondaryH, primaryB, secondaryB} {
		for _, v := range h.Violations() {
			for _, rv := range v.RuleViolations {
				rules = appendUniqueLabRule(rules, rv.RuleID)
			}
		}
	}
	if logs := lab.UsageLogs(); len(logs) != 1 || logs[0].ProviderID != 12 {
		rules = appendUniqueLabRule(rules, "failover_usage_attribution_mismatch")
	}

	if len(rules) > 0 {
		entry.Status = testkit.BaselineStatusFail
		entry.Rules = rules
	} else {
		entry.Status = testkit.BaselineStatusPass
	}
	return entry
}

// runStage5WSScopedCustomCell exercises a custom child tool nested inside a
// namespace declaration over the Responses WebSocket HTTP bridge. It returns
// BaselineStatusPass only when upstream function-only validation succeeds and
// client frames restore custom_tool_call with namespace="code" and name="exec".
func runStage5WSScopedCustomCell(t *testing.T, prov labProviderKindSpec, useIR bool) testkit.LegacyBaselineEntry {
	t.Helper()
	entry := testkit.LegacyBaselineEntry{
		Client:   protocol.ProtocolResponsesWebSocket,
		Upstream: protocol.ProtocolOpenAIResponses,
		Scenario: scenarioStage5WSScopedCustom,
		Law:      lawT5WSBridge,
	}

	modelJSON, _ := json.Marshal(prov.upstreamModel)
	upSSE := strings.Join([]string{
		"event: response.created",
		fmt.Sprintf(`data: {"type":"response.created","sequence_number":0,"response":{"id":"resp_ws_sc","object":"response","created_at":1760000230,"status":"in_progress","model":%s,"output":[]}}`, modelJSON),
		"",
		"event: response.output_item.added",
		`data: {"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"fc_wsc","type":"function_call","status":"in_progress","call_id":"call_wsc","name":"code__exec","arguments":""}}`,
		"",
		"event: response.function_call_arguments.done",
		`data: {"type":"response.function_call_arguments.done","sequence_number":2,"item_id":"fc_wsc","output_index":0,"arguments":"{\"input\":\"ls -la\"}"}`,
		"",
		"event: response.output_item.done",
		`data: {"type":"response.output_item.done","sequence_number":3,"output_index":0,"item":{"id":"fc_wsc","type":"function_call","status":"completed","call_id":"call_wsc","name":"code__exec","arguments":"{\"input\":\"ls -la\"}"}}`,
		"",
		"event: response.completed",
		fmt.Sprintf(`data: {"type":"response.completed","sequence_number":4,"response":{"id":"resp_ws_sc","object":"response","created_at":1760000230,"status":"completed","model":%s,"output":[{"id":"fc_wsc","type":"function_call","status":"completed","call_id":"call_wsc","name":"code__exec","arguments":"{\"input\":\"ls -la\"}"}],"usage":{"input_tokens":14,"output_tokens":5,"total_tokens":19,"input_tokens_details":{"cached_tokens":0},"output_tokens_details":{"reasoning_tokens":0}}}}`, modelJSON),
		"",
		"",
	}, "\n")

	mockH := mockupstream.NewWithConfig(mockupstream.Config{
		Script:     testkit.Script{Name: "ws_scoped_custom", Default: testkit.Reply{Raw: upSSE}},
		Validation: prov.validation,
	})
	upSrv := httptest.NewServer(mockH)
	defer upSrv.Close()

	lab := newProtocolLabRouter(t, labOptions{
		Providers: []labProvider{makeLabProviderSpec(101, 0, upSrv.URL, prov)},
		AllowedProtocols: []protocol.ProtocolID{
			protocol.ProtocolResponsesWebSocket,
			protocol.ProtocolOpenAIResponses,
		},
		UseIRConversion: useIR,
	})
	gwSrv := httptest.NewServer(lab)
	defer gwSrv.Close()

	conn, cancel := dialStage5LabWS(t, gwSrv)
	defer cancel()
	events, err := sendAndReadStage5WSTurn(t.Context(), conn, []byte(`{
		"type":"response.create",
		"model":"gpt-5",
		"tools":[{"type":"namespace","name":"code","tools":[{"type":"custom","name":"exec"}]}],
		"input":[{"type":"message","role":"user","content":"scoped ws custom"}]
	}`))
	_ = conn.Close(websocket.StatusNormalClosure, "done")

	var rules []string
	if err != nil {
		rules = appendUniqueLabRule(rules, "ws_read_error")
	}
	for _, v := range mockH.Violations() {
		for _, rv := range v.RuleViolations {
			rules = appendUniqueLabRule(rules, rv.RuleID)
		}
	}
	joined := string(bytes.Join(events, []byte("\n")))
	if !strings.Contains(joined, `"type":"custom_tool_call"`) ||
		!strings.Contains(joined, `"namespace":"code"`) ||
		!strings.Contains(joined, `"name":"exec"`) {
		rules = appendUniqueLabRule(rules, ruleClientToolNotRestored)
	}

	if len(rules) > 0 {
		entry.Status = testkit.BaselineStatusFail
		entry.Rules = rules
	} else {
		entry.Status = testkit.BaselineStatusPass
	}
	return entry
}

// runStage5WSNativeCarrierCell verifies PrepareNativeReplay coexisting with
// client-tool lowering on the Responses WebSocket HTTP bridge. Matching
// same-account trc1: carriers must unpack to raw ciphertext while foreign
// carriers strip cleanly and user-text trc1: literals stay untouched.
func runStage5WSNativeCarrierCell(t *testing.T, prov labProviderKindSpec, useIR bool) testkit.LegacyBaselineEntry {
	t.Helper()
	entry := testkit.LegacyBaselineEntry{
		Client:   protocol.ProtocolResponsesWebSocket,
		Upstream: protocol.ProtocolOpenAIResponses,
		Scenario: scenarioStage5WSNativeCarrier,
		Law:      lawT5WSBridge,
	}

	sameScheme := ir.SchemeOpenAI
	wantUnpacked := "gAAAA_ws_same_101"
	if prov.platform == capability.PlatformGrok {
		sameScheme = ir.SchemeXAI
		wantUnpacked = "xai_ws_same_101"
	}
	sameCarrier, err := ir.FormatCarrier(ir.Carrier{
		Scheme:     sameScheme,
		Data:       wantUnpacked,
		ProviderID: 101,
	})
	require.NoError(t, err)
	foreignCarrier, err := ir.FormatCarrier(ir.Carrier{
		Scheme: ir.SchemeAnthropic,
		Data:   "EqQBForeignWS",
		Text:   "Foreign WS thought.",
	})
	require.NoError(t, err)

	replySSE := buildUpstreamTextSSE(protocol.ProtocolOpenAIResponses, prov.upstreamModel, "ws_car", "carrier-ok")
	mockH := mockupstream.NewWithConfig(mockupstream.Config{
		Script:     testkit.Script{Name: "ws_carrier", Default: testkit.Reply{Raw: replySSE}},
		Validation: prov.validation,
	})
	upSrv := httptest.NewServer(mockH)
	defer upSrv.Close()

	lab := newProtocolLabRouter(t, labOptions{
		Providers: []labProvider{makeLabProviderSpec(101, 0, upSrv.URL, prov)},
		AllowedProtocols: []protocol.ProtocolID{
			protocol.ProtocolResponsesWebSocket,
			protocol.ProtocolOpenAIResponses,
		},
		UseIRConversion: useIR,
	})
	gwSrv := httptest.NewServer(lab)
	defer gwSrv.Close()

	conn, cancel := dialStage5LabWS(t, gwSrv)
	defer cancel()
	frame := []byte(fmt.Sprintf(`{
		"type":"response.create",
		"model":"gpt-5",
		"store":false,
		"tools":[{"type":"custom","name":"apply_patch"}],
		"input":[
			{"type":"message","role":"user","content":"keep literal trc1:plain:demo"},
			{"type":"reasoning","id":"rs_same","summary":[{"type":"summary_text","text":"s"}],"encrypted_content":%q},
			{"type":"reasoning","id":"rs_foreign","summary":[],"encrypted_content":%q},
			{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}
		]
	}`, sameCarrier, foreignCarrier))
	_, rErr := sendAndReadStage5WSTurn(t.Context(), conn, frame)
	_ = conn.Close(websocket.StatusNormalClosure, "done")

	var rules []string
	if rErr != nil {
		rules = appendUniqueLabRule(rules, "ws_read_error")
	}
	for _, v := range mockH.Violations() {
		for _, rv := range v.RuleViolations {
			rules = appendUniqueLabRule(rules, rv.RuleID)
		}
	}
	for _, rec := range mockH.Requests() {
		if hasUnstrippedCarrierInTokenPaths(protocol.ProtocolOpenAIResponses, rec.Body) {
			rules = appendUniqueLabRule(rules, ruleUnstrippedTRC1Carrier)
		} else if gjson.GetBytes(rec.Body, "input.1.encrypted_content").String() != wantUnpacked {
			rules = appendUniqueLabRule(rules, ruleUnstrippedTRC1Carrier)
		}
		require.Contains(t, string(rec.Body), "trc1:plain:demo")
	}

	if len(rules) > 0 {
		entry.Status = testkit.BaselineStatusFail
		entry.Rules = rules
	} else {
		entry.Status = testkit.BaselineStatusPass
	}
	return entry
}

// runStage5WSToolCollisionCell sends colliding tool names over the Responses
// WebSocket HTTP bridge and verifies WebSocket close code 1008 with zero
// upstream requests, zero failover, and zero schedule health penalties. Any
// non-1008 close status, upstream request, or health mutation marks the cell failed.
func runStage5WSToolCollisionCell(t *testing.T, prov labProviderKindSpec, useIR bool) testkit.LegacyBaselineEntry {
	t.Helper()
	entry := testkit.LegacyBaselineEntry{
		Client:   protocol.ProtocolResponsesWebSocket,
		Upstream: protocol.ProtocolOpenAIResponses,
		Scenario: scenarioStage5WSToolCollision1008,
		Law:      lawT5WSBridge,
	}

	primaryH := mockupstream.NewWithConfig(mockupstream.Config{
		Script:     testkit.Script{Name: "ws_unused_primary", Default: testkit.Reply{Raw: ""}},
		Validation: prov.validation,
	})
	secondaryH := mockupstream.NewWithConfig(mockupstream.Config{
		Script:     testkit.Script{Name: "ws_unused_secondary", Default: testkit.Reply{Raw: ""}},
		Validation: prov.validation,
	})
	primarySrv := httptest.NewServer(primaryH)
	defer primarySrv.Close()
	secondarySrv := httptest.NewServer(secondaryH)
	defer secondarySrv.Close()

	lab := newProtocolLabRouter(t, labOptions{
		Providers: []labProvider{
			makeLabProviderSpec(1, 0, primarySrv.URL, prov),
			makeLabProviderSpec(2, 1, secondarySrv.URL, prov),
		},
		AllowedProtocols: []protocol.ProtocolID{
			protocol.ProtocolResponsesWebSocket,
			protocol.ProtocolOpenAIResponses,
		},
		MaxProviderSwitches: 2,
		UseIRConversion:     useIR,
	})
	gwSrv := httptest.NewServer(lab)
	defer gwSrv.Close()

	conn, cancel := dialStage5LabWS(t, gwSrv)
	defer cancel()
	defer func() { _ = conn.CloseNow() }()

	readCtx, readCancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer readCancel()
	writeErr := conn.Write(readCtx, websocket.MessageText, []byte(`{
		"type":"response.create",
		"model":"gpt-5",
		"tools":[
			{"type":"function","name":"db__query","parameters":{"type":"object"}},
			{"type":"namespace","name":"db","tools":[{"type":"function","name":"query","parameters":{"type":"object"}}]}
		],
		"input":[{"type":"message","role":"user","content":"ws collide"}]
	}`))
	require.NoError(t, writeErr)

	var closeCode websocket.StatusCode
	for range 4 {
		_, _, rErr := conn.Read(readCtx)
		if rErr != nil {
			closeCode = websocket.CloseStatus(rErr)
			break
		}
	}

	var rules []string
	if closeCode != websocket.StatusPolicyViolation {
		rules = appendUniqueLabRule(rules, ruleUnexpectedCollisionStatus)
	}
	if len(primaryH.Requests()) > 0 || len(secondaryH.Requests()) > 0 {
		rules = appendUniqueLabRule(rules, ruleCollisionTriggeredFailover)
	}
	if stage5ProviderWasPenalized(lab, 1) || stage5ProviderWasPenalized(lab, 2) {
		rules = appendUniqueLabRule(rules, ruleCollisionPenalizedHealth)
	}
	if len(lab.UsageLogs()) > 0 {
		rules = appendUniqueLabRule(rules, ruleDuplicateUsageLogs)
	}

	if len(rules) > 0 {
		entry.Status = testkit.BaselineStatusFail
		entry.Rules = rules
	} else {
		entry.Status = testkit.BaselineStatusPass
	}
	return entry
}

// stage5ProviderWasPenalized reports whether provider id on lab recorded any
// error message, status degradation, rate-limit window, overload cooldown, or
// temporary unschedulable penalty. Missing provider IDs return false without
// failing the caller.
func stage5ProviderWasPenalized(lab *protocolLabRouter, id int64) bool {
	rec, ok := lab.ProviderRecord(id)
	if !ok {
		return false
	}
	return rec.Status != billing.StatusActive ||
		!rec.Schedulable ||
		strings.TrimSpace(rec.ErrorMessage) != "" ||
		rec.TempUnschedulableUntil != nil ||
		rec.RateLimitResetAt != nil ||
		rec.OverloadUntil != nil
}

// dialStage5LabWS upgrades a Responses WebSocket client connection to gwSrv's
// /v1/responses endpoint with synthetic lab bearer credentials under a 10-second
// dial timeout. Callers must invoke the returned CancelFunc and close the
// connection when the turn exchange finishes.
func dialStage5LabWS(t *testing.T, gwSrv *httptest.Server) (*websocket.Conn, context.CancelFunc) {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(gwSrv.URL, "http") + "/v1/responses"
	dialCtx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	conn, _, err := websocket.Dial(dialCtx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer lab-api-key"}},
	})
	require.NoError(t, err)
	return conn, cancel
}

// sendAndReadStage5WSTurn writes frame over conn under a 10-second turn budget
// and collects server JSON text frames until a terminal response.completed,
// response.failed, response.incomplete, or error event arrives. Transport read
// failures or standalone error frames return a non-nil error alongside all
// frames received up to that point.
func sendAndReadStage5WSTurn(parentCtx context.Context, conn *websocket.Conn, frame []byte) ([][]byte, error) {
	ctx, cancel := context.WithTimeout(parentCtx, 10*time.Second)
	defer cancel()
	if err := conn.Write(ctx, websocket.MessageText, frame); err != nil {
		return nil, err
	}
	var events [][]byte
	for {
		_, msg, err := conn.Read(ctx)
		if err != nil {
			return events, err
		}
		events = append(events, bytes.Clone(msg))
		switch gjson.GetBytes(msg, "type").String() {
		case "response.completed", "response.failed", "response.incomplete":
			return events, nil
		case "error":
			return events, errors.New("received websocket error frame: " + string(msg))
		}
	}
}

// extractStage5WSCompletedID scans events in reverse order and returns the
// trimmed response.id from the latest terminal response.completed frame. Slices
// without a completed frame or with a blank identifier return an empty string.
func extractStage5WSCompletedID(events [][]byte) string {
	for _, ev := range slices.Backward(events) {
		if gjson.GetBytes(ev, "type").String() == "response.completed" {
			return strings.TrimSpace(gjson.GetBytes(ev, "response.id").String())
		}
	}
	return ""
}

// recordStage5Comparison updates summary counters in place for one paired
// legacy-vs-IR cell and appends diagnostic strings onto regressedDetails or
// unresolvedToolDetails when regressions or unexpected IR failures occur.
// Whenever leg failed, it also appends a verified stage5DefectResolution record
// onto defects.
func recordStage5Comparison(
	summary *stage5ReconciliationSummary,
	defects *[]stage5DefectResolution,
	routeSlug, providerKind string,
	leg, got testkit.LegacyBaselineEntry,
	regressedDetails, unresolvedToolDetails *[]string,
) {
	summary.TotalCells++
	switch leg.Status {
	case testkit.BaselineStatusPass:
		summary.LegacyPassed++
	case testkit.BaselineStatusSkip:
		summary.LegacySkipped++
	case testkit.BaselineStatusFail:
		summary.LegacyFailed++
	}

	switch got.Status {
	case testkit.BaselineStatusPass:
		summary.IRPassed++
	case testkit.BaselineStatusSkip:
		summary.IRSkipped++
	case testkit.BaselineStatusFail:
		summary.IRFailed++
	}

	if leg.Status == testkit.BaselineStatusPass && got.Status != testkit.BaselineStatusPass {
		summary.Regressed++
		*regressedDetails = append(*regressedDetails, fmt.Sprintf("%s|%s|%s: got=%s rules=%v", routeSlug, got.Scenario, got.Law, got.Status, got.Rules))
	}

	isExpectedNativeBehavior := got.Status == testkit.BaselineStatusFail && isStage5NativeNonConvertedBehavior(providerKind, got)
	if got.Status == testkit.BaselineStatusFail && !isExpectedNativeBehavior {
		summary.ClientToolDefectsRemaining++
		*unresolvedToolDetails = append(*unresolvedToolDetails, fmt.Sprintf("%s|%s|%s: rules=%v", routeSlug, got.Scenario, got.Law, got.Rules))
	}

	if leg.Status != testkit.BaselineStatusFail {
		return
	}

	rec := stage5DefectResolution{
		Route:        routeSlug,
		Client:       leg.Client,
		Upstream:     leg.Upstream,
		ProviderKind: providerKind,
		Scenario:     leg.Scenario,
		Law:          leg.Law,
		LegacyRules:  slices.Clone(leg.Rules),
		LegacyReason: describeStage5LegacyReason(providerKind, leg),
	}
	if got.Status == testkit.BaselineStatusPass {
		summary.Fixed++
		rec.Stage5Status = "fixed"
		rec.Resolution = describeStage5FixedResolution(providerKind, leg)
	} else {
		summary.StillPresent++
		rec.Stage5Status = "still_present"
		rec.Stage5Rules = slices.Clone(got.Rules)
		rec.Resolution = describeStage5StillPresentResolution(providerKind, got)
	}
	*defects = append(*defects, rec)
}

// addStage5Summaries returns the element-wise sum of a and b.
func addStage5Summaries(a, b stage5ReconciliationSummary) stage5ReconciliationSummary {
	return stage5ReconciliationSummary{
		TotalCells:                 a.TotalCells + b.TotalCells,
		LegacyPassed:               a.LegacyPassed + b.LegacyPassed,
		LegacySkipped:              a.LegacySkipped + b.LegacySkipped,
		LegacyFailed:               a.LegacyFailed + b.LegacyFailed,
		IRPassed:                   a.IRPassed + b.IRPassed,
		IRSkipped:                  a.IRSkipped + b.IRSkipped,
		IRFailed:                   a.IRFailed + b.IRFailed,
		Fixed:                      a.Fixed + b.Fixed,
		StillPresent:               a.StillPresent + b.StillPresent,
		Regressed:                  a.Regressed + b.Regressed,
		ClientToolDefectsRemaining: a.ClientToolDefectsRemaining + b.ClientToolDefectsRemaining,
	}
}

// isStage5NativeNonConvertedBehavior reports whether entry is one of the known
// native same-protocol HTTP SSE framing or non-OpenAI error-masking behaviors
// on requests without lowered client tools. WebSocket bridge entries and any
// client-tool adaptation failures return false so unresolved defects fail
// reconciliation immediately.
func isStage5NativeNonConvertedBehavior(providerKind string, entry testkit.LegacyBaselineEntry) bool {
	if entry.Client != protocol.ProtocolOpenAIResponses || entry.Upstream != protocol.ProtocolOpenAIResponses {
		return false
	}
	switch entry.Scenario {
	case "stream_truncated", "stream_error_event", "upstream_sse_quirks":
		return entry.Law == lawT5Stream
	case scenarioDisconnectAfterData:
		return entry.Law == lawT5MidstreamTruncate
	case scenarioUpstreamHTTPError:
		return entry.Law == lawT5ErrorFormat &&
			providerKind != "openai_apikey_passthrough" &&
			len(entry.Rules) == 1 &&
			entry.Rules[0] == "unexpected_error_status_502"
	default:
		return false
	}
}

// describeStage5LegacyReason returns a verified single-line root-cause
// explanation for one failing UseIRConversion=false cell on a Stage 5 route.
// Unrecognized combinations return empty so reconciliation assertions fail immediately.
func describeStage5LegacyReason(providerKind string, leg testkit.LegacyBaselineEntry) string {
	only := func(expected ...string) bool {
		if len(leg.Rules) != len(expected) {
			return false
		}
		for _, r := range expected {
			if !slices.Contains(leg.Rules, r) {
				return false
			}
		}
		return true
	}

	isOpenAIPassthrough := providerKind == "openai_apikey_passthrough"

	switch leg.Law {
	case lawT5Stream:
		switch {
		case only(ruleUnstrippedTRC1Carrier):
			return "Legacy same-protocol Responses forwarding passes trc1: continuity envelopes verbatim without calling PrepareNativeReplay to unwrap same-account ciphertext or strip foreign tokens."
		case leg.Scenario == "tools_namespace" && slices.Contains(leg.Rules, "RSP-DIALECT-FUNCTION-ONLY"):
			return "Legacy bridge.NeedsOpenAIResponsesClientToolAdaptation screens only custom and tool_search types, leaving namespace-only declarations and function_call.namespace unflattened on OpenAI API Key passthrough and DeepSeek."
		case only("missing_response_output"):
			if isOpenAIPassthrough {
				return "Native upstream/openai ReadPassthroughStreaming calls SanitizeOpenAIResponseFailedEventForClient on upstream response.failed events, deleting response.output before forwarding the sanitized frame to the client."
			}
			return "Native upstream/openai ReadStreamingResponse calls SanitizeOpenAIResponseFailedEventForClient on upstream response.failed events, deleting response.output before delivering the sanitized frame to the client."
		case only("missing_sequence_number", "dangling_item_before_failed"):
			if isOpenAIPassthrough {
				return "Native upstream/openai ReadPassthroughStreaming returns a missing-terminal error on truncated EOF, causing outer HTTP error handling to call httpapi.WriteResponsesFailedSSE, which appends a synthetic response.failed frame without sequence_number or open-item closure."
			}
			return "Native upstream/openai ReadStreamingResponse returns a missing-terminal error on truncated EOF, causing outer HTTP error handling to call httpapi.WriteResponsesFailedSSE, which appends a synthetic response.failed frame without sequence_number or open-item closure."
		case only("missing_sequence_number", "invalid_output_index", "non_contiguous_sequence_number"):
			if isOpenAIPassthrough {
				return "Native upstream/openai ReadPassthroughStreaming forwards raw upstream quirk SSE frames without synthesizing missing output_item.added events or renumbering sequence_number gaps."
			}
			return "Native upstream/openai ReadStreamingResponse forwards raw upstream quirk SSE frames without synthesizing missing output_item.added events or renumbering sequence_number gaps."
		}

	case lawT5Usage:
		if leg.Scenario == "tools_namespace" && only(ruleRequestRejectedBeforeStream) {
			return "Function-only upstream validation rejected unflattened namespace declarations with HTTP 400 because legacy NeedsOpenAIResponsesClientToolAdaptation skipped namespace-only requests."
		}

	case lawT5MidstreamTruncate:
		if isOpenAIPassthrough && only("missing_sequence_number", "dangling_item_before_failed", ruleMissingUsageLog) {
			return "Native upstream/openai ReadPassthroughStreaming returns a mid-stream read error without settling non-terminal response.in_progress usage, and outer HTTP error handling appends an unnumbered response.failed frame via httpapi.WriteResponsesFailedSSE without closing open items."
		}
		if only("non_contiguous_sequence_number", "bare_error_after_response_created", ruleMissingUsageLog) {
			return "Native upstream/openai ReadStreamingResponse emits a local bare error frame with fixed sequence_number=0 after response.created via sendErrorEvent on mid-stream disconnect and ignores non-terminal response.in_progress usage."
		}
		if only("non_contiguous_sequence_number", "bare_error_after_response_created") {
			return "Native upstream/openai ReadStreamingResponse (invoked by Grok Responses streaming) emits a local bare error frame with fixed sequence_number=0 after response.created via sendErrorEvent when the upstream TCP socket disconnects mid-stream."
		}

	case lawT5ErrorFormat:
		if !isOpenAIPassthrough && only("unexpected_error_status_502") {
			return "Native httpapi.OpenAIResponseOutput.ResponseError passes deterministic HTTP 400 client errors through only on PlatformOpenAI, falling into its internal status switch default branch (http.StatusBadGateway) on unspecified non-OpenAI upstream HTTP 400 responses."
		}

	case lawT5ClientTools:
		switch leg.Scenario {
		case scenarioStage5BufferedTools:
			if only(ruleClientToolNotRestored) {
				return "Legacy bridge.FlattenResponsesNamespacesExcept filters namespace children to type==\"function\", dropping the custom code/exec declaration when flattening sibling namespaces and leaving buffered code__exec calls without custom_tool_call or namespace restoration state."
			}
		case scenarioStage5ScopedCustom:
			if slices.Contains(leg.Rules, "RSP-DIALECT-FUNCTION-ONLY") {
				return "Legacy bridge.FlattenResponsesNamespacesExcept ignores non-function namespace children and returns unchanged when no function child exists, leaving the outer namespace wrapper intact so function-only Responses upstreams reject the request with HTTP 400."
			}
			if only(ruleClientToolNotRestored) {
				return "Legacy bridge.FlattenResponsesNamespacesExcept leaves custom-only namespace wrappers intact (len(names)==0) and SanitizeGrokResponsesTools strips unsupported namespace entries from tools[], leaving an empty client-tool mapping so streamed code__exec calls are never restored."
			}
		case scenarioStage5OmittedArgsDone:
			if only(ruleClientToolNotRestored) {
				return "Legacy ResponsesClientToolStreamRestorer emits custom_tool_call_input.done only on response.function_call_arguments.done, dropping input completion events when compatible upstreams jump straight to output_item.done."
			}
		case scenarioStage5ToolCollision400:
			return "Legacy client-tool collision handling returns an untyped error (triggering HTTP 502 or provider failover/health observations on OpenAI passthrough and DeepSeek prelude) instead of a local MODEL_CAPABILITY_UNSUPPORTED HTTP 400."
		}

	case lawT5WSBridge:
		switch leg.Scenario {
		case scenarioStage5WSWarmupContinuation:
			if only(ruleClientToolNotRestored) {
				return "Legacy Grok proxyOpenAIWSHTTPBridgeTurn runs SanitizeGrokResponsesInput before AdaptResponsesClientToolsJSONWithMapping, promoting replayed warmup additional_tools into top-level tools and discarding Turn 1's inherited custom, search, and namespace declarations."
			}
		case scenarioStage5WSPrebyteFailover:
			return "Legacy proxyOpenAIWSHTTPBridgeTurn overwrites request-context WSBridgeTools before upstream HTTP dispatch, duplicating promoted additional_tools or losing prior session state across pre-output failover."
		case scenarioStage5WSScopedCustom:
			if slices.Contains(leg.Rules, "RSP-DIALECT-FUNCTION-ONLY") {
				return "Legacy AdaptResponsesClientToolsJSONWithMapping delegates to FlattenResponsesNamespacesExcept, which ignores custom children and leaves custom-only namespace declarations unflattened so the function-only upstream rejects the WebSocket HTTP bridge request with HTTP 400."
			}
			if only(ruleClientToolNotRestored) {
				return "Legacy AdaptResponsesClientToolsJSONWithMapping leaves custom-only namespace wrappers unflattened and SanitizeGrokResponsesTools strips unsupported namespace entries during Grok preparation, leaving an empty mapping so WebSocket code__exec calls are not restored."
			}
		case scenarioStage5WSNativeCarrier:
			return "Legacy proxyOpenAIWSHTTPBridgeTurn forwards trc1: continuity envelopes verbatim without invoking PrepareNativeReplay before outbound HTTP bridge dispatch."
		case scenarioStage5WSToolCollision1008:
			return "Legacy proxyOpenAIWSHTTPBridgeTurn returns an untyped adaptation error on tool collisions instead of MODEL_CAPABILITY_UNSUPPORTED, failing to close with WebSocket 1008 policy violation without failover or health penalty."
		}
	}
	return ""
}

// describeStage5FixedResolution returns a verified single-line explanation of
// how Stage 5's IR client-tool adaptation resolved leg on UseIRConversion=true.
// Unrecognized law or scenario combinations return an empty string so
// TestProtocolLabStage5ResponsesToolsLegacyVsIR fails immediately.
func describeStage5FixedResolution(_ string, leg testkit.LegacyBaselineEntry) string {
	switch leg.Law {
	case lawT5Stream:
		if slices.Contains(leg.Rules, ruleUnstrippedTRC1Carrier) {
			return "PrepareNativeReplay runs on native OpenAI API Key, DeepSeek, and Grok Responses routes under UseIRConversion, unpacking same-account trc1: tokens and stripping foreign carriers."
		}
		if leg.Scenario == "tools_namespace" {
			return "NeedsResponsesToolAdaptation inspects Dialect.Tools against ToolSupportNamespace so AdaptResponsesTools flattens namespace-only requests and NewResponsesToolStreamBody restores namespaces."
		}
	case lawT5Usage:
		if leg.Scenario == "tools_namespace" {
			return "AdaptResponsesTools flattens namespace-only requests for function-only upstreams so the SSE stream completes HTTP 200 and settles UsageLog tokens matching client usage."
		}
	case lawT5ClientTools:
		switch leg.Scenario {
		case scenarioStage5BufferedTools:
			return "AdaptResponsesTools lowers custom children inside namespaces via ToolMap and RestoreResponsesTools restores buffered custom_tool_call, tool_search_call, namespaced function_call, and scoped custom_tool_call items while preserving 64-bit integer metadata."
		case scenarioStage5ScopedCustom:
			return "AdaptResponsesTools flattens and lowers custom children inside namespaces on function-only targets while ToolMap and NewResponsesToolStream restore custom_tool_call items with their enclosing namespace and original custom name."
		case scenarioStage5OmittedArgsDone:
			return "NewResponsesToolStream synthesizes missing custom_tool_call_input.delta and custom_tool_call_input.done frames before response.output_item.done when upstreams omit arguments.done."
		case scenarioStage5ToolCollision400:
			return "httpapi.AdaptClientToolsIR (on OpenAI API Key passthrough and DeepSeek Responses prelude, mirrored by grokforward.Forward on Grok) writes a local HTTP 400 invalid_request_error (param=\"tools\") and returns MODEL_CAPABILITY_UNSUPPORTED to skip failover and health penalties."
		}
	case lawT5WSBridge:
		switch leg.Scenario {
		case scenarioStage5WSWarmupContinuation:
			return "proxyOpenAIWSHTTPBridgeTurn skips pre-adaptation SanitizeGrokResponsesInput under UseIRConversion and AdaptResponsesTools deduplicates replayed warmup additional_tools against inherited LoweredTools."
		case scenarioStage5WSPrebyteFailover:
			return "proxyOpenAIWSHTTPBridgeTurn defers SetOpenAIWSHTTPBridgeToolMap publication until local warmup delivery or downstream stream commitment, keeping pre-output failovers isolated."
		case scenarioStage5WSScopedCustom:
			return "AdaptResponsesTools flattens and lowers scoped custom children inside namespaces while NewResponsesToolStreamBody restores custom_tool_call identities and namespaces across WebSocket HTTP bridge streams."
		case scenarioStage5WSNativeCarrier:
			return "prepareHTTPBridgeNativeReplay unpacks matching trc1: continuity carriers and strips foreign envelopes before Grok cache hashing and HTTP bridge request dispatch."
		case scenarioStage5WSToolCollision1008:
			return "proxyOpenAIWSHTTPBridgeTurn wraps AdaptResponsesTools collision errors with MODEL_CAPABILITY_UNSUPPORTED so WS entry closes with 1008 policy violation without failover or health penalty."
		}
	}
	return ""
}

// describeStage5StillPresentResolution returns a verified single-line
// explanation for native non-converted HTTP SSE framing and error-masking
// behaviors that remain outside Stage 5's client-tool adaptation scope per
// Section 2.2. Unrecognized scenarios return an empty string so reconciliation
// assertions reject unverified entries.
func describeStage5StillPresentResolution(providerKind string, got testkit.LegacyBaselineEntry) string {
	isOpenAIPassthrough := providerKind == "openai_apikey_passthrough"
	switch got.Scenario {
	case "stream_truncated":
		if isOpenAIPassthrough {
			return "Same-protocol OpenAI API Key passthrough without lowered tools bypasses convert and uses native ReadPassthroughStreaming plus outer httpapi.WriteResponsesFailedSSE on truncated EOF per Section 2.2."
		}
		return "Same-protocol Responses without lowered tools bypasses convert and uses native ReadStreamingResponse plus outer httpapi.WriteResponsesFailedSSE on truncated EOF per Section 2.2."
	case "stream_error_event":
		if isOpenAIPassthrough {
			return "Same-protocol OpenAI API Key passthrough without lowered tools bypasses convert and uses native ReadPassthroughStreaming with SanitizeOpenAIResponseFailedEventForClient per Section 2.2, which strips response.output on response.failed frames."
		}
		return "Same-protocol Responses without lowered tools bypasses convert and uses native ReadStreamingResponse with SanitizeOpenAIResponseFailedEventForClient per Section 2.2, which strips response.output on response.failed frames."
	case "upstream_sse_quirks":
		if isOpenAIPassthrough {
			return "Same-protocol OpenAI API Key passthrough without lowered tools bypasses convert and uses native ReadPassthroughStreaming without IR item synthesis or sequence renumbering per Section 2.2."
		}
		return "Same-protocol Responses without lowered tools bypasses convert and uses native ReadStreamingResponse without IR item synthesis or sequence renumbering per Section 2.2."
	case scenarioDisconnectAfterData:
		if isOpenAIPassthrough {
			return "Same-protocol OpenAI API Key passthrough mid-stream socket disconnect on text_basic stays outside convert per Section 2.2, retaining native ReadPassthroughStreaming and outer httpapi.WriteResponsesFailedSSE behavior."
		}
		return "Same-protocol Responses mid-stream socket disconnect on text_basic stays outside convert per Section 2.2, retaining native ReadStreamingResponse sendErrorEvent(sequence_number=0) framing."
	case scenarioUpstreamHTTPError:
		return "Native httpapi.OpenAIResponseOutput.ResponseError status masking for non-OpenAI platforms without passthrough rules stays unchanged outside convert per Section 2.2, returning a valid OpenAI JSON error envelope with HTTP 502."
	default:
		return ""
	}
}
