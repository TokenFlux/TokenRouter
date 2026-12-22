package images

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/egress"
	gatewaygeneration "github.com/TokenFlux/TokenRouter/internal/gateway/generation"
	gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/selection"
	"github.com/TokenFlux/TokenRouter/internal/infra/httpclient/tlsfingerprint"
	"github.com/TokenFlux/TokenRouter/internal/modelcatalog/testkit"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// runner_test.go exercises multi-provider same-turn failover, mixed-platform
// routing, multimodal token usage extraction, and zero-retention prompt
// scrubbing in Dependencies.Execute using offline HTTP transport stubs.

const tinyPNGB64 = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAIAAACQd1PeAAAADElEQVR4nGP4z8AAAAMBAQDJ/pLvAAAAAElFTkSuQmCC"

// fakeImageRequests supplies deterministic endpoint URLs and URL validation for
// offline images failover scenarios.
type fakeImageRequests struct{}

// fakeImageTransport dispatches outbound HTTP calls by provider ID and records
// which providers were invoked in order.
type fakeImageTransport struct {
	mu       sync.Mutex                                            // serializes calls slice and handler lookup
	calls    []int64                                               // ordered provider IDs invoked across attempts
	handlers map[int64]func(*http.Request) (*http.Response, error) // canned HTTP responder per provider ID
}

// fakeProviderStore serves an ordered list of ExecutionProviders to selection
// schedulers during failover tests.
type fakeProviderStore struct {
	selection.Providers                                     // unimplemented selection methods stay nil in offline tests
	genericProviders    []gatewayprovider.ExecutionProvider // Gemini-compatible fixture providers
	compatProviders     []gatewayprovider.ExecutionProvider // OpenAI and Grok fixture providers
}

// fakeGroupReader returns a cloned active group to selection schedulers.
type fakeGroupReader struct {
	group *routing.Group // target group fixture cloned on reads
}

// fakeEmptyPricingRepo returns empty pricing configurations for policy setup.
type fakeEmptyPricingRepo struct {
	routing.PricingConfigRepository // unimplemented repository methods stay nil in offline tests
}

// ImagesURL builds an HTTPS Images endpoint under the provider's base_url.
func (fakeImageRequests) ImagesURL(prov *gatewayprovider.ExecutionProvider, endpoint string) (string, error) {
	base := strings.TrimRight(prov.View().GetCredential("base_url"), "/")
	if base == "" {
		base = "https://openai.test/v1"
	}
	return base + endpoint, nil
}

// ValidateBaseURL accepts HTTPS fixture URLs directly.
func (fakeImageRequests) ValidateBaseURL(raw string) (string, error) {
	return raw, nil
}

// TLSProfile returns nil so fixture requests use the recording transport cleanly.
func (fakeImageRequests) TLSProfile(*gatewayprovider.ExecutionProvider, ...egress.TLSFingerprintRouterMatchResult) *tlsfingerprint.Profile {
	return nil
}

// Do invokes the provider-specific response callback under lock-recorded order.
func (t *fakeImageTransport) Do(req *http.Request, _ string, providerID int64, _ int) (*http.Response, error) {
	t.mu.Lock()
	t.calls = append(t.calls, providerID)
	handler := t.handlers[providerID]
	t.mu.Unlock()
	if handler == nil {
		return &http.Response{
			StatusCode: http.StatusBadGateway,
			Header:     http.Header{},
			Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"unconfigured provider"}}`)),
		}, nil
	}
	return handler(req)
}

// DoWithTLS delegates to Do for offline failover tests.
func (t *fakeImageTransport) DoWithTLS(req *http.Request, proxy string, providerID int64, concurrency int, _ *tlsfingerprint.Profile) (*http.Response, error) {
	return t.Do(req, proxy, providerID, concurrency)
}

// GetByID finds a provider across compatible and generic fixture lists.
func (s fakeProviderStore) GetByID(_ context.Context, id int64) (*gatewayprovider.ExecutionProvider, error) {
	for i := range s.compatProviders {
		if s.compatProviders[i].Record.ID == id {
			cp := s.compatProviders[i]
			return &cp, nil
		}
	}
	for i := range s.genericProviders {
		if s.genericProviders[i].Record.ID == id {
			cp := s.genericProviders[i]
			return &cp, nil
		}
	}
	return nil, nil
}

// ListSchedulableByGroupIDAndPlatform returns matching active fixture providers.
func (s fakeProviderStore) ListSchedulableByGroupIDAndPlatform(_ context.Context, _ int64, platform string) ([]gatewayprovider.ExecutionProvider, error) {
	var out []gatewayprovider.ExecutionProvider
	for _, p := range s.compatProviders {
		if p.Record.Platform == platform {
			out = append(out, p)
		}
	}
	for _, p := range s.genericProviders {
		if p.Record.Platform == platform {
			out = append(out, p)
		}
	}
	return out, nil
}

// ListSchedulableByGroupID returns all fixture providers in the group.
func (s fakeProviderStore) ListSchedulableByGroupID(_ context.Context, _ int64) ([]gatewayprovider.ExecutionProvider, error) {
	out := make([]gatewayprovider.ExecutionProvider, 0, len(s.compatProviders)+len(s.genericProviders))
	out = append(out, s.compatProviders...)
	out = append(out, s.genericProviders...)
	return out, nil
}

// GetByID returns a cloned copy of the configured group.
func (g fakeGroupReader) GetByID(context.Context, int64) (*routing.Group, error) {
	return routing.CloneGroup(g.group), nil
}

// GetByIDLite returns a cloned copy of the configured group.
func (g fakeGroupReader) GetByIDLite(context.Context, int64) (*routing.Group, error) {
	return routing.CloneGroup(g.group), nil
}

// ListAll returns nil pricing entries.
func (fakeEmptyPricingRepo) ListAll(context.Context) ([]routing.PricingConfig, error) {
	return nil, nil
}

// GetGroupPlatforms returns nil group platform overrides.
func (fakeEmptyPricingRepo) GetGroupPlatforms(context.Context, []int64) (map[int64]string, error) {
	return nil, nil
}

// TestRunnerFailsOverAcrossProvidersAndCapturesTokenUsage reproduces a 502 Bad
// Gateway failure on the initially admitted OpenAI provider inside a multi-account
// group. It verifies that Runner switches within the same turn to the backup
// provider, releases the initial concurrency slot once, and preserves normalized
// six-bucket multimodal token usage.
func TestRunnerFailsOverAcrossProvidersAndCapturesTokenUsage(t *testing.T) {
	group := &routing.Group{
		ID:               69,
		Status:           "active",
		AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolImagesGenerations},
	}
	p1 := gatewayprovider.NewExecutionProvider(&providercore.Record{
		LoadLocation: time.LoadLocation,
		ID:           101,
		Name:         "openai-primary",
		Platform:     capability.PlatformOpenAI,
		Type:         capability.ProviderTypeAPIKey,
		Status:       "active",
		Schedulable:  true,
		Priority:     1,
		GroupIDs:     []int64{group.ID},
		Credentials: map[string]any{
			"api_key":         "sk-primary-101",
			"base_url":        "https://openai1.test/v1",
			"model_whitelist": []string{"gpt-image-2"},
		},
	})
	p2 := gatewayprovider.NewExecutionProvider(&providercore.Record{
		LoadLocation: time.LoadLocation,
		ID:           102,
		Name:         "openai-backup",
		Platform:     capability.PlatformOpenAI,
		Type:         capability.ProviderTypeAPIKey,
		Status:       "active",
		Schedulable:  true,
		Priority:     2,
		GroupIDs:     []int64{group.ID},
		Credentials: map[string]any{
			"api_key":         "sk-backup-102",
			"base_url":        "https://openai2.test/v1",
			"model_whitelist": []string{"gpt-image-2"},
		},
	})

	pngBytes, decodeErr := base64.StdEncoding.DecodeString(tinyPNGB64)
	require.NoError(t, decodeErr)
	transport := &fakeImageTransport{
		handlers: map[int64]func(*http.Request) (*http.Response, error){
			101: func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusBadGateway,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(bytes.NewBufferString(`{"error":{"message":"upstream bad gateway"}}`)),
				}, nil
			},
			102: func(*http.Request) (*http.Response, error) {
				respJSON := fmt.Sprintf(`{
					"created": 1700000000,
					"data": [{"b64_json": %q}],
					"usage": {
						"input_tokens": 120,
						"output_tokens": 1756,
						"input_tokens_details": {"text_tokens": 60, "image_tokens": 60, "cached_tokens": 20},
						"output_tokens_details": {"image_tokens": 1756}
					}
				}`, tinyPNGB64)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(bytes.NewBufferString(respJSON)),
				}, nil
			},
		},
	}

	groups := fakeGroupReader{group: group}
	store := fakeProviderStore{compatProviders: []gatewayprovider.ExecutionProvider{*p1, *p2}}
	policies := routing.NewPricingConfigService(fakeEmptyPricingRepo{}, nil, routing.PricingConfigOptions{ReadGroup: groups.GetByIDLite})
	compat := selection.NewCompatible(selection.CompatibleDependencies{
		Reads:  selection.Reads{Providers: store, Groups: groups},
		Shared: selection.Shared{GroupPolicies: policies},
	}, selection.DefaultOptions())

	creds := &providercore.OpenAIExecutionCredentials{}
	attrs := &routing.ModelAttributeService{Catalog: routing.ModelAttributeCatalog{View: testkit.OfflineView}}
	runner := &Dependencies{
		Requests:         fakeImageRequests{},
		Credentials:      creds,
		Transport:        transport,
		Attributes:       attrs,
		SelectCompatible: compat,
		MaxSwitches:      3,
	}

	initialReleased := 0
	run := gatewayimage.Task{
		RunID:            "crun_failover_test",
		GroupID:          group.ID,
		UserID:           7,
		APIKeyID:         9,
		Model:            "gpt-image-2",
		Operation:        gatewayimage.OperationGenerate,
		ImageSize:        "1536x1024",
		ResponseMIMEType: "image/png",
	}
	payload := gatewayimage.TaskPayload{
		Prompt:    "cozy cabin in snowy forest",
		ImageSize: "1536x1024",
	}

	res, err := runner.Execute(
		context.Background(),
		group,
		nil,
		"gpt-image-2",
		nil,
		&gatewayprovider.SelectionResult{Provider: p1, Acquired: true, ReleaseFunc: func() { initialReleased++ }},
		run,
		payload,
	)
	require.NoError(t, err)
	require.NotNil(t, res)
	require.Equal(t, []int64{101, 102}, transport.calls)
	require.Equal(t, 1, initialReleased)
	require.Equal(t, int64(102), res.ProviderID)
	require.Equal(t, capability.PlatformOpenAI, res.Platform)
	require.Len(t, res.Outputs, 1)
	require.Equal(t, pngBytes, res.Outputs[0].Bytes)
	require.True(t, res.Usage.HasUsage)
	require.Equal(t, 100, res.Usage.InputTokens)
	require.Equal(t, 20, res.Usage.CacheReadTokens)
	require.Equal(t, 60, res.Usage.ImageInputTokens)
	require.Equal(t, 1756, res.Usage.OutputTokens)
	require.Equal(t, 1756, res.Usage.ImageOutputTokens)
}

// TestRunnerMixedPlatformFailoverAndContentPolicyScrubbing reproduces a mixed
// OpenAI-relay and native-Gemini group serving gemini-3.1-flash-image. It
// verifies same-turn failover from a 503 relay to native Gemini, and confirms
// that an HTTP 200 IMAGE_SAFETY rejection stops immediately without retrying
// sibling providers while stripping echoed prompt text.
func TestRunnerMixedPlatformFailoverAndContentPolicyScrubbing(t *testing.T) {
	group := &routing.Group{
		ID:     67,
		Status: "active",
		AllowedProtocols: []protocol.ProtocolID{
			protocol.ProtocolImagesGenerations,
			protocol.ProtocolGeminiGenerateContent,
		},
	}
	openaiRelay := gatewayprovider.NewExecutionProvider(&providercore.Record{
		LoadLocation: time.LoadLocation,
		ID:           201,
		Name:         "gemini-openai-relay",
		Platform:     capability.PlatformOpenAI,
		Type:         capability.ProviderTypeAPIKey,
		Status:       "active",
		Schedulable:  true,
		GroupIDs:     []int64{group.ID},
		Credentials: map[string]any{
			"api_key":         "sk-relay-201",
			"base_url":        "https://relay.test/v1",
			"model_whitelist": []string{"gemini-3.1-flash-image"},
		},
	})
	nativeGemini := gatewayprovider.NewExecutionProvider(&providercore.Record{
		LoadLocation: time.LoadLocation,
		ID:           202,
		Name:         "gemini-native",
		Platform:     capability.PlatformGemini,
		Type:         capability.ProviderTypeAPIKey,
		Status:       "active",
		Schedulable:  true,
		GroupIDs:     []int64{group.ID},
		Credentials: map[string]any{
			"api_key":         "AIzaSyDummyTestKey000000000000000000000",
			"base_url":        "https://gemini.test",
			"model_whitelist": []string{"gemini-3.1-flash-image"},
		},
	})

	transport := &fakeImageTransport{
		handlers: map[int64]func(*http.Request) (*http.Response, error){
			201: func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusServiceUnavailable,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(bytes.NewBufferString(`{"error":{"message":"relay overloaded"}}`)),
				}, nil
			},
			202: func(*http.Request) (*http.Response, error) {
				body := fmt.Sprintf(`{
					"modelVersion": "gemini-3.1-flash-image-preview",
					"candidates": [{"finishReason": "STOP", "content": {"parts": [{"inlineData": {"mimeType": "image/png", "data": %q}}]}}],
					"usageMetadata": {
						"promptTokenCount": 80,
						"candidatesTokenCount": 1120,
						"thoughtsTokenCount": 180,
						"candidatesTokensDetails": [{"modality": "IMAGE", "tokenCount": 1120}]
					}
				}`, tinyPNGB64)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(bytes.NewBufferString(body)),
				}, nil
			},
		},
	}

	groups := fakeGroupReader{group: group}
	store := fakeProviderStore{
		compatProviders:  []gatewayprovider.ExecutionProvider{*openaiRelay},
		genericProviders: []gatewayprovider.ExecutionProvider{*nativeGemini},
	}
	policies := routing.NewPricingConfigService(fakeEmptyPricingRepo{}, nil, routing.PricingConfigOptions{ReadGroup: groups.GetByIDLite})
	compat := selection.NewCompatible(selection.CompatibleDependencies{
		Reads:  selection.Reads{Providers: store, Groups: groups},
		Shared: selection.Shared{GroupPolicies: policies},
	}, selection.DefaultOptions())
	generic := selection.NewGeneric(selection.GenericDependencies{
		Reads:  selection.Reads{Providers: store, Groups: groups},
		Shared: selection.Shared{GroupPolicies: policies},
	}, selection.DefaultOptions())

	runner := &Dependencies{
		Requests:         fakeImageRequests{},
		Credentials:      &providercore.OpenAIExecutionCredentials{},
		Transport:        transport,
		Attributes:       &routing.ModelAttributeService{Catalog: routing.ModelAttributeCatalog{View: testkit.OfflineView}},
		SelectCompatible: compat,
		SelectGeneric:    generic,
		MaxSwitches:      3,
	}

	run := gatewayimage.Task{
		RunID:       "crun_mixed_67",
		GroupID:     group.ID,
		Model:       "gemini-3.1-flash-image",
		Operation:   gatewayimage.OperationGenerate,
		ImageSize:   "1K",
		AspectRatio: "16:9",
	}
	res, err := runner.Execute(
		context.Background(),
		group,
		nil,
		"gemini-3.1-flash-image",
		nil,
		&gatewayprovider.SelectionResult{Provider: openaiRelay, Acquired: true},
		run,
		gatewayimage.TaskPayload{Prompt: "mountain sunrise", ImageSize: "1K", AspectRatio: "16:9"},
	)
	require.NoError(t, err)
	require.Equal(t, []int64{201, 202}, transport.calls)
	require.Equal(t, int64(202), res.ProviderID)
	require.Equal(t, capability.PlatformGemini, res.Platform)
	require.Equal(t, 80, res.Usage.InputTokens)
	require.Equal(t, 1300, res.Usage.OutputTokens)
	require.Equal(t, 1120, res.Usage.ImageOutputTokens)

	// Now verify Gemini HTTP 200 IMAGE_SAFETY stops immediately without failing
	// over to another provider and scrubs echoed user prompt text.
	transport.calls = nil
	secretPrompt := "a secret sapphire phoenix burning over crystal towers"
	transport.handlers[202] = func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body: io.NopCloser(bytes.NewBufferString(
				`{"candidates":[{"finishReason":"IMAGE_SAFETY","finishMessage":"Blocked prompt: a secret sapphire phoenix burning over crystal towers"}]}`,
			)),
		}, nil
	}
	_, safetyErr := runner.Execute(
		context.Background(),
		group,
		nil,
		"gemini-3.1-flash-image",
		nil,
		&gatewayprovider.SelectionResult{Provider: nativeGemini, Acquired: true},
		run,
		gatewayimage.TaskPayload{Prompt: secretPrompt, ImageSize: "1K", AspectRatio: "16:9"},
	)
	require.Error(t, safetyErr)
	require.Equal(t, []int64{202}, transport.calls)
	var upErr *gatewayimage.UpstreamError
	require.ErrorAs(t, safetyErr, &upErr)
	require.Equal(t, upstream.ImageContentPolicyBlocked, upErr.Code)
	require.False(t, upErr.Retryable)
	require.NotContains(t, upErr.Message, "sapphire phoenix")
	require.NotContains(t, upErr.Message, "crystal towers")
	require.Contains(t, upErr.Message, "[prompt]")
}

// TestRunnerCapsUnrequestedServiceTierAndStopsAfterPost200GIFDownloadFailure
// reproduces unrequested priority service_tier echoes, post-HTTP-200 GIF
// validation errors, and edit failover with input_fidelity="high". It verifies
// that unrequested priority tiers stay standard, post-200 GIF decode failures
// stop immediately without re-billing sibling providers, and OAuth candidates
// lacking input_fidelity are skipped during failover.
func TestRunnerCapsUnrequestedServiceTierAndStopsAfterPost200GIFDownloadFailure(t *testing.T) {
	group := &routing.Group{
		ID:               77,
		Status:           "active",
		AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolImagesGenerations, protocol.ProtocolImagesEdits},
	}
	p1 := gatewayprovider.NewExecutionProvider(&providercore.Record{
		LoadLocation: time.LoadLocation,
		ID:           301,
		Name:         "openai-p1",
		Platform:     capability.PlatformOpenAI,
		Type:         capability.ProviderTypeAPIKey,
		Status:       "active",
		Schedulable:  true,
		Priority:     1,
		Concurrency:  4,
		GroupIDs:     []int64{group.ID},
		Credentials: map[string]any{
			"api_key":         "sk-p1",
			"base_url":        "https://openai1.test/v1",
			"model_whitelist": []string{"gpt-image-1", "gpt-image-2.5", "gpt-image-2.6-flare"},
		},
	})
	oauthSibling := gatewayprovider.NewExecutionProvider(&providercore.Record{
		LoadLocation: time.LoadLocation,
		ID:           302,
		Name:         "openai-oauth",
		Platform:     capability.PlatformOpenAI,
		Type:         capability.ProviderTypeOAuth,
		Status:       "active",
		Schedulable:  true,
		Priority:     2,
		Concurrency:  4,
		GroupIDs:     []int64{group.ID},
		Credentials: map[string]any{
			"access_token":    "oauth-token-302",
			"model_whitelist": []string{"gpt-image-1", "gpt-image-2.5"},
		},
	})
	p3 := gatewayprovider.NewExecutionProvider(&providercore.Record{
		LoadLocation: time.LoadLocation,
		ID:           303,
		Name:         "openai-p3",
		Platform:     capability.PlatformOpenAI,
		Type:         capability.ProviderTypeAPIKey,
		Status:       "active",
		Schedulable:  true,
		Priority:     3,
		Concurrency:  4,
		GroupIDs:     []int64{group.ID},
		Credentials: map[string]any{
			"api_key":         "sk-p3",
			"base_url":        "https://openai3.test/v1",
			"model_whitelist": []string{"gpt-image-1", "gpt-image-2.5", "gpt-image-2.6-flare"},
		},
	})
	transport := &fakeImageTransport{
		handlers: map[int64]func(*http.Request) (*http.Response, error){
			301: func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body: io.NopCloser(bytes.NewBufferString(
						`{"service_tier":"priority","model":"gpt-image-2.5","usage":{"input_tokens":40,"output_tokens":1756,"output_tokens_details":{"image_tokens":1756}},"data":[{"b64_json":"` + tinyPNGB64 + `"}]}`,
					)),
				}, nil
			},
			303: func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(bytes.NewBufferString(`{"data":[{"b64_json":"` + tinyPNGB64 + `"}]}`)),
				}, nil
			},
		},
	}
	groups := fakeGroupReader{group: group}
	store := fakeProviderStore{compatProviders: []gatewayprovider.ExecutionProvider{*p1, *oauthSibling, *p3}}
	policies := routing.NewPricingConfigService(fakeEmptyPricingRepo{}, nil, routing.PricingConfigOptions{ReadGroup: groups.GetByIDLite})
	compat := selection.NewCompatible(selection.CompatibleDependencies{
		Reads:  selection.Reads{Providers: store, Groups: groups},
		Shared: selection.Shared{GroupPolicies: policies},
	}, selection.DefaultOptions())
	runner := &Dependencies{
		Requests:         fakeImageRequests{},
		Credentials:      &providercore.OpenAIExecutionCredentials{},
		Transport:        transport,
		Attributes:       &routing.ModelAttributeService{Catalog: routing.ModelAttributeCatalog{View: testkit.OfflineView}},
		SelectCompatible: compat,
		MaxSwitches:      3,
	}

	res, err := runner.Execute(
		context.Background(),
		group,
		nil,
		"gpt-image-2.5",
		nil,
		&gatewayprovider.SelectionResult{Provider: p1, Acquired: true},
		gatewayimage.Task{
			RunID:     "crun_tier_cap",
			GroupID:   77,
			Platform:  capability.PlatformOpenAI,
			Model:     "gpt-image-2.5",
			Operation: gatewayimage.OperationGenerate,
			ImageSize: "1024x1024",
		},
		gatewayimage.TaskPayload{Prompt: "wooden chair", ImageSize: "1024x1024"},
	)
	require.NoError(t, err)
	require.Empty(t, res.ServiceTier, "unrequested priority tier must not propagate to creative settlement")

	// Return HTTP 200 for a GIF request with non-GIF PNG bytes: must fail
	// non-retryably on provider 301 without failing over to sibling providers.
	transport.calls = nil
	_, gifErr := runner.Execute(
		context.Background(),
		group,
		nil,
		"gpt-image-2.6-flare",
		nil,
		&gatewayprovider.SelectionResult{Provider: p1, Acquired: true},
		gatewayimage.Task{
			RunID:            "crun_gif_post200",
			GroupID:          77,
			Platform:         capability.PlatformOpenAI,
			Model:            "gpt-image-2.6-flare",
			Operation:        gatewayimage.OperationGenerate,
			ImageSize:        "1024x1024",
			FrameCount:       4,
			FrameDurationMS:  250,
			ResponseMIMEType: "image/gif",
		},
		gatewayimage.TaskPayload{
			Prompt:          "spinning coin",
			ImageSize:       "1024x1024",
			OutputFormat:    "gif",
			FrameCount:      4,
			FrameDurationMS: 250,
		},
	)
	require.Error(t, gifErr)
	require.Equal(t, []int64{301}, transport.calls)
	var upErr *gatewayimage.UpstreamError
	require.ErrorAs(t, gifErr, &upErr)
	require.Equal(t, upstream.InvalidImageOutputCode, upErr.Code)
	require.False(t, upErr.Retryable)

	// Verify input_fidelity="high" on edit skips OAuth candidate 302 during
	// failover from 301 (503) and succeeds on API-key candidate 303.
	transport.calls = nil
	transport.handlers[301] = func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusServiceUnavailable,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(bytes.NewBufferString(`{"error":{"message":"temporarily unavailable"}}`)),
		}, nil
	}
	rawPNG, decodeErr := base64.StdEncoding.DecodeString(tinyPNGB64)
	require.NoError(t, decodeErr)
	editRes, editErr := runner.Execute(
		context.Background(),
		group,
		nil,
		"gpt-image-1",
		nil,
		&gatewayprovider.SelectionResult{Provider: p1, Acquired: true},
		gatewayimage.Task{
			RunID:     "crun_edit_fidelity_failover",
			GroupID:   77,
			Platform:  capability.PlatformOpenAI,
			Model:     "gpt-image-1",
			Operation: gatewayimage.OperationEdit,
			ImageSize: "1024x1024",
		},
		gatewayimage.TaskPayload{
			Prompt:        "sharpen wooden chair",
			ImageSize:     "1024x1024",
			InputFidelity: "high",
			Sources: []gatewayimage.InputImage{
				{Bytes: rawPNG, Mime: "image/png"},
			},
		},
	)
	require.NoError(t, editErr)
	require.Equal(t, []int64{301, 303}, transport.calls)
	require.Equal(t, int64(303), editRes.ProviderID)

	// Verify complexity="low" skips candidate 302 mapped to gpt-image-2.5 during
	// failover from 301 (503) and succeeds on candidate 303 supporting gpt-image-2.6-flare.
	oauthSibling.Record.Credentials["model_mapping"] = map[string]any{"gpt-image-2.6-flare": "gpt-image-2.5"}
	transport.calls = nil
	complexityRes, complexityErr := runner.Execute(
		context.Background(),
		group,
		nil,
		"gpt-image-2.6-flare",
		nil,
		&gatewayprovider.SelectionResult{Provider: p1, Acquired: true},
		gatewayimage.Task{
			RunID:     "crun_complexity_failover",
			GroupID:   77,
			Platform:  capability.PlatformOpenAI,
			Model:     "gpt-image-2.6-flare",
			Operation: gatewayimage.OperationGenerate,
			ImageSize: "1024x1024",
		},
		gatewayimage.TaskPayload{
			Prompt:     "minimalist icon layout",
			ImageSize:  "1024x1024",
			Complexity: "low",
		},
	)
	require.NoError(t, complexityErr)
	require.Equal(t, []int64{301, 303}, transport.calls)
	require.Equal(t, int64(303), complexityRes.ProviderID)
}

// TestCreativeImageResultDiagnostics reproduces a post-200 size failure
// without retrying generation or retaining any of the source document.
func TestCreativeImageResultDiagnostics(t *testing.T) {
	target := gatewayprovider.NewExecutionProvider(&providercore.Record{LoadLocation: time.LoadLocation, ID: 301, Name: "fixture", Platform: capability.PlatformOpenAI, Type: capability.ProviderTypeAPIKey, Status: "active", Schedulable: true, Concurrency: 1, Credentials: map[string]any{"api_key": "offline", "base_url": "https://offline.test/v1", "images_generations_mode": "non_streaming"}})
	const model = "nano-banana-3"
	const doc = `{"data":[{"b64_json":"` + tinyPNGB64 + `"}]}`
	fileBytes := int64(base64.StdEncoding.DecodedLen(len(tinyPNGB64)))
	for _, tc := range []struct {
		name, body, code string
		cap, file        int64
	}{
		{"exact", doc, "", int64(len(doc)), fileBytes},
		{"document", doc, "IMAGE_RESPONSE_TOO_LARGE", int64(len(doc)) - 1, fileBytes},
		{"file", doc, "IMAGE_OUTPUT_TOO_LARGE", 512, fileBytes - 1},
		{"malformed", doc[:len(doc)-1], "INVALID_IMAGE_RESPONSE", 512, 8},
		{"invalid_base64", `{"data":[{"b64_json":"!!!!"}]}`, "INVALID_IMAGE_OUTPUT", 512, 8},
		{"not_an_image", `{"data":[{"b64_json":"SGVsbG8="}]}`, "INVALID_IMAGE_OUTPUT", 512, 8},
		{"invalid_data_url", `{"data":[{"url":"data:image/png;base64,SGVsbG8="}]}`, "INVALID_IMAGE_OUTPUT", 512, 8},
		{"truncated_png", `{"data":[{"b64_json":"` + tinyPNGB64[:len(tinyPNGB64)-4] + `"}]}`, "INVALID_IMAGE_OUTPUT", 512, fileBytes},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := &fakeImageTransport{handlers: map[int64]func(*http.Request) (*http.Response, error){
				301: func(*http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, ContentLength: -1, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
				},
			}}
			d := Dependencies{Requests: fakeImageRequests{}, Credentials: &providercore.OpenAIExecutionCredentials{}, Transport: tr, ImageLimits: protocol.ImageLimits{OutputBytes: tc.file, ResponseBytes: tc.cap}}
			req := gatewayimage.ConstructIR(gatewayimage.Task{Model: model, Operation: gatewayimage.OperationGenerate, ImageSize: "8K"}, gatewayimage.TaskPayload{Prompt: "sensitive fixture", ImageSize: "8K", AspectRatio: "16:9"})
			diag := d.ExecuteIR(t.Context(), selectedImageTarget(t, target, req, model), req)
			require.Len(t, tr.calls, 1)
			require.Nil(t, diag.FailoverErr)
			require.False(t, diag.Retryable)
			if tc.code == "" {
				require.NoError(t, diag.TerminalErr)
				require.Len(t, diag.Response.Parts, 1)
				return
			}
			var result *gatewayimage.UpstreamError
			require.ErrorAs(t, diag.TerminalErr, &result)
			require.Equal(t, tc.code, result.Code)
			require.Zero(t, diag.ObservedImages)
			require.False(t, result.Retryable)
			require.Equal(t, 502, diag.StatusCode)
			require.Equal(t, 200, diag.upstreamStatus())
			require.Contains(t, diag.Detail, "bytes_read")
			require.NotContains(t, diag.Detail, "sensitive")
			require.NotContains(t, diag.Detail, "iVBOR")
		})
	}
}

// TestPreselectedProviderUsesCurrentGroupPolicy exercises the second group
// read between slot admission and execution, including an upstream denial.
func TestPreselectedProviderUsesCurrentGroupPolicy(t *testing.T) {
	group := &routing.Group{ID: 12, Status: "active", AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolGeminiGenerateContent}}
	target := gatewayprovider.NewExecutionProvider(&providercore.Record{
		ID: 55, Platform: "openai", Type: "apikey", Status: "active", Schedulable: true,
		Credentials: map[string]any{"model_mapping": map[string]any{"new-alias": "gpt-image-1", "gpt-image-1": "gpt-image-2"}, "model_whitelist": []string{"gpt-image-1", "gpt-image-2"}},
	})
	run := gatewayimage.Task{GroupID: group.ID, Model: "draw", Operation: "generate", ImageSize: "1024x1024"}
	runner := &Dependencies{Attributes: &routing.ModelAttributeService{Catalog: routing.ModelAttributeCatalog{View: testkit.OfflineView}}}
	for _, allowed := range []bool{false, true} {
		released := 0
		s := &runSession{
			ctx: t.Context(), runner: runner, group: group, groupMappedModel: "new-alias",
			run: run, request: gatewayimage.ConstructIR(run, gatewayimage.TaskPayload{Prompt: "test"}),
			initial:       &gatewayprovider.SelectionResult{Provider: target, Acquired: true, ReleaseFunc: func() { released++ }},
			allowUpstream: func(model string) bool { return allowed && model == "gpt-image-1" },
		}
		_, ok, err := s.SelectGeneration(t.Context(), map[int64]struct{}{})
		require.NoError(t, err)
		require.Equal(t, allowed, ok)
		if allowed {
			candidate, planned := s.currentSel.Provider.Route.Candidate()
			require.True(t, planned)
			require.Equal(t, protocol.ProtocolGeminiGenerateContent, candidate.ClientProtocol)
			require.Equal(t, protocol.ProtocolImagesGenerations, candidate.UpstreamProtocol)
			require.Equal(t, "gpt-image-1", candidate.Models.ProviderMappedModel)
			require.Equal(t, candidate.Models.ProviderMappedModel, s.currentModel)
			require.Equal(t, candidate.Models.ProviderMappedModel, s.currentSel.Provider.Capabilities.Target.Model)
			s.currentRel()
		}
		require.Equal(t, 1, released)
	}
}

// TestRunSession_GenerationEligibleChecksGrokAndReleasesSlot verifies that
// non-Grok providers pass without probing, while ineligible Grok providers
// release their pre-acquired slot and return false.
func TestRunSession_GenerationEligibleChecksGrokAndReleasesSlot(t *testing.T) {
	openAIReleased := 0
	openAISession := &runSession{
		runner:     &Dependencies{},
		currentSel: &gatewayprovider.SelectionResult{Provider: gatewayprovider.NewExecutionProvider(&providercore.Record{ID: 1, Platform: capability.PlatformOpenAI})},
		currentRel: func() { openAIReleased++ },
	}
	eligible, _, err := openAISession.GenerationEligible(t.Context(), gatewaygeneration.GenerationSelection{})
	require.NoError(t, err)
	require.True(t, eligible)
	require.Zero(t, openAIReleased)

	grokReleased := 0
	grokSession := &runSession{
		runner: &Dependencies{},
		currentSel: &gatewayprovider.SelectionResult{Provider: gatewayprovider.NewExecutionProvider(&providercore.Record{
			ID:       2,
			Platform: capability.PlatformGrok,
			Type:     capability.ProviderTypeOAuth,
			Extra:    map[string]any{"grok_media_eligible": false},
		})},
		currentRel: func() { grokReleased++ },
	}
	eligible, reason, err := grokSession.GenerationEligible(t.Context(), gatewaygeneration.GenerationSelection{})
	require.NoError(t, err)
	require.False(t, eligible)
	require.Equal(t, "override_disabled", reason)
	require.Equal(t, 1, grokReleased)
	require.Nil(t, grokSession.currentRel)
}

// TestRunSession_OnBeforeAttemptStopsBeforeExecuteIROnError verifies that
// ForwardGeneration invokes onBeforeAttempt before calling ExecuteIR and aborts
// without touching transport when persistence fails.
func TestRunSession_OnBeforeAttemptStopsBeforeExecuteIROnError(t *testing.T) {
	transportCalls := 0
	boom := errors.New("persist provider failed")
	var gotID int64
	var gotPlatform string
	prov := gatewayprovider.NewExecutionProvider(&providercore.Record{ID: 42, Platform: capability.PlatformOpenAI})
	session := &runSession{
		runner: &Dependencies{
			Requests: creativeDownloadRequests{},
			Transport: &creativeDownloadTransport{
				do: func(*http.Request, string, int64, int) (*http.Response, error) {
					transportCalls++
					return nil, errors.New("should not execute upstream")
				},
			},
		},
		run:          gatewayimage.Task{GroupID: 1, Model: "gpt-image-2", Operation: gatewayimage.OperationGenerate},
		request:      &ir.Request{Model: "gpt-image-2", Image: &ir.ImageOptions{Operation: gatewayimage.OperationGenerate}},
		currentRoute: gatewayimage.OperationRoute{Platform: capability.PlatformOpenAI, Source: protocol.ProtocolImagesGenerations},
		currentSel:   &gatewayprovider.SelectionResult{Provider: prov},
		onBeforeAttempt: func(_ context.Context, providerID int64, platform string) error {
			gotID = providerID
			gotPlatform = platform
			return boom
		},
	}
	outcome := session.ForwardGeneration(context.Background(), gatewaygeneration.GenerationSelection{}, nil)
	require.Equal(t, int64(42), gotID)
	require.Equal(t, capability.PlatformOpenAI, gotPlatform)
	require.ErrorIs(t, outcome.Err, boom)
	require.ErrorIs(t, session.terminalErr, boom)
	require.True(t, outcome.ImageError)
	require.True(t, outcome.ImageErrorRetryable)
	require.Zero(t, transportCalls)
}

// TestRunSession_InitialAdmittedConsumedWithoutReResolve ensures a pre-admitted
// selection marked via initialAdmitted is consumed directly without repeating
// ResolveCreativeTarget or option validation.
func TestRunSession_InitialAdmittedConsumedWithoutReResolve(t *testing.T) {
	route := gatewayimage.OperationRoute{Platform: capability.PlatformOpenAI, Source: protocol.ProtocolImagesGenerations}
	prov := gatewayprovider.NewExecutionProvider(&providercore.Record{ID: 9, Platform: capability.PlatformOpenAI})
	prov.Capabilities = &modelrules.Resolution{Target: modelrules.Target{Model: "gpt-image-2"}}
	session := &runSession{
		initial:         &gatewayprovider.SelectionResult{Provider: prov, Acquired: true},
		initialAdmitted: true,
		initialRoute:    route,
		routes:          []gatewayimage.OperationRoute{route},
	}
	_, ok, err := session.SelectGeneration(context.Background(), map[int64]struct{}{})
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, "gpt-image-2", session.currentModel)
	require.Equal(t, int64(9), session.currentSel.Provider.Record.ID)
	require.Nil(t, session.initial)
}

// TestTaskStreamOutcome tests transport transitions after sending a paid
// request. Only completed images can be delivered and counted as work.
func TestTaskStreamOutcome(t *testing.T) {
	const model = "gpt-image-2"
	const frame = "data: " + `{"type":"image_generation.completed","b64_json":"` + tinyPNGB64 + `","usage":{"output_tokens":55}}` + "\n\n"
	const preview = "data: " + `{"type":"image_generation.partial_image","b64_json":"` + tinyPNGB64 + `"}` + "\n\n"
	for _, tc := range []struct {
		name, stream string
		wantOutput   bool
	}{
		{"download_failure", "data: {\"type\":\"image_generation.completed\",\"url\":\"https://image.test/failed.png\"}\n\n", false},
		{"timeout_before_headers", "", false},
		{"timeout_after_preview", preview, false},
		{"timeout_after_completion", frame, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			group := &routing.Group{ID: 69, Status: "active", AllowedProtocols: []protocol.ProtocolID{protocol.ProtocolImagesGenerations}}
			prov := gatewayprovider.NewExecutionProvider(&providercore.Record{
				ID: 55, Platform: "openai", Type: "apikey", Status: "active", Schedulable: true, GroupIDs: []int64{group.ID},
				Credentials: map[string]any{"api_key": "fixture", "images_generations_mode": "streaming", "model_whitelist": []string{model}},
			})
			tr := &fakeImageTransport{handlers: map[int64]func(*http.Request) (*http.Response, error){
				55: func(r *http.Request) (*http.Response, error) {
					if r.Method == http.MethodGet {
						return &http.Response{StatusCode: 503, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(""))}, nil
					}
					n, err := io.Copy(io.Discard, r.Body)
					require.NoError(t, err)
					require.Positive(t, n)
					if tc.stream == "" {
						return nil, context.DeadlineExceeded
					}
					body := io.MultiReader(strings.NewReader(tc.stream), iotest.ErrReader(context.DeadlineExceeded))
					return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(body)}, nil
				},
			}}
			d := Dependencies{
				Requests: fakeImageRequests{}, Transport: tr, Credentials: &providercore.OpenAIExecutionCredentials{},
				Attributes: &routing.ModelAttributeService{Catalog: routing.ModelAttributeCatalog{View: testkit.OfflineView}},
			}
			task := gatewayimage.Task{RunID: "crun_receipt", GroupID: group.ID, UserID: 7, APIKeyID: 9, Model: model, Operation: "generate", ImageSize: "1024x1024", ResponseMIMEType: "image/png"}
			result, err := d.Execute(t.Context(), group, nil, model, nil, &gatewayprovider.SelectionResult{Provider: prov, Acquired: true, ReleaseFunc: func() {}}, task, gatewayimage.TaskPayload{Prompt: "draw"})
			if tc.name == "download_failure" {
				require.Len(t, tr.calls, 4)
				require.Nil(t, result)
				failure, ok := errors.AsType[*gatewayimage.UpstreamError](err)
				require.True(t, ok)
				require.Equal(t, upstream.ImageDownloadFailed, failure.Code)
				require.False(t, failure.Retryable)
				return
			}
			require.Len(t, tr.calls, 1)
			if !tc.wantOutput {
				require.ErrorIs(t, err, gatewayimage.ErrOutcomeUnknown)
				require.Nil(t, result)
				return
			}
			require.NoError(t, err)
			require.Len(t, result.Outputs, 1)
			require.NotEmpty(t, result.Outputs[0].Bytes)
			require.Equal(t, 55, result.Usage.OutputTokens)
		})
	}
}
