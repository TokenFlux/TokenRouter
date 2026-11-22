package convert

import (
	"bytes"
	"encoding/json/v2"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
)

// TestAdaptAndRestoreResponsesTools_CustomNamespaceSearchAndWSWarmup exercises
// same-protocol Responses client-tool lowering, ToolMap JSON serialization, WS
// warmup LoweredTools inheritance, compaction/cache-breakpoint preservation,
// and streaming restoration with hosted tool events. Adapted requests must pass
// function-only strict validation and restore client tool identities cleanly.
func TestAdaptAndRestoreResponsesTools_CustomNamespaceSearchAndWSWarmup(t *testing.T) {
	fnOnlyDialect := Dialect{
		Name:             "openai-apikey",
		Tools:            ToolSupportFunction,
		ToolNameMaxBytes: 64,
	}
	fullDialect := Dialect{
		Name:  "openai-oauth",
		Tools: ToolSupportAllResponses,
	}

	for _, scenario := range []string{"tools_custom", "tools_namespace", "tools_search"} {
		t.Run("wire_"+scenario, func(t *testing.T) {
			rawReq, err := testkit.ReadTestdataFile("wire/openai_responses/request/" + scenario + ".json")
			require.NoError(t, err)

			require.False(t, NeedsResponsesToolAdaptation(fullDialect, rawReq, nil))
			require.True(t, NeedsResponsesToolAdaptation(fnOnlyDialect, rawReq, nil))

			adapted, tm, losses, err := AdaptResponsesTools(rawReq, fnOnlyDialect, nil)
			require.NoError(t, err)
			require.NotNil(t, tm)
			require.NotEmpty(t, losses)

			violations := testkit.ValidateResponsesRequest(adapted, testkit.RequestValidationOptions{
				DialectRules: []string{"function-only"},
			})
			require.Empty(t, violations, "function-only violations on %s: %v", scenario, violations)

			// Verify ToolMap round-trips cleanly through JSON v2 serialization.
			marshaledMap, err := json.Marshal(tm, json.Deterministic(true))
			require.NoError(t, err)
			var unmarshaledMap ToolMap
			require.NoError(t, json.Unmarshal(marshaledMap, &unmarshaledMap))
			require.Equal(t, tm.CustomTools, unmarshaledMap.CustomTools)
			require.Equal(t, tm.ToolSearch, unmarshaledMap.ToolSearch)
			require.Equal(t, tm.NamespaceTools, unmarshaledMap.NamespaceTools)
			require.Equal(t, tm.CallNames, unmarshaledMap.CallNames)
		})
	}

	t.Run("preserves compaction, prompt_cache_breakpoint, and >53-bit integers", func(t *testing.T) {
		clientBody := []byte(`{
			"model":"gpt-5.3-codex",
			"prompt_cache_key":"pck_9007199254740993",
			"seed_big":9007199254740993,
			"tools":[
				{"type":"custom","name":"apply_patch","description":"Patch files","format":{"type":"grammar","syntax":"lark"}},
				{"type":"web_search"}
			],
			"input":[
				{"type":"compaction","encrypted_content":"cmp_opaque_blob"},
				{"type":"message","role":"user","prompt_cache_breakpoint":true,"content":[{"type":"input_text","text":"patch main.go"}]},
				{"id":"ctc_patch_1","type":"custom_tool_call","call_id":"call_p1","name":"apply_patch","input":"*** Begin Patch\n+ok"},
				{"id":"ctco_patch_1","type":"custom_tool_call_output","call_id":"call_p1","output":"applied"}
			]
		}`)

		adapted, tm, losses, err := AdaptResponsesTools(clientBody, fnOnlyDialect, nil)
		require.NoError(t, err)
		require.NotNil(t, tm)
		require.True(t, tm.IsCustomTool("apply_patch"))
		require.Len(t, losses, 3)

		adaptedStr := string(adapted)
		require.Contains(t, adaptedStr, `"seed_big":9007199254740993`)
		require.Contains(t, adaptedStr, `"type":"compaction"`)
		require.Contains(t, adaptedStr, `"prompt_cache_breakpoint":true`)
		require.Contains(t, adaptedStr, `"type":"web_search"`)
		require.Contains(t, adaptedStr, `"id":"fc_patch_1"`)
		require.Empty(t, testkit.ValidateResponsesRequest(adapted, testkit.RequestValidationOptions{
			DialectRules: []string{"function-only"},
		}))
	})

	t.Run("WS warmup turn 1 LoweredTools carries into omitted-tools turn 2 and restores stream with hosted events", func(t *testing.T) {
		turn1Warmup := []byte(`{
			"type":"response.create",
			"model":"gpt-5.3-codex",
			"generate":false,
			"tools":[
				{"type":"tool_search","description":"Custom workspace connector search."},
				{"type":"custom","name":"apply_patch","description":"Apply patch"},
				{"type":"namespace","name":"git","tools":[{"type":"function","name":"status","parameters":{"type":"object"}}]}
			],
			"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"warmup"}]}]
		}`)

		adapted1, tm1, _, err := AdaptResponsesTools(turn1Warmup, fnOnlyDialect, nil)
		require.NoError(t, err)
		require.NotNil(t, tm1)
		require.NotEmpty(t, tm1.LoweredTools)
		require.Contains(t, string(adapted1), `"generate":false`)

		// Turn 2 omits "tools" completely and replays custom + namespaced calls.
		turn2Omitted := []byte(`{
			"type":"response.create",
			"model":"gpt-5.3-codex",
			"input":[
				{"type":"message","role":"user","content":[{"type":"input_text","text":"continue"}]},
				{"id":"ctc_1","type":"custom_tool_call","call_id":"c_patch","name":"apply_patch","input":"*** Begin Patch"},
				{"type":"custom_tool_call_output","call_id":"c_patch","output":"done"},
				{"id":"fc_2","type":"function_call","call_id":"c_git","namespace":"git","name":"status","arguments":"{}"},
				{"type":"function_call_output","call_id":"c_git","output":"clean"}
			]
		}`)
		require.True(t, NeedsResponsesToolAdaptation(fnOnlyDialect, turn2Omitted, tm1))

		adapted2, tm2, _, err := AdaptResponsesTools(turn2Omitted, fnOnlyDialect, tm1)
		require.NoError(t, err)
		require.NotNil(t, tm2)
		require.Contains(t, string(adapted2), `"git__status"`)
		require.Contains(t, string(adapted2), `"Custom workspace connector search."`)
		require.Empty(t, testkit.ValidateResponsesRequest(adapted2, testkit.RequestValidationOptions{
			DialectRules: []string{"function-only"},
		}))

		// Stream restoration: hosted web_search events pass through, custom wrapper deltas
		// buffer until arguments.done, search call restores execution:"client", namespace restores,
		// and sequence_number stays contiguous.
		upstreamFrames := []sse.Frame{
			{Event: "response.created", Data: []byte(`{"type":"response.created","sequence_number":0,"response":{"id":"resp_1","object":"response","created_at":1760000000,"status":"in_progress","model":"gpt-5.3-codex","output":[]}}`)},
			{Event: "response.in_progress", Data: []byte(`{"type":"response.in_progress","sequence_number":1,"response":{"id":"resp_1","object":"response","created_at":1760000000,"status":"in_progress","model":"gpt-5.3-codex","output":[]}}`)},
			{Event: "response.output_item.added", Data: []byte(`{"type":"response.output_item.added","sequence_number":2,"output_index":0,"item":{"id":"ws_1","type":"web_search_call","status":"in_progress"}}`)},
			{Event: "response.web_search_call.searching", Data: []byte(`{"type":"response.web_search_call.searching","sequence_number":3,"output_index":0,"item_id":"ws_1"}`)},
			{Event: "response.output_item.done", Data: []byte(`{"type":"response.output_item.done","sequence_number":4,"output_index":0,"item":{"id":"ws_1","type":"web_search_call","status":"completed"}}`)},
			{Event: "response.output_item.added", Data: []byte(`{"type":"response.output_item.added","sequence_number":5,"output_index":1,"item":{"id":"fc_custom_1","type":"function_call","status":"in_progress","call_id":"call_p2","name":"apply_patch","arguments":""}}`)},
			{Event: "response.function_call_arguments.delta", Data: []byte(`{"type":"response.function_call_arguments.delta","sequence_number":6,"output_index":1,"item_id":"fc_custom_1","delta":"{\"input\":\"*** Begin "}`)},
			{Event: "response.function_call_arguments.delta", Data: []byte(`{"type":"response.function_call_arguments.delta","sequence_number":7,"output_index":1,"item_id":"fc_custom_1","delta":"Patch\\n+hello\"}"}`)},
			{Event: "response.function_call_arguments.done", Data: []byte(`{"type":"response.function_call_arguments.done","sequence_number":8,"output_index":1,"item_id":"fc_custom_1","arguments":"{\"input\":\"*** Begin Patch\\n+hello\"}"}`)},
			{Event: "response.output_item.done", Data: []byte(`{"type":"response.output_item.done","sequence_number":9,"output_index":1,"item":{"id":"fc_custom_1","type":"function_call","status":"completed","call_id":"call_p2","name":"apply_patch","arguments":"{\"input\":\"*** Begin Patch\\n+hello\"}"}}`)},
			{Event: "response.output_item.added", Data: []byte(`{"type":"response.output_item.added","sequence_number":10,"output_index":2,"item":{"id":"fc_git_2","type":"function_call","status":"in_progress","call_id":"call_g2","name":"git__status","arguments":""}}`)},
			{Event: "response.function_call_arguments.delta", Data: []byte(`{"type":"response.function_call_arguments.delta","sequence_number":11,"output_index":2,"item_id":"fc_git_2","delta":"{}"}`)},
			{Event: "response.function_call_arguments.done", Data: []byte(`{"type":"response.function_call_arguments.done","sequence_number":12,"output_index":2,"item_id":"fc_git_2","arguments":"{}"}`)},
			{Event: "response.output_item.done", Data: []byte(`{"type":"response.output_item.done","sequence_number":13,"output_index":2,"item":{"id":"fc_git_2","type":"function_call","status":"completed","call_id":"call_g2","name":"git__status","arguments":"{}"}}`)},
			{Event: "response.completed", Data: []byte(`{"type":"response.completed","sequence_number":14,"response":{"id":"resp_1","object":"response","created_at":1760000000,"status":"completed","model":"gpt-5.3-codex","output":[{"id":"ws_1","type":"web_search_call","status":"completed"},{"id":"fc_custom_1","type":"function_call","status":"completed","call_id":"call_p2","name":"apply_patch","arguments":"{\"input\":\"*** Begin Patch\\n+hello\"}"},{"id":"fc_git_2","type":"function_call","status":"completed","call_id":"call_g2","name":"git__status","arguments":"{}"}],"usage":{"input_tokens":50,"output_tokens":20,"total_tokens":70,"input_tokens_details":{"cached_tokens":0},"output_tokens_details":{"reasoning_tokens":0}}}}`)},
		}

		stream := NewResponsesToolStream(tm2)
		var clientFrames []sse.Frame
		for _, f := range upstreamFrames {
			batch, wErr := stream.Write(f)
			require.NoError(t, wErr)
			clientFrames = append(clientFrames, batch...)
		}
		tail, cErr := stream.Close(nil)
		require.NoError(t, cErr)
		clientFrames = append(clientFrames, tail...)

		require.Empty(t, testkit.ValidateStreamGrammar(protocol.ProtocolOpenAIResponses, clientFrames, testkit.GrammarOptions{}))
		rendered := string(formatSSEFrames(clientFrames))
		require.Contains(t, rendered, "response.web_search_call.searching")
		require.Contains(t, rendered, "response.custom_tool_call_input.delta")
		require.Contains(t, rendered, `"id":"ctc_custom_1"`)
		require.Contains(t, rendered, `"namespace":"git"`)
		require.Contains(t, rendered, `"name":"status"`)
		require.True(t, clientFrames[len(clientFrames)-1].Terminal)

		// Also verify buffered RestoreResponsesTools on the completed response payload.
		bufferedUpstream := []byte(`{"id":"resp_1","object":"response","status":"completed","big_num":9007199254740993,"output":[{"id":"fc_custom_1","type":"function_call","call_id":"call_p2","name":"apply_patch","arguments":"{\"input\":\"*** Begin Patch\"}"},{"id":"fc_search_1","type":"function_call","call_id":"call_s1","name":"tool_search","arguments":"{\"query\":\"git\"}"},{"id":"fc_git_2","type":"function_call","call_id":"call_g2","name":"git__status","arguments":"{}"}]}`)
		restoredBuf, err := RestoreResponsesTools(bufferedUpstream, tm2)
		require.NoError(t, err)
		restoredStr := string(restoredBuf)
		require.Contains(t, restoredStr, `"big_num":9007199254740993`)
		require.Contains(t, restoredStr, `"type":"custom_tool_call"`)
		require.Contains(t, restoredStr, `"type":"tool_search_call"`)
		require.Contains(t, restoredStr, `"execution":"client"`)
		require.Contains(t, restoredStr, `"namespace":"git"`)

		// Explicit empty tools: [] with historical calls lowers history via inherited and resets ToolMap.
		resetWithHistory := []byte(`{
			"model":"gpt-5.3-codex",
			"tools":[],
			"input":[
				{"type":"message","role":"user","content":[{"type":"input_text","text":"summary"}]},
				{"id":"ctc_r1","type":"custom_tool_call","call_id":"c_p1","name":"apply_patch","input":"*** Begin Patch"},
				{"type":"custom_tool_call_output","call_id":"c_p1","output":"ok"},
				{"id":"tsc_r2","type":"tool_search_call","call_id":"c_s1","execution":"client","arguments":{"query":"git"}},
				{"type":"tool_search_output","call_id":"c_s1","execution":"client","status":"completed","tools":[]},
				{"id":"fc_r3","type":"function_call","call_id":"c_g1","namespace":"git","name":"status","arguments":"{}"},
				{"type":"function_call_output","call_id":"c_g1","output":"clean"}
			]
		}`)
		require.True(t, NeedsResponsesToolAdaptation(fnOnlyDialect, resetWithHistory, tm2))
		adaptedReset, tmReset, _, err := AdaptResponsesTools(resetWithHistory, fnOnlyDialect, tm2)
		require.NoError(t, err)
		require.Nil(t, tmReset)
		require.Contains(t, string(adaptedReset), `"git__status"`)
		require.Empty(t, testkit.ValidateResponsesRequest(adaptedReset, testkit.RequestValidationOptions{
			DialectRules: []string{"function-only"},
		}))

		// Explicit replacement with ordinary function tools clears inherited ToolMap while lowering history.
		replaceToolsBody := []byte(`{
			"model":"gpt-5.3-codex",
			"tools":[{"type":"function","name":"ping","parameters":{"type":"object"}}],
			"input":[
				{"type":"message","role":"user","content":[{"type":"input_text","text":"ping now"}]},
				{"id":"fc_r4","type":"function_call","call_id":"c_g2","namespace":"git","name":"status","arguments":"{}"},
				{"type":"function_call_output","call_id":"c_g2","output":"clean"}
			]
		}`)
		require.True(t, NeedsResponsesToolAdaptation(fnOnlyDialect, replaceToolsBody, tm2))
		adaptedReplace, tmReplace, _, err := AdaptResponsesTools(replaceToolsBody, fnOnlyDialect, tm2)
		require.NoError(t, err)
		require.Nil(t, tmReplace)
		require.Contains(t, string(adaptedReplace), `"git__status"`)
		require.Empty(t, testkit.ValidateResponsesRequest(adaptedReplace, testkit.RequestValidationOptions{
			DialectRules: []string{"function-only"},
		}))
	})

	t.Run("toolless continuation without inherited and standalone defer_loading lower cleanly", func(t *testing.T) {
		toollessHistory := []byte(`{
			"model":"gpt-5.3-codex",
			"input":[
				{"type":"message","role":"user","content":[{"type":"input_text","text":"summarize"}]},
				{"id":"ctc_h1","type":"custom_tool_call","call_id":"c_p1","name":"apply_patch","input":"*** Begin Patch"},
				{"type":"custom_tool_call_output","call_id":"c_p1","output":"patched"},
				{"id":"tsc_h2","type":"tool_search_call","call_id":"c_s1","execution":"client","arguments":{"query":"db"}},
				{"type":"tool_search_output","call_id":"c_s1","execution":"client","status":"completed","tools":[]},
				{"id":"fc_h3","type":"function_call","call_id":"c_n1","namespace":"db","name":"query","arguments":"{}"},
				{"type":"function_call_output","call_id":"c_n1","output":"rows"}
			]
		}`)
		require.True(t, NeedsResponsesToolAdaptation(fnOnlyDialect, toollessHistory, nil))
		adaptedToolless, tmToolless, _, err := AdaptResponsesTools(toollessHistory, fnOnlyDialect, nil)
		require.NoError(t, err)
		require.Nil(t, tmToolless)
		require.Contains(t, string(adaptedToolless), `"db__query"`)
		require.Empty(t, testkit.ValidateResponsesRequest(adaptedToolless, testkit.RequestValidationOptions{
			DialectRules: []string{"function-only"},
		}))

		// Standalone defer_loading without tool_search strips defer_loading under function-only dialect.
		deferOnlyBody := []byte(`{
			"model":"gpt-5.3-codex",
			"tools":[
				{"type":"function","name":"lookup","defer_loading":true,"parameters":{"type":"object"}},
				{"type":"custom","name":"apply_patch","defer_loading":true}
			],
			"input":"hello"
		}`)
		require.True(t, NeedsResponsesToolAdaptation(fnOnlyDialect, deferOnlyBody, nil))
		adaptedDefer, _, _, err := AdaptResponsesTools(deferOnlyBody, fnOnlyDialect, nil)
		require.NoError(t, err)
		require.NotContains(t, string(adaptedDefer), `"defer_loading"`)
		require.Empty(t, testkit.ValidateResponsesRequest(adaptedDefer, testkit.RequestValidationOptions{
			DialectRules: []string{"function-only"},
		}))
	})

	t.Run("recorded Codex and pi Responses corpus requests preserve or adapt cleanly", func(t *testing.T) {
		corpusReqs, err := testkit.CorpusRequests(protocol.ProtocolOpenAIResponses)
		require.NoError(t, err)
		require.NotEmpty(t, corpusReqs)

		for _, fix := range corpusReqs {
			t.Run(fix.Path, func(t *testing.T) {
				needs := NeedsResponsesToolAdaptation(fnOnlyDialect, fix.Data, nil)
				adapted, _, _, err := AdaptResponsesTools(fix.Data, fnOnlyDialect, nil)
				require.NoError(t, err)
				if !needs {
					require.True(t, bytes.Equal(fix.Data, adapted), "non-adapted corpus fixture %s must remain byte-identical", fix.Path)
				}
				require.Empty(t, testkit.ValidateResponsesRequest(adapted, testkit.RequestValidationOptions{
					DialectRules: []string{"function-only"},
				}))

				// Also verify IR lowerTools via Exchange does not leak tool_search execution:"client" Extra onto function tools.
				ex, err := NewExchange(fix.Data, Options{
					Route: Route{
						Client:   protocol.ProtocolOpenAIResponses,
						Upstream: protocol.ProtocolOpenAIResponses,
						Dialect:  fnOnlyDialect,
					},
					Runtime: newDeterministicRuntime(),
				})
				require.NoError(t, err)
				upIRBytes, err := ex.UpstreamRequest()
				require.NoError(t, err)
				require.NotContains(t, string(upIRBytes), `"execution":"client"`)
				require.Empty(t, testkit.ValidateResponsesRequest(upIRBytes, testkit.RequestValidationOptions{
					DialectRules: []string{"function-only"},
				}))
			})
		}
	})
}
