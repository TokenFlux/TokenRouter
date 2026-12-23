package messages

import (
	"context"
	"fmt"
	"time"

	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/modelinput"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	protocolanthropic "github.com/TokenFlux/TokenRouter/internal/protocol/anthropic"
	claude "github.com/TokenFlux/TokenRouter/internal/upstream/anthropic"
)

// passthrough.go executes Anthropic API Key passthrough with request-local
// Messages hooks.
// API Key passthrough retains the Anthropic client response shape while using
// the Messages attempt orchestration. The adapter resolves the provider proxy
// and passes wire, response, and stream observations through hooks belonging to
// the same request.

// passthroughInput supplies body, model, timing, and parsed-state values for passthrough.
type passthroughInput struct {
	// Body retains the current passthrough bytes without an input-owned copy.
	// Filtering callbacks decide allocation, and the caller keeps the returned
	// representation available through the synchronous exchange.
	Body []byte
	// Parsed optionally receives body replacement before execution. It remains
	// shared with the request caller, whose field/range views are reparsed by ReplaceBody.
	Parsed *requeststate.ParsedRequest
	// RequestModel names the mapped provider request; OriginalModel retains the
	// logical input model before that passthrough mapping. Both are carried into
	// the result for later output and completion decisions.
	RequestModel, OriginalModel string    // provider request model; original input model
	RequestStream               bool      // requested streaming output mode
	StartTime                   time.Time // forwarding interval start time
}

// ResolveProxy stores the selected provider proxy when both proxy references
// exist. Passthrough uses this direct selection for the exchange, independently
// of the ordinary custom-base relay branch.
func (a *attempt) ResolveProxy() {
	if a.provider.Record.ProxyID != nil && a.provider.Record.Proxy != nil {
		a.proxyURL = a.provider.Record.Proxy.URL()
	}
}

// passthroughCachePolicy applies group Anthropic prompt-cache breakpoint placement and
// ephemeral TTL rewriting on API-key passthrough requests while leaving
// untouched passthrough payloads byte-for-byte unchanged when policy is passive.
func (a *attempt) passthroughCachePolicy(ctx context.Context, body []byte, model string) []byte {
	if a.state != nil {
		a.state.CachePolicyApplied = true
	}
	return modelinput.ApplyAnthropicCachePolicy(ctx, a.provider, body, modelinput.AnthropicCachePolicyOptions{
		Origin: modelinput.AnthropicCacheOriginNative,
		Models: []string{model},
	})
}

// passthrough builds fresh attempt state for API key forwarding to the
// selected provider. Token-path trc1 continuity envelopes are unpacked or
// stripped before shared passthrough filtering republishes the parsed request body.
func (r *Runtime) passthrough(ctx context.Context, output HTTPBoundary, target *gatewayprovider.ExecutionProvider, input passthroughInput) (*gatewayexecution.NativeResult, error) {
	var err error
	input.Body, err = r.prepareNativeMessagesReplay(ctx, target, input.RequestModel, input.Body)
	if err != nil {
		return nil, err
	}
	p := newAttempt(r, output, target)
	in := p.input()
	done, err := p.Begin()
	if err != nil {
		return nil, err
	}
	// Keep the attempt active through credential acquisition and response
	// handling. The deferred release also runs when an early policy or
	// preparation error returns before the exchange completes.
	defer done()
	err = p.Credential(ctx)
	if err != nil {
		return nil, err
	}
	if tokenType := p.tokenType; tokenType != "apikey" {
		return nil, fmt.Errorf("anthropic api key passthrough requires apikey token, got: %s", tokenType)
	}

	p.ResolveProxy()

	logging.LegacyPrintf("service.gateway", "[Anthropic auto passthrough] Selected API key passthrough: provider=%d name=%s model=%s stream=%v",
		in.ProviderID, in.ProviderName, input.RequestModel, input.RequestStream)

	p.c.MarkPassthrough()

	input.Body = protocolanthropic.StripEmptyTextBlocks(input.Body)
	// Search history eligibility follows the already mapped provider model.
	// Remove unsupported server-tool blocks before the parsed body is republished
	// so subsequent request views use this forwarding representation.
	input.Body = p.FilterSearchHistory(input.Body, input.RequestModel)
	// Apply group prompt-cache breakpoint and TTL policy for eligible Claude
	// passthrough requests before republishing the shared parsed body so
	// downstream views match wire bytes.
	input.Body = p.passthroughCachePolicy(ctx, input.Body, input.RequestModel)
	if input.Parsed != nil {
		// Reparse the filtered body in the shared request state. Later body views
		// and usage-hash extraction then read these bytes rather than the input
		// representation retained before filtering.
		if err := input.Parsed.ReplaceBody(input.Body); err != nil {
			return nil, err
		}
	}

	exchange := r.passthroughExchange(ctx, output, p.state, target, p.token, p.proxyURL, &input)
	selected := &claude.Target{Model: input.RequestModel, Passthrough: true, Exchange: exchange, StartedAt: input.StartTime}
	return p.exchangeMessages(ctx, in, selected, input.Body, input.OriginalModel, input.RequestStream, nil)
}
