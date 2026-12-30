package provider

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient/tlsfingerprint"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// imageProbeSink retains test events from a synchronous native Images probe.
type imageProbeSink struct {
	events []providercore.TestEvent // emitted probe output events
}

// Begin accepts the probe's metadata commitment for this in-memory fixture.
func (*imageProbeSink) Begin(context.Context, bool) error { return nil }

// Emit records each probe event for completion and image assertions.
func (s *imageProbeSink) Emit(_ context.Context, event providercore.TestEvent) error {
	s.events = append(s.events, event)
	return nil
}

// TestExecuteImageAPIKeyStreamOnly probes a provider that accepts only streams.
// Both successful aggregation and incomplete-stream failure must submit exactly
// one generation, with the automatic preview request disabling partial images.
// An unsolicited expired preview cannot trigger a download or abort the probe.
func TestExecuteImageAPIKeyStreamOnly(t *testing.T) {
	for _, failed := range []bool{false, true} {
		body := "data: {\"type\":\"image_generation.partial_image\",\"url\":\"https://preview.invalid/expired\"}\n\ndata: {\"type\":\"image_generation.completed\",\"b64_json\":\"aW1hZ2U=\"}\n\n"
		if failed {
			body += "data: {"
		}
		transport := &codexInviteResetHTTPUpstreamStub{responses: []*http.Response{{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(body))}}}
		probe := &OpenAIProviderTest{
			Transport:    transport,
			ValidateURL:  func(raw string) (string, error) { return raw, nil },
			ApplyRouting: func(*TestRun, *providercore.Record, *http.Request, bool) {},
			ResolveTLS:   func(*TestRun, *providercore.Record) *tlsfingerprint.Profile { return nil },
		}
		sink := &imageProbeSink{}
		run := NewTestRun(t.Context(), nil, sink)
		value := &providercore.Record{Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey, Credentials: map[string]any{"api_key": "fixture", providercore.ImagesGenerationsModeKey: "streaming"}}
		err := probe.ExecuteImageAPIKey(run, run.Context, value, "gpt-image-2", "draw")
		run.Cancel()
		require.Equal(t, failed, err != nil)
		require.Len(t, transport.requests, 1)
		require.True(t, gjson.Get(transport.bodies[0], "stream").Bool())
		require.EqualValues(t, 0, gjson.Get(transport.bodies[0], "partial_images").Int())
		last := sink.events[len(sink.events)-1]
		if failed {
			require.Equal(t, "error", last.Type)
		} else {
			require.Equal(t, "test_complete", last.Type)
		}
	}
}

// TestLegacyCompactProbeUsesRequestedIdentity checks that probes and gateway
// selection agree when an ordinary alias and dedicated Compact rule coexist.
func TestLegacyCompactProbeUsesRequestedIdentity(t *testing.T) {
	for _, tc := range []struct {
		rules map[string]any
		want  string
	}{
		{map[string]any{"GPT-*-luna": "preferred", "base": "second"}, "preferred"},
		{map[string]any{"BASE": "second"}, "second"},
		{map[string]any{"GPT-*-luna": "a", "gpt-*-LUNA": "b", "base": "second"}, ""},
	} {
		transport := &codexInviteResetHTTPUpstreamStub{responses: []*http.Response{{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}"))}}}
		probe := &OpenAIProviderTest{
			Transport:    transport,
			ValidateURL:  func(raw string) (string, error) { return raw, nil },
			ApplyRouting: func(*TestRun, *providercore.Record, *http.Request, bool) {},
			ResolveTLS:   func(*TestRun, *providercore.Record) *tlsfingerprint.Profile { return nil },
		}
		run := NewTestRun(t.Context(), nil, &imageProbeSink{})
		record := &providercore.Record{Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey, Credentials: map[string]any{
			"api_key": "fixture", "model_mapping": map[string]any{"gpt-*": "base"}, "compact_model_mapping": tc.rules,
		}}
		err := probe.Execute(run, record, "gpt-6-luna", "", providercore.ProviderTestModeLegacyCompact)
		run.Cancel()
		if tc.want == "" {
			require.ErrorContains(t, err, "ambiguous model mapping")
			require.Empty(t, transport.requests)
			continue
		}
		require.NoError(t, err)
		require.Len(t, transport.bodies, 1)
		require.Equal(t, tc.want, gjson.Get(transport.bodies[0], "model").String())
	}
}
