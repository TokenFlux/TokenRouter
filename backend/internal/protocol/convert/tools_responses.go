package convert

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
)

// tools_responses.go implements same-protocol OpenAI Responses client-tool
// lowering entrypoints, declaration parsing and serialization, and WebSocket
// inherited-tool carryover without full IR round-tripping. Companion files
// split fast-path scanning (tools_responses_scan.go), history/choice rewriting
// and buffered restoration (tools_responses_rewrite.go), and stateful SSE
// stream restoration (tools_responses_stream.go).

// rawTopToolEntry records one top-level tools[] JSON element and, when it is a
// namespace container, its child-array member key and raw child elements.
type rawTopToolEntry struct {
	raw         jsontext.Value   // original top-level tools[] JSON element
	isNamespace bool             // true when top-level element has type == "namespace"
	nsName      string           // trimmed namespace name when isNamespace is true
	childKey    string           // "tools" or "children" member name on namespace object
	rawChildren []jsontext.Value // original child array elements inside namespace object
}

// rawToolOrigin pairs an IR tool slot's source raw JSON bytes with its
// top-level tools[] container index and optional namespace child slot.
type rawToolOrigin struct {
	raw           jsontext.Value // original tool or namespace-child JSON object
	fromNamespace bool           // true when extracted from a namespace tools/children array
	topIndex      int            // index into rawTopToolEntry slice
	childIndex    int            // index into rawTopToolEntry.rawChildren when fromNamespace is true
}

// AdaptResponsesTools lowers unsupported custom, namespace, and tool_search
// declarations and history items inside a same-protocol Responses HTTP or WS
// request body in place while preserving unrelated fields, item-level cache
// breakpoints, compaction items, raw reasoning tokens, and large integers.
//
// Payloads that require no changes return clientBody unchanged alongside a
// detached clone of inherited (or nil when explicit replacement cleared tools).
// When tools are lowered, the returned ToolMap retains serialized LoweredTools
// declarations so subsequent WS continuation turns omitting tools[] or model
// still supply the lowered list upstream.
func AdaptResponsesTools(
	clientBody []byte,
	dialect ir.Dialect,
	inherited *ToolMap,
) ([]byte, *ToolMap, []ir.Loss, error) {
	eff := resolveEffectiveDialect(Route{
		Client:   protocol.ProtocolOpenAIResponses,
		Upstream: protocol.ProtocolOpenAIResponses,
		Dialect:  dialect,
	})
	needCustom := !eff.Tools.Has(ir.ToolSupportCustom)
	needNamespace := !eff.Tools.Has(ir.ToolSupportNamespace)
	needSearch := !eff.Tools.Has(ir.ToolSupportClientSearch)
	if !needCustom && !needNamespace && !needSearch {
		return clientBody, inherited.Clone(), nil, nil
	}

	root, err := wirejson.ParseOrderedObject(clientBody)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("adapt responses tools: %w", err)
	}

	scope, nestedScope, skip, err := selectResponsesAdaptationScope(root)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("adapt responses tools nested response: %w", err)
	}
	if skip {
		return clientBody, inherited.Clone(), nil, nil
	}

	rebuiltScope, tm, losses, changed, err := adaptResponsesScopeMembers(
		scope,
		eff,
		needCustom,
		needNamespace,
		needSearch,
		inherited,
	)
	if err != nil {
		return nil, nil, nil, err
	}
	if !changed {
		return clientBody, tm, nil, nil
	}

	if nestedScope {
		encNested, err := rebuiltScope.Encode()
		if err != nil {
			return nil, nil, nil, err
		}
		root = root.Set("response", encNested)
	} else {
		root = rebuiltScope
	}
	outBytes, err := root.Encode()
	if err != nil {
		return nil, nil, nil, err
	}
	return outBytes, tm, losses, nil
}

// HasResponsesToolAdaptation reports whether AdaptResponsesTools lowered any
// custom, namespace, or client tool_search declaration or rewrote historical
// input/tool_choice items. Plain function declarations carried across WebSocket
// HTTP bridge turns solely via ToolMap.LoweredTools return false so ordinary
// function-only continuations are not misclassified as tool adaptations.
func HasResponsesToolAdaptation(tools *ToolMap, losses []ir.Loss) bool {
	if len(losses) > 0 || tools.HasRestorations() {
		return true
	}
	return tools != nil && len(tools.DeclaredNamespaces) > 0
}

// RestoreResponsesTools restores lowered custom, search, and namespaced tool
// calls inside a buffered Responses JSON response body without re-parsing
// unrelated numeric or extension fields through float64. Empty bodies, nil
// mappings, or payloads with no lowered call items return upstreamBody unchanged.
func RestoreResponsesTools(upstreamBody []byte, tools *ToolMap) ([]byte, error) {
	if len(bytes.TrimSpace(upstreamBody)) == 0 || !tools.HasRestorations() {
		return upstreamBody, nil
	}
	root, err := wirejson.ParseOrderedObject(upstreamBody)
	if err != nil {
		return nil, fmt.Errorf("restore responses tools: %w", err)
	}
	restored, changed, err := restoreResponsesEnvelopeMembers(root, tools)
	if err != nil {
		return nil, err
	}
	if !changed {
		return upstreamBody, nil
	}
	out, err := restored.Encode()
	if err != nil {
		return nil, err
	}
	return out, nil
}

// selectResponsesAdaptationScope resolves whether root is a non-create WS frame
// (skip=true), a nested WS response.create envelope (nested=true), or a
// top-level Responses request object. Top-level tools, input, or tool_choice
// fields take precedence so unrelated root response fields never shadow HTTP payloads.
func selectResponsesAdaptationScope(root wirejson.OrderedObject) (wirejson.OrderedObject, bool, bool, error) {
	if rawType, hasType := root.Find("type"); hasType {
		var frameType string
		if err := unmarshalPermissive(rawType, &frameType); err == nil {
			trimmed := strings.TrimSpace(frameType)
			if trimmed != "" && trimmed != "response.create" {
				return nil, false, true, nil
			}
		}
	}
	_, hasTools := root.Find("tools")
	_, hasInput := root.Find("input")
	_, hasToolChoice := root.Find("tool_choice")
	// Enter a nested response object only when root omits all request tool and
	// input fields, matching nested WebSocket response.create envelopes safely.
	if !hasTools && !hasInput && !hasToolChoice {
		if rawResp, hasResp := root.Find("response"); hasResp && rawResp.Kind() == '{' {
			nested, err := wirejson.ParseOrderedObject(rawResp)
			if err != nil {
				return nil, false, false, err
			}
			return nested, true, false, nil
		}
	}
	return root, false, false, nil
}

// adaptResponsesScopeMembers lowers tools, input, and tool_choice on scope
// according to dialect and inherited session state, returning the updated
// ordered members, next-turn ToolMap, original-coordinate ir.Loss slice, and
// whether any wire member changed. Requests requiring no rewrites return
// changed=false without re-encoding untouched fields.
//
// Omitted tools[] turns reconstruct declarations from inherited.LoweredTools.
// Explicit tools: [] resets or ordinary function replacements clear returned
// session restorations while consulting non-conflicting inherited mappings to
// lower historical calls in input[].
func adaptResponsesScopeMembers(
	scope wirejson.OrderedObject,
	dialect ir.Dialect,
	needCustom, needNamespace, needSearch bool,
	inherited *ToolMap,
) (wirejson.OrderedObject, *ToolMap, []ir.Loss, bool, error) {
	maxBytes := dialect.ToolNameMaxBytes
	if maxBytes <= 0 {
		maxBytes = ir.DefaultToolNameMaxBytes
	}

	rawToolsVal, toolsPresent := scope.Find("tools")
	var toolElems []jsontext.Value
	toolsReset := false
	injectedFromInherited := false

	if toolsPresent {
		if rawToolsVal.Kind() == '[' {
			parsed, err := wirejson.ParseRawArray(rawToolsVal)
			if err != nil {
				return nil, nil, nil, false, err
			}
			toolElems = parsed
			if len(toolElems) == 0 {
				toolsReset = true
			}
		} else {
			toolsReset = true
		}
	} else if inherited != nil && len(inherited.LoweredTools) > 0 {
		rebuilt, err := rebuildClientToolsFromInherited(inherited.LoweredTools, inherited)
		if err != nil {
			return nil, nil, nil, false, err
		}
		toolElems = rebuilt
		injectedFromInherited = true
	}

	var inputElems []jsontext.Value
	var origInputIndices []int
	hasInputItems := false
	singleObjectInput := false
	if rawInputVal, ok := scope.Find("input"); ok {
		switch rawInputVal.Kind() {
		case '[':
			parsed, err := wirejson.ParseRawArray(rawInputVal)
			if err != nil {
				return nil, nil, nil, false, err
			}
			inputElems = parsed
			origInputIndices = make([]int, len(parsed))
			for i := range parsed {
				origInputIndices[i] = i
			}
			hasInputItems = true
		case '{':
			inputElems = []jsontext.Value{rawInputVal}
			origInputIndices = []int{0}
			hasInputItems = true
			singleObjectInput = true
		}
	}

	origInputElems := inputElems
	changed := injectedFromInherited
	liftedAdditionalTools := false
	var losses []ir.Loss

	// Lift additional_tools carrier items out of input[] into toolElems unless
	// tools[] was explicitly reset, because function-only Responses endpoints
	// reject additional_tools inside input[].
	if !toolsReset && hasInputItems && (needNamespace || needCustom || needSearch) {
		filteredInput := make([]jsontext.Value, 0, len(inputElems))
		filteredIndices := make([]int, 0, len(inputElems))
		for i, item := range inputElems {
			if item.Kind() == '{' {
				if m, err := wirejson.ParseOrderedObject(item); err == nil {
					if typ, _ := m.String("type"); strings.TrimSpace(typ) == "additional_tools" {
						addToolsRaw, ok := m.Find("tools")
						if !ok || addToolsRaw.Kind() != '[' {
							return nil, nil, nil, false, fmt.Errorf("additional_tools tools must be an array")
						}
						addElems, err := wirejson.ParseRawArray(addToolsRaw)
						if err != nil {
							return nil, nil, nil, false, err
						}
						// Deduplicate identical replayed additional_tools declarations against
						// inherited session tools on omitted-tools continuation turns while
						// keeping new or conflicting definitions for lowering and collision checks.
						if injectedFromInherited {
							toolElems = appendInheritedAdditionalTools(toolElems, addElems)
						} else {
							toolElems = append(toolElems, addElems...)
						}
						liftedAdditionalTools = true
						changed = true
						continue
					}
				}
			}
			filteredInput = append(filteredInput, item)
			filteredIndices = append(filteredIndices, origInputIndices[i])
		}
		inputElems = filteredInput
		origInputIndices = filteredIndices
		if liftedAdditionalTools && singleObjectInput {
			singleObjectInput = false
		}
	}

	if toolsReset || len(toolElems) == 0 {
		var effInherited *ToolMap
		if inherited != nil && !toolsReset {
			effInherited = inherited.Clone()
		}
		var inheritedForHistory *ToolMap
		if inherited != nil {
			inheritedForHistory = inherited.Clone()
		}
		histTM, err := collectResponsesInputHistoryMap(inputElems, inheritedForHistory, maxBytes)
		if err != nil {
			return nil, nil, nil, false, err
		}
		if liftedAdditionalTools && !toolsReset {
			scope = scope.Set("tools", jsontext.Value("[]"))
			changed = true
		}
		if hasInputItems {
			rebuiltIn, inChanged, inLosses, err := rewriteResponsesRawInputItems(
				inputElems,
				origInputIndices,
				histTM,
				maxBytes,
				needCustom,
				needNamespace,
				needSearch,
			)
			if err != nil {
				return nil, nil, nil, false, err
			}
			if inChanged || liftedAdditionalTools {
				updatedScope, encErr := writeRebuiltInputOnScope(scope, rebuiltIn, singleObjectInput)
				if encErr != nil {
					return nil, nil, nil, false, encErr
				}
				scope = updatedScope
				changed = true
				losses = append(losses, inLosses...)
			}
		}
		if !toolsReset {
			tcUpdated, tcChanged, err := rewriteResponsesRawToolChoice(scope, histTM, nil, maxBytes, needCustom, needNamespace, needSearch, &losses)
			if err != nil {
				return nil, nil, nil, false, err
			}
			if tcChanged {
				scope = tcUpdated
				changed = true
			}
		}
		if toolsReset {
			return scope, nil, losses, changed, nil
		}
		return scope, effInherited, losses, changed, nil
	}

	irTools, irNamespaces, topEntries, origins, err := parseRawResponsesToolsForLowering(toolElems)
	if err != nil {
		return nil, nil, nil, false, err
	}

	syntheticReq := &ir.Request{
		Model:      "gpt-5",
		Tools:      irTools,
		Namespaces: irNamespaces,
		Messages:   extractToolSearchMessagesFromRawInput(inputElems),
	}
	coords := newSourceCoords(syntheticReq)
	var inheritedForMap *ToolMap
	if !toolsPresent || injectedFromInherited {
		inheritedForMap = inherited
	}
	tm, toolLosses, err := lowerTools(
		syntheticReq,
		coords,
		Route{
			Client:   protocol.ProtocolOpenAIResponses,
			Upstream: protocol.ProtocolOpenAIResponses,
			Dialect:  dialect,
		},
		inheritedForMap,
	)
	if err != nil {
		return nil, nil, nil, false, err
	}
	if tm == nil {
		tm = &ToolMap{}
	}

	if len(toolLosses) > 0 || len(syntheticReq.Tools) != len(irTools) || (needNamespace && len(irNamespaces) > 0) {
		changed = true
		losses = append(losses, toolLosses...)
	}

	// Merge historical tool_search_output and additional_tools evidence from
	// pre-lift input into tm while enforcing name-collision checks against active tools.
	if err := mergeRawHistoryIdentityEvidence(tm, origInputElems, maxBytes); err != nil {
		return nil, nil, nil, false, err
	}

	rebuiltTools, toolsRewritten, err := serializeAdaptedResponsesTools(
		topEntries,
		origins,
		coords,
		syntheticReq.Tools,
		maxBytes,
		needCustom,
		needNamespace,
		needSearch,
	)
	if err != nil {
		return nil, nil, nil, false, err
	}
	if toolsRewritten || injectedFromInherited || liftedAdditionalTools {
		encTools, err := wirejson.EncodeRawArray(rebuiltTools)
		if err != nil {
			return nil, nil, nil, false, err
		}
		scope = scope.Set("tools", encTools)
		changed = true
	}

	// Merge non-conflicting inherited mappings into inputTM when explicit tools[]
	// replaced an earlier turn's session tools so historical calls in input[]
	// still lower cleanly while returned tm tracks only the active turn's tools.
	inputTM := tm
	if toolsPresent && !injectedFromInherited && inherited != nil {
		inputTM = mergeInheritedForHistoryRewrite(tm, inherited)
	}

	if hasInputItems {
		rebuiltIn, inChanged, inLosses, err := rewriteResponsesRawInputItems(
			inputElems,
			origInputIndices,
			inputTM,
			maxBytes,
			needCustom,
			needNamespace,
			needSearch,
		)
		if err != nil {
			return nil, nil, nil, false, err
		}
		if inChanged || liftedAdditionalTools {
			updatedScope, encErr := writeRebuiltInputOnScope(scope, rebuiltIn, singleObjectInput)
			if encErr != nil {
				return nil, nil, nil, false, encErr
			}
			scope = updatedScope
			changed = true
			losses = append(losses, inLosses...)
		}
	}

	tcUpdated, tcChanged, err := rewriteResponsesRawToolChoice(scope, tm, rebuiltTools, maxBytes, needCustom, needNamespace, needSearch, &losses)
	if err != nil {
		return nil, nil, nil, false, err
	}
	if tcChanged {
		scope = tcUpdated
		changed = true
	}

	if !tm.HasRestorations() && len(tm.DeclaredNamespaces) == 0 {
		return scope, nil, losses, changed, nil
	}
	tm.LoweredTools = cloneRawValueSlice(rebuiltTools)
	return scope, tm, losses, changed, nil
}

// appendInheritedAdditionalTools appends lifted additional_tools elements onto
// inherited session toolElems while skipping exact duplicate declarations from
// replayed WebSocket warmup or prior-turn input history. New declarations and
// conflicting shapes with the same name remain in the returned slice so
// downstream lowering and collision detection still enforce uniqueness.
func appendInheritedAdditionalTools(base, added []jsontext.Value) []jsontext.Value {
	baseTools, baseNS, _, _, err := parseRawResponsesToolsForLowering(base)
	if err != nil {
		// Preserve all inherited and newly lifted elements when pre-parsing base
		// fails so adaptResponsesScopeMembers's main parseRawResponsesToolsForLowering
		// call reports the authoritative JSON syntax error without losing added items.
		return append(base, added...)
	}
	seen := make(map[string]bool, len(baseTools))
	for _, t := range baseTools {
		if fp := inheritedToolFingerprint(t); fp != "" {
			seen[fp] = true
		}
	}
	seenNS := make(map[string]bool, len(baseNS))
	for _, ns := range baseNS {
		if ns.Name != "" {
			seenNS[ns.Name] = true
		}
	}

	out := base
	for _, el := range added {
		elTools, _, topEntries, origins, pErr := parseRawResponsesToolsForLowering([]jsontext.Value{el})
		if pErr != nil || len(topEntries) == 0 {
			// Retain malformed or unparsed additional_tools elements verbatim in out
			// so the subsequent lowering pass surfaces the exact tool decoding failure
			// rather than silently discarding invalid carrier entries.
			out = append(out, el)
			continue
		}
		if !topEntries[0].isNamespace {
			if len(elTools) == 1 {
				if fp := inheritedToolFingerprint(elTools[0]); fp != "" {
					if seen[fp] {
						continue
					}
					seen[fp] = true
				}
			}
			out = append(out, el)
			continue
		}

		nsName := topEntries[0].nsName
		if len(elTools) == 0 {
			if nsName != "" && seenNS[nsName] {
				continue
			}
			if nsName != "" {
				seenNS[nsName] = true
			}
			out = append(out, el)
			continue
		}

		var keptChildren []jsontext.Value
		for idx, ct := range elTools {
			fp := inheritedToolFingerprint(ct)
			if fp != "" && seen[fp] {
				continue
			}
			if fp != "" {
				seen[fp] = true
			}
			if idx < len(origins) && origins[idx].childIndex >= 0 && origins[idx].childIndex < len(topEntries[0].rawChildren) {
				keptChildren = append(keptChildren, topEntries[0].rawChildren[origins[idx].childIndex])
			}
		}
		if len(keptChildren) == 0 {
			continue
		}
		if len(keptChildren) == len(topEntries[0].rawChildren) {
			out = append(out, el)
			continue
		}
		if m, mErr := wirejson.ParseOrderedObject(el); mErr == nil {
			if encArr, aErr := wirejson.EncodeRawArray(keptChildren); aErr == nil {
				m = m.Set(topEntries[0].childKey, encArr)
				if rebuiltEl, rErr := m.Encode(); rErr == nil {
					out = append(out, rebuiltEl)
					continue
				}
			}
		}
		// Retain the original namespace wrapper when partial child re-encoding fails
		// so surviving novel or conflicting child declarations are never dropped before
		// downstream lowering and collision validation run.
		out = append(out, el)
	}
	return out
}

// inheritedToolFingerprint returns a canonical identity key combining tool kind,
// namespace, bare name, and normalized schema or grammar shape for deduplicating
// replayed WebSocket additional_tools items against inherited session tools.
// Unnamed function or custom tools, hosted items with nil raw payloads, and
// unrecognized ToolKind values return an empty string so callers skip seen-map
// deduplication and preserve those entries untouched.
func inheritedToolFingerprint(t ir.Tool) string {
	switch t.Kind {
	case ir.ToolClientSearch:
		return "search"
	case ir.ToolFunction:
		if t.Name == "" {
			return ""
		}
		return "fn\x00" + t.Namespace + "\x00" + t.Name + "\x00" +
			fingerprintIRToolShape(ir.ToolFunction, t.Name, t.Description, t.InputSchema, t.Strict)
	case ir.ToolCustom:
		if t.Name == "" {
			return ""
		}
		return "custom\x00" + t.Namespace + "\x00" + t.Name + "\x00" +
			fingerprintIRToolShape(ir.ToolCustom, t.Name, t.Description, t.Format, nil)
	case ir.ToolHosted:
		if t.Hosted == nil {
			return ""
		}
		return "hosted\x00" + string(bytes.TrimSpace(t.Hosted.Raw))
	default:
		return ""
	}
}

// writeRebuiltInputOnScope writes rebuiltIn back to scope["input"] as either a
// single JSON object when singleObject is true with one element, or a compact
// JSON array otherwise. Any encoding failure returns a non-nil error.
func writeRebuiltInputOnScope(
	scope wirejson.OrderedObject,
	rebuiltIn []jsontext.Value,
	singleObject bool,
) (wirejson.OrderedObject, error) {
	if singleObject && len(rebuiltIn) == 1 {
		return scope.Set("input", rebuiltIn[0]), nil
	}
	encIn, err := wirejson.EncodeRawArray(rebuiltIn)
	if err != nil {
		return nil, err
	}
	return scope.Set("input", encIn), nil
}

// mergeInheritedForHistoryRewrite returns a detached ToolMap combining active
// declarations with non-conflicting inherited namespace and custom call
// mappings. Active FunctionTools take precedence and shadow inherited entries
// sharing the same upstream identifier.
func mergeInheritedForHistoryRewrite(active, inherited *ToolMap) *ToolMap {
	merged := active.Clone()
	if merged == nil {
		merged = &ToolMap{}
	}
	if inherited == nil {
		return merged
	}
	if merged.CustomTools == nil && len(inherited.CustomTools) > 0 {
		merged.CustomTools = make(map[string]bool, len(inherited.CustomTools))
	}
	for k, v := range inherited.CustomTools {
		if !merged.FunctionTools[k] {
			merged.CustomTools[k] = v
		}
	}
	if merged.CustomNames == nil && len(inherited.CustomNames) > 0 {
		merged.CustomNames = make(map[string]NamespacedName, len(inherited.CustomNames))
	}
	for k, ident := range inherited.CustomNames {
		if _, exists := merged.CustomNames[k]; !exists && !merged.FunctionTools[k] {
			merged.CustomNames[k] = ident
		}
	}
	if merged.ScopedCustom == nil && len(inherited.ScopedCustom) > 0 {
		merged.ScopedCustom = make(map[NamespacedName]NamespacedName, len(inherited.ScopedCustom))
	}
	for k, ident := range inherited.ScopedCustom {
		if _, exists := merged.ScopedCustom[k]; !exists {
			merged.ScopedCustom[k] = ident
		}
	}
	if merged.CallNames == nil && len(inherited.CallNames) > 0 {
		merged.CallNames = make(map[NamespacedName]string, len(inherited.CallNames))
	}
	for ident, up := range inherited.CallNames {
		if _, exists := merged.CallNames[ident]; !exists && !merged.FunctionTools[up] {
			merged.CallNames[ident] = up
		}
	}
	if merged.NamespaceTools == nil && len(inherited.NamespaceTools) > 0 {
		merged.NamespaceTools = make(map[string]NamespacedName, len(inherited.NamespaceTools))
	}
	for up, ident := range inherited.NamespaceTools {
		if _, exists := merged.NamespaceTools[up]; !exists && !merged.FunctionTools[up] {
			merged.NamespaceTools[up] = ident
		}
	}
	return merged
}

// rebuildClientToolsFromInherited reconstructs client-shaped tool JSON items
// from inherited.LoweredTools and inherited identity maps for WebSocket
// continuation turns that omit tools[]. Non-object entries and unmapped
// function or hosted declarations return independent byte clones.
//
// Proxy tool_search functions revert to tool_search declarations, custom
// functions restore their original unsanitized client names and optional
// namespace wrappers, and flattened or preserved namespace containers restore
// child identities so lowerTools reproduces identical mappings.
func rebuildClientToolsFromInherited(lowered []jsontext.Value, inherited *ToolMap) ([]jsontext.Value, error) {
	out := make([]jsontext.Value, 0, len(lowered))
	for _, raw := range lowered {
		if raw.Kind() != '{' {
			out = append(out, jsontext.Value(bytes.Clone(raw)))
			continue
		}
		m, err := wirejson.ParseOrderedObject(raw)
		if err != nil {
			return nil, err
		}
		typ, _ := m.String("type")
		typ = strings.TrimSpace(typ)
		name, _ := m.String("name")
		name = strings.TrimSpace(name)

		if typ == "namespace" {
			rebuiltNS, nsErr := rebuildInheritedNamespaceEntry(raw, m, name, inherited)
			if nsErr != nil {
				return nil, nsErr
			}
			out = append(out, rebuiltNS)
			continue
		}

		switch {
		case inherited.IsToolSearchProxy(name):
			tsMembers := wirejson.OrderedObject{{Name: "type", Value: wirejson.MarshalString("tool_search")}}
			if rawDesc, hasDesc := m.Find("description"); hasDesc {
				tsMembers = append(tsMembers, wirejson.Member{Name: "description", Value: rawDesc})
			}
			ts, err := tsMembers.Encode()
			if err != nil {
				return nil, err
			}
			out = append(out, ts)

		case inherited.IsCustomTool(name):
			orig, _ := inherited.LookupCustomTool(name)
			m = m.SetString("type", "custom")
			if orig.Name != "" {
				m = m.SetString("name", orig.Name)
			}
			m = m.Delete("parameters")
			childEnc, err := m.Encode()
			if err != nil {
				return nil, err
			}
			if orig.Namespace == "" {
				out = append(out, childEnc)
				continue
			}
			childArr, err := wirejson.EncodeRawArray([]jsontext.Value{childEnc})
			if err != nil {
				return nil, err
			}
			nsObj, err := wirejson.OrderedObject{
				{Name: "type", Value: wirejson.MarshalString("namespace")},
				{Name: "name", Value: wirejson.MarshalString(orig.Namespace)},
				{Name: "tools", Value: childArr},
			}.Encode()
			if err != nil {
				return nil, err
			}
			out = append(out, nsObj)

		case inherited.NamespaceTools[name].Namespace != "" && !inherited.FunctionTools[name]:
			ident := inherited.NamespaceTools[name]
			m = m.SetString("type", "function")
			m = m.SetString("name", ident.Name)
			childEnc, err := m.Encode()
			if err != nil {
				return nil, err
			}
			childArr, err := wirejson.EncodeRawArray([]jsontext.Value{childEnc})
			if err != nil {
				return nil, err
			}
			nsObj, err := wirejson.OrderedObject{
				{Name: "type", Value: wirejson.MarshalString("namespace")},
				{Name: "name", Value: wirejson.MarshalString(ident.Namespace)},
				{Name: "tools", Value: childArr},
			}.Encode()
			if err != nil {
				return nil, err
			}
			out = append(out, nsObj)

		default:
			out = append(out, jsontext.Value(bytes.Clone(raw)))
		}
	}
	return out, nil
}

// rebuildInheritedNamespaceEntry restores lowered custom child declarations
// inside a preserved namespace wrapper stored in inherited.LoweredTools.
// Namespaces with no lowered custom children return a detached clone of raw.
func rebuildInheritedNamespaceEntry(
	raw jsontext.Value,
	m wirejson.OrderedObject,
	nsName string,
	inherited *ToolMap,
) (jsontext.Value, error) {
	if inherited == nil || len(inherited.ScopedCustom) == 0 {
		return jsontext.Value(bytes.Clone(raw)), nil
	}
	childKey := "tools"
	childrenRaw, hasTools := m.Find("tools")
	if !hasTools || childrenRaw.Kind() != '[' {
		childKey = "children"
		childrenRaw, _ = m.Find("children")
	}
	if len(childrenRaw) == 0 || childrenRaw.Kind() != '[' {
		return jsontext.Value(bytes.Clone(raw)), nil
	}
	chElems, err := wirejson.ParseRawArray(childrenRaw)
	if err != nil {
		return nil, err
	}
	anyChanged := false
	rebuiltChildren := make([]jsontext.Value, len(chElems))
	for i, ch := range chElems {
		if ch.Kind() != '{' {
			rebuiltChildren[i] = ch
			continue
		}
		cm, cErr := wirejson.ParseOrderedObject(ch)
		if cErr != nil {
			return nil, cErr
		}
		cName, _ := cm.String("name")
		orig, isScopedCustom := inherited.LookupCustomCall(nsName, strings.TrimSpace(cName))
		if !isScopedCustom {
			rebuiltChildren[i] = ch
			continue
		}
		cm = cm.SetString("type", "custom")
		if orig.Name != "" {
			cm = cm.SetString("name", orig.Name)
		}
		cm = cm.Delete("parameters")
		encCh, cErr := cm.Encode()
		if cErr != nil {
			return nil, cErr
		}
		rebuiltChildren[i] = encCh
		anyChanged = true
	}
	if !anyChanged {
		return jsontext.Value(bytes.Clone(raw)), nil
	}
	encArr, err := wirejson.EncodeRawArray(rebuiltChildren)
	if err != nil {
		return nil, err
	}
	m = m.Set(childKey, encArr)
	return m.Encode()
}

// parseRawResponsesToolsForLowering extracts IR Tool and Namespace slices from
// rawTools alongside top-level container descriptors and per-IR-slot
// rawToolOrigin records so untouched tools, namespace wrappers, and lowered
// child objects retain all original JSON members and numeric tokens.
// Unrecognized tool types stay wrapped as ToolHosted opaque items.
func parseRawResponsesToolsForLowering(
	rawTools []jsontext.Value,
) ([]ir.Tool, []ir.Namespace, []rawTopToolEntry, []rawToolOrigin, error) {
	var tools []ir.Tool
	var namespaces []ir.Namespace
	topEntries := make([]rawTopToolEntry, len(rawTools))
	var origins []rawToolOrigin

	for topIdx, raw := range rawTools {
		topEntries[topIdx] = rawTopToolEntry{raw: raw}
		if raw.Kind() != '{' {
			origins = append(origins, rawToolOrigin{raw: raw, topIndex: topIdx})
			tools = append(tools, ir.Tool{
				Kind:   ir.ToolHosted,
				Hosted: &ir.OpaqueItem{Origin: protocol.ProtocolOpenAIResponses, Raw: raw},
			})
			continue
		}
		m, err := wirejson.ParseOrderedObject(raw)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		typ, _ := m.String("type")
		typ = strings.TrimSpace(typ)
		name, _ := m.String("name")
		name = strings.TrimSpace(name)
		desc, _ := m.String("description")
		deferPtr := readMemberBoolPtr(m, "defer_loading")
		strictPtr := readMemberBoolPtr(m, "strict")

		switch typ {
		case "function":
			params, _ := m.Find("parameters")
			origins = append(origins, rawToolOrigin{raw: raw, topIndex: topIdx})
			tools = append(tools, ir.Tool{
				Kind:         ir.ToolFunction,
				Name:         name,
				Description:  desc,
				InputSchema:  params,
				Strict:       strictPtr,
				DeferLoading: deferPtr,
			})
		case "custom":
			format, _ := m.Find("format")
			origins = append(origins, rawToolOrigin{raw: raw, topIndex: topIdx})
			tools = append(tools, ir.Tool{
				Kind:         ir.ToolCustom,
				Name:         name,
				Description:  desc,
				Format:       format,
				DeferLoading: deferPtr,
			})
		case "tool_search":
			origins = append(origins, rawToolOrigin{raw: raw, topIndex: topIdx})
			tools = append(tools, ir.Tool{
				Kind:         ir.ToolClientSearch,
				Name:         name,
				Description:  desc,
				Strict:       strictPtr,
				DeferLoading: deferPtr,
			})
		case "namespace":
			topEntries[topIdx].isNamespace = true
			topEntries[topIdx].nsName = name
			if name != "" {
				namespaces = append(namespaces, ir.Namespace{
					Name:         name,
					Description:  desc,
					DeferLoading: deferPtr,
				})
			}
			childKey := "tools"
			childrenRaw, hasTools := m.Find("tools")
			if !hasTools || childrenRaw.Kind() != '[' {
				if altRaw, hasAlt := m.Find("children"); hasAlt && altRaw.Kind() == '[' {
					childKey = "children"
					childrenRaw = altRaw
				}
			}
			topEntries[topIdx].childKey = childKey
			if len(childrenRaw) > 0 && childrenRaw.Kind() == '[' {
				chElems, err := wirejson.ParseRawArray(childrenRaw)
				if err != nil {
					return nil, nil, nil, nil, err
				}
				topEntries[topIdx].rawChildren = chElems
				for childIdx, ch := range chElems {
					if ch.Kind() != '{' {
						continue
					}
					cm, err := wirejson.ParseOrderedObject(ch)
					if err != nil {
						return nil, nil, nil, nil, err
					}
					cType, _ := cm.String("type")
					cName, _ := cm.String("name")
					cName = strings.TrimSpace(cName)
					cDesc, _ := cm.String("description")
					cDefer := readMemberBoolPtr(cm, "defer_loading")
					cStrict := readMemberBoolPtr(cm, "strict")
					switch strings.TrimSpace(cType) {
					case "function":
						cParams, _ := cm.Find("parameters")
						origins = append(origins, rawToolOrigin{
							raw:           ch,
							fromNamespace: true,
							topIndex:      topIdx,
							childIndex:    childIdx,
						})
						tools = append(tools, ir.Tool{
							Kind:         ir.ToolFunction,
							Namespace:    name,
							Name:         cName,
							Description:  cDesc,
							InputSchema:  cParams,
							Strict:       cStrict,
							DeferLoading: cDefer,
						})
					case "custom":
						cFmt, _ := cm.Find("format")
						origins = append(origins, rawToolOrigin{
							raw:           ch,
							fromNamespace: true,
							topIndex:      topIdx,
							childIndex:    childIdx,
						})
						tools = append(tools, ir.Tool{
							Kind:         ir.ToolCustom,
							Namespace:    name,
							Name:         cName,
							Description:  cDesc,
							Format:       cFmt,
							DeferLoading: cDefer,
						})
					}
				}
			}
		default:
			origins = append(origins, rawToolOrigin{raw: raw, topIndex: topIdx})
			tools = append(tools, ir.Tool{
				Kind:         ir.ToolHosted,
				Name:         name,
				DeferLoading: deferPtr,
				Hosted:       &ir.OpaqueItem{Origin: protocol.ProtocolOpenAIResponses, Type: typ, Raw: raw},
			})
		}
	}
	return tools, namespaces, topEntries, origins, nil
}

// extractToolSearchMessagesFromRawInput extracts completed tool_search_output
// tool arrays from inputElems into synthetic RoleTool messages so lowerTools
// promotes discovered declarations into active tools. Incomplete, failed, or
// non-array items are skipped without failing request adaptation.
func extractToolSearchMessagesFromRawInput(inputElems []jsontext.Value) []ir.Message {
	var msgs []ir.Message
	for _, item := range inputElems {
		if item.Kind() != '{' {
			continue
		}
		m, err := wirejson.ParseOrderedObject(item)
		if err != nil {
			continue
		}
		typ, _ := m.String("type")
		if strings.TrimSpace(typ) != "tool_search_output" {
			continue
		}
		if _, hasStatus := m.Find("status"); hasStatus {
			statusStr, ok := m.String("status")
			if !ok || strings.TrimSpace(statusStr) != "completed" {
				continue
			}
		}
		rawDisc, ok := m.Find("tools")
		if !ok || rawDisc.Kind() != '[' {
			continue
		}
		callID, _ := m.String("call_id")
		msgs = append(msgs, ir.Message{
			Role: ir.RoleTool,
			Parts: []ir.Part{{
				Kind: ir.PartToolResult,
				Result: &ir.ToolResult{
					CallID:  callID,
					Tool:    ir.ToolRef{Kind: ir.ToolClientSearch},
					Content: []ir.Part{{Kind: ir.PartText, Text: string(rawDisc)}},
				},
			}},
		})
	}
	return msgs
}

// serializeAdaptedResponsesTools serializes loweredIR using topEntries,
// origins, and coords so untouched top-level function, hosted, and preserved
// namespace tools stay byte-for-byte identical across empty, single-child, and
// multi-child groups. It reports whether any tools[] element changed.
//
// When needNamespace is true, namespace wrappers flatten into top-level
// functions while updating only modified JSON members on each child object.
// When needNamespace is false, outer namespace containers keep their raw JSON
// unless a child custom tool lowered, defer_loading stripped, or discoveries
// appended into that group.
func serializeAdaptedResponsesTools(
	topEntries []rawTopToolEntry,
	origins []rawToolOrigin,
	coords *sourceCoords,
	loweredIR []ir.Tool,
	maxBytes int,
	needCustom, needNamespace, needSearch bool,
) ([]jsontext.Value, bool, error) {
	needStripDefer := needSearch && !hasClientSearchTool(loweredIR)
	if !needNamespace {
		return serializeNamespacePreservingTools(
			topEntries,
			origins,
			coords,
			loweredIR,
			maxBytes,
			needStripDefer,
			needCustom,
			needSearch,
		)
	}

	changed := len(loweredIR) != len(origins)
	for _, top := range topEntries {
		if top.isNamespace {
			changed = true
			break
		}
	}
	out := make([]jsontext.Value, 0, len(loweredIR))

	for i, lt := range loweredIR {
		srcIdx := coords.origToolIndex(i)
		if srcIdx >= 0 && srcIdx < len(origins) {
			orig := origins[srcIdx]
			if orig.fromNamespace {
				changed = true
			}
			rendered, itemChanged, handled, err := renderOriginBackedTool(
				orig.raw,
				lt,
				needStripDefer,
				needCustom,
				needSearch,
			)
			if err != nil {
				return nil, false, err
			}
			if handled {
				if itemChanged {
					changed = true
				}
				out = append(out, rendered)
				continue
			}
		}

		changed = true
		enc, err := marshalIRToolAsResponsesWire(lt, maxBytes, true)
		if err != nil {
			return nil, false, err
		}
		out = append(out, enc)
	}
	return out, changed, nil
}

// serializeNamespacePreservingTools serializes loweredIR when the target
// dialect natively supports namespace wrappers (needNamespace is false).
// Untouched empty, single-child, and multi-child namespace containers retain
// their exact raw JSON bytes without marking tools[] rewritten.
//
// Groups whose child custom tools lowered, whose defer_loading flags stripped,
// or whose tool_search discoveries promoted into an existing namespace rewrite
// only their affected child array or outer members in place. Newly discovered
// namespaces append as trailing namespace objects in discovery order.
func serializeNamespacePreservingTools(
	topEntries []rawTopToolEntry,
	origins []rawToolOrigin,
	coords *sourceCoords,
	loweredIR []ir.Tool,
	maxBytes int,
	needStripDefer, needCustom, needSearch bool,
) ([]jsontext.Value, bool, error) {
	changed := false
	topPresent := make([]bool, len(topEntries))
	topRendered := make([]jsontext.Value, len(topEntries))
	nsChildren := make([][]jsontext.Value, len(topEntries))
	nsChanged := make([]bool, len(topEntries))
	for g, top := range topEntries {
		if top.isNamespace && len(top.rawChildren) > 0 {
			nsChildren[g] = slices.Clone(top.rawChildren)
		}
	}

	var promotedTop []jsontext.Value
	promotedByNS := make(map[string][]jsontext.Value)
	var promotedNSOrder []string

	for i, lt := range loweredIR {
		srcIdx := coords.origToolIndex(i)
		if srcIdx >= 0 && srcIdx < len(origins) {
			orig := origins[srcIdx]
			rendered, itemChanged, handled, err := renderOriginBackedTool(
				orig.raw,
				lt,
				needStripDefer,
				needCustom,
				needSearch,
			)
			if err != nil {
				return nil, false, err
			}
			if !handled {
				rendered, err = marshalIRToolAsResponsesWire(lt, maxBytes, false)
				if err != nil {
					return nil, false, err
				}
				itemChanged = true
			}
			if orig.fromNamespace {
				if orig.topIndex >= 0 && orig.topIndex < len(nsChildren) &&
					orig.childIndex >= 0 && orig.childIndex < len(nsChildren[orig.topIndex]) {
					nsChildren[orig.topIndex][orig.childIndex] = rendered
					if itemChanged {
						nsChanged[orig.topIndex] = true
						changed = true
					}
				}
			} else if orig.topIndex >= 0 && orig.topIndex < len(topEntries) {
				topPresent[orig.topIndex] = true
				topRendered[orig.topIndex] = rendered
				if itemChanged {
					changed = true
				}
			}
			continue
		}

		changed = true
		enc, err := marshalIRToolAsResponsesWire(lt, maxBytes, false)
		if err != nil {
			return nil, false, err
		}
		if lt.Namespace == "" {
			promotedTop = append(promotedTop, enc)
		} else {
			if _, seen := promotedByNS[lt.Namespace]; !seen {
				promotedNSOrder = append(promotedNSOrder, lt.Namespace)
			}
			promotedByNS[lt.Namespace] = append(promotedByNS[lt.Namespace], enc)
		}
	}

	out := make([]jsontext.Value, 0, len(topEntries)+len(promotedTop)+len(promotedNSOrder))
	for g, top := range topEntries {
		if !top.isNamespace {
			if !topPresent[g] {
				changed = true
				continue
			}
			out = append(out, topRendered[g])
			continue
		}

		childrenSlice := nsChildren[g]
		if extraPromoted := promotedByNS[top.nsName]; len(extraPromoted) > 0 {
			childrenSlice = append(childrenSlice, extraPromoted...)
			nsChanged[g] = true
			changed = true
			delete(promotedByNS, top.nsName)
		}

		outerM, mErr := wirejson.ParseOrderedObject(top.raw)
		if mErr != nil {
			return nil, false, mErr
		}
		_, hasOuterDefer := outerM.Find("defer_loading")
		stripOuterDefer := needStripDefer && hasOuterDefer
		if !nsChanged[g] && !stripOuterDefer {
			out = append(out, top.raw)
			continue
		}

		if nsChanged[g] {
			encChildren, cErr := wirejson.EncodeRawArray(childrenSlice)
			if cErr != nil {
				return nil, false, cErr
			}
			key := top.childKey
			if key == "" {
				key = "tools"
			}
			outerM = outerM.Set(key, encChildren)
		}
		if stripOuterDefer {
			outerM = outerM.Delete("defer_loading")
		}
		encNS, encErr := outerM.Encode()
		if encErr != nil {
			return nil, false, encErr
		}
		out = append(out, encNS)
		changed = true
	}

	out = append(out, promotedTop...)
	for _, nsName := range promotedNSOrder {
		rem := promotedByNS[nsName]
		if len(rem) == 0 {
			continue
		}
		encArr, err := wirejson.EncodeRawArray(rem)
		if err != nil {
			return nil, false, err
		}
		encNS, err := wirejson.OrderedObject{
			{Name: "type", Value: wirejson.MarshalString("namespace")},
			{Name: "name", Value: wirejson.MarshalString(nsName)},
			{Name: "tools", Value: encArr},
		}.Encode()
		if err != nil {
			return nil, false, err
		}
		out = append(out, encNS)
	}
	return out, changed, nil
}

// renderOriginBackedTool updates origRaw in place to match lowered IR tool lt
// while keeping untouched JSON members verbatim. Unrecognized origin transitions
// return handled=false so callers fall back to marshalIRToolAsResponsesWire.
func renderOriginBackedTool(
	origRaw jsontext.Value,
	lt ir.Tool,
	needStripDefer, needCustom, needSearch bool,
) (jsontext.Value, bool, bool, error) {
	if lt.Kind == ir.ToolHosted {
		if needStripDefer && origRaw.Kind() == '{' {
			if m, err := wirejson.ParseOrderedObject(origRaw); err == nil {
				if _, hasD := m.Find("defer_loading"); hasD {
					m = m.Delete("defer_loading")
					enc, encErr := m.Encode()
					if encErr != nil {
						return nil, false, false, encErr
					}
					return enc, true, true, nil
				}
			}
		}
		return origRaw, false, true, nil
	}
	if origRaw.Kind() != '{' {
		return nil, false, false, nil
	}
	m, err := wirejson.ParseOrderedObject(origRaw)
	if err != nil {
		return nil, false, false, nil
	}
	origType, _ := m.String("type")
	origType = strings.TrimSpace(origType)
	origName, _ := m.String("name")
	origName = strings.TrimSpace(origName)

	switch {
	case origType == "function" && lt.Kind == ir.ToolFunction:
		itemChanged := false
		if lt.Name != origName {
			m = m.SetString("name", lt.Name)
			itemChanged = true
		}
		if needStripDefer {
			if _, hasD := m.Find("defer_loading"); hasD {
				m = m.Delete("defer_loading")
				itemChanged = true
			}
		}
		if !itemChanged {
			return origRaw, false, true, nil
		}
		enc, encErr := m.Encode()
		if encErr != nil {
			return nil, false, false, encErr
		}
		return enc, true, true, nil

	case origType == "custom" && needCustom && lt.Kind == ir.ToolFunction:
		m = m.SetString("type", "function")
		m = m.SetString("name", lt.Name)
		m = m.Set("parameters", jsontext.Value(ir.CustomToolInputSchemaJSON))
		m = m.Delete("format")
		if needStripDefer {
			m = m.Delete("defer_loading")
		}
		enc, encErr := m.Encode()
		if encErr != nil {
			return nil, false, false, encErr
		}
		return enc, true, true, nil

	case origType == "custom" && !needCustom && lt.Kind == ir.ToolCustom:
		itemChanged := false
		if lt.Name != origName {
			m = m.SetString("name", lt.Name)
			itemChanged = true
		}
		if needStripDefer {
			if _, hasD := m.Find("defer_loading"); hasD {
				m = m.Delete("defer_loading")
				itemChanged = true
			}
		}
		if !itemChanged {
			return origRaw, false, true, nil
		}
		enc, encErr := m.Encode()
		if encErr != nil {
			return nil, false, false, encErr
		}
		return enc, true, true, nil

	case origType == "tool_search" && !needSearch:
		return origRaw, false, true, nil
	}
	return nil, false, false, nil
}

// marshalIRToolAsResponsesWire serializes one lowered or promoted ir.Tool into
// a Responses tools[] JSON object within maxBytes while preserving carried
// extension fields. Hosted tools with raw wire bytes return a detached clone,
// and flattenNamespace controls whether t.Namespace prefixes t.Name.
func marshalIRToolAsResponsesWire(t ir.Tool, maxBytes int, flattenNamespace bool) (jsontext.Value, error) {
	if t.Kind == ir.ToolHosted && t.Hosted != nil && len(t.Hosted.Raw) > 0 {
		return jsontext.Value(bytes.Clone(t.Hosted.Raw)), nil
	}
	name := t.Name
	if flattenNamespace && t.Namespace != "" {
		name = ir.FlattenNamespaceToolName(t.Namespace, name, maxBytes)
	}
	switch t.Kind {
	case ir.ToolCustom:
		members := wirejson.OrderedObject{
			{Name: "type", Value: wirejson.MarshalString("custom")},
			{Name: "name", Value: wirejson.MarshalString(name)},
		}
		if t.Description != "" {
			members = append(members, wirejson.Member{Name: "description", Value: wirejson.MarshalString(t.Description)})
		}
		if len(t.Format) > 0 {
			members = append(members, wirejson.Member{Name: "format", Value: t.Format})
		}
		if t.DeferLoading != nil {
			members = append(members, wirejson.Member{Name: "defer_loading", Value: marshalBoolRaw(*t.DeferLoading)})
		}
		members = appendSortedExtraMembers(members, t.Extra)
		return members.Encode()

	case ir.ToolClientSearch:
		members := wirejson.OrderedObject{
			{Name: "type", Value: wirejson.MarshalString("tool_search")},
		}
		if t.Description != "" {
			members = append(members, wirejson.Member{Name: "description", Value: wirejson.MarshalString(t.Description)})
		}
		members = appendSortedExtraMembers(members, t.Extra)
		return members.Encode()

	default:
		members := wirejson.OrderedObject{
			{Name: "type", Value: wirejson.MarshalString("function")},
			{Name: "name", Value: wirejson.MarshalString(name)},
		}
		if t.Description != "" {
			members = append(members, wirejson.Member{Name: "description", Value: wirejson.MarshalString(t.Description)})
		}
		if len(t.InputSchema) > 0 {
			members = append(members, wirejson.Member{Name: "parameters", Value: t.InputSchema})
		}
		if t.Strict != nil {
			members = append(members, wirejson.Member{Name: "strict", Value: marshalBoolRaw(*t.Strict)})
		}
		if t.DeferLoading != nil {
			members = append(members, wirejson.Member{Name: "defer_loading", Value: marshalBoolRaw(*t.DeferLoading)})
		}
		members = appendSortedExtraMembers(members, t.Extra)
		return members.Encode()
	}
}

// appendSortedExtraMembers appends non-colliding extension entries from extra
// onto members in deterministic lexical key order without direct map indexing.
// Zero Extra values or keys already present on members are skipped.
func appendSortedExtraMembers(members wirejson.OrderedObject, extra ir.Extra) wirejson.OrderedObject {
	if extra.IsZero() {
		return members
	}
	var pairs wirejson.OrderedObject
	for k, v := range extra.Members {
		if _, exists := members.Find(k); !exists {
			pairs = append(pairs, wirejson.Member{Name: k, Value: v})
		}
	}
	slices.SortFunc(pairs, func(a, b wirejson.Member) int {
		return strings.Compare(a.Name, b.Name)
	})
	return append(members, pairs...)
}

// isPermissiveJSONObject reports whether trimmed is a single syntactically
// complete JSON object under jsontext.AllowInvalidUTF8(true) and
// jsontext.AllowDuplicateNames(true). Non-object scalars, arrays, or raw SSE
// keepalives return false, while duplicate-key objects enter wirejson.ParseOrderedObject
// to surface a structured duplicate-key error.
func isPermissiveJSONObject(trimmed []byte) bool {
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return false
	}
	dec := jsontext.NewDecoder(bytes.NewReader(trimmed), jsontext.AllowInvalidUTF8(true), jsontext.AllowDuplicateNames(true))
	if _, err := dec.ReadValue(); err != nil {
		return false
	}
	_, tailErr := dec.ReadToken()
	return errors.Is(tailErr, io.EOF)
}

// readMemberInt64 decodes a signed 64-bit integer JSON member named key from
// members. Missing keys, non-numeric JSON tokens, fractional literals, or
// values outside int64 range return (0, false).
func readMemberInt64(members wirejson.OrderedObject, key string) (int64, bool) {
	raw, ok := members.Find(key)
	if !ok || len(raw) == 0 || raw.Kind() != '0' {
		return 0, false
	}
	v, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

// readMemberBoolPtr decodes an optional boolean JSON member named key from
// members into a newly allocated boolean pointer. Missing keys, null values, or
// non-boolean JSON tokens return nil.
func readMemberBoolPtr(members wirejson.OrderedObject, key string) *bool {
	raw, ok := members.Find(key)
	if !ok || len(raw) == 0 {
		return nil
	}
	switch raw.Kind() {
	case 't':
		v := true
		return &v
	case 'f':
		v := false
		return &v
	default:
		return nil
	}
}

// marshalBoolRaw returns the raw JSON boolean literal bytes for v.
func marshalBoolRaw(v bool) jsontext.Value {
	if v {
		return jsontext.Value("true")
	}
	return jsontext.Value("false")
}

// cloneRawValueSlice returns an independent deep copy of every raw JSON element
// in in so callers cannot mutate cached declarations. Empty inputs return nil
// so ToolMap.LoweredTools omits empty arrays during JSON serialization.
func cloneRawValueSlice(in []jsontext.Value) []jsontext.Value {
	if len(in) == 0 {
		return nil
	}
	out := make([]jsontext.Value, len(in))
	for i, v := range in {
		out[i] = jsontext.Value(bytes.Clone(v))
	}
	return out
}
