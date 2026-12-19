package convert

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
)

// tools_responses_rewrite.go rewrites Responses raw input history items and
// tool_choice selectors for lowered client tools and restores raw response
// envelopes and output arrays back to their original client tool identities.

// collectResponsesInputHistoryMap extracts declaration evidence from
// additional_tools and tool_search_output items when tools[] is absent or
// explicitly reset. Non-nil inherited mappings merge afterward and return an
// error if historical declarations conflict with inherited session identities.
func collectResponsesInputHistoryMap(
	inputElems []jsontext.Value,
	inherited *ToolMap,
	maxBytes int,
) (*ToolMap, error) {
	tm := &ToolMap{
		CustomTools:        make(map[string]bool),
		CustomNames:        make(map[string]NamespacedName),
		ScopedCustom:       make(map[NamespacedName]NamespacedName),
		NamespaceTools:     make(map[string]NamespacedName),
		CallNames:          make(map[NamespacedName]string),
		FunctionTools:      make(map[string]bool),
		DeclaredNamespaces: make(map[string]bool),
	}
	if err := mergeRawHistoryIdentityEvidence(tm, inputElems, maxBytes); err != nil {
		return nil, err
	}
	if inherited != nil {
		maps.Copy(tm.CustomTools, inherited.CustomTools)
		maps.Copy(tm.CustomNames, inherited.CustomNames)
		maps.Copy(tm.ScopedCustom, inherited.ScopedCustom)
		if inherited.ToolSearch {
			tm.ToolSearch = true
		}
		for ident, up := range inherited.CallNames {
			if cur, exists := tm.CallNames[ident]; exists && cur != up {
				return nil, fmt.Errorf("historical tool identity conflicts with inherited mapping")
			}
			tm.CallNames[ident] = up
		}
		for up, ident := range inherited.NamespaceTools {
			if cur, exists := tm.NamespaceTools[up]; exists && cur != ident {
				return nil, fmt.Errorf("historical upstream tool name conflicts with inherited mapping")
			}
			tm.NamespaceTools[up] = ident
		}
		maps.Copy(tm.DeclaredNamespaces, inherited.DeclaredNamespaces)
	}
	return tm, nil
}

// mergeRawHistoryIdentityEvidence registers tool declarations embedded in
// completed tool_search_output and additional_tools items into tm while
// rejecting executable name collisions against active tools. Incomplete search
// outputs, non-declaration items, and null tool arrays are skipped without
// mutating tm, whereas non-array tools fields return an error.
//
// Plain functions discovered through tool_search_output or additional_tools
// also register {Namespace: fnName, Name: fnName} aliases so Codex calls that
// repeat the function's own name in namespace resolve and restore cleanly.
func mergeRawHistoryIdentityEvidence(tm *ToolMap, inputElems []jsontext.Value, maxBytes int) error {
	if tm.CustomTools == nil {
		tm.CustomTools = make(map[string]bool)
	}
	if tm.CustomNames == nil {
		tm.CustomNames = make(map[string]NamespacedName)
	}
	if tm.NamespaceTools == nil {
		tm.NamespaceTools = make(map[string]NamespacedName)
	}
	if tm.CallNames == nil {
		tm.CallNames = make(map[NamespacedName]string)
	}
	if tm.FunctionTools == nil {
		tm.FunctionTools = make(map[string]bool)
	}
	if tm.DeclaredNamespaces == nil {
		tm.DeclaredNamespaces = make(map[string]bool)
	}

	owners := make(map[string]string)
	for up := range tm.FunctionTools {
		owners[up] = fmt.Sprintf("function:%q:%q", "", up)
	}
	for up := range tm.CustomTools {
		canon := NamespacedName{Name: up}
		if orig, ok := tm.CustomNames[up]; ok {
			canon = orig
		}
		owners[up] = fmt.Sprintf("custom:%q:%q", canon.Namespace, canon.Name)
	}
	for up, canon := range tm.NamespaceTools {
		if tm.FunctionTools[up] && canon.Namespace == canon.Name && canon.Name == up {
			owners[up] = fmt.Sprintf("function:%q:%q", "", up)
		} else {
			owners[up] = fmt.Sprintf("function:%q:%q", canon.Namespace, canon.Name)
		}
	}

	discoveredFunctions := make(map[string]bool)
	for _, item := range inputElems {
		if item.Kind() != '{' {
			continue
		}
		m, err := parseOrderedObject(item)
		if err != nil {
			continue
		}
		typ, _ := readMemberString(m, "type")
		typ = strings.TrimSpace(typ)
		if typ != "tool_search_output" && typ != "additional_tools" {
			continue
		}
		if typ == "tool_search_output" {
			if _, hasStatus := findRawMember(m, "status"); hasStatus {
				st, ok := readMemberString(m, "status")
				if !ok || strings.TrimSpace(st) != "completed" {
					continue
				}
			}
		}
		rawTools, ok := findRawMember(m, "tools")
		if !ok || rawTools.Kind() == 'n' {
			continue
		}
		if rawTools.Kind() != '[' {
			return fmt.Errorf("%s tools must be an array", typ)
		}
		var histTools []wireDiscoveredTool
		if err := unmarshalPermissive(rawTools, &histTools); err != nil {
			return err
		}
		for _, ht := range histTools {
			htType := strings.TrimSpace(ht.Type)
			htName := strings.TrimSpace(ht.Name)
			switch htType {
			case "namespace":
				if htName == "" {
					continue
				}
				tm.DeclaredNamespaces[htName] = true
				children := ht.Tools
				if len(children) == 0 {
					children = ht.Children
				}
				for _, ch := range children {
					cType := strings.TrimSpace(ch.Type)
					cName := strings.TrimSpace(ch.Name)
					if cName == "" {
						continue
					}
					switch cType {
					case "function":
						up := ir.FlattenNamespaceToolName(htName, cName, maxBytes)
						canon := NamespacedName{Namespace: htName, Name: cName}
						if canon.Namespace == defaultFunctionsNamespace {
							canon.Namespace = ""
						}
						owner := fmt.Sprintf("function:%q:%q", canon.Namespace, canon.Name)
						if prev, exists := owners[up]; exists && prev != owner {
							return fmt.Errorf("namespace tool %q/%q conflicts with upstream function name %q", htName, cName, up)
						}
						owners[up] = owner
						tm.CallNames[NamespacedName{Namespace: htName, Name: cName}] = up
						tm.NamespaceTools[up] = canon
						if canon.Namespace == "" {
							tm.CallNames[canon] = up
							tm.FunctionTools[up] = true
						}
					case "custom":
						up, _ := sanitizeExecutableToolName(ir.FlattenNamespaceToolName(htName, cName, maxBytes), maxBytes)
						canon := NamespacedName{Namespace: htName, Name: cName}
						if canon.Namespace == defaultFunctionsNamespace {
							canon.Namespace = ""
						}
						owner := fmt.Sprintf("custom:%q:%q", canon.Namespace, canon.Name)
						if prev, exists := owners[up]; exists && prev != owner {
							return fmt.Errorf("namespace custom tool %q/%q conflicts with upstream function name %q", htName, cName, up)
						}
						owners[up] = owner
						tm.CallNames[NamespacedName{Namespace: htName, Name: cName}] = up
					}
				}
			case "function":
				if htName == "" {
					continue
				}
				owner := fmt.Sprintf("function:%q:%q", "", htName)
				if prev, exists := owners[htName]; exists && prev != owner {
					return fmt.Errorf("tool %q conflicts with an existing converted tool identity", htName)
				}
				owners[htName] = owner
				tm.CallNames[NamespacedName{Name: htName}] = htName
				tm.CallNames[NamespacedName{Namespace: defaultFunctionsNamespace, Name: htName}] = htName
				tm.FunctionTools[htName] = true
				discoveredFunctions[htName] = true

			case "custom":
				if htName == "" {
					continue
				}
				sanitized, _ := sanitizeExecutableToolName(htName, maxBytes)
				owner := fmt.Sprintf("custom:%q:%q", "", htName)
				if prev, exists := owners[sanitized]; exists && prev != owner {
					return fmt.Errorf("tool %q conflicts with an existing converted tool identity", htName)
				}
				owners[sanitized] = owner
				tm.CallNames[NamespacedName{Name: htName}] = sanitized
				tm.CallNames[NamespacedName{Namespace: defaultFunctionsNamespace, Name: htName}] = sanitized
			}
		}
	}

	// Codex calls to plain functions discovered via tool_search_output or
	// additional_tools place the function's bare name in namespace; register that
	// self-qualified alias unless it collides with a declared namespace tool.
	for fnName := range discoveredFunctions {
		if !tm.FunctionTools[fnName] || fnName == defaultFunctionsNamespace {
			continue
		}
		ident := NamespacedName{Namespace: fnName, Name: fnName}
		if prev, exists := tm.CallNames[ident]; exists && prev != fnName {
			return fmt.Errorf("discovered function %q conflicts with a namespace tool of the same identity", fnName)
		}
		tm.CallNames[ident] = fnName
		tm.NamespaceTools[fnName] = ident
	}
	return nil
}

// rewriteResponsesRawInputItems lowers custom, search, and namespaced call and
// output items in inputElems while keeping all other items (such as compaction,
// raw reasoning tokens, and prompt_cache_breakpoint) byte-for-byte unchanged.
// Disappeared namespace calls receive deterministic collision-free replay names
// from allocateIRHistoryNames without mutating active restoration state in tm.
//
// It reports whether any element changed alongside original-coordinate input[i]
// LossToolLowered entries, and returns an error when historical replay names
// collide or tool_search_output omits a non-empty string call_id.
func rewriteResponsesRawInputItems(
	inputElems []jsontext.Value,
	origIndices []int,
	tm *ToolMap,
	maxBytes int,
	needCustom, needNamespace, needSearch bool,
) ([]jsontext.Value, bool, []ir.Loss, error) {
	var syntheticMsgs []ir.Message
	for _, item := range inputElems {
		if item.Kind() != '{' {
			continue
		}
		m, err := parseOrderedObject(item)
		if err != nil {
			continue
		}
		typ, _ := readMemberString(m, "type")
		switch strings.TrimSpace(typ) {
		case "function_call":
			ns, _ := readMemberString(m, "namespace")
			name, _ := readMemberString(m, "name")
			syntheticMsgs = append(syntheticMsgs, ir.Message{
				Role: ir.RoleAssistant,
				Parts: []ir.Part{{
					Kind: ir.PartToolCall,
					Call: &ir.ToolCall{Tool: ir.ToolRef{Kind: ir.ToolFunction, Namespace: ns, Name: name}},
				}},
			})
		case "custom_tool_call":
			ns, _ := readMemberString(m, "namespace")
			name, _ := readMemberString(m, "name")
			syntheticMsgs = append(syntheticMsgs, ir.Message{
				Role: ir.RoleAssistant,
				Parts: []ir.Part{{
					Kind: ir.PartToolCall,
					Call: &ir.ToolCall{Tool: ir.ToolRef{Kind: ir.ToolCustom, Namespace: ns, Name: name}},
				}},
			})
		}
	}
	historyNames, err := allocateIRHistoryNames(syntheticMsgs, tm, maxBytes, needNamespace, false)
	if err != nil {
		return nil, false, nil, err
	}

	var losses []ir.Loss
	changed := false
	out := make([]jsontext.Value, len(inputElems))

	for idx, item := range inputElems {
		if item.Kind() != '{' {
			out[idx] = item
			continue
		}
		m, err := parseOrderedObject(item)
		if err != nil {
			return nil, false, nil, err
		}
		typ, _ := readMemberString(m, "type")
		typ = strings.TrimSpace(typ)
		origIdx := idx
		if idx < len(origIndices) {
			origIdx = origIndices[idx]
		}
		iPath := fmt.Sprintf("input[%d]", origIdx)

		switch typ {
		case "custom_tool_call":
			if needCustom {
				name, _ := readMemberString(m, "name")
				trimmedName := strings.TrimSpace(name)
				ns, _ := readMemberString(m, "namespace")
				trimmedNS := strings.TrimSpace(ns)
				targetName := trimmedName
				if needNamespace {
					if trimmedNS != "" {
						targetName = ir.FlattenNamespaceToolName(trimmedNS, targetName, maxBytes)
					}
					m = deleteRawMember(m, "namespace")
				}
				sanitized, _ := sanitizeExecutableToolName(targetName, maxBytes)
				inStr, _ := readMemberString(m, "input")
				m = setStringMember(m, "type", "function_call")
				m = setStringMember(m, "name", sanitized)
				m = setStringMember(m, "arguments", wrapCustomToolInput(inStr))
				m = deleteRawMember(m, "input")
				m = normalizeRawItemIDMember(m)
				enc, err := encodeOrderedObject(m)
				if err != nil {
					return nil, false, nil, err
				}
				out[idx] = enc
				changed = true
				losses = append(losses, ir.Loss{Kind: ir.LossToolLowered, Path: iPath})
				continue
			}
			if needNamespace {
				if _, hasNS := findRawMember(m, "namespace"); hasNS {
					ns, _ := readMemberString(m, "namespace")
					trimmedNS := strings.TrimSpace(ns)
					name, _ := readMemberString(m, "name")
					trimmedName := strings.TrimSpace(name)
					if trimmedNS != "" {
						flat := ir.FlattenNamespaceToolName(trimmedNS, trimmedName, maxBytes)
						if flat != name {
							m = setStringMember(m, "name", flat)
						}
					}
					m = deleteRawMember(m, "namespace")
					enc, err := encodeOrderedObject(m)
					if err != nil {
						return nil, false, nil, err
					}
					out[idx] = enc
					changed = true
					if trimmedNS != "" && trimmedNS != defaultFunctionsNamespace {
						losses = append(losses, ir.Loss{Kind: ir.LossToolLowered, Path: iPath})
					}
					continue
				}
			}
			out[idx] = item

		case "custom_tool_call_output":
			if needCustom {
				m = setStringMember(m, "type", "function_call_output")
				m = normalizeRawItemIDMember(m)
				m = normalizeRawToolOutputMember(m)
				enc, err := encodeOrderedObject(m)
				if err != nil {
					return nil, false, nil, err
				}
				out[idx] = enc
				changed = true
				losses = append(losses, ir.Loss{Kind: ir.LossToolLowered, Path: iPath})
				continue
			}
			out[idx] = item

		case "tool_search_call":
			if needSearch {
				argsStr := extractRawArgumentsAsString(m)
				m = setStringMember(m, "type", "function_call")
				m = setStringMember(m, "name", toolSearchProxyName)
				m = setStringMember(m, "arguments", argsStr)
				m = deleteRawMember(m, "execution")
				m = normalizeRawItemIDMember(m)
				enc, err := encodeOrderedObject(m)
				if err != nil {
					return nil, false, nil, err
				}
				out[idx] = enc
				changed = true
				losses = append(losses, ir.Loss{Kind: ir.LossToolLowered, Path: iPath})
				continue
			}
			out[idx] = item

		case "tool_search_output":
			if needSearch {
				callID, _ := readMemberString(m, "call_id")
				if strings.TrimSpace(callID) == "" {
					return nil, false, nil, fmt.Errorf("tool_search_output requires non-empty string call_id")
				}
				m = setStringMember(m, "type", "function_call_output")
				m = normalizeRawItemIDMember(m)
				_, hasOut := findRawMember(m, "output")
				rawDisc, hasDisc := findRawMember(m, "tools")
				if !hasOut && hasDisc {
					m = setRawMember(m, "output", rawDisc)
					hasOut = true
				}
				if hasOut {
					m = normalizeRawToolOutputMember(m)
					m = deleteRawMember(m, "tools")
					m = deleteRawMember(m, "status")
					m = deleteRawMember(m, "execution")
				}
				enc, err := encodeOrderedObject(m)
				if err != nil {
					return nil, false, nil, err
				}
				out[idx] = enc
				changed = true
				losses = append(losses, ir.Loss{Kind: ir.LossToolLowered, Path: iPath})
				continue
			}
			out[idx] = item

		case "function_call":
			if needNamespace {
				_, hasNSField := findRawMember(m, "namespace")
				ns, _ := readMemberString(m, "namespace")
				name, _ := readMemberString(m, "name")
				if hasNSField || ns != "" {
					// Codex treats "functions" as the implicit bare-function scope; strip
					// that default namespace without renaming or recording LossToolLowered.
					resolved := name
					if ns != "" && ns != defaultFunctionsNamespace {
						var ok bool
						resolved, ok = historyNames[NamespacedName{Namespace: ns, Name: name}]
						if !ok {
							return nil, false, nil, fmt.Errorf("cannot convert historical tool call %q in namespace %q", name, ns)
						}
					}
					itemChanged := false
					if resolved != name {
						m = setStringMember(m, "name", resolved)
						itemChanged = true
					}
					if hasNSField {
						m = deleteRawMember(m, "namespace")
						itemChanged = true
					}
					if itemChanged {
						enc, err := encodeOrderedObject(m)
						if err != nil {
							return nil, false, nil, err
						}
						out[idx] = enc
						changed = true
						if ns != "" && ns != defaultFunctionsNamespace {
							losses = append(losses, ir.Loss{Kind: ir.LossToolLowered, Path: iPath})
						}
						continue
					}
				}
			}
			out[idx] = item

		default:
			out[idx] = item
		}
	}
	return out, changed, losses, nil
}

// rewriteResponsesRawToolChoice lowers custom, search, namespace, and
// allowed_tools tool_choice objects on scope while appending a "tool_choice"
// LossToolChoiceApproximated entry when any selector changes. Undeclared
// namespace groups or unresolved qualified selectors return an error.
func rewriteResponsesRawToolChoice(
	scope []rawMember,
	tm *ToolMap,
	rebuiltTools []jsontext.Value,
	maxBytes int,
	needCustom, needNamespace, needSearch bool,
	losses *[]ir.Loss,
) ([]rawMember, bool, error) {
	rawTC, ok := findRawMember(scope, "tool_choice")
	if !ok || rawTC.Kind() != '{' {
		return scope, false, nil
	}
	m, err := parseOrderedObject(rawTC)
	if err != nil {
		return nil, false, err
	}
	typ, _ := readMemberString(m, "type")
	typ = strings.TrimSpace(typ)
	name, _ := readMemberString(m, "name")
	name = strings.TrimSpace(name)

	if needNamespace && typ == "namespace" {
		if isDeclaredNamespaceInMap(tm, name) {
			// Function-only Responses endpoints cannot restrict selection to a
			// flattened multi-tool namespace group; approximate group choice to "auto".
			scope = setRawMember(scope, "tool_choice", jsontext.Value(`"auto"`))
			*losses = append(*losses, ir.Loss{Kind: ir.LossToolChoiceApproximated, Path: "tool_choice"})
			return scope, true, nil
		}
		return nil, false, fmt.Errorf("cannot convert namespace choice %q without a declared group", name)
	}

	if typ == "allowed_tools" {
		updatedM, atChanged, degradeAuto, err := rewriteRawAllowedToolsChoice(m, tm, rebuiltTools, maxBytes, needCustom, needNamespace, needSearch)
		if err != nil {
			return nil, false, err
		}
		if !atChanged {
			return scope, false, nil
		}
		if degradeAuto {
			// Empty declared namespaces inside allowed_tools leave zero callable
			// functions when no sibling entries survive; degrade choice to "auto".
			scope = setRawMember(scope, "tool_choice", jsontext.Value(`"auto"`))
			*losses = append(*losses, ir.Loss{Kind: ir.LossToolChoiceApproximated, Path: "tool_choice"})
			return scope, true, nil
		}
		encTC, err := encodeOrderedObject(updatedM)
		if err != nil {
			return nil, false, err
		}
		scope = setRawMember(scope, "tool_choice", encTC)
		*losses = append(*losses, ir.Loss{Kind: ir.LossToolChoiceApproximated, Path: "tool_choice"})
		return scope, true, nil
	}

	updatedM, tcChanged, err := rewriteSingleRawToolSelector(m, tm, maxBytes, needCustom, needNamespace, needSearch)
	if err != nil {
		return nil, false, err
	}
	if !tcChanged {
		return scope, false, nil
	}
	encTC, err := encodeOrderedObject(updatedM)
	if err != nil {
		return nil, false, err
	}
	scope = setRawMember(scope, "tool_choice", encTC)
	*losses = append(*losses, ir.Loss{Kind: ir.LossToolChoiceApproximated, Path: "tool_choice"})
	return scope, true, nil
}

// rewriteRawAllowedToolsChoice lowers custom, search, namespace-group, and
// qualified function entries inside flat tools[] or nested allowed_tools.tools[]
// on an allowed_tools selector. When namespace expansion leaves zero callable
// entries overall, degradeAuto signals the caller to replace tool_choice with "auto".
func rewriteRawAllowedToolsChoice(
	m []rawMember,
	tm *ToolMap,
	rebuiltTools []jsontext.Value,
	maxBytes int,
	needCustom, needNamespace, needSearch bool,
) ([]rawMember, bool, bool, error) {
	changed := false
	degradeAuto := false
	if rawList, ok := findRawMember(m, "tools"); ok && rawList.Kind() == '[' {
		rebuilt, listChanged, emptyAfterNS, err := rewriteRawAllowedToolArray(rawList, tm, rebuiltTools, maxBytes, needCustom, needNamespace, needSearch)
		if err != nil {
			return nil, false, false, err
		}
		if listChanged {
			m = setRawMember(m, "tools", rebuilt)
			changed = true
			if emptyAfterNS {
				degradeAuto = true
			}
		}
	}
	if rawWrap, ok := findRawMember(m, "allowed_tools"); ok && rawWrap.Kind() == '{' {
		wm, err := parseOrderedObject(rawWrap)
		if err != nil {
			return nil, false, false, err
		}
		if rawList, ok := findRawMember(wm, "tools"); ok && rawList.Kind() == '[' {
			rebuilt, listChanged, emptyAfterNS, err := rewriteRawAllowedToolArray(rawList, tm, rebuiltTools, maxBytes, needCustom, needNamespace, needSearch)
			if err != nil {
				return nil, false, false, err
			}
			if listChanged {
				wm = setRawMember(wm, "tools", rebuilt)
				encWrap, err := encodeOrderedObject(wm)
				if err != nil {
					return nil, false, false, err
				}
				m = setRawMember(m, "allowed_tools", encWrap)
				changed = true
				if emptyAfterNS {
					degradeAuto = true
				}
			}
		}
	}
	return m, changed, degradeAuto, nil
}

// rewriteRawAllowedToolArray lowers individual entries inside an allowed_tools
// array, expanding declared namespace entries into their flattened function
// references when needNamespace is true. Undeclared namespace entries return an
// error, while empty expansions with no surviving peers set emptyAfterNS=true.
func rewriteRawAllowedToolArray(
	rawList jsontext.Value,
	tm *ToolMap,
	rebuiltTools []jsontext.Value,
	maxBytes int,
	needCustom, needNamespace, needSearch bool,
) (jsontext.Value, bool, bool, error) {
	elems, err := parseRawArray(rawList)
	if err != nil {
		return nil, false, false, err
	}
	changed := false
	sawEmptyNS := false
	seenFn := make(map[string]bool)
	out := make([]jsontext.Value, 0, len(elems))

	appendUniqueAllowed := func(raw jsontext.Value) {
		if raw.Kind() == '{' {
			if pm, pErr := parseOrderedObject(raw); pErr == nil {
				pType, _ := readMemberString(pm, "type")
				pName, _ := readMemberString(pm, "name")
				_, hasPNS := findRawMember(pm, "namespace")
				if strings.TrimSpace(pType) == "function" && !hasPNS && strings.TrimSpace(pName) != "" {
					key := strings.TrimSpace(pName)
					if seenFn[key] {
						changed = true
						return
					}
					seenFn[key] = true
				}
			}
		}
		out = append(out, raw)
	}

	for _, el := range elems {
		if el.Kind() != '{' {
			out = append(out, el)
			continue
		}
		em, err := parseOrderedObject(el)
		if err != nil {
			return nil, false, false, err
		}
		eType, _ := readMemberString(em, "type")
		eType = strings.TrimSpace(eType)
		if needNamespace && eType == "namespace" {
			nsName, _ := readMemberString(em, "name")
			nsName = strings.TrimSpace(nsName)
			if !isDeclaredNamespaceInMap(tm, nsName) {
				return nil, false, false, fmt.Errorf("cannot convert namespace choice %q without a declared group", nsName)
			}
			expanded := collectNamespaceExecutableNames(tm, rebuiltTools, nsName)
			if len(expanded) == 0 {
				sawEmptyNS = true
			}
			for _, fnName := range expanded {
				encFn, fErr := encodeOrderedObject([]rawMember{
					{name: "type", value: mustMarshalString("function")},
					{name: "name", value: mustMarshalString(fnName)},
				})
				if fErr != nil {
					return nil, false, false, fErr
				}
				appendUniqueAllowed(encFn)
			}
			changed = true
			continue
		}

		updated, itemChanged, err := rewriteSingleRawToolSelector(em, tm, maxBytes, needCustom, needNamespace, needSearch)
		if err != nil {
			return nil, false, false, err
		}
		if !itemChanged {
			appendUniqueAllowed(el)
			continue
		}
		enc, err := encodeOrderedObject(updated)
		if err != nil {
			return nil, false, false, err
		}
		appendUniqueAllowed(enc)
		changed = true
	}
	if !changed {
		return rawList, false, false, nil
	}
	encArr, err := encodeRawArray(out)
	if err != nil {
		return nil, false, false, err
	}
	return encArr, true, sawEmptyNS && len(out) == 0, nil
}

// rewriteSingleRawToolSelector lowers one specific function, custom, or
// tool_search selector object in place across flat name and nested function.name
// shapes. Unresolved namespace qualifications propagate an error from tm.ResolveCallName.
func rewriteSingleRawToolSelector(
	m []rawMember,
	tm *ToolMap,
	maxBytes int,
	needCustom, needNamespace, needSearch bool,
) ([]rawMember, bool, error) {
	typ, _ := readMemberString(m, "type")
	typ = strings.TrimSpace(typ)
	name, _ := readMemberString(m, "name")
	name = strings.TrimSpace(name)
	_, hasNSField := findRawMember(m, "namespace")
	ns, _ := readMemberString(m, "namespace")

	tcChanged := false
	if needNamespace && (hasNSField || ns != "") {
		targetName := name
		useNestedFn := false
		if targetName == "" {
			if rawFn, hasFn := findRawMember(m, "function"); hasFn && rawFn.Kind() == '{' {
				if fnMembers, err := parseOrderedObject(rawFn); err == nil {
					targetName, _ = readMemberString(fnMembers, "name")
					useNestedFn = true
				}
			}
		}
		resolved := targetName
		if ns != "" {
			var err error
			resolved, err = tm.ResolveCallName(ns, targetName)
			if err != nil {
				return nil, false, err
			}
		}
		if useNestedFn {
			if resolved != targetName {
				rawFn, _ := findRawMember(m, "function")
				fnMembers, _ := parseOrderedObject(rawFn)
				fnMembers = setStringMember(fnMembers, "name", resolved)
				encFn, err := encodeOrderedObject(fnMembers)
				if err != nil {
					return nil, false, err
				}
				m = setRawMember(m, "function", encFn)
			}
		} else if resolved != name {
			m = setStringMember(m, "name", resolved)
		}
		m = deleteRawMember(m, "namespace")
		name = resolved
		ns = ""
		tcChanged = true
	}

	if needCustom && typ == "custom" {
		sanitized, _ := sanitizeExecutableToolName(name, maxBytes)
		_, isScopedCustom := tm.LookupCustomCall(ns, sanitized)
		if isScopedCustom || tm.IsCustomTool(sanitized) {
			m = setStringMember(m, "type", "function")
			if sanitized != name {
				m = setStringMember(m, "name", sanitized)
			}
			tcChanged = true
		}
	} else if needSearch && typ == "tool_search" && tm != nil && tm.ToolSearch {
		m = []rawMember{
			{name: "type", value: mustMarshalString("function")},
			{name: "name", value: mustMarshalString(toolSearchProxyName)},
		}
		tcChanged = true
	}
	return m, tcChanged, nil
}

// restoreResponsesEnvelopeMembers restores lowered tool call items inside
// output[], response.output[], data.output[], and data.response.output[]
// envelopes recursively. Unchanged arrays and unrelated envelope fields keep
// their original raw JSON bytes without re-encoding.
func restoreResponsesEnvelopeMembers(members []rawMember, tools *ToolMap) ([]rawMember, bool, error) {
	changed := false
	if rawOut, ok := findRawMember(members, "output"); ok && rawOut.Kind() == '[' {
		rebuilt, outChanged, err := restoreResponsesOutputArray(rawOut, tools)
		if err != nil {
			return nil, false, err
		}
		if outChanged {
			members = setRawMember(members, "output", rebuilt)
			changed = true
		}
	}
	if rawResp, ok := findRawMember(members, "response"); ok && rawResp.Kind() == '{' {
		rMembers, err := parseOrderedObject(rawResp)
		if err != nil {
			return nil, false, err
		}
		if nestedOut, hasOut := findRawMember(rMembers, "output"); hasOut && nestedOut.Kind() == '[' {
			rebuilt, nChanged, err := restoreResponsesOutputArray(nestedOut, tools)
			if err != nil {
				return nil, false, err
			}
			if nChanged {
				rMembers = setRawMember(rMembers, "output", rebuilt)
				encResp, err := encodeOrderedObject(rMembers)
				if err != nil {
					return nil, false, err
				}
				members = setRawMember(members, "response", encResp)
				changed = true
			}
		}
	}
	if rawData, ok := findRawMember(members, "data"); ok && rawData.Kind() == '{' {
		dMembers, err := parseOrderedObject(rawData)
		if err != nil {
			return nil, false, err
		}
		dRestored, dChanged, err := restoreResponsesEnvelopeMembers(dMembers, tools)
		if err != nil {
			return nil, false, err
		}
		if dChanged {
			encData, err := encodeOrderedObject(dRestored)
			if err != nil {
				return nil, false, err
			}
			members = setRawMember(members, "data", encData)
			changed = true
		}
	}
	return members, changed, nil
}

// restoreResponsesOutputArray restores lowered function_call items inside
// rawOutput back into custom_tool_call, tool_search_call, or namespaced
// function_call items using tools. Unmapped function calls, hosted tool items,
// and message or reasoning items remain byte-for-byte untouched.
func restoreResponsesOutputArray(rawOutput jsontext.Value, tools *ToolMap) (jsontext.Value, bool, error) {
	items, err := parseRawArray(rawOutput)
	if err != nil {
		return nil, false, err
	}
	changed := false
	out := make([]jsontext.Value, len(items))
	for i, item := range items {
		if item.Kind() != '{' {
			out[i] = item
			continue
		}
		m, err := parseOrderedObject(item)
		if err != nil {
			return nil, false, err
		}
		typ, _ := readMemberString(m, "type")
		if strings.TrimSpace(typ) != "function_call" {
			out[i] = item
			continue
		}
		name, _ := readMemberString(m, "name")
		trimmedName := strings.TrimSpace(name)
		ns, _ := readMemberString(m, "namespace")
		itemID, _ := readMemberString(m, "id")

		origCustom, isCustom := tools.LookupCustomCall(ns, trimmedName)
		switch {
		case isCustom:
			args := extractRawArgumentsAsString(m)
			m = setStringMember(m, "type", "custom_tool_call")
			if retyped := retypeToolCallItemID(strings.TrimSpace(itemID), "custom_tool_call"); retyped != itemID && itemID != "" {
				m = setStringMember(m, "id", retyped)
			}
			m = setStringMember(m, "name", origCustom.Name)
			m = setStringMember(m, "input", unwrapCustomToolInput(args))
			m = deleteRawMember(m, "arguments")
			if origCustom.Namespace == "" {
				m = deleteRawMember(m, "namespace")
			} else {
				m = setStringMember(m, "namespace", origCustom.Namespace)
			}
			enc, err := encodeOrderedObject(m)
			if err != nil {
				return nil, false, err
			}
			out[i] = enc
			changed = true

		case tools.IsToolSearchProxyCall(ns, trimmedName):
			args := extractRawArgumentsAsString(m)
			m = setStringMember(m, "type", "tool_search_call")
			if retyped := retypeToolCallItemID(strings.TrimSpace(itemID), "tool_search_call"); retyped != itemID && itemID != "" {
				m = setStringMember(m, "id", retyped)
			}
			m = setStringMember(m, "execution", "client")
			m = setRawMember(m, "arguments", normalizeSearchArgumentsRaw(args))
			m = deleteRawMember(m, "name")
			m = deleteRawMember(m, "namespace")
			enc, err := encodeOrderedObject(m)
			if err != nil {
				return nil, false, err
			}
			out[i] = enc
			changed = true

		default:
			trimmedNS := strings.TrimSpace(ns)
			if trimmedNS == "" || trimmedNS == defaultFunctionsNamespace {
				if pair, found := tools.LookupNamespaceTool(trimmedName); found {
					updatedItem, itemChanged := applyRestoredNamespaceMembers(m, name, pair)
					if itemChanged {
						enc, err := encodeOrderedObject(updatedItem)
						if err != nil {
							return nil, false, err
						}
						out[i] = enc
						changed = true
						continue
					}
				}
			}
			out[i] = item
		}
	}
	if !changed {
		return rawOutput, false, nil
	}
	enc, err := encodeRawArray(out)
	if err != nil {
		return nil, false, err
	}
	return enc, true, nil
}

// normalizeRawItemIDMember retypes ctc_ and tsc_ item IDs to fc_ prefixes on
// lowered function items. Unrecognized non-empty IDs that would violate
// Responses function item prefix rules are removed, while valid fc_ IDs remain unchanged.
func normalizeRawItemIDMember(members []rawMember) []rawMember {
	id, ok := readMemberString(members, "id")
	if !ok {
		return members
	}
	norm, changed := normalizeLoweredItemID(id)
	if !changed {
		return members
	}
	if norm == "" {
		return deleteRawMember(members, "id")
	}
	return setStringMember(members, "id", norm)
}

// normalizeRawToolOutputMember normalizes the output field on a lowered
// function_call_output item. String values and supported content-block arrays
// remain untouched, JSON null converts to "", and other JSON values compact into
// single-line JSON strings.
func normalizeRawToolOutputMember(members []rawMember) []rawMember {
	rawOut, ok := findRawMember(members, "output")
	if !ok || rawOut.Kind() == '"' {
		return members
	}
	if rawOut.Kind() == 'n' {
		return setStringMember(members, "output", "")
	}
	if rawOut.Kind() == '[' && isSupportedResponsesOutputPartArray(rawOut) {
		return members
	}
	return setStringMember(members, "output", compactRawJSONString(rawOut))
}

// isSupportedResponsesOutputPartArray reports whether rawArr is a non-empty
// JSON array containing only input_text, input_image, or input_file objects.
// Empty arrays, malformed JSON, or unsupported block types return false.
func isSupportedResponsesOutputPartArray(rawArr jsontext.Value) bool {
	elems, err := parseRawArray(rawArr)
	if err != nil || len(elems) == 0 {
		return false
	}
	for _, el := range elems {
		if el.Kind() != '{' {
			return false
		}
		m, err := parseOrderedObject(el)
		if err != nil {
			return false
		}
		typ, _ := readMemberString(m, "type")
		switch typ {
		case "input_text", "input_image", "input_file":
		default:
			return false
		}
	}
	return true
}

// extractRawArgumentsAsString extracts the arguments member from members as a
// JSON string for function_call compatibility. Missing or empty values fall
// back to "{}", while non-string JSON values compact into a single-line string.
func extractRawArgumentsAsString(members []rawMember) string {
	rawArgs, ok := findRawMember(members, "arguments")
	if !ok || len(rawArgs) == 0 {
		return "{}"
	}
	if rawArgs.Kind() == '"' {
		var s string
		if err := unmarshalPermissive(rawArgs, &s); err == nil {
			return s
		}
	}
	return compactRawJSONString(rawArgs)
}

// compactRawJSONString compacts insignificant JSON whitespace inside raw while
// preserving exact member order and arbitrary-precision numeric literals.
// Inputs that fail JSON compaction fall back to trimmed raw bytes without mutating raw.
func compactRawJSONString(raw jsontext.Value) string {
	cloned := jsontext.Value(bytes.Clone(bytes.TrimSpace(raw)))
	if err := cloned.Compact(); err == nil {
		return string(cloned)
	}
	return string(bytes.TrimSpace(raw))
}

// normalizeSearchArgumentsRaw converts arguments text into a valid JSON value
// for restored tool_search_call.arguments members. Blank strings fall back to
// "{}", single JSON values return verbatim, and non-JSON text marshals as a string.
func normalizeSearchArgumentsRaw(args string) jsontext.Value {
	trimmed := strings.TrimSpace(args)
	if trimmed == "" {
		return jsontext.Value("{}")
	}
	dec := jsontext.NewDecoder(strings.NewReader(trimmed), jsontext.AllowInvalidUTF8(true))
	val, err := dec.ReadValue()
	if err == nil {
		// Clone val before calling ReadToken because jsontext.Decoder reuses its
		// internal token buffer on the subsequent EOF probe.
		cloned := bytes.Clone(val)
		if _, tailErr := dec.ReadToken(); errors.Is(tailErr, io.EOF) {
			return jsontext.Value(cloned)
		}
	}
	return mustMarshalString(args)
}

// isDeclaredNamespaceInMap reports whether nsName is a non-empty namespace
// group declared directly in tm or backed by non-self-aliased namespace tools.
// Nil maps, empty names, or bare discovered functions return false.
func isDeclaredNamespaceInMap(tm *ToolMap, nsName string) bool {
	if tm == nil || nsName == "" {
		return false
	}
	if tm.DeclaredNamespaces[nsName] {
		return true
	}
	return hasNamespaceInToolMap(tm, nsName)
}

// isSelfAliasedBareFunction reports whether (ident, up) is the synthetic
// {Namespace: fn, Name: fn} alias registered for a bare discovered function
// rather than a real namespace group. Declared namespaces return false.
func isSelfAliasedBareFunction(tm *ToolMap, ns, up string, ident NamespacedName) bool {
	return tm.FunctionTools[up] && ident.Namespace == ident.Name && !tm.DeclaredNamespaces[ns]
}

// hasNamespaceInToolMap reports whether tm has any registered scoped tool
// belonging to ns across CallNames, NamespaceTools, and ScopedCustom. Nil maps,
// empty namespace strings, and self-qualified bare discovered function aliases
// return false.
func hasNamespaceInToolMap(tm *ToolMap, ns string) bool {
	if tm == nil || ns == "" {
		return false
	}
	for ident, up := range tm.CallNames {
		if ident.Namespace == ns && !isSelfAliasedBareFunction(tm, ns, up, ident) {
			return true
		}
	}
	for up, ident := range tm.NamespaceTools {
		if ident.Namespace == ns && !isSelfAliasedBareFunction(tm, ns, up, ident) {
			return true
		}
	}
	for ident := range tm.ScopedCustom {
		if ident.Namespace == ns {
			return true
		}
	}
	return false
}

// collectNamespaceExecutableNames returns all flattened upstream function names
// belonging to declared namespace nsName in deterministic order. Declaration
// order in rebuiltTools takes precedence, with lexical sorting for remaining aliases.
func collectNamespaceExecutableNames(
	tm *ToolMap,
	rebuiltTools []jsontext.Value,
	nsName string,
) []string {
	if tm == nil || nsName == "" {
		return nil
	}
	candidates := make(map[string]bool)
	if nsName == defaultFunctionsNamespace {
		for up, ident := range tm.NamespaceTools {
			if ident.Namespace == "" && tm.FunctionTools[up] {
				candidates[up] = true
			}
		}
		if len(candidates) == 0 {
			for up := range tm.FunctionTools {
				candidates[up] = true
			}
		}
	} else {
		for ident, up := range tm.CallNames {
			if ident.Namespace == nsName && !isSelfAliasedBareFunction(tm, nsName, up, ident) {
				candidates[up] = true
			}
		}
		for up, ident := range tm.NamespaceTools {
			if ident.Namespace == nsName && !isSelfAliasedBareFunction(tm, nsName, up, ident) {
				candidates[up] = true
			}
		}
		for up, ident := range tm.CustomNames {
			if ident.Namespace == nsName {
				candidates[up] = true
			}
		}
	}
	if len(candidates) == 0 {
		return nil
	}

	out := make([]string, 0, len(candidates))
	seen := make(map[string]bool, len(candidates))
	for _, raw := range rebuiltTools {
		if raw.Kind() != '{' {
			continue
		}
		m, err := parseOrderedObject(raw)
		if err != nil {
			continue
		}
		typ, _ := readMemberString(m, "type")
		if strings.TrimSpace(typ) != "function" {
			continue
		}
		fnName, _ := readMemberString(m, "name")
		fnName = strings.TrimSpace(fnName)
		if candidates[fnName] && !seen[fnName] {
			out = append(out, fnName)
			seen[fnName] = true
		}
	}

	var rem []string
	for up := range candidates {
		if !seen[up] {
			rem = append(rem, up)
		}
	}
	slices.Sort(rem)
	return append(out, rem...)
}
