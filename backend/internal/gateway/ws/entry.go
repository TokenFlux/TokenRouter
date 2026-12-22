package ws

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"
	"github.com/TokenFlux/TokenRouter/internal/gateway/modeltrace"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry/timing"
	"github.com/TokenFlux/TokenRouter/internal/moderation"
	"github.com/TokenFlux/TokenRouter/internal/pkg/requestcontext"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	wire "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// entry.go orchestrates admission, provider attempts, and completion for
// upgraded Responses WebSocket connections. User and provider slots are
// released between turns, while the Key request reservation stays held across a
// classified retry of the same logical request and is released after that
// request finishes.
//
// RunEntry performs first-frame prompt, model, moderation, funding, session
// isolation, and continuation ownership checks before selecting a provider.
// Execution hooks reacquire later-turn resources, reauthenticate after user
// admission, validate external continuation references while admitting
// response IDs completed on the current connection, preserve risk evidence by
// turn, and capture completion before background submission. A lost Key lease
// triggers an internal session abort that also reaches HTTP bridge work
// detached from ordinary client cancellation. Provider replacement retains
// request-record identity and requires a safe current-turn payload after a
// later failure; local policy and preemption exits keep their distinct close
// and health-reporting behavior.

// RunEntry performs upgraded connection admission, provider attempts, and
// per-turn completion through the supplied bindings. Callers supply a nonnil
// context, complete EntryKey, subject, and initialized ports after
// authenticating and reading the first client frame.
//
// Initial checks precede provider execution. The first turn owns user, Key, and
// provider reservations, and verifies same-group response ownership for any
// supplied previous_response_id; later turns reauthenticate after user
// acquisition, reacquire their own slots, and verify ownership when a supplied
// previous_response_id was not produced on this connection. Classified provider
// retries retain the Key reservation and logical child request identity,
// release the old provider slot, and obey switch and OAuth-429 budgets.
// AfterTurn records completed connection response IDs, releases resources, and
// captures accounting or risk outcomes, skipping normal submission for local
// warmup. Later-turn failover requires a self-contained retry payload so
// replacement cannot repeat the initial request.
func RunEntry(ctx context.Context, p EntryPorts, in EntryInput, client ClientSocket, firstMessage []byte) {
	// A lost Key turn lease signals the separate session abort, reaching HTTP
	// bridge work that detached itself from ordinary client cancellation.
	ctx, abortSession := requestcontext.WithAbort(ctx)
	defer abortSession()
	requestRecords := newEntryRequestRecords(ctx)
	defer requestRecords.close()
	apiKey, subject, reqLog := in.Key, in.Subject, p.Logger()
	clientLifecycleCtx, firstTurnStartedAt := in.ClientLifecycleContext, in.FirstTurnStartedAt
	var err error
	if err = wirejson.ValidateRequestObject(firstMessage); err != nil {
		p.Close(1008, "invalid JSON payload")
		return
	}
	// Apply user replacements before model parsing and moderation, then rewrite
	// additional tool models with Key rules so session hashing sees the same
	// accepted first request.
	firstMessage = p.Prompt(ctx, firstMessage)
	// Normalize Codex standalone missing-call-ID outputs before model rewriting
	// and continuation coverage inspection so valid client sessions are not
	// treated as unlinked tool history.
	if normalizedFirst, normRes := requeststate.NormalizeCodexBootstrapsForClient(firstMessage, in.Codex); normRes.Changed() {
		firstMessage = normalizedFirst
		if normRes.AutomationChanged {
			reqLog.Info("openai.codex_automation_bootstrap_normalized", EntryString("normalization", "call_output_to_user_message"))
		}
		if normRes.DelegationChanged {
			reqLog.Info("openai.codex_delegation_bootstrap_normalized", EntryString("normalization", "call_output_to_user_message"))
		}
		if normRes.StandaloneChanged {
			reqLog.Info("openai.codex_standalone_output_normalized",
				EntryInt("rewritten_count", normRes.RewrittenCount),
				EntryInt("dropped_count", normRes.DroppedCount),
				EntryString("item_labels", strings.Join(normRes.ItemLabels, ",")),
			)
		}
	}
	firstMessage, err = modeltrace.RewriteAPIKeyAdditionalModels(firstMessage, apiKey.ModelMapping)
	if err != nil {
		p.Close(1008, "invalid websocket tool model")
		return
	}

	reqModel := strings.TrimSpace(gjson.GetBytes(firstMessage, "model").String())
	if reqModel == "" {
		p.Close(1008, "model is required in first response.create payload")
		return
	}
	chain := NewResponseChain(in.Codex)
	features, featureErr := chain.Inspect(firstMessage)
	if featureErr != nil {
		p.Close(1008, featureErr.Error())
		return
	}
	if features.Persistent && !apiKey.Group.AllowsOpenAIPersistent() {
		p.PolicyDenied()
		p.Close(1008, PersistentReasoningDisabledReason)
		return
	}
	ctx = requeststate.WithResponsesFeatures(ctx, features)
	clientReqModel := reqModel
	telemetry.UpdateRequest(requestRecords.next, func(record *telemetry.RequestRecord) { record.Model = clientReqModel })
	ctx, reqModel = p.Redirect(ctx, clientReqModel)
	p.BindContext(ctx)
	previousResponseID := strings.TrimSpace(gjson.GetBytes(firstMessage, "previous_response_id").String())
	previousResponseIDKind := p.ClassifyPrevious(previousResponseID)
	if previousResponseID != "" && previousResponseIDKind == "message_id" {
		p.Close(1008, "previous_response_id must be a response.id (resp_*), not a message id")
		return
	}
	// Continuation can move between providers only when each supplied tool output
	// has its call context; otherwise that output still needs the prior upstream
	// chain.
	firstMessageToolCoverage := wire.AnalyzeToolCallOutputContextCoverageBytes(firstMessage)
	previousResponseCanMove := !firstMessageToolCoverage.HasFunctionCallOutput || firstMessageToolCoverage.ContextCoversAllCallIDs
	reqLog = reqLog.With(
		EntryBool("ws_ingress", true),
		EntryString("model", clientReqModel),
		EntryBool("has_previous_response_id", previousResponseID != ""),
		EntryString("previous_response_id_kind", previousResponseIDKind),
	)
	p.SetLogger(reqLog)
	p.ObserveFirst(clientReqModel)
	firstCyber := p.CaptureCyber(firstMessage)
	// Client-frame and upstream-event callbacks can run concurrently. Keep each
	// turn's excerpt and moderation input under one lock so warning capture reads
	// its selected turn's stored evidence.
	cyberPromptExcerptByTurn := map[int]string{}
	cyberSnapshotByTurn := map[int]moderation.ContentModerationInput{}
	var cyberPromptExcerptMu sync.RWMutex
	setCyberPromptExcerpt := func(turn int, promptExcerpt string, snapshot moderation.ContentModerationInput) {
		if turn <= 0 {
			return
		}
		cyberPromptExcerptMu.Lock()
		cyberPromptExcerptByTurn[turn] = strings.TrimSpace(promptExcerpt)
		cyberSnapshotByTurn[turn] = snapshot
		cyberPromptExcerptMu.Unlock()
	}
	getCyberSnapshot := func(turn int) moderation.ContentModerationInput {
		cyberPromptExcerptMu.RLock()
		defer cyberPromptExcerptMu.RUnlock()
		return cyberSnapshotByTurn[turn]
	}
	getCyberPromptExcerpt := func(turn int) string {
		cyberPromptExcerptMu.RLock()
		defer cyberPromptExcerptMu.RUnlock()
		return cyberPromptExcerptByTurn[turn]
	}
	clearCyberPromptExcerpt := func(turn int) {
		cyberPromptExcerptMu.Lock()
		delete(cyberPromptExcerptByTurn, turn)
		delete(cyberSnapshotByTurn, turn)
		cyberPromptExcerptMu.Unlock()
	}
	setCyberPromptExcerpt(1, firstCyber.Excerpt, firstCyber.Input)

	if decision := p.Moderate(ctx, reqModel, firstMessage); decision != nil && decision.Blocked {
		p.ModerationError(ctx, decision)
		p.Close(1008, decision.Message)
		return
	}
	// Check explicit and derived session blocks before provider admission, so a
	// previously blocked conversation ends before reserving upstream resources.
	if cyberBlockKey := p.BlockedSession(ctx, firstMessage); cyberBlockKey != "" {
		p.BlockedError(ctx)
		p.Close(1008, p.BlockedMessage())
		p.BlockedOps(reqModel, cyberBlockKey)
		return
	}

	// Preview the same group-scoped policy used by frame normalization.
	// Keep the original bytes for usage capture and provider retries.
	var effortPolicy routing.ReasoningEffortPolicy
	if apiKey.Group != nil {
		effortPolicy = apiKey.Group.EffortPolicy
	}
	ctx, groupMappingWS, policyErr := planWebSocketTurn(ctx, p, reqModel, firstMessage, effortPolicy)
	if policyErr != nil {
		p.PolicyDenied()
		p.Close(1008, policyErr.Error())
		return
	}
	mappedFirstMessage, routingModelWS, _ := p.ImageIntent(reqModel, firstMessage, groupMappingWS)
	imageIntent := p.ExplicitImage(routingModelWS, mappedFirstMessage)
	initialSchedulingCtx := ctx
	if imageIntent {
		// Attach the image admission scope before provider selection, so explicit
		// first-turn image intent participates in model-level rate-limit eligibility
		// for that selection.
		initialSchedulingCtx = p.ImageContext(initialSchedulingCtx)
	}
	if imageIntent && !p.ImagesAllowed() {
		p.FeatureDenied()
		p.Close(1008, p.ImageDeniedMessage())
		return
	}

	var currentUserRelease func()
	var currentProviderRelease func()
	releaseProviderSlot := func() {
		if currentProviderRelease != nil {
			currentProviderRelease()
			currentProviderRelease = nil
		}
	}
	releaseTurnSlots := func() {
		releaseProviderSlot()
		if currentUserRelease != nil {
			currentUserRelease()
			currentUserRelease = nil
		}
	}
	// Register provider-then-user cleanup before admission begins, so every later
	// return releases acquired turn resources even when no execution callback
	// reports completion.
	defer releaseTurnSlots()

	userReleaseFunc, userAcquired, err := p.AcquireUser(ctx)
	if err != nil {
		reqLog.Warn("openai.websocket_user_slot_acquire_failed", EntryError(err))
		p.Close(1011, "failed to acquire user concurrency slot")
		return
	}
	if !userAcquired {
		p.Close(1013, "too many concurrent requests, please retry later")
		return
	}
	currentUserRelease = p.WrapRelease(ctx, userReleaseFunc)
	ensureUserSlotHeld := func() bool {
		if currentUserRelease != nil {
			return true
		}
		userReleaseFunc, userAcquired, err := p.AcquireUser(ctx)
		if err != nil {
			reqLog.Warn("openai.websocket_user_slot_reacquire_failed", EntryError(err))
			p.Close(1011, "failed to acquire user concurrency slot")
			return false
		}
		if !userAcquired {
			p.Close(1013, "too many concurrent requests, please retry later")
			return false
		}
		currentUserRelease = p.WrapRelease(ctx, userReleaseFunc)
		return true
	}

	p.LoadSubscription()
	requestPlatform := p.Platform()
	if err := p.Eligibility(ctx); err != nil {
		reqLog.Info("openai.websocket_billing_eligibility_check_failed", EntryError(err))
		p.Close(1008, "billing check failed")
		return
	}

	// Serialize Key reservation updates across turn callbacks, releasing the slot
	// while idle but retaining it through provider retries of the same logical
	// turn.
	var keyMu sync.Mutex
	var keyRelease func()
	acquireKey := func() error {
		keyMu.Lock()
		defer keyMu.Unlock()
		if keyRelease != nil {
			return nil
		}
		admitted, release, err := p.AcquireKey(ctx)
		if err != nil {
			return err
		}
		// Connect this Key lease's internal abort to session abort, so lost admission
		// also ends detached bridge work instead of leaving its generation running.
		stop := requestcontext.AfterAbort(admitted, abortSession)
		keyRelease = func() {
			// Stop a pending lease-abort callback before normal release signals that
			// lease; an already-started abort still represents the competing loss path.
			stop()
			release()
		}
		return nil
	}
	releaseKey := func() {
		// Remove the callback under the Key mutex and invoke it after unlocking,
		// allowing later admission or abort handling to inspect reservation state
		// without recursive locking.
		keyMu.Lock()
		release := keyRelease
		keyRelease = nil
		keyMu.Unlock()
		if release != nil {
			release()
		}
	}
	defer releaseKey()
	if err := acquireKey(); err != nil {
		closed := p.CloseInfo(err)
		p.Close(closed.Status, closed.Reason)
		return
	}

	sessionHash := p.SessionHash(
		firstMessage,
		EntryFallbackSeed(subject.UserID, apiKey.ID, apiKey.GroupID),
	)
	var cyberBlockedThisConn atomic.Bool
	explicitSessionHash := p.ExplicitHash(firstMessage)
	if explicitSessionHash != "" {
		if err := p.Isolate(ctx, "openai", explicitSessionHash); err != nil {
			p.IsolationError(ctx, err)
			p.Close(1008, p.IsolationReason(err))
			return
		}
	}
	if previousResponseID != "" {
		previousResponseHash := scheduler.DeriveSessionHash(previousResponseID)
		if err := p.Isolate(ctx, "openai_previous_response", previousResponseHash); err != nil {
			p.IsolationError(ctx, err)
			p.Close(1008, p.IsolationReason(err))
			return
		}
		owned, ownershipErr := p.ValidateOwner(ctx, previousResponseID)
		if ownershipErr != nil {
			reqLog.Warn("openai.websocket_previous_response_owner_lookup_failed", EntryError(ownershipErr))
		}
		if !owned {
			reqLog.Warn("openai.websocket_request_validation_failed", EntryString("reason", "previous_response_owner_mismatch"))
			p.Close(1008, "previous_response_id is not available for this user")
			return
		}
	}
	ctx = p.Guardian(ctx, firstMessage, reqModel)
	failoverState := failover.NewFailoverState[*EntryFailure](max(in.MaxProviderSwitches, 0))
	wsAttemptMessage := append([]byte(nil), firstMessage...)
	selectionModel := reqModel
	// Provider replacement releases its slot before another selection but
	// preserves the logical request's Key reservation; shared FailoverState
	// enforces cancellation, Retry-After windows, and the switch budget.
	handleWSFailover := func(selection *EntrySelection, provider *EntryProvider, failoverErr *EntryFailure) bool {
		if ctx.Err() != nil {
			return false
		}
		if failoverErr.ReportScheduleFailure {
			selection.Target.Report(selection.Target.MappedModel(initialSchedulingCtx, groupMappingWS.MappedModel), false, nil)
		}
		releaseProviderSlot()
		decision := failoverState.Recover(ctx, nil, failover.Recovery{ProviderID: provider.ID}, failoverErr)
		if decision.Action != failover.SwitchProvider {
			if ctx.Err() == nil {
				p.CloseFailover(failoverErr)
			}
			return false
		}
		selection.Target.Switched()
		reqLog.Warn("openai.websocket_upstream_failover_switching",
			EntryInt64("provider_id", provider.ID),
			EntryInt("upstream_status", failoverErr.StatusCode),
			EntryInt("switch_count", failoverState.SwitchCount),
			EntryInt("max_switches", failoverState.MaxSwitches),
		)
		if ctx.Err() != nil {
			return false
		}
		return ensureUserSlotHeld()
	}

	// Explicit image intent in the OpenAI platform requires Responses capability.
	// Group-model detection keeps passive tool namespaces on ordinary text
	// eligibility rather than treating every namespace as image generation.
	requiredCapability := imageIntent && requestPlatform == "openai"

	for {
		if ctx.Err() != nil {
			return
		}
		reqLog.Debug("openai.websocket_provider_selecting", EntryInt("excluded_provider_count", len(failoverState.FailedProviderIDs)))
		// Selection and forwarding belong to the same logical turn. Reuse its
		// attribute session before inspecting candidates, including after provider failover.
		attemptRecords := requestRecords.attempt()
		selectionCtx := attemptRecords.context(initialSchedulingCtx, 1)
		selectionCtx = gatewayimage.WithResponsesImageSelection(selectionCtx, wsAttemptMessage, in.Codex)
		selection, scheduleDecision, err := p.Select(selectionCtx, previousResponseID, sessionHash, selectionModel, failoverState.FailedProviderIDs, requiredCapability, previousResponseCanMove, requestPlatform)
		if err != nil {
			reqLog.Warn("openai.websocket_provider_select_failed",
				EntryError(p.SelectionLogError(err, requestPlatform)),
				EntryInt("excluded_provider_count", len(failoverState.FailedProviderIDs)),
			)
			if local := EntryModelAttributeClose(err); local.Present {
				p.PolicyDenied()
				p.Close(local.Status, local.Reason)
				return
			}
			if failoverState.LastFailoverErr != nil {
				p.CloseFailover(failoverState.LastFailoverErr)
			} else {
				p.Close(1013, "no available provider")
			}
			return
		}
		if selection == nil || selection.Provider == nil {
			if failoverState.LastFailoverErr != nil {
				p.CloseFailover(failoverState.LastFailoverErr)
			} else {
				p.Close(1013, "no available provider")
			}
			return
		}

		provider := selection.Provider
		providerMaxConcurrency := provider.Concurrency
		if selection.WaitPlan != nil && selection.WaitPlan.MaxConcurrency > 0 {
			providerMaxConcurrency = selection.WaitPlan.MaxConcurrency
		}
		providerReleaseFunc := selection.ReleaseFunc
		if !selection.Acquired {
			if selection.WaitPlan == nil {
				p.Close(1013, "provider is busy, please retry later")
				return
			}
			fastReleaseFunc, fastAcquired, err := p.AcquireProvider(
				ctx,
				provider.ID,
				selection.WaitPlan.MaxConcurrency,
			)
			if err != nil {
				reqLog.Warn("openai.websocket_provider_slot_acquire_failed", EntryInt64("provider_id", provider.ID), EntryError(err))
				p.Close(1011, "failed to acquire provider concurrency slot")
				return
			}
			if !fastAcquired {
				p.Close(1013, "provider is busy, please retry later")
				return
			}
			providerReleaseFunc = fastReleaseFunc
		}
		currentProviderRelease = p.WrapRelease(ctx, providerReleaseFunc)
		// Affinity persistence is advisory for future requests: record its failure
		// while continuing the already admitted selection and its acquired provider
		// slot.
		if err := p.BindSticky(ctx, sessionHash, provider.ID); err != nil {
			reqLog.Warn("openai.websocket_bind_sticky_session_failed", EntryInt64("provider_id", provider.ID), EntryError(err))
		}

		err = selection.Target.Credential(ctx)
		if err != nil {
			reqLog.Warn("openai.websocket_get_access_token_failed", EntryInt64("provider_id", provider.ID), EntryError(err))
			if ctx.Err() != nil {
				return
			}
			if failoverErr, ok := p.Failover(err); ok {
				if handleWSFailover(selection, provider, failoverErr) {
					continue
				}
				return
			}
			p.Close(1011, "failed to get access token")
			return
		}
		if err := selection.Target.EnforceClient(ctx, firstMessage); err != nil {
			reqLog.Warn("openai.websocket_client_policy_rejected", EntryInt64("provider_id", provider.ID), EntryError(err))
			p.Close(1008, "client is not allowed")
			return
		}

		reqLog.Debug("openai.websocket_provider_selected",
			EntryInt64("provider_id", provider.ID),
			EntryString("provider_name", provider.Name),
			EntryString("schedule_layer", scheduleDecision.Layer),
			EntryInt("candidate_count", scheduleDecision.CandidateCount),
		)

		// Retain first-request bytes for completion when a turn capture omits its
		// body. The executor resolves each client model through group and provider
		// mapping separately.
		wsFirstMessageForUsageFallback := append([]byte(nil), firstMessage...)
		// Initialize policy from the authenticated Key and publish refreshed usable
		// values per turn; cache-read failure retains the last accepted value in this
		// provider attempt.
		var currentFastModePolicy atomic.Value
		currentFastModePolicy.Store(apiKey.FastModePolicy)
		// Bind diagnostic selection to this provider while retaining the current
		// execution cancellation context used by the existing turn callbacks.
		contextForAttempt := func() context.Context {
			return telemetry.WithRequestProvider(ctx, provider.ID, provider.RequestIDHeader)
		}
		hooks := &EntryHooks{
			Chain:                  chain,
			ContextForTurn:         func(turn int) context.Context { return attemptRecords.context(contextForAttempt(), turn) },
			TurnStarted:            func(turn int, _ time.Time) { _ = attemptRecords.context(contextForAttempt(), turn) },
			ClientLifecycleContext: clientLifecycleCtx,
			InitialRequestModel:    clientReqModel,
			InitialTurnStartedAt:   firstTurnStartedAt,
			EffortPolicy:           effortPolicy,
			EffortModel: func(model string) string {
				if model == "" || model == clientReqModel {
					return groupMappingWS.MappedModel
				}
				turnCtx, redirected := p.Redirect(ctx, model)
				_, mapping := p.Plan(turnCtx, redirected)
				return mapping.MappedModel
			},
			ResolveFastModePolicy: func(_ int) string {
				fallback, _ := currentFastModePolicy.Load().(string)
				if !apiKey.RefreshFastPolicy {
					return fallback
				}
				policy, ok := p.RefreshFast(ctx)
				// An unsuccessful refresh supplies no usable policy, so keep this attempt's
				// last accepted value for its per-frame Fast decision.
				if !ok {
					return fallback
				}

				currentFastModePolicy.Store(policy)
				return policy
			},
			ResolveRoutingModel: func(turn int, requestedModel string, payload []byte) (string, error) {
				requestedModel = strings.TrimSpace(requestedModel)
				if requestedModel == "" {
					requestedModel = clientReqModel
				}
				turnFeatures, err := chain.Inspect(payload)
				if err != nil {
					return "", p.CloseError(1008, err.Error(), err)
				}
				attemptRecords.setFeatures(turn, turnFeatures)
				turnCtx, redirectedModel := p.Redirect(attemptRecords.context(ctx, turn), requestedModel)
				turnCtx = requeststate.WithRoutingReasoningEffort(turnCtx, chain.RoutingEffort(payload, in.Codex))
				// Build this turn's route plan after Key redirection, so image intent and
				// selected-provider eligibility use the current group model while the
				// client identifier remains separate.
				turnCtx, turnMapping := p.Plan(turnCtx, redirectedModel)
				mappedPayload, turnRoutingModel, _ := p.ImageIntent(redirectedModel, payload, turnMapping)
				turnImageIntent := p.ExplicitImage(turnRoutingModel, mappedPayload)
				turnCtx = gatewayimage.WithResponsesImageSelection(turnCtx, mappedPayload, in.Codex)

				if turnImageIntent && !p.ImagesAllowed() {
					p.FeatureDenied()
					return "", p.CloseError(
						1008,
						p.ImageDeniedMessage(),
						nil,
					)
				}
				if turnImageIntent {
					// Attach this turn's explicit image scope before rechecking the already
					// selected provider, so model-level image admission follows its current
					// payload intent.
					turnCtx = p.ImageContext(turnCtx)
				}
				turnCapability := turnImageIntent && requestPlatform == "openai"
				routingModel, resolveErr := selection.Target.ResolveRouting(turnCtx, redirectedModel, turnCapability, mappedPayload)
				if resolveErr != nil {
					return "", p.CloseError(1008, EntryLocalRoutingErrorReason(redirectedModel, resolveErr), EntryLocalRoutingCause(resolveErr))
				}
				return routingModel, nil
			},
			BeforeRequest: func(turn int, payload []byte, originalModel, _ string) ([]byte, error) {
				turnContext := attemptRecords.context(contextForAttempt(), turn)
				telemetry.UpdateRequest(turnContext, func(record *telemetry.RequestRecord) { record.Model = originalModel })
				if turn == 1 {
					return payload, nil
				}
				if err := wirejson.ValidateRequestObject(payload); err != nil {
					return payload, p.CloseError(1008, "invalid websocket request payload", err)
				}
				turnFeatures, err := chain.Inspect(payload)
				if err != nil {
					return payload, p.CloseError(1008, err.Error(), err)
				}
				if turnFeatures.Persistent && !apiKey.Group.AllowsOpenAIPersistent() {
					p.PolicyDenied()
					return payload, p.CloseError(1008, PersistentReasoningDisabledReason, ErrPersistentReasoningDisabled)
				}
				attemptRecords.setFeatures(turn, turnFeatures)
				rewrittenPayload, rewriteErr := modeltrace.RewriteAPIKeyAdditionalModels(payload, apiKey.ModelMapping)
				if rewriteErr != nil {
					return payload, p.CloseError(1008, "invalid websocket tool model", rewriteErr)
				}
				payload = rewrittenPayload
				payloadPreviousResponseID := strings.TrimSpace(gjson.GetBytes(payload, "previous_response_id").String())
				model := strings.TrimSpace(originalModel)
				if model == "" {
					model = strings.TrimSpace(gjson.GetBytes(payload, "model").String())
				}
				if model == "" {
					model = clientReqModel
				}
				_, model = p.Redirect(ctx, model)
				snapshot := p.CaptureCyber(payload)
				setCyberPromptExcerpt(turn, snapshot.Excerpt, snapshot.Input)
				if decision := p.Moderate(ctx, model, payload); decision != nil && decision.Blocked {
					p.ModerationError(ctx, decision)
					return payload, p.CloseError(1008, decision.Message, nil)
				}
				if payloadPreviousResponseID != "" {
					if p.ClassifyPrevious(payloadPreviousResponseID) == "message_id" {
						return payload, p.CloseError(1008, "previous_response_id must be a response.id (resp_*), not a message id", nil)
					}
					previousResponseHash := scheduler.DeriveSessionHash(payloadPreviousResponseID)
					if err := p.Isolate(ctx, "openai_previous_response", previousResponseHash); err != nil {
						p.IsolationError(ctx, err)
						return payload, p.CloseError(1008, p.IsolationReason(err), err)
					}
					// Responses produced earlier on this socket already belong to its
					// authenticated user; check shared group ownership for any external ID.
					if !chain.Owns(payloadPreviousResponseID) {
						owned, ownershipErr := p.ValidateOwner(ctx, payloadPreviousResponseID)
						if ownershipErr != nil {
							reqLog.Warn("openai.websocket_previous_response_owner_lookup_failed", EntryError(ownershipErr))
						}
						if !owned {
							reqLog.Warn("openai.websocket_request_validation_failed", EntryString("reason", "previous_response_owner_mismatch"))
							return payload, p.CloseError(1008, "previous_response_id is not available for this user", nil)
						}
					}
				}
				if explicitHash := p.ExplicitHash(payload); explicitHash != "" {
					if err := p.Isolate(ctx, "openai", explicitHash); err != nil {
						p.IsolationError(ctx, err)
						return payload, p.CloseError(1008, p.IsolationReason(err), err)
					}
				}
				return payload, nil
			},
			BeforeTurn: func(turn int) error {
				_ = attemptRecords.context(contextForAttempt(), turn)
				if cyberBlockedThisConn.Load() {
					return p.CloseError(1008, p.BlockedMessage(), nil)
				}
				if turn == 1 {
					return nil
				}
				// Clear provider and user ownership before reacquiring later-turn slots, so
				// replacing stored callbacks cannot abandon an earlier reservation during
				// this admission sequence.
				releaseTurnSlots()
				userReleaseFunc, userAcquired, err := p.AcquireUser(ctx)
				if err != nil {
					return p.CloseError(1011, "failed to acquire user concurrency slot", err)
				}
				if !userAcquired {
					return p.CloseError(1013, "too many concurrent requests, please retry later", nil)
				}
				// After waiting for the user slot, reauthenticate identity, protocol
				// permission, and funding before Key or provider admission; release that
				// user slot if verification fails.
				admissionCtx := attemptRecords.context(contextForAttempt(), turn)
				if err := p.AuthorizeTurn(admissionCtx); err != nil {
					if userReleaseFunc != nil {
						userReleaseFunc()
					}
					if errors.Is(err, ErrPersistentReasoningDisabled) {
						p.PolicyDenied()
						return p.CloseError(1008, PersistentReasoningDisabledReason, err)
					}
					return p.CloseError(1008, "API key or billing eligibility changed; reconnect required", err)
				}
				// Key admission follows successful reauthorization. If later provider
				// acquisition fails, deferred connection cleanup releases this Key
				// reservation while the immediate branch returns the user slot.
				if err := acquireKey(); err != nil {
					if userReleaseFunc != nil {
						userReleaseFunc()
					}
					return err
				}
				providerReleaseFunc, providerAcquired, err := p.AcquireProvider(ctx, provider.ID, providerMaxConcurrency)
				if err != nil {
					if userReleaseFunc != nil {
						userReleaseFunc()
					}
					return p.CloseError(1011, "failed to acquire provider concurrency slot", err)
				}
				if !providerAcquired {
					if userReleaseFunc != nil {
						userReleaseFunc()
					}
					return p.CloseError(1013, "provider is busy, please retry later", nil)
				}
				currentUserRelease = p.WrapRelease(ctx, userReleaseFunc)
				currentProviderRelease = p.WrapRelease(ctx, providerReleaseFunc)
				return nil
			},
			OnUpstreamError: func(turn int, originalModel string, statusCode int, responseBody []byte, warningText string) {
				model := strings.TrimSpace(originalModel)
				if model == "" {
					model = clientReqModel
				}
				selection.Target.Warning(ctx, model, statusCode, responseBody, warningText, EntryCyberSnapshot{Excerpt: getCyberPromptExcerpt(turn), Input: getCyberSnapshot(turn)})
			},
			AfterTurn: func(capture TurnCapture) {
				turn := capture.Turn
				result := capture.Result
				turnErr := capture.Err
				if turnErr == nil && result != nil && entrySucceeded(result) {
					// Local continuation uses the accepted request, never the pending
					// frame. Failed attempts must not change the next turn's selection.
					chain.Record(result.RequestID, capture.RequestBody, result.RequestedReasoningEffort)
				}
				// Record retry classification before releasing the Key reservation: a
				// failed attempt that can select another provider retains the same logical
				// turn identity and allowance.
				turnFailover, requestRetry := p.Failover(turnErr)
				requestRetry = requestRetry && turnFailover != nil && turnFailover.RetryNext
				requestCtx := attemptRecords.finish(contextForAttempt(), capture, provider.ID, provider.Platform, turnErr != nil && requestRetry)
				if turnErr == nil || !requestRetry {
					releaseKey()
					// Release this turn's cost hold on any non-retry exit that does not
					// hand ownership over to asynchronous completion submission below.
					defer func() {
						if handle, ok := requeststate.CostHoldHandleFromContext(requestCtx); ok {
							handle.Release(requestCtx)
						}
					}()
				}
				turnClientModel := strings.TrimSpace(capture.OriginalModel)
				if turnClientModel == "" {
					turnClientModel = clientReqModel
				}
				turnCtx, turnModel := p.Redirect(requestCtx, turnClientModel)
				turnCtx = requeststate.WithRoutingReasoningEffort(turnCtx, chain.RoutingEffort(capture.RequestBody, in.Codex))
				// Resolve completion from this turn's client model and request context, so
				// its group billing source and redirect trace do not borrow another turn's
				// mapped identity.
				turnCtx, turnGroupMapping := p.Plan(turnCtx, turnModel)
				releaseTurnSlots()
				defer p.ClearCyber()
				turnRequestBodyForCyber := capture.RequestBody
				// A capture without request bytes uses the retained first-request body for
				// risk recording, preserving an available payload hash and policy input on
				// that path.
				if len(turnRequestBodyForCyber) == 0 {
					turnRequestBodyForCyber = wsFirstMessageForUsageFallback
				}
				cyberPolicyHandled := selection.Target.RecordMarked(turnCtx, turnModel, turnErr != nil, turnRequestBodyForCyber, turnGroupMapping.ToUsageFields(turnModel, ""), billing.HashUsageRequestPayload(turnRequestBodyForCyber))

				if cyberPolicyHandled {
					cyberBlockedThisConn.Store(true)
				}
				defer clearCyberPromptExcerpt(turn)
				if turnErr != nil {
					if result == nil || result.ImageCount <= 0 {
						return
					}
					if cyberPolicyHandled {
						return
					}
					reqLog.Warn("openai.websocket_partial_error_with_image_result",
						EntryInt64("provider_id", provider.ID),
						EntryInt("image_count", result.ImageCount),
						EntryError(turnErr),
					)
				}
				// A local warmup supplies no billable upstream exchange. After releasing
				// resources and risk state, skip quota refresh, health feedback, and normal
				// usage submission for it.
				if result == nil || result.LocalWarmup {
					return
				}
				// A rejected turn can have diagnostic metadata but no billable
				// receipt. Preserve usage-bearing partials and explicit zero receipts.
				if result.UpstreamTerminalEvent == "response.failed" && result.ImageCount == 0 && result.SearchCount == 0 && result.WebSearchCalls == 0 && result.TokenEvidence().State == protocol.UsageMissing {
					return
				}
				// Select this turn's billing identity before completion capture, allowing
				// the group's requested or mapped source to override the result's initial
				// billing candidate.
				result.BillingModel = EntryBillingModel(result, turnGroupMapping, turnModel, result.UpstreamModel)
				if provider.Type == "oauth" {
					selection.Target.UpdateUsage(ctx, result.ResponseHeaders)
				}
				scheduleModel := strings.TrimSpace(result.UpstreamModel)
				// Use provider mapping when the result omits its upstream model, keeping
				// health feedback attached to the selected turn's scheduling identity.
				if scheduleModel == "" {
					scheduleModel = selection.Target.MappedModel(turnCtx, turnGroupMapping.MappedModel)
				}
				selection.Target.Report(scheduleModel, entrySucceeded(result), result.Timings.TTFTMs())

				turnRequestBody := capture.RequestBody
				// When capture omits its body, completion uses the retained first-request
				// bytes, matching the risk and payload-hash source available on this path.
				if len(turnRequestBody) == 0 {
					turnRequestBody = wsFirstMessageForUsageFallback
				}
				// Prepare HTTP-backed completion data and capture the recorder and error
				// observer before submission, so background work uses this logical turn's
				// identity and accounting inputs.
				completionInput := selection.Target.PrepareCompletion(turnCtx, result, capture, turnModel, turnGroupMapping, turnRequestBody, cyberPolicyHandled)
				recorder, report := p.CompletionRecorder(), p.CompletionObserver()
				p.SubmitCompletion(timing.WithPerformance(turnCtx, result.Timings), result, func(taskCtx context.Context) {
					if err := recorder.Record(taskCtx, completionInput); err != nil {
						report(completionInput.Provider.ID, completionInput.Result.RequestID, err)
					}
				})
			},
		}

		// Prepare an attempt-owned continuation payload while leaving client-model
		// mapping to frame normalization, so the next provider can apply its own
		// route and identity policies.
		wsFirstMessage := append([]byte(nil), wsAttemptMessage...)
		// A continuation without a matching sticky hit can belong to another target.
		// Strip its anchor when tool context permits moving the first request, so
		// the selected provider receives a request it can execute independently.
		if previousResponseID != "" && !scheduleDecision.StickyPreviousHit && previousResponseCanMove {
			wsFirstMessage = p.RemovePrevious(wsFirstMessage)
			reqLog.Debug("openai.websocket_previous_response_id_stripped_cross_group",
				EntryInt64("provider_id", provider.ID),
				EntryString("schedule_layer", scheduleDecision.Layer),
			)
		}

		if preemptCtx, cleanupPreempt, armed := selection.Target.BeginPreemption(ctx, wsFirstMessage); armed {
			ctx = preemptCtx
			defer cleanupPreempt()
		}

		if err := selection.Target.Run(contextForAttempt(), client, wsFirstMessage, hooks); err != nil {
			if p.SessionPreempted(err) {
				return
			}
			if failoverErr, ok := p.Failover(err); ok {
				// Extract later-turn replay separately from initial request bytes; an empty
				// recognized current-turn payload closes the request rather than repeating
				// an earlier turn.
				retryPayload, retryCurrentTurn := CurrentTurnRetryPayload(err)
				nextAttemptMessage, retrySafe := EntryNextAttemptMessage(wsAttemptMessage, retryPayload, retryCurrentTurn)
				if !retrySafe {
					p.CloseFailover(failoverErr)
					return
				}
				wsAttemptMessage = nextAttemptMessage
				if retryCurrentTurn {
					// A later turn can introduce video or change reasoning. Rebuild
					// requirements from the replay body before selecting its replacement.
					retryFeatures, inspectErr := chain.Inspect(wsAttemptMessage)
					if inspectErr != nil {
						p.Close(1008, inspectErr.Error())
						return
					}
					// The replacement starts at the first-frame boundary.
					// Restore additional Key model redirects from the client envelope.
					wsAttemptMessage, err = modeltrace.RewriteAPIKeyAdditionalModels(wsAttemptMessage, apiKey.ModelMapping)
					if err != nil {
						p.Close(1008, "invalid websocket tool model")
						return
					}
					retryCtx := requeststate.WithResponsesFeatures(initialSchedulingCtx, retryFeatures)
					retryCtx, selectionModel = p.Redirect(retryCtx, payloadString(wsAttemptMessage, "model"))
					initialSchedulingCtx, groupMappingWS, policyErr = planWebSocketTurn(retryCtx, p, selectionModel, wsAttemptMessage, effortPolicy)
					if policyErr != nil {
						p.PolicyDenied()
						p.Close(1008, policyErr.Error())
						return
					}
					previousResponseID = ""
					reqLog.Warn("openai.websocket_current_turn_failover_retry",
						EntryInt64("provider_id", provider.ID),
						EntryInt("upstream_status", failoverErr.StatusCode),
						EntryInt("retry_payload_bytes", len(retryPayload)),
					)
				}
				if handleWSFailover(selection, provider, failoverErr) {
					continue
				}
				return
			}

			if errors.Is(context.Cause(ctx), scheduler.ErrOpenAIWSIngressLeaseLost) {
				reqLog.Warn("openai.websocket_ingress_lease_lost",
					EntryInt64("provider_id", provider.ID),
					EntryError(err),
				)
				p.Close(1013, "websocket ingress capacity lease lost; please reconnect")
				return
			}

			if local := EntryModelAttributeClose(err); local.Present {
				p.PolicyDenied()
				p.Close(local.Status, local.Reason)
				return
			}
			closeErr := p.CloseInfo(err)
			hasClientCloseErr := closeErr.Present
			if p.LocalPolicyError(err) {
				p.PolicyDenied()
			}

			if p.EndedByClient(err) {
				closedFields := []EntryField{EntryInt64("provider_id", provider.ID)}
				if hasClientCloseErr {
					closedFields = append(closedFields, EntryString("reason", closeErr.Reason))
				} else {
					closedFields = append(closedFields, EntryError(err))
				}
				reqLog.Info("openai.websocket_ingress_closed_normally", closedFields...)
				// A clean untyped client exit has no gateway-selected close instruction;
				// send normal 1000 so it does not receive the proxy-failure status used by
				// the tail below.
				if hasClientCloseErr {
					p.Close(closeErr.Status, closeErr.Reason)
				} else {
					p.Close(1000, "")
				}
				return
			}

			if p.ReportFailure(err) {
				selection.Target.Report(selection.Target.MappedModel(initialSchedulingCtx, groupMappingWS.MappedModel), false, nil)
			}
			selection.Target.LogFailure(err)
			if hasClientCloseErr {
				p.Close(closeErr.Status, closeErr.Reason)
				return
			}
			p.Close(1011, "upstream websocket proxy failed")
			return
		}
		reqLog.Info("openai.websocket_ingress_closed", EntryInt64("provider_id", provider.ID))
		return
	}
}

// planWebSocketTurn previews the active client choice for provider selection.
// Replaying a later turn may change both the model and the effort. The original
// frame remains available for normalization and requested-effort attribution.
func planWebSocketTurn(ctx context.Context, p EntryPorts, model string, body []byte, policy routing.ReasoningEffortPolicy) (context.Context, routing.GroupMappingResult, error) {
	ctx, mapping := p.Plan(ctx, model)
	preview, _, err := requeststate.ApplyReasoningEffortPolicy(ctx, body, protocol.ProtocolResponsesWebSocket, mapping.MappedModel, policy)
	if err != nil {
		return ctx, mapping, err
	}
	effort := requeststate.ExtractRoutingReasoningEffortForContext(ctx, preview, protocol.ProtocolResponsesWebSocket)
	ctx = requeststate.WithRoutingReasoningEffort(ctx, effort)
	if plan, ok := requeststate.RoutePlanFromContext(ctx); ok {
		ctx = requeststate.WithRoutePlan(ctx, plan.WithReasoningEffort(effort))
	}
	return ctx, mapping, nil
}
