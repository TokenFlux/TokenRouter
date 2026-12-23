package exchange

import (
	"context"
	"errors"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	"github.com/TokenFlux/TokenRouter/internal/gateway/admission"
	"github.com/TokenFlux/TokenRouter/internal/gateway/completion"
	gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/images"
	"github.com/TokenFlux/TokenRouter/internal/gateway/provider/modelinput"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/codec/generatecontent"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// image_pricing.go extracts billable image options for the current attempt.
// Input images alone and optional hosted tools do not predict image output.
// Native conversion borrows media, never downloading a reference for pricing.

// EstimateImageRequest projects geometry on a private copy for converted
// attempts. Billing identity follows the same model chain as completion.
func EstimateImageRequest(ctx context.Context, target *gatewayprovider.ExecutionProvider, req *ir.Request, mapping routing.GroupMappingResult, requested string) billing.ImageEstimate {
	model := requeststate.FirstNonEmpty(mapping.MappedModel, req.Model, requested)
	upstream := gatewayprovider.ExecutionModelPolicy(target).UpstreamModel(ctx, model)
	o := req.Image
	if candidate, ok := target.Route.Candidate(); ok && candidate.Operation.IsImage() {
		upstream = requeststate.FirstNonEmpty(candidate.Models.ProviderMappedModel, upstream)
		if candidate.ClientProtocol != candidate.UpstreamProtocol || target.Record.Platform == capability.PlatformGrok {
			o = images.ProjectEstimate(target, upstream, o)
		}
	}
	upstream = requeststate.FirstNonEmpty(upstream, model)
	prompt, refs := req.ImageInputs()
	count := max(1, o.N)
	if req.Sampling.CandidateCount != nil {
		count = max(count, int(*req.Sampling.CandidateCount))
	}
	usage := pricing.ImageTokenEstimateInput{Prompt: prompt, ImageSize: o.Size, Quality: o.Quality, ThinkingLevel: o.ThinkingLevel, OutputCount: count, SourceCount: len(refs), HasMask: o.Mask != nil}
	if o.FrameCount != nil && strings.EqualFold(o.OutputFormat, "gif") {
		usage.FrameCount = *o.FrameCount
	}
	name := completion.OpenAIUsageBillingModel(&completion.Result{Model: model, UpstreamModel: upstream, ImageCount: count}, mapping.ToUsageFields(requested, upstream))
	quote := billing.ImageEstimate{PricingInput: billing.PricingInput{Model: name}, RequestedModel: requested, UpstreamModel: upstream, Operation: o.Operation, Usage: usage}
	attachImageReference(ctx, target, &quote)
	return quote
}

func attachImageReference(ctx context.Context, target *gatewayprovider.ExecutionProvider, quote *billing.ImageEstimate) {
	// Resolving a hosted tool must never cache the tool as the text driver.
	snapshot := *target
	if attr := gatewayprovider.ExecutionModelResolution(ctx, &snapshot, quote.UpstreamModel, nil); attr != nil {
		quote.ReferenceModel = requeststate.FirstNonEmpty(attr.ReferenceModel, attr.Target.AttributeModel)
	}
}

// CheckGenerationCost selects a single estimate per HTTP attempt or WS turn.
// Price admission for an image-only model has no text pricing record.
func CheckGenerationCost(ctx context.Context, guard *admission.APICostGuard, prices *admission.ModelPricing, target *gatewayprovider.ExecutionProvider, source protocol.ProtocolID, input admission.APICostGuardInput) error {
	if guard == nil || input.Key == nil {
		return nil
	}
	if !guard.Enabled(ctx) || prices == nil || target == nil {
		return guard.CheckAndHold(ctx, input)
	}
	onlyImage := target.Capabilities != nil && target.Capabilities.Attributes.OutputOnly("image")
	switch source {
	case protocol.ProtocolGeminiGenerateContent:
		if onlyImage || gatewayprovider.IsImageAttempt(ctx, target) {
			req, err := generatecontent.DecodeImageRequest(input.Body)
			if err != nil {
				return rejectImageParameters(err)
			}
			requested := requeststate.ClientModelFromContext(ctx)
			mapping := routing.GroupMappingResult{MappedModel: requeststate.MappedModelFromContext(ctx)}
			if plan, ok := requeststate.RoutePlanFromContext(ctx); ok {
				mapping = plan.Mapping()
				requested = plan.Models().RequestedModel
			}
			req.Model = requeststate.FirstNonEmpty(mapping.MappedModel, requested, input.BillingModel)
			quote := EstimateImageRequest(ctx, target, req, mapping, requested)
			quote.ServiceTier = input.ServiceTier
			return guard.CheckImage(ctx, input, prices.Resolver, quote)
		}
	case protocol.ProtocolOpenAIResponses, protocol.ProtocolResponsesWebSocket:
		quote, ok, err := responsesImageEstimate(ctx, target, input.Key, input.Body, onlyImage)
		if err != nil {
			return rejectImageParameters(err)
		}
		if ok {
			quote.ServiceTier = input.ServiceTier
			return guard.CheckImage(ctx, input, prices.Resolver, quote)
		}
	}
	return guard.CheckAndHold(ctx, input)
}

func responsesImageEstimate(ctx context.Context, target *gatewayprovider.ExecutionProvider, key *apikey.APIKey, body []byte, onlyImage bool) (billing.ImageEstimate, bool, error) {
	var quote billing.ImageEstimate
	choice := gjson.GetBytes(body, "tool_choice")
	if !onlyImage {
		if !modelinput.ImageIntent().OpenAIJSONToolChoiceSelectsExplicitImageGeneration(choice) && choice.String() != "required" {
			return quote, false, nil
		}
		if target.Record.Platform == capability.PlatformGrok {
			return quote, false, nil
		}
		switch target.Route.Protocol() {
		case "", protocol.ProtocolOpenAIResponses, protocol.ProtocolResponsesWebSocket:
		default:
			return quote, false, nil
		}
		policy := provider.CodexImagePolicyAllow
		if gatewayimage.ResponsesImageSelectionFromContext(ctx).Codex {
			policy = gatewayprovider.ExecutionProtocolRecord(target).CodexImageGenerationExplicitToolPolicy()
		}
		if modelinput.GroupResponsesExplicitToolPolicy(modelinput.APIKeyGroup(key), policy) == provider.CodexImagePolicyStrip {
			return quote, false, nil
		}
	}
	tools := gjson.GetBytes(body, "tools").Array()
	var tool gjson.Result
	for _, item := range tools {
		if item.Get("type").String() == "image_generation" {
			tool = item
			break
		}
	}
	if !onlyImage && (!tool.Exists() || choice.String() == "required" && len(tools) != 1) {
		return quote, false, nil
	}
	cfg, err := modelinput.ResolveResponsesImageBilling(ctx, target, body, nil)
	if err != nil {
		return quote, false, err
	}
	if cfg.Model == "" {
		return quote, false, nil
	}
	if !tool.Exists() {
		tool = gjson.ParseBytes(body)
	}
	usage := pricing.ImageTokenEstimateInput{Quality: tool.Get("quality").String(), ImageSize: cfg.InputSize, OutputCount: max(1, int(tool.Get("n").Int())), HasMask: tool.Get("input_image_mask").Exists() || tool.Get("mask").Exists()}
	if tool.Get("output_format").String() == "gif" {
		frames, _, e := protocol.NormalizeGIFOptions("gif", optionalImageInt(tool.Get("frame_count")), nil)
		if e != nil {
			return quote, false, e
		}
		usage.FrameCount = frames
	}
	var text []string
	input := gjson.GetBytes(body, "input")
	if input.Type == gjson.String {
		text = append(text, input.String())
	}
	for _, item := range input.Array() {
		if item.Get("role").String() == "assistant" {
			continue
		}
		content := item.Get("content")
		if content.Type == gjson.String {
			text = append(text, content.String())
			continue
		}
		if item.Get("type").String() == "input_image" {
			usage.SourceCount++
		}
		for _, part := range content.Array() {
			switch part.Get("type").String() {
			case "input_image":
				usage.SourceCount++
			case "input_text", "text":
				text = append(text, part.Get("text").String())
			}
		}
	}
	usage.Prompt = strings.Join(text, "\n")
	operation := "generate"
	if usage.SourceCount > 0 || tool.Get("action").String() == "edit" {
		operation = "edit"
	}
	// Use completion's source policy for the price card, but keep the
	// actual image model for geometry and token estimation.
	requested := gjson.GetBytes(body, "model").String()
	mapping := routing.GroupMappingResult{MappedModel: requested}
	if plan, ok := requeststate.RoutePlanFromContext(ctx); ok {
		mapping = plan.Mapping()
		requested = plan.Models().RequestedModel
	}
	mapped := requeststate.FirstNonEmpty(mapping.MappedModel, requested)
	driver := gatewayprovider.ExecutionModelPolicy(target).UpstreamModel(ctx, mapped)
	if target.Capabilities != nil && target.Capabilities.Target.Model != "" {
		driver = target.Capabilities.Target.Model
	}
	name := completion.OpenAIUsageBillingModel(&completion.Result{Model: mapped, UpstreamModel: driver, BillingModel: cfg.Model, ImageCount: usage.OutputCount}, mapping.ToUsageFields(requested, driver))
	quote = billing.ImageEstimate{PricingInput: billing.PricingInput{Model: name}, Operation: operation, RequestedModel: cfg.Model, UpstreamModel: cfg.Model, Usage: usage}
	attachImageReference(ctx, target, &quote)
	return quote, true, nil
}

func optionalImageInt(value gjson.Result) *int {
	if !value.Exists() {
		return nil
	}
	return new(int(value.Int()))
}

func rejectImageParameters(err error) error {
	return errors.Join(admission.ErrAPICostRejected, apperror.BadRequest("invalid_image_parameters", "Invalid image parameters").WithCause(err))
}

// CheckWSGenerationCost resolves the current turn on a private provider copy.
// The connection may change its selected model between turns.
func CheckWSGenerationCost(ctx context.Context, guard *admission.APICostGuard, prices *admission.ModelPricing, provider *gatewayprovider.ExecutionProvider, mapped string, input admission.APICostGuardInput) error {
	if input.ResolvedPricing != nil {
		input.ServiceTier = resolveEstimatedServiceTier(ctx, input.Key, nil, protocol.ProtocolResponsesWebSocket, "", input.ResolvedPricing, input.BillingModel, input.Body)
	}
	input.ReasoningEffort = requeststate.RoutingReasoningEffortFromContext(ctx)
	if provider == nil || guard == nil || !guard.Enabled(ctx) {
		return guard.CheckAndHold(ctx, input)
	}
	target := *provider
	if input.ResolvedPricing == nil {
		attr, err := gatewayprovider.ResolveModelAttributes(ctx, &target, mapped, nil)
		if err != nil {
			return err
		}
		target.Capabilities = &attr
	}
	return CheckGenerationCost(ctx, guard, prices, &target, protocol.ProtocolResponsesWebSocket, input)
}
