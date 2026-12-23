package messages

import (
	"bytes"
	"context"
	"fmt"
	"time"

	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/logging"
	protocolanthropic "github.com/TokenFlux/TokenRouter/internal/protocol/anthropic"
	protocolopenai "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	claude "github.com/TokenFlux/TokenRouter/internal/upstream/anthropic"
)

// messages.go prepares and executes a Messages attempt and returns usage or
// classified failure evidence. A Messages attempt retains its client's logical
// model while preparing a provider-mapped, platform-normalized request. Every
// selected ordinary rewrite reparses shared request state before the next
// preparation step. Alternate emulation, API-key passthrough, and Bedrock paths
// return before this sequence; OAuth mimicry is gated by client-format evidence
// and controls system/cache and tool-name handling independently of those
// alternate paths.
//
// HTTP handling finishes before acceptance and response reading. Later stream
// errors combine body evidence, health policy, byte progress, and writer
// commitment: unchanged byte count can permit persisted observations, while an
// uncommitted writer is required for replacement output or failover. Ordinary
// reader failure may retain observed usage for completion when no failover
// signal was selected; classified stream events use their own handling path.

// forwardMessages executes one selected-provider request and returns complete or
// eligible partial observations. A nonnil parsed request and configured attempt
// callbacks are required; alternate delegates return before ordinary Begin and
// preparation, and successful Begin supplies the deferred release callback.
//
// Ordinary rewrites update parsed request state in sequence while retaining the
// entry model for the result. The executor supplies serial hooks and owns body
// closure. HTTP errors stop before acceptance; classified stream errors use
// health plus writer commitment, and other stream failures retain positive usage
// only when the error does not carry a failover signal.
func (p *attempt) forwardMessages(ctx context.Context, parsed *requeststate.ParsedRequest) (*gatewayexecution.NativeResult, error) {
	in := p.input()
	startTime := time.Now()
	if parsed == nil {
		return nil, fmt.Errorf("parse request: empty request")
	}

	if in.ProviderPresent && p.ShouldEmulate(ctx, parsed.GroupID, parsed.Body.Bytes()) {
		return p.Emulate(ctx, parsed)
	}

	if in.ProviderPresent && in.Passthrough {
		passthroughBody := parsed.Body.Bytes()
		passthroughModel := parsed.Model
		if passthroughModel != "" {
			if mappedModel := p.MappedModel(passthroughModel); mappedModel != passthroughModel {
				passthroughBody = protocolopenai.ReplaceModelInBody(passthroughBody, mappedModel)
				logging.LegacyPrintf("service.gateway", "Passthrough model mapping: %s -> %s (provider: %s)", parsed.Model, mappedModel, in.ProviderName)
				passthroughModel = mappedModel
			}
		}
		// The passthrough delegate receives the selected local body together with
		// original parsed metadata. Its own preparation decides when filtered bytes
		// are republished, keeping this early mapping separate from ordinary rewrites.
		return p.s.passthrough(ctx, p.c, p.provider, passthroughInput{Body: passthroughBody, Parsed: parsed, RequestModel: passthroughModel, OriginalModel: parsed.Model, RequestStream: parsed.Stream, StartTime: startTime})
	}

	if in.ProviderPresent && in.Bedrock {
		return p.Bedrock(ctx, parsed, startTime)
	}

	done, err := p.Begin()
	if err != nil {
		return nil, err
	}
	// Keep the attempt registered through preparation, error policy, and
	// response reading. This deferred release covers every return after Begin
	// succeeds, including failures before any upstream exchange.
	defer done()
	if in.Platform == "anthropic" && in.HTTPPresent {
		if err := p.Beta(ctx, parsed.Model); err != nil {
			return nil, err
		}
	}

	// Reparse each selected body before following preparation steps use cached
	// request fields. ParsedRequest may already hold replacement bytes on parse
	// failure, so the error ends this attempt rather than implying rollback.
	body := parsed.Body.Bytes()
	replaceBody := func(next []byte) error {
		if err := parsed.ReplaceBody(next); err != nil {
			return fmt.Errorf("rewrite request body: %w", err)
		}
		body = parsed.Body.Bytes()
		return nil
	}
	reqModel := parsed.Model
	reqStream := parsed.Stream
	originalModel := reqModel

	if in.HTTPPresent {
		p.DebugOriginal(body, reqModel, reqStream)
	}

	// Provider mapping establishes the model used by mimic and cache preparation.
	// Platform normalization follows those steps and retains the entry model for
	// returned client/billing metadata.
	providerMappedModel := p.MappedModel(reqModel)
	if providerMappedModel != reqModel {
		if err := replaceBody(protocolopenai.ReplaceModelInBody(body, providerMappedModel)); err != nil {
			return nil, err
		}
		reqModel = providerMappedModel
		parsed.Model = providerMappedModel
		logging.LegacyPrintf("service.gateway", "Model mapping applied: %s -> %s (provider: %s, source=provider)", originalModel, providerMappedModel, in.ProviderName)
	}

	// Client-format evidence disables OAuth mimicry, retaining that client's
	// system/cache/tool preparation through this phase. Later shared cache limits
	// and model-specific compatibility filters still apply to the selected body.
	isClaudeCode := p.IsClaudeCode(ctx, body, parsed.MetadataUserID)

	shouldMimicClaudeCode := in.OAuth && !isClaudeCode

	if shouldMimicClaudeCode {
		systemRewritten := false
		systemPromptInjectionEnabled, systemPrompt, systemPromptBlocks := p.SystemSettings(ctx)
		// The enabled branch records an invoked rewrite even when the callback
		// returns unchanged bytes. This phase flag determines whether OAuth
		// normalization strips system markers in the subsequent cache handling.
		if systemPromptInjectionEnabled {
			if err := replaceBody(p.RewriteSystem(body, parsed, systemPrompt, systemPromptBlocks)); err != nil {
				return nil, err
			}
			systemRewritten = true
		}

		// Retain system markers after the enabled rewrite path; otherwise remove
		// incoming system markers during OAuth normalization. CachePolicy later
		// constrains the combined markers independently of this phase flag.
		normalizeOpts := claude.ClaudeOAuthNormalizeOptions{StripSystemCacheControl: !systemRewritten}
		if metadata := p.Metadata(ctx, parsed); metadata != "" {
			normalizeOpts.InjectMetadata = true
			normalizeOpts.MetadataUserID = metadata
		}

		normalizedBody := p.NormalizeOAuth(body, normalizeOpts)
		if err := replaceBody(normalizedBody); err != nil {
			return nil, err
		}

		// Publish adapted tool names before binding their response restoration
		// state. When no rewrite is found, the alternate tool-side breakpoint
		// operates on the normalized body without binding a new name mapping.
		if next, found := p.RewriteTools(body); found {
			if err := replaceBody(next); err != nil {
				return nil, err
			}
			p.BindTools()
		} else if err := replaceBody(claude.ApplyToolsLastCacheBreakpoint(body)); err != nil {
			return nil, err
		}
	}

	// Dateline normalization is optional under provider/settings policy. Publish
	// only its reported change so unchanged requests continue with the existing
	// parsed body before total cache-marker enforcement.
	if next, ok := p.NormalizeDateline(ctx, body); ok {
		if err := replaceBody(next); err != nil {
			return nil, err
		}
	}

	// Unpack matching trc1 continuity envelopes or delete incompatible blocks
	// against the resolved platform wire model before cache-limit counting and
	// thinking-block filters inspect message content.
	mappedModel := p.PlatformModel(reqModel)
	rewritten, prepErr := p.PrepareNativeReplay(ctx, body, mappedModel)
	if prepErr != nil {
		return nil, prepErr
	}
	if !bytes.Equal(rewritten, body) {
		if err := replaceBody(rewritten); err != nil {
			return nil, err
		}
	}

	// Resolve the platform wire name after provider-specific preparation. The
	// parsed model and outgoing JSON move together while originalModel remains
	// available for the result's logical client identity.
	if mappedModel != reqModel {
		if err := replaceBody(protocolopenai.ReplaceModelInBody(body, mappedModel)); err != nil {
			return nil, err
		}
		reqModel = mappedModel
		parsed.Model = mappedModel
		logging.LegacyPrintf("service.gateway", "Platform model normalization applied: %s -> %s (provider: %s)", providerMappedModel, mappedModel, in.ProviderName)
	}

	if err := p.Credential(ctx); err != nil {
		return nil, err
	}
	p.Transport()

	// Apply model-compatible empty-text, search-history, and thinking filters
	// before group cache policy and exchange. Reparse each selected body so
	// later filters and breakpoint placement operate on the surviving content blocks.
	if err := replaceBody(protocolanthropic.StripEmptyTextBlocks(body)); err != nil {
		return nil, err
	}

	if err := replaceBody(p.FilterSearchHistory(body, reqModel)); err != nil {
		return nil, err
	}

	if err := replaceBody(p.FilterThinking(body, reqModel)); err != nil {
		return nil, err
	}
	if p.PassbackThinking(reqModel) {
		// Passback-required models can need a different thinking mode in request
		// JSON. Publish and log only a reported normalization before the executor
		// uses those bytes, retaining the filtered body on the unapplied path.
		if rewritten, applied := p.NormalizeThinking(body, reqModel); applied {
			if err := replaceBody(rewritten); err != nil {
				return nil, err
			}
			logging.LegacyPrintf("service.gateway", "Provider %d: rewrote thinking.type for %s", in.ProviderID, reqModel)
		}
	}

	// Apply group cache breakpoint placement, four-breakpoint quota enforcement,
	// and TTL rewriting against the resolved upstream model after content
	// filtering so injected breakpoints never land on blocks removed by filters.
	if err := replaceBody(p.CachePolicy(ctx, body, reqModel)); err != nil {
		return nil, err
	}

	target := &claude.Target{
		Model: reqModel, StartedAt: startTime, MimicClaudeCode: shouldMimicClaudeCode,
		Exchange: p.s.exchangeOptions(ctx, p.c, p.state, p.provider, p.token, p.tokenType, reqModel, reqStream, shouldMimicClaudeCode, p.proxyURL, p.profile, replaceBody),
		Accepted: func() {
			if parsed.OnUpstreamAccepted != nil {
				parsed.OnUpstreamAccepted()
			}
		},
	}
	// An internal retry may already have published an updated request body.
	// Compare with the current parsed state before accepting the final wire bytes.
	adoptWire := func(wire []byte) error {
		if bytes.Equal(wire, body) {
			return nil
		}
		return replaceBody(wire)
	}
	return p.exchangeMessages(ctx, in, target, body, originalModel, reqStream, adoptWire)
}
