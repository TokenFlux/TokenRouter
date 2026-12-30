package ws

import (
	"context"
	"errors"

	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"
	"github.com/TokenFlux/TokenRouter/internal/gateway/modeltrace"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	wire "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// entry_recovery.go retains the current turn's replay payload and selection
// constraints independently of transport-specific forwarding and leases.
type entryRoute struct {
	selectionCtx                 context.Context
	mapping                      routing.GroupMappingResult
	model, previous, sessionHash string
	canMove, requiresResponses   bool
	body                         []byte
	recovery                     *failover.FailoverState[*failover.UpstreamFailoverError]
}

func (s *entrySession) serve(ctx context.Context, route *entryRoute) {
	for {
		if ctx.Err() != nil {
			return
		}
		s.log.Debug("openai.websocket_provider_selecting", zap.Int("excluded_provider_count", len(route.recovery.FailedProviderIDs)))
		// Selection and forwarding belong to the same logical turn. Reuse its
		// attribute session before inspecting candidates, including after provider failover.
		attemptRecords := s.records.attempt()
		selectionCtx := attemptRecords.context(route.selectionCtx, 1)
		selectionCtx = gatewayimage.WithResponsesImageSelection(selectionCtx, route.body, s.input.Codex)
		selection, scheduleDecision, err := s.ports.Select(selectionCtx, route.previous, route.sessionHash, route.model, route.recovery.FailedProviderIDs, route.requiresResponses, route.canMove, s.input.Platform)
		if err != nil {
			s.log.Warn("openai.websocket_provider_select_failed",
				zap.Error(s.ports.SelectionLogError(err, s.input.Platform)),
				zap.Int("excluded_provider_count", len(route.recovery.FailedProviderIDs)),
			)
			if local := EntryModelAttributeClose(err); local.Present {
				s.ports.PolicyDenied()
				s.ports.Close(local.Status, local.Reason)
				return
			}
		}
		if err != nil || selection == nil || selection.Provider == nil {
			if route.recovery.LastFailoverErr != nil {
				s.ports.CloseFailover(route.recovery.LastFailoverErr)
			} else {
				s.ports.Close(1013, "no available provider")
			}
			return
		}

		provider := selection.Provider
		providerLimit, ok := s.holdSelection(ctx, selection)
		if !ok {
			return
		}
		// Affinity persistence is advisory for future requests: record its failure
		// while continuing the already admitted selection and its acquired provider
		// slot.
		if err := s.ports.BindSticky(ctx, route.sessionHash, provider.ID); err != nil {
			s.log.Warn("openai.websocket_bind_sticky_session_failed", zap.Int64("provider_id", provider.ID), zap.Error(err))
		}

		err = selection.Target.Credential(ctx)
		if err != nil {
			s.log.Warn("openai.websocket_get_access_token_failed", zap.Int64("provider_id", provider.ID), zap.Error(err))
			if ctx.Err() != nil {
				return
			}
			if failoverErr, ok := errors.AsType[*failover.UpstreamFailoverError](err); ok && failoverErr != nil {
				if s.replaceProvider(ctx, route, selection, failoverErr) {
					continue
				}
				return
			}
			s.ports.Close(1011, "failed to get access token")
			return
		}
		if err := selection.Target.EnforceClient(ctx, s.first); err != nil {
			s.log.Warn("openai.websocket_client_policy_rejected", zap.Int64("provider_id", provider.ID), zap.Error(err))
			s.ports.Close(1008, "client is not allowed")
			return
		}

		s.log.Debug("openai.websocket_provider_selected",
			zap.Int64("provider_id", provider.ID),
			zap.String("provider_name", provider.Name),
			zap.String("schedule_layer", scheduleDecision.Layer),
			zap.Int("candidate_count", scheduleDecision.CandidateCount),
		)

		// Prepare an attempt-owned continuation payload while leaving client-model
		// mapping to frame normalization, so the next provider can apply its own
		// route and identity policies.
		wsFirstMessage := append([]byte(nil), route.body...)
		// A continuation without a matching sticky hit can belong to another target.
		// Strip its anchor when tool context permits moving the first request, so
		// the selected provider receives a request it can execute independently.
		if route.previous != "" && !scheduleDecision.StickyPreviousHit && route.canMove {
			wsFirstMessage = wire.RemovePreviousResponseIDFromBody(wsFirstMessage)
			s.log.Debug("openai.websocket_previous_response_id_stripped_cross_group",
				zap.Int64("provider_id", provider.ID),
				zap.String("schedule_layer", scheduleDecision.Layer),
			)
		}

		if preemptCtx, cleanupPreempt, armed := selection.Target.BeginPreemption(ctx, wsFirstMessage); armed {
			ctx = preemptCtx
			defer cleanupPreempt()
		}

		attempt := &entryAttempt{
			session: s, ctx: ctx, selection: selection, providerLimit: providerLimit,
			records: attemptRecords, mapping: route.mapping,
			fallback: append([]byte(nil), s.first...),
		}
		err = selection.Target.Run(attempt.providerContext(), wsFirstMessage, attempt.hooks())
		if err == nil {
			s.log.Info("openai.websocket_ingress_closed", zap.Int64("provider_id", provider.ID))
			return
		}
		if IsSessionPreemptedError(err) {
			return
		}
		failure, _ := errors.AsType[*failover.UpstreamFailoverError](err)
		if failure == nil {
			s.closeAttempt(ctx, route, selection, err)
			return
		}
		if !s.prepareRetry(route, provider.ID, failure, err) || !s.replaceProvider(ctx, route, selection, failure) {
			return
		}
	}
}

// Provider replacement releases its slot before another selection but
// preserves the logical request's Key reservation; shared FailoverState
// enforces cancellation, Retry-After windows, and the switch budget.
func (s *entrySession) replaceProvider(ctx context.Context, route *entryRoute, selection *EntrySelection, failoverErr *failover.UpstreamFailoverError) bool {
	provider := selection.Provider
	if ctx.Err() != nil {
		return false
	}
	if failover.IsProviderFault(failoverErr, failoverErr.StatusCode) {
		selection.Target.Report(selection.Target.MappedModel(route.selectionCtx, route.mapping.MappedModel), false, nil)
	}
	s.leases.releaseProvider()
	decision := route.recovery.Recover(ctx, nil, failover.Recovery{ProviderID: provider.ID}, failoverErr)
	if decision.Action != failover.SwitchProvider {
		if ctx.Err() == nil {
			s.ports.CloseFailover(failoverErr)
		}
		return false
	}
	selection.Target.Switched()
	s.log.Warn("openai.websocket_upstream_failover_switching",
		zap.Int64("provider_id", provider.ID),
		zap.Int("upstream_status", failoverErr.StatusCode),
		zap.Int("switch_count", route.recovery.SwitchCount),
		zap.Int("max_switches", route.recovery.MaxSwitches),
	)
	if ctx.Err() != nil {
		return false
	}
	return s.ensureUser(ctx, "openai.websocket_user_slot_reacquire_failed")
}

// prepareRetry reloads the current logical turn before selecting a replacement.
// A later request must never fall back to replaying the initial frame.
func (s *entrySession) prepareRetry(route *entryRoute, providerID int64, failoverErr *failover.UpstreamFailoverError, err error) bool {
	retryPayload, retryCurrentTurn := CurrentTurnRetryPayload(err)
	nextAttemptMessage, retrySafe := EntryNextAttemptMessage(route.body, retryPayload, retryCurrentTurn)
	if !retrySafe {
		s.ports.CloseFailover(failoverErr)
		return false
	}
	route.body = nextAttemptMessage
	if !retryCurrentTurn {
		return true
	}
	// A later turn can introduce video or change reasoning. Rebuild
	// requirements from the replay body before selecting its replacement.
	retryFeatures, inspectErr := s.chain.Inspect(route.body)
	if inspectErr != nil {
		s.ports.Close(1008, inspectErr.Error())
		return false
	}
	// The replacement starts at the first-frame boundary.
	// Restore additional Key model redirects from the client envelope.
	route.body, err = modeltrace.RewriteAPIKeyAdditionalModels(route.body, s.input.Key.ModelMapping)
	if err != nil {
		s.ports.Close(1008, "invalid websocket tool model")
		return false
	}
	retryCtx := requeststate.WithResponsesFeatures(route.selectionCtx, retryFeatures)
	retryCtx, route.model, err = s.ports.Redirect(retryCtx, payloadString(route.body, "model"))
	if err != nil {
		s.ports.Close(1008, err.Error())
		return false
	}
	var policyErr error
	route.selectionCtx, route.mapping, policyErr = planWebSocketTurn(retryCtx, s.ports, route.model, route.body, s.effortPolicy)
	if policyErr != nil {
		s.ports.PolicyDenied()
		s.ports.Close(1008, policyErr.Error())
		return false
	}
	route.previous = ""
	s.log.Warn("openai.websocket_current_turn_failover_retry",
		zap.Int64("provider_id", providerID),
		zap.Int("upstream_status", failoverErr.StatusCode),
		zap.Int("retry_payload_bytes", len(retryPayload)),
	)

	return true
}

func (s *entrySession) closeAttempt(ctx context.Context, route *entryRoute, selection *EntrySelection, err error) {
	provider := selection.Provider
	if errors.Is(context.Cause(ctx), scheduler.ErrOpenAIWSIngressLeaseLost) {
		s.log.Warn("openai.websocket_ingress_lease_lost",
			zap.Int64("provider_id", provider.ID),
			zap.Error(err),
		)
		s.ports.Close(1013, "websocket ingress capacity lease lost; please reconnect")
		return
	}

	if local := EntryModelAttributeClose(err); local.Present {
		s.ports.PolicyDenied()
		s.ports.Close(local.Status, local.Reason)
		return
	}
	closeErr := s.ports.CloseInfo(err)
	hasClientCloseErr := closeErr.Present
	if _, limited := errors.AsType[*routing.ReasoningEffortOverLimitError](err); limited {
		s.ports.PolicyDenied()
	}

	if closeErr.ClientEnded {
		closedFields := []zap.Field{zap.Int64("provider_id", provider.ID)}
		if hasClientCloseErr {
			closedFields = append(closedFields, zap.String("reason", closeErr.Reason))
		} else {
			closedFields = append(closedFields, zap.Error(err))
		}
		s.log.Info("openai.websocket_ingress_closed_normally", closedFields...)
		// A clean untyped client exit has no gateway-selected close instruction;
		// send normal 1000 so it does not receive the proxy-failure status used by
		// the tail below.
		if hasClientCloseErr {
			s.ports.Close(closeErr.Status, closeErr.Reason)
		} else {
			s.ports.Close(1000, "")
		}
		return
	}

	if closeErr.ProviderFault {
		selection.Target.Report(selection.Target.MappedModel(route.selectionCtx, route.mapping.MappedModel), false, nil)
	}
	selection.Target.LogFailure(err)
	if hasClientCloseErr {
		s.ports.Close(closeErr.Status, closeErr.Reason)
		return
	}
	s.ports.Close(1011, "upstream websocket proxy failed")
}
