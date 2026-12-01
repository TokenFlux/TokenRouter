package mediaentry

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"go.uber.org/zap"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	keyhttp "github.com/TokenFlux/TokenRouter/internal/apikey/httpapi"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/egress"
	"github.com/TokenFlux/TokenRouter/internal/gateway/deepseektools"
	"github.com/TokenFlux/TokenRouter/internal/gateway/forward"
	gatewayhttp "github.com/TokenFlux/TokenRouter/internal/gateway/httpapi"
	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/gateway/requeststate"
	"github.com/TokenFlux/TokenRouter/internal/identity/httpapi/authctx"
	"github.com/TokenFlux/TokenRouter/internal/moderation"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	providercore "github.com/TokenFlux/TokenRouter/internal/provider"

	"github.com/TokenFlux/TokenRouter/internal/server/clientip"
)

// deepseek_tools.go adapts the DeepSeek tool endpoints to shared selection,
// moderation and settlement.
// A tool request names its tool through the path and carries no model, so the
// adapter selects a provider by text-generation capability instead of a
// requested model name. The billed quantity is the unit the vendor reports or
// the text the caller submits, which keeps pages, audio duration, characters
// and calls on their documented quantities rather than charging one call each.

// deepSeekToolRun retains the admitted tool request and its selected provider.
type deepSeekToolRun struct {
	h     *Runtime                      // shared media runtime
	c     *gin.Context                  // active HTTP request
	input gatewayhttp.DeepSeekToolInput // admitted tool bytes and specification
	key   *apikey.APIKey                // middleware key supplying group and funding
	log   *zap.Logger                   // request diagnostic logger
	// selection is installed by selectProvider and read by forwarding and
	// settlement, which require a successful selection.
	selection *gatewayprovider.SelectionResult
}

// NewDeepSeekTool captures the middleware key and admitted tool input for one
// exchange. Selection installs the provider the run then forwards through.
func (p mediaHTTPAdapter) NewDeepSeekTool(c *gin.Context, input gatewayhttp.DeepSeekToolInput, log *zap.Logger) gatewayhttp.DeepSeekToolExecution {
	key, _ := keyhttp.GetAPIKeyFromContext(c)
	return &deepSeekToolRun{h: p.h, c: c, input: input, key: key, log: log}
}

// Run moderates submitted text, selects a provider, forwards the vendor bytes,
// and settles the reported units.
//
// Moderation applies to the search query and the synthesized text, which are
// the operator-visible content a tool submits. A blocked request returns
// without selecting a provider, and a selection or forwarding failure returns
// its error so the caller presents the endpoint envelope. A delivered response
// keeps its output even when settlement then fails, because bytes already sent
// cannot be retracted.
func (p *deepSeekToolRun) Run(ctx context.Context) error {
	if p.blockedByModeration() {
		return nil
	}
	selection, err := p.selectProvider(ctx)
	if err != nil {
		p.log.Warn("deepseek_tool.select_failed", zap.String("tool", string(p.input.Spec.Tool)), zap.Error(err))
		return err
	}
	if selection == nil || selection.Provider == nil {
		p.log.Warn("deepseek_tool.no_provider", zap.String("tool", string(p.input.Spec.Tool)))
		gatewayhttp.WriteSystemOneError(p.c, http.StatusServiceUnavailable, "upstream_error", "", "", "No available providers for this tool")
		return nil
	}
	forwarder := p.h.bindings.Platform.DeepSeekTool
	if forwarder == nil {
		gatewayhttp.WriteSystemOneError(p.c, http.StatusServiceUnavailable, "api_error", "", "", "Tool execution is not configured")
		return nil
	}
	body, err := forwarder(ctx, p.c, selection.Provider, p.input)
	if err != nil {
		p.log.Warn("deepseek_tool.forward_failed", zap.String("tool", string(p.input.Spec.Tool)), zap.Error(err))
		return err
	}
	p.settle(ctx, body)
	return nil
}

// blockedByModeration checks the content a tool submits and presents the
// rejection itself.
// Only Search and TTS carry operator-visible text: the search query and the
// synthesized text. OCR and ASR submit files, and Fetch submits a URL, so those
// tools have no text to inspect and pass through unchanged.
func (p *deepSeekToolRun) blockedByModeration() bool {
	text := p.submittedText()
	if text == "" {
		return false
	}
	key, _ := keyhttp.GetAPIKeyFromContext(p.c)
	subject, _ := authctx.GetAuthSubjectFromContext(p.c)
	audit, err := json.Marshal(struct {
		Messages []map[string]string `json:"messages"`
	}{Messages: []map[string]string{{"role": "user", "content": text}}})
	if err != nil {
		return false
	}
	decision := p.h.checkContentModeration(p.c, p.log, key, subject, moderation.ContentModerationProtocolOpenAIChat, string(p.input.Spec.Tool), audit)
	if decision == nil || !decision.Blocked {
		return false
	}
	gatewayhttp.WriteSystemOneError(p.c, gatewayhttp.ContentModerationStatus(decision), gatewayhttp.ContentModerationErrorCode(decision), "", "", decision.Message)
	return true
}

// submittedText returns the text a tool submits for moderation. A character
// billed tool names its text field, a search tool sends a query, and other
// tools return an empty string because they submit files or URLs.
func (p *deepSeekToolRun) submittedText() string {
	var payload struct {
		Query string `json:"query"`
		Text  string `json:"text"`
	}
	if err := json.Unmarshal(p.input.Body, &payload); err != nil {
		return ""
	}
	if p.input.Spec.TextField != "" {
		return payload.Text
	}
	return payload.Query
}

// selectionModel returns the chat model a tool request selects a provider by.
// The group's served models supply the identity when the key carries them, and a
// vendor chat model name is the fallback because a relay always serves one
// beside its tools. Selection needs a schedulable chat identity, not the tool
// model the capability matrix classifies as chat-unsupported.
func (p *deepSeekToolRun) selectionModel() string {
	if p.key != nil && p.key.Group != nil {
		for _, model := range p.key.Group.Models {
			if isChatModelName(model) {
				return model
			}
		}
	}
	return "deepseek-flash"
}

// isChatModelName reports whether a served model name is a chat model rather
// than a tool endpoint. Tool models bill by page, call, duration, or characters
// and therefore cannot carry a text-generation request.
func isChatModelName(model string) bool {
	for _, tool := range []string{"ocr", "asr", "tts", "search", "fetch"} {
		if strings.HasSuffix(model, "-"+tool) {
			return false
		}
	}
	return true
}

// selectProvider resolves one provider for the tool under the current key group.
// Text-generation capability admits a provider, because a relay serves the
// tools from the same upstream account as its models. A failed selection
// returns its error, which the caller presents as an upstream failure.
func (p *deepSeekToolRun) selectProvider(ctx context.Context) (*gatewayprovider.SelectionResult, error) {
	// A tool request carries no model and its vendor path accepts none, so
	// selection needs some schedulable identity to reach a provider. The group's
	// chat model supplies that identity: it shares the provider, key, and quota the
	// tool would use, while the forwarded request still names the tool through the
	// path alone. Selection therefore never gates on a tool model that the
	// capability matrix classifies as chat-unsupported.
	toolModel := p.selectionModel()
	// A tool request reaches the provider through the OpenAI chat surface, so the
	// route plan and client protocol are the chat ones. Without that plan, protocol
	// qualification has no route to match and reports the only candidate as
	// model-limited.
	ctx, _ = mediaHTTPAdapter{h: p.h}.Plan(p.c, toolModel, false)
	ctx = requeststate.WithClientProtocol(ctx, protocol.ProtocolOpenAIChatCompletions)
	selection, _, err := p.h.bindings.Common.Selection.SelectProviderWithSchedulerForCapability(ctx, p.key.GroupID, "", "", toolModel, nil, egress.OpenAIUpstreamTransportHTTPSSE, providercore.OpenAIEndpointCapabilityTextGeneration, false, false)
	if err != nil {
		return nil, err
	}
	p.selection = selection
	if selection == nil || selection.Provider == nil {
		return selection, nil
	}
	gatewayhttp.SetOpsSelectedProvider(p.c, gatewayprovider.ExecutionSnapshot(selection.Provider))
	return selection, nil
}

// settle records the billable quantity for a delivered response.
// A page-billed tool charges the reported page count and a duration-billed tool
// charges the reported audio length; a call-billed tool charges one call. A
// response that reports no usable quantity keeps its delivered output and logs
// the gap, since the vendor answered without stating what to bill.
func (p *deepSeekToolRun) settle(ctx context.Context, body []byte) {
	units := p.billableUnits(body)
	p.log.Info("deepseek_tool.units", zap.String("tool", string(p.input.Spec.Tool)), zap.String("unit", string(p.input.Spec.Unit)), zap.Float64("units", units), zap.Int("body_bytes", len(p.input.Body)))
	if units <= 0 {
		p.log.Warn("deepseek_tool.missing_units", zap.String("tool", string(p.input.Spec.Tool)))
		return
	}
	if p.selection == nil || p.selection.Provider == nil {
		return
	}
	// The vendor model name, not the bare tool suffix, is what a pricing card lists,
	// so settlement matches the configured per-request card for this tool.
	toolModel := "deepseek-" + string(p.input.Spec.Tool)
	value := &forward.OpenAIResult{
		Model:         toolModel,
		UpstreamModel: toolModel,
		ToolUnits:     units,
	}
	key, _ := keyhttp.GetAPIKeyFromContext(p.c)
	subscription, _ := gatewayhttp.SubscriptionFromContext(p.c)
	input := gatewayprovider.CaptureOpenAI(ctx, &gatewayprovider.OpenAICapture{
		RequestPayloadHash: billing.HashUsageRequestPayload(p.input.Body),
		Result:             value,
		APIKey:             key,
		User:               key.User,
		Provider:           gatewayprovider.ExecutionCompletionRecord(p.selection.Provider),
		Subscription:       subscription,
		InboundEndpoint:    p.input.Spec.EndpointPath(),
		UpstreamEndpoint:   p.input.Spec.EndpointPath(),
		UserAgent:          p.c.GetHeader("User-Agent"),
		IPAddress:          clientip.GetClientIP(p.c),
		APIKeyService:      p.h.bindings.Quota,
	})
	recorder, log := p.h.bindings.Common.Recorder, p.log
	p.h.submitOpenAIUsageRecordTask(p.c, value, func(completionContext context.Context) {
		if err := recorder.Record(completionContext, input, true); err != nil {
			log.Error("deepseek_tool.record_usage_failed", zap.Error(err))
		}
	})
}

// billableUnits returns the quantity a delivered response bills. Call-billed
// tools report one unit and page-billed tools report the vendor count. A
// duration-billed tool reports the vendor duration as fractional hours, which is
// the unit speech recognition is priced in, so a short recording is charged its
// own length rather than a whole hour. A character-billed tool counts the text
// the caller submitted, because the vendor answers with audio and reports no
// length.
func (p *deepSeekToolRun) billableUnits(body []byte) float64 {
	switch {
	case p.input.Spec.BillsHours():
		return deepseektools.BilledHours(p.input.Spec, body)
	case p.input.Spec.Unit == deepseektools.UnitCharacter:
		return float64(utf8.RuneCountInString(p.submittedText()))
	default:
		return float64(deepseektools.BillableUnits(p.input.Spec, body))
	}
}
