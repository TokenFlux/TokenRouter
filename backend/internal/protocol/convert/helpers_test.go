package convert

import (
	"bytes"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
	"github.com/TokenFlux/TokenRouter/internal/protocol/testkit"
)

// geminiPlaceholderSignature is the compatibility thoughtSignature marker used
// on Gemini routes when historical functionCall parts carry no cached signature.
const geminiPlaceholderSignature = "skip_thought_signature_validator"

var (
	// stage1Routes enumerates all six directed cross-protocol routes among
	// Anthropic Messages, OpenAI Responses, and OpenAI Chat Completions.
	stage1Routes = []routeSpec{
		{
			slug: "messages_to_responses",
			route: Route{
				Client:   protocol.ProtocolAnthropicMessages,
				Upstream: protocol.ProtocolOpenAIResponses,
				Dialect: Dialect{
					Name:         "openai",
					ProviderID:   101,
					Tools:        ToolSupportAllResponses,
					ReplayScheme: ir.SchemeOpenAI,
				},
			},
			clientMdl:  "claude-sonnet-4-5",
			validation: testkit.RequestValidationOptions{},
		},
		{
			slug: "messages_to_chat",
			route: Route{
				Client:   protocol.ProtocolAnthropicMessages,
				Upstream: protocol.ProtocolOpenAIChatCompletions,
				Dialect: Dialect{
					Name:             "deepseek",
					Tools:            ToolSupportFunction,
					ReasoningHistory: HistoryToolTurns,
				},
			},
			clientMdl: "claude-sonnet-4-5",
			validation: testkit.RequestValidationOptions{
				DialectRules: []string{"deepseek-thinking"},
			},
		},
		{
			slug: "responses_to_messages",
			route: Route{
				Client:   protocol.ProtocolOpenAIResponses,
				Upstream: protocol.ProtocolAnthropicMessages,
				Dialect: Dialect{
					Name:         "anthropic",
					Tools:        ToolSupportFunction | ToolSupportHostedWebSearch,
					ReplayScheme: ir.SchemeAnthropic,
				},
			},
			clientMdl: "gpt-5",
			validation: testkit.RequestValidationOptions{
				StrictTopLevel: true,
			},
		},
		{
			slug: "responses_to_chat",
			route: Route{
				Client:   protocol.ProtocolOpenAIResponses,
				Upstream: protocol.ProtocolOpenAIChatCompletions,
				Dialect: Dialect{
					Name:             "deepseek",
					Tools:            ToolSupportFunction,
					ReasoningHistory: HistoryToolTurns,
				},
			},
			clientMdl: "gpt-5",
			validation: testkit.RequestValidationOptions{
				DialectRules: []string{"deepseek-thinking"},
			},
		},
		{
			slug: "chat_to_responses",
			route: Route{
				Client:   protocol.ProtocolOpenAIChatCompletions,
				Upstream: protocol.ProtocolOpenAIResponses,
				Dialect: Dialect{
					Name:         "openai",
					ProviderID:   101,
					Tools:        ToolSupportAllResponses,
					ReplayScheme: ir.SchemeOpenAI,
				},
			},
			clientMdl:  "gpt-4o",
			validation: testkit.RequestValidationOptions{},
		},
		{
			slug: "chat_to_messages",
			route: Route{
				Client:   protocol.ProtocolOpenAIChatCompletions,
				Upstream: protocol.ProtocolAnthropicMessages,
				Dialect: Dialect{
					Name:         "anthropic",
					Tools:        ToolSupportFunction | ToolSupportHostedWebSearch,
					ReplayScheme: ir.SchemeAnthropic,
				},
			},
			clientMdl: "gpt-4o",
			validation: testkit.RequestValidationOptions{
				StrictTopLevel: true,
			},
		},
	}

	// stage3GeminiRoutes enumerates the three Stage 3 cross-protocol routes from
	// Anthropic Messages, OpenAI Responses, and OpenAI Chat Completions to Google
	// Gemini GenerateContent.
	stage3GeminiRoutes = []routeSpec{
		{
			slug: "messages_to_gemini",
			route: Route{
				Client:   protocol.ProtocolAnthropicMessages,
				Upstream: protocol.ProtocolGeminiGenerateContent,
				Dialect: Dialect{
					Name:             "gemini",
					Tools:            ToolSupportFunction | ToolSupportHostedWebSearch,
					ReplayScheme:     ir.SchemeGemini,
					SchemaDialect:    SchemaGemini,
					PlaceholderToken: geminiPlaceholderSignature,
				},
			},
			clientMdl: "claude-sonnet-4-5",
			validation: testkit.RequestValidationOptions{
				DialectRules: []string{"gemini-signature"},
			},
		},
		{
			slug: "responses_to_gemini",
			route: Route{
				Client:   protocol.ProtocolOpenAIResponses,
				Upstream: protocol.ProtocolGeminiGenerateContent,
				Dialect: Dialect{
					Name:             "gemini",
					Tools:            ToolSupportFunction | ToolSupportHostedWebSearch,
					ReplayScheme:     ir.SchemeGemini,
					SchemaDialect:    SchemaGemini,
					PlaceholderToken: geminiPlaceholderSignature,
				},
			},
			clientMdl: "gpt-5",
			validation: testkit.RequestValidationOptions{
				DialectRules: []string{"gemini-signature"},
			},
		},
		{
			slug: "chat_to_gemini",
			route: Route{
				Client:   protocol.ProtocolOpenAIChatCompletions,
				Upstream: protocol.ProtocolGeminiGenerateContent,
				Dialect: Dialect{
					Name:             "gemini",
					Tools:            ToolSupportFunction | ToolSupportHostedWebSearch,
					ReplayScheme:     ir.SchemeGemini,
					SchemaDialect:    SchemaGemini,
					PlaceholderToken: geminiPlaceholderSignature,
				},
			},
			clientMdl: "gpt-4o",
			validation: testkit.RequestValidationOptions{
				DialectRules: []string{"gemini-signature"},
			},
		},
	}

	// stage4AntigravityRoutes enumerates all six {Messages, Responses, Chat} x
	// {claude-*, gemini-*} Stage 4 Antigravity routes matching the route slugs in
	// upstream/antigravity/dual_baseline_diff_scenario_test.go.
	stage4AntigravityRoutes = []routeSpec{
		{
			slug: "antigravity_messages_claude",
			route: Route{
				Client:   protocol.ProtocolAnthropicMessages,
				Upstream: protocol.ProtocolGeminiGenerateContent,
				Dialect: Dialect{
					Name:             "antigravity",
					Tools:            ToolSupportFunction | ToolSupportHostedWebSearch,
					ToolNameMaxBytes: 64,
					ReplayScheme:     ir.SchemeAntigravityClaude,
					ReasoningHistory: HistoryNone,
					SchemaDialect:    SchemaAntigravity,
				},
			},
			clientMdl: "claude-sonnet-4-5",
			validation: testkit.RequestValidationOptions{
				DialectRules: []string{"antigravity-schema"},
			},
		},
		{
			slug: "antigravity_messages_gemini",
			route: Route{
				Client:   protocol.ProtocolAnthropicMessages,
				Upstream: protocol.ProtocolGeminiGenerateContent,
				Dialect: Dialect{
					Name:             "antigravity",
					Tools:            ToolSupportFunction | ToolSupportHostedWebSearch,
					ToolNameMaxBytes: 64,
					ReplayScheme:     ir.SchemeGemini,
					ReasoningHistory: HistoryNone,
					SchemaDialect:    SchemaAntigravity,
					PlaceholderToken: geminiPlaceholderSignature,
				},
			},
			clientMdl: "gemini-2.5-flash",
			validation: testkit.RequestValidationOptions{
				DialectRules: []string{"antigravity-schema", "gemini-signature"},
			},
		},
		{
			slug: "antigravity_responses_claude",
			route: Route{
				Client:   protocol.ProtocolOpenAIResponses,
				Upstream: protocol.ProtocolGeminiGenerateContent,
				Dialect: Dialect{
					Name:             "antigravity",
					Tools:            ToolSupportFunction | ToolSupportHostedWebSearch,
					ToolNameMaxBytes: 64,
					ReplayScheme:     ir.SchemeAntigravityClaude,
					ReasoningHistory: HistoryNone,
					SchemaDialect:    SchemaAntigravity,
				},
			},
			clientMdl: "claude-sonnet-4-5",
			validation: testkit.RequestValidationOptions{
				DialectRules: []string{"antigravity-schema"},
			},
		},
		{
			slug: "antigravity_responses_gemini",
			route: Route{
				Client:   protocol.ProtocolOpenAIResponses,
				Upstream: protocol.ProtocolGeminiGenerateContent,
				Dialect: Dialect{
					Name:             "antigravity",
					Tools:            ToolSupportFunction | ToolSupportHostedWebSearch,
					ToolNameMaxBytes: 64,
					ReplayScheme:     ir.SchemeGemini,
					ReasoningHistory: HistoryNone,
					SchemaDialect:    SchemaAntigravity,
					PlaceholderToken: geminiPlaceholderSignature,
				},
			},
			clientMdl: "gemini-2.5-flash",
			validation: testkit.RequestValidationOptions{
				DialectRules: []string{"antigravity-schema", "gemini-signature"},
			},
		},
		{
			slug: "antigravity_chat_claude",
			route: Route{
				Client:   protocol.ProtocolOpenAIChatCompletions,
				Upstream: protocol.ProtocolGeminiGenerateContent,
				Dialect: Dialect{
					Name:             "antigravity",
					Tools:            ToolSupportFunction | ToolSupportHostedWebSearch,
					ToolNameMaxBytes: 64,
					ReplayScheme:     ir.SchemeAntigravityClaude,
					ReasoningHistory: HistoryNone,
					SchemaDialect:    SchemaAntigravity,
				},
			},
			clientMdl: "claude-sonnet-4-5",
			validation: testkit.RequestValidationOptions{
				DialectRules: []string{"antigravity-schema"},
			},
		},
		{
			slug: "antigravity_chat_gemini",
			route: Route{
				Client:   protocol.ProtocolOpenAIChatCompletions,
				Upstream: protocol.ProtocolGeminiGenerateContent,
				Dialect: Dialect{
					Name:             "antigravity",
					Tools:            ToolSupportFunction | ToolSupportHostedWebSearch,
					ToolNameMaxBytes: 64,
					ReplayScheme:     ir.SchemeGemini,
					ReasoningHistory: HistoryNone,
					SchemaDialect:    SchemaAntigravity,
					PlaceholderToken: geminiPlaceholderSignature,
				},
			},
			clientMdl: "gemini-2.5-flash",
			validation: testkit.RequestValidationOptions{
				DialectRules: []string{"antigravity-schema", "gemini-signature"},
			},
		},
	}

	// activeConversionRoutes combines all Stage 1 text routes and Stage 3 Gemini
	// routes for T3 and T4 conformance and multi-turn replay matrices.
	activeConversionRoutes = append(append([]routeSpec(nil), stage1Routes...), stage3GeminiRoutes...)
)

// routeSpec pairs a stable route slug with its default Route, echoed client
// model, and strict validation options for Stage 1, Stage 3, Stage 4, and
// Stage 5 conversion law and differential matrices.
type routeSpec struct {
	slug       string                           // stable route identifier such as "messages_to_responses"
	route      Route                            // client protocol, upstream protocol, and default Dialect
	clientMdl  string                           // client-visible model echoed in responses
	validation testkit.RequestValidationOptions // strict upstream request validator options
}

// memCallMemory is a thread-safe in-memory CallMemory implementation for tests.
type memCallMemory struct {
	mu      sync.Mutex             // serializes concurrent Remember and Recall calls
	entries map[string]CallBinding // client call ID -> cloned CallBinding
}

// newMemCallMemory constructs an empty thread-safe in-memory memCallMemory store for tests.
func newMemCallMemory() *memCallMemory {
	return &memCallMemory{
		entries: make(map[string]CallBinding),
	}
}

// Remember stores an independent copy of binding under clientCallID.
func (m *memCallMemory) Remember(clientCallID string, binding CallBinding) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := binding
	if binding.Token != nil {
		tok := *binding.Token
		cp.Token = &tok
	}
	m.entries[clientCallID] = cp
}

// Recall retrieves a detached copy of the CallBinding recorded for clientCallID.
func (m *memCallMemory) Recall(clientCallID string) (CallBinding, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	b, ok := m.entries[clientCallID]
	if !ok {
		return CallBinding{}, false
	}
	if b.Token != nil {
		tok := *b.Token
		b.Token = &tok
	}
	return b, true
}

// newDeterministicRuntime returns a repeatable Runtime fixed at 2025-10-09 UTC
// with sequentially numbered identifiers for golden and parity assertions.
func newDeterministicRuntime() Runtime {
	seq := 0
	return Runtime{
		Now: func() time.Time {
			return time.Unix(1760000000, 0).UTC()
		},
		NewID: func(prefix string) string {
			seq++
			if prefix == "" {
				return fmt.Sprintf("id_%d", seq)
			}
			if prefix[len(prefix)-1] == '_' || prefix[len(prefix)-1] == '-' {
				return fmt.Sprintf("%s%d", prefix, seq)
			}
			return fmt.Sprintf("%s_%d", prefix, seq)
		},
	}
}

// allProtocolRequestFixtures returns all wire and recorded client corpus request
// fixtures for proto in deterministic order.
func allProtocolRequestFixtures(t *testing.T, proto protocol.ProtocolID) []testkit.Fixture {
	t.Helper()
	wireReqs, err := testkit.WireFixtures(proto, testkit.FixtureRequest)
	require.NoError(t, err)
	require.NotEmpty(t, wireReqs)

	corpusReqs, err := testkit.CorpusRequests(proto)
	require.NoError(t, err)
	require.NotEmpty(t, corpusReqs)

	combined := make([]testkit.Fixture, 0, len(wireReqs)+len(corpusReqs))
	combined = append(combined, wireReqs...)
	combined = append(combined, corpusReqs...)
	return combined
}

// minimalClientRequest returns a minimal valid request JSON body for proto so
// response/stream laws can construct an Exchange even when a stream scenario has
// no matching client request fixture on proto.
func minimalClientRequest(proto protocol.ProtocolID, includeUsage bool) []byte {
	switch proto {
	case protocol.ProtocolAnthropicMessages:
		return []byte(`{"model":"claude-sonnet-4-5","max_tokens":256,"stream":true,"messages":[{"role":"user","content":"prompt"}]}`)
	case protocol.ProtocolOpenAIResponses:
		return []byte(`{"model":"gpt-5","stream":true,"input":"prompt"}`)
	default:
		if includeUsage {
			return []byte(`{"model":"gpt-4o","stream":true,"stream_options":{"include_usage":true},"messages":[{"role":"user","content":"prompt"}]}`)
		}
		return []byte(`{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"prompt"}]}`)
	}
}

// formatSSEFrames serializes frames into wire SSE bytes through sse.Append.
func formatSSEFrames(frames []sse.Frame) []byte {
	var out []byte
	for _, f := range frames {
		out = sse.Append(out, f)
	}
	return out
}

// decodeRawStreamToResponse parses rawSSE with sse.NewReader, decodes all frames
// through proto's registered StreamDecoder, and folds them into an ir.Response.
func decodeRawStreamToResponse(t *testing.T, proto protocol.ProtocolID, rawSSE []byte) ([]ir.Event, *ir.Response) {
	t.Helper()
	rd := sse.NewReader(bytes.NewReader(rawSSE))
	dec, err := NewStreamDecoder(proto)
	require.NoError(t, err)

	var events []ir.Event
	for rd.Scan() {
		batch, decErr := dec.Decode(rd.Frame())
		require.NoError(t, decErr)
		events = append(events, batch...)
	}
	require.NoError(t, rd.Err())
	events = append(events, dec.Close(nil)...)
	require.NoError(t, ir.ValidateStream(events))

	resp, err := ir.Accumulate(events)
	require.NoError(t, err)
	return events, resp
}
