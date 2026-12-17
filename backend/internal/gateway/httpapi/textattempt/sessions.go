package textattempt

import (
	"context"

	"go.uber.org/zap"

	gatewayadapter "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// sessions.go tracks provider registrations across text attempts.
// The first selection can reuse a prefetched provider binding scoped to the
// request's group. When the request changes groups, selection consults the
// destination group's binding before trying another provider.
//
// Session tracking is created at request Begin and can register successive
// provider attempts before Finish decides retention from the served outcome.
// Optional callbacks provide sticky prefetch and session counters. Successful
// Anthropic OAuth/setup-token results with configured base RPM also increment
// the provider's soft counter; that effect follows session finishing and
// reports failure diagnostically, while the caller controls Finish invocation
// count.

// SessionPorts binds sticky lookup, attempt registration, and provider RPM
// observations.
type SessionPorts struct {
	// New, StickyProviderID, Track, and IncrementRPM bind shared selection
	// services to this request. Begin creates request-local tracking; later
	// lifecycle callbacks use those registrations and publish only eligible
	// completion observations.
	New              func() *scheduler.SessionAttempts                                           // request-local session tracker constructor
	StickyProviderID func(context.Context, *int64, string) int64                                 // current group-affinity provider reader
	Track            func(*scheduler.SessionAttempts, *gatewayadapter.ExecutionProvider, string) // selected provider-session registration callback
	IncrementRPM     func(context.Context, int64) error                                          // provider soft-RPM observation callback
}

// Begin initializes sticky-prefetch and optional session tracking for this
// request. A configured sticky reader uses the current group and session;
// group-bound results are published to request and selection contexts before
// the optional SessionAttempts object is constructed.
func (b *textSession) Begin() {
	if b.bindings.Sessions.StickyProviderID != nil && b.source != protocol.ProtocolGeminiGenerateContent {
		id := b.bindings.Sessions.StickyProviderID(b.Context(), b.apiKey.GroupID, b.sessionHash)
		if b.apiKey.GroupID != nil {
			b.c.Request = b.c.Request.WithContext(requeststate.WithPrefetchedStickySession(b.Context(), id, *b.apiKey.GroupID))
			if b.selectionCtx != nil {
				b.selectionCtx = requeststate.WithPrefetchedStickySession(b.selectionCtx, id, *b.apiKey.GroupID)
			}
		}
	}
	if b.bindings.Sessions.New != nil {
		b.sessionAttempts = b.bindings.Sessions.New()
	}
}

// Finish completes session retention and optionally increments an eligible
// provider's RPM. Callers invoke it once at request completion. SessionAttempts
// tolerates repeated finishing, but the Anthropic soft-RPM callback can run
// again on another eligible invocation; its failure is logged after session
// finishing.
func (b *textSession) Finish(served bool) {
	if b.sessionAttempts != nil {
		// Resolve registration retention before the soft-RPM update so
		// a failed diagnostic counter write cannot leave this request's
		// session attempts unfinished.
		b.sessionAttempts.Finish(scheduler.AttemptOutcome{Served: served})
	}
	if !served || b.provider == nil || b.result == nil || !b.provider.View().IsAnthropicOAuthOrSetupToken() || gatewayadapter.ExecutionRuntimeConfig(b.provider).GetBaseRPM() <= 0 || b.bindings.Sessions.IncrementRPM == nil {
		return
	}
	// RPM is a post-serve soft observation for eligible Anthropic
	// credentials. A failed increment is logged after completion and does
	// not reopen provider execution.
	if err := b.bindings.Sessions.IncrementRPM(b.Context(), b.provider.Record.ID); err != nil {
		b.reqLog.Warn("gateway.rpm_increment_failed", zap.Int64("provider_id", b.provider.Record.ID), zap.Error(err))
	}
}
