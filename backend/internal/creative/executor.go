package creative

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
	"github.com/TokenFlux/TokenRouter/internal/routing"
)

// executor.go admits an image provider slot for a queued creative task.
// Preparation validates the current group and records the expected model.
// The shared runner checks the group policy again with the loaded inputs
// before dispatching either the initial provider or a failover candidate.

// ExecutionGroup supplies current model policy and protocol settings for
// provider selection.
type ExecutionGroup struct {
	// current group model admission policy
	RoutingPolicy routing.GroupRoutingPolicy
	// AllowsProtocol checks which client entries remain available on this group.
	AllowsProtocol func(protocol.ProtocolID) bool
	// ConfigureContext binds the selected entry and forced platform for
	// scheduling. Execution receives a fresh group snapshot.
	ConfigureContext func(context.Context, OperationRoute, string) context.Context
}

// Selection binds one provider admission to its model and execution callbacks.
// Only an acquired selection transfers a slot to the worker.
type Selection struct {
	ProviderID        int64
	Platform          string
	Acquired, Waiting bool
	Release           func()
	ResolveModel      func(context.Context, string) string
	ResolveAttributes func(context.Context, string) (modelrules.Resolution, error)
	ExecuteAttempt    func(context.Context, CreativeRun, CreativeRunPayload) (*CreativeExecuteResult, error)
}

// Executor prepares current group rules and provider capacity for creative
// execution attempts.
type Executor struct {
	MaxOutputBytes int64 // per-file limit shared with the platform adapters
	// shared model attribute resolution service
	Attributes *routing.ModelAttributeService
	// required current group rules reader
	Group func(context.Context, int64) (*ExecutionGroup, error)
	// Select uses the allowed entry in ctx and the requested platform.
	// A nil result skips an unavailable platform.
	Select  func(context.Context, string, CreativeRun) (*Selection, error)
	Timeout time.Duration // per-attempt execution time budget
}

// preparedExecution holds the accepted slot's dispatch callback and limits.
type preparedExecution struct {
	execute        func(context.Context, CreativeRun, CreativeRunPayload) (*CreativeExecuteResult, error)
	maxOutputBytes int64
	timeout        time.Duration
}

// Prepare checks group policy and acquires one eligible image provider. Rejected
// slots are released immediately. If only waiting selections remain, the worker
// requeues the task without consuming an execution attempt.
// @project-doc docs/domains/creative_studio.md#creative_model_policy
func (e *Executor) Prepare(ctx context.Context, run CreativeRun) (*CreativeExecution, error) {
	if e == nil {
		return nil, errors.New("creative executor is not configured")
	}
	if e.Group == nil {
		return nil, errors.New("creative group repository is not configured")
	}
	ctx = routing.WithModelAttributes(ctx, e.Attributes)
	group, err := e.Group(ctx, run.GroupID)
	if err != nil || group == nil {
		return nil, CreativeNonRetryableError("creative group %d policy is unavailable", run.GroupID)
	}
	policy := newGroupModelPolicy(group.RoutingPolicy)
	groupModel, allowed := policy.resolve(run.Model)
	if !allowed {
		return nil, CreativeNonRetryableError("creative model %s is restricted by group %d", run.Model, run.GroupID)
	}
	var lastErr error
	waiting := false
	for _, route := range ExecutionRoutes(ctx, run, groupModel, "", group.AllowsProtocol) {
		if e.Select == nil {
			break
		}
		selectionCtx := ctx
		if group.ConfigureContext != nil {
			selectionCtx = group.ConfigureContext(ctx, route, run.Operation)
		}
		selection, selectErr := e.Select(selectionCtx, route.Platform, run)
		if selectErr != nil {
			lastErr = selectErr
			continue
		}
		if selection == nil {
			continue
		}
		if !selection.Acquired {
			waiting = waiting || selection.Waiting
			continue
		}
		model := strings.TrimSpace(selection.ResolveModel(selectionCtx, groupModel))
		var resolved modelrules.Resolution
		if selection.ResolveAttributes != nil {
			resolved, err = selection.ResolveAttributes(selectionCtx, model)
		}
		if err != nil || model == "" || selection.Platform != route.Platform || !policy.allowsUpstream(model) ||
			routing.RequireImageOperation(resolved.Attributes, route.Source, ImageOperationIntent(run.Operation)) != nil {
			if selection.Release != nil {
				selection.Release()
			}
			if err != nil {
				return nil, err
			}
			lastErr = CreativeNonRetryableError("creative upstream model %s is unavailable for group %d", model, run.GroupID)
			continue
		}
		referenceModel := resolved.ReferenceModel
		if referenceModel == "" {
			referenceModel = resolved.Target.AttributeModel
		}
		return &CreativeExecution{
			ProviderID:     selection.ProviderID,
			Platform:       selection.Platform,
			UpstreamModel:  model,
			ReferenceModel: referenceModel,
			ReleaseFunc:    selection.Release,
			Target:         &preparedExecution{execute: selection.ExecuteAttempt, timeout: e.Timeout, maxOutputBytes: e.MaxOutputBytes},
		}, nil
	}
	if waiting {
		return nil, ErrCreativeExecutionPending
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, CreativeNonRetryableError("no compatible creative provider available for group %d model %s", run.GroupID, run.Model)
}

// IsRetryable returns the creative worker retry classification for the
// supplied execution error.
func (e *Executor) IsRetryable(err error) bool { return IsRetryableCreativeError(err) }

// ExecutionRoutes orders authorized entries for both preparation and retries.
// A saved platform is a preference within the currently compatible routes.
func ExecutionRoutes(ctx context.Context, run CreativeRun, groupModel, thinkingLevel string, allows func(protocol.ProtocolID) bool) []OperationRoute {
	if run.FrameCount > 0 || OutputFormatFromMIME(run.ResponseMIMEType) == "gif" {
		return OperationRoutes([]string{PlatformOpenAI}, run.Operation, func(source protocol.ProtocolID) bool {
			return source != protocol.ProtocolGeminiGenerateContent && (allows == nil || allows(source))
		})
	}
	var reference, author string
	if session := routing.ModelAttributesFromContext(ctx); session != nil {
		if resolved, err := session.Resolve(ctx, run.GroupID, modelrules.Target{Platform: PlatformOpenAI, Model: groupModel}); err == nil {
			reference, author = resolved.ReferenceModel, resolved.CanonicalAuthor
		}
	}
	platforms := PreferredPlatformsForModel(groupModel, thinkingLevel, reference, author)
	if index := slices.Index(platforms, run.Platform); index > 0 {
		copy(platforms[1:], platforms[:index])
		platforms[0] = run.Platform
	}
	return OperationRoutes(platforms, run.Operation, allows)
}

// PreferredPlatformsForModel orders candidate execution platforms so mixed
// groups try a model family's native protocol first (such as Gemini
// GenerateContent for Gemini and Nano Banana models) before cross-protocol
// OpenAI relays. Optional resolved reference_model or canonical author hints
// are evaluated ahead of raw model aliases.
func PreferredPlatformsForModel(model, thinkingLevel string, hints ...string) []string {
	if strings.TrimSpace(thinkingLevel) != "" {
		return []string{PlatformGemini, PlatformOpenAI, PlatformGrok}
	}
	candidates := make([]string, 0, len(hints)+1)
	candidates = append(candidates, hints...)
	candidates = append(candidates, model)
	for _, candidate := range candidates {
		lower := strings.ToLower(strings.TrimSpace(candidate))
		if lower == "" {
			continue
		}
		bare := lower
		if slash := strings.LastIndex(bare, "/"); slash >= 0 {
			bare = bare[slash+1:]
		}
		switch {
		case lower == "google",
			strings.HasPrefix(lower, "google/"),
			strings.HasPrefix(bare, "gemini-"),
			strings.Contains(bare, "nano-banana"):
			return []string{PlatformGemini, PlatformOpenAI, PlatformGrok}
		case lower == "xai",
			strings.HasPrefix(lower, "xai/"),
			strings.HasPrefix(bare, "grok-"):
			return []string{PlatformGrok, PlatformOpenAI, PlatformGemini}
		case lower == "openai",
			strings.HasPrefix(lower, "openai/"),
			strings.HasPrefix(bare, "gpt-image-"),
			strings.HasPrefix(bare, "chatgpt-image"),
			strings.HasPrefix(bare, "dall-e-"):
			return []string{PlatformOpenAI, PlatformGemini, PlatformGrok}
		}
	}
	return []string{PlatformOpenAI, PlatformGemini, PlatformGrok}
}

// Execute applies the worker timeout and validates the final image once.
// The runner owns provider selection, slot release, and scheduler feedback.
func (t *preparedExecution) Execute(ctx context.Context, run CreativeRun, payload CreativeRunPayload) (*CreativeExecuteResult, error) {
	if t == nil || t.execute == nil {
		return nil, errors.New("creative execution handler is not configured")
	}
	timeout := t.timeout
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	run.RequestedOutputCount = 1
	result, err := t.execute(ctx, run, payload)
	if err != nil {
		return nil, err
	}
	if result == nil {
		return nil, CreativeNonRetryableError("creative executor returned no result")
	}
	result.Outputs, err = normalizeCreativeOutputs(result.Outputs, t.maxOutputBytes)
	if err != nil {
		return nil, err
	}
	if run.FrameCount > 0 && result.Outputs[0].Mime != "image/gif" {
		return nil, CreativeImageResultError("INVALID_IMAGE_RESPONSE", "platform did not return GIF output")
	}
	return result, nil
}
