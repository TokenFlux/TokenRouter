package generatecontent

import (
	"errors"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
)

// request_search.go selects live Google Search and reconciles the function
// selector after tool lowering. Selection reads the final declaration set
// without deleting entries, keeping encoder losses at the original indices.
// Native Gemini declarations carry their own configuration and bypass this
// policy. Hosted searches are distinct from functions with identical names.

type googleSearchPlan struct {
	index  int            // selected foreign search declaration, or -1 when omitted
	choice *ir.ToolChoice // function selector for the surviving declarations
}

// planGoogleSearch evaluates access and selection before deduplication so a
// cached-only declaration cannot mask a separately permitted live search.
// @project-doc docs/architecture/protocol_conversion.md#google_search_adaptation
func planGoogleSearch(tools []ir.Tool, choice *ir.ToolChoice, dialect ir.Dialect, losses *[]ir.Loss) (googleSearchPlan, error) {
	plan := googleSearchPlan{index: -1, choice: choice}
	if choice != nil && choice.Tool.Kind == ir.ToolHosted && isSearchType(choice.Tool.Name) {
		return plan, errors.New("tool_choice: Gemini cannot force a hosted Google Search invocation")
	}
	var hasSearch, hasFunctions, namedFunction bool
	// Index only restricted requests. A Codex request may declare hundreds of
	// functions, and the selector may repeat a large subset of those names.
	var allowed map[ir.ToolRef]bool
	if choice != nil && len(choice.AllowedTools) != 0 {
		allowed = make(map[ir.ToolRef]bool, len(choice.AllowedTools))
		for _, ref := range choice.AllowedTools {
			allowed[ref] = false
			if ref.Kind == ir.ToolHosted && isSearchType(ref.Name) {
				hasSearch = true
			}
		}
	}
	for i := range tools {
		t := &tools[i]
		if isHostedSearch(t) {
			hasSearch = true
			_, permitted := allowed[ir.ToolRef{Kind: ir.ToolHosted, Name: t.Hosted.Type}]
			if plan.index < 0 && dialect.Tools.Has(ir.ToolSupportHostedWebSearch) &&
				(t.ExternalWebAccess == nil || *t.ExternalWebAccess) && (allowed == nil || permitted) {
				plan.index = i
			}
			continue
		}
		if t.Kind == ir.ToolHosted {
			continue
		}
		hasFunctions = true
		ref := ir.ToolRef{Kind: t.Kind, Name: t.Name, Namespace: t.Namespace}
		if _, listed := allowed[ref]; listed {
			allowed[ref] = true
		}
		if choice != nil && choice.Tool == ref {
			namedFunction = true
		}
	}

	if !hasSearch {
		return plan, nil
	}
	if dialect.GoogleSearchStandaloneOnly && hasFunctions {
		plan.index = -1
	}
	if choice == nil {
		return plan, nil
	}
	// Messages selects hosted tools by name, Responses by hosted type.
	// Neither can force a built-in through Gemini's allowedFunctionNames.
	switch choice.Mode {
	case ir.ToolChoiceTool:
		if !namedFunction {
			return plan, errors.New("tool_choice: Gemini requires a declared function to force a call")
		}
		plan.index = -1
		return plan, nil
	case ir.ToolChoiceNone:
		plan.index = -1
	}

	// A restricted list with no surviving functions must not become an
	// unrestricted empty allowedFunctionNames. NONE still permits natural text.
	var functions []ir.ToolRef
	for _, ref := range choice.AllowedTools {
		if allowed[ref] {
			functions = append(functions, ref)
		}
	}
	noFunctions := !hasFunctions || (allowed != nil && len(functions) == 0)
	if choice.Mode == ir.ToolChoiceRequired && noFunctions {
		return plan, errors.New("tool_choice: Gemini requires an allowed function and cannot force hosted Google Search")
	}
	switch {
	case !hasFunctions:
		plan.choice = nil
	case noFunctions || choice.Mode == ir.ToolChoiceNone:
		plan.choice = &ir.ToolChoice{Mode: ir.ToolChoiceNone}
	case choice.Mode == ir.ToolChoiceRequired && len(functions) == 1:
		// ANY with one allowed function decodes as an explicit selection.
		plan.choice = &ir.ToolChoice{Mode: ir.ToolChoiceTool, Tool: functions[0]}
	case len(functions) != len(choice.AllowedTools):
		plan.choice = &ir.ToolChoice{Mode: choice.Mode, AllowedTools: functions}
	}
	if plan.choice == nil || plan.choice.Mode != choice.Mode || len(plan.choice.AllowedTools) != len(choice.AllowedTools) {
		*losses = append(*losses, ir.Loss{Kind: ir.LossToolChoiceApproximated, Path: "tool_choice"})
	}
	if plan.choice != nil && plan.choice.Mode == ir.ToolChoiceAuto && (plan.index >= 0 || allowed != nil) && !dialect.PreserveSearchToolMode {
		validated := *plan.choice
		validated.Validated = true
		plan.choice = &validated
	}
	return plan, nil
}

// isHostedSearch excludes native Gemini built-ins and ordinary client tools.
func isHostedSearch(t *ir.Tool) bool {
	return t.Kind == ir.ToolHosted && t.Hosted != nil && t.Hosted.Origin != protocol.ProtocolGeminiGenerateContent &&
		isSearchType(t.Hosted.Type)
}

func isSearchType(typ string) bool {
	return strings.HasPrefix(typ, "web_search") || typ == "google_search"
}
