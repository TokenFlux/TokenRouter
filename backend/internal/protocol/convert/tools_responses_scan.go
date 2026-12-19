package convert

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"io"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
)

// tools_responses_scan.go implements zero-IR fast-path scanning to detect
// whether a same-protocol OpenAI Responses request requires client-tool
// adaptation under the target dialect without decoding untouched payloads.

// NeedsResponsesToolAdaptation reports whether a same-protocol OpenAI Responses
// HTTP or WebSocket request requires client-tool lowering under dialect.
// Dialects that natively support custom, namespace, and client_search tools, as
// well as malformed JSON bodies or WS frames other than response.create, return
// false without allocating an IR tree.
//
// Requests carrying non-empty inherited mappings always return true so WS
// continuation, explicit tools: [] reset, and tool-replacement turns update
// session state cleanly.
func NeedsResponsesToolAdaptation(dialect ir.Dialect, clientBody []byte, inherited *ToolMap) bool {
	eff := resolveEffectiveDialect(Route{
		Client:   protocol.ProtocolOpenAIResponses,
		Upstream: protocol.ProtocolOpenAIResponses,
		Dialect:  dialect,
	})
	needCustom := !eff.Tools.Has(ir.ToolSupportCustom)
	needNamespace := !eff.Tools.Has(ir.ToolSupportNamespace)
	needSearch := !eff.Tools.Has(ir.ToolSupportClientSearch)
	if !needCustom && !needNamespace && !needSearch {
		return false
	}

	dec := newZeroCopyDecoder(clientBody)
	needs, err := scanResponsesRootAdaptation(dec, clientBody, needCustom, needNamespace, needSearch, !inherited.IsEmpty())
	if err != nil {
		return false
	}
	if _, err := dec.ReadToken(); !errors.Is(err, io.EOF) {
		return false
	}
	return needs
}

// readBorrowedDecoderValue reads the next JSON value from dec and immediately
// resolves its byte span against raw via dec.InputOffset(). Slicing the caller's
// immutable raw buffer preserves zero-copy reads without retaining dec's
// scratch slice across subsequent Peek, Read, or Skip calls.
func readBorrowedDecoderValue(dec *jsontext.Decoder, raw []byte) (jsontext.Value, error) {
	val, err := dec.ReadValue()
	if err != nil {
		return nil, err
	}
	end := dec.InputOffset()
	start := end - int64(len(val))
	if start < 0 || end > int64(len(raw)) || start > end {
		return jsontext.Value(bytes.Clone(val)), nil
	}
	return jsontext.Value(raw[start:end:end]), nil
}

// scanResponsesRootAdaptation streams one top-level Responses JSON object on dec
// backed by raw without cloning untouched fields, reporting whether client-tool
// lowering is required after validating root syntax, duplicate keys, and frame
// eligibility. Non-create WebSocket frames return false, while nested
// response.create envelopes inspect their inner response subslice of raw when
// top-level tool and input fields are absent.
func scanResponsesRootAdaptation(
	dec *jsontext.Decoder,
	raw []byte,
	needCustom, needNamespace, needSearch, hasInherited bool,
) (bool, error) {
	tok, err := dec.ReadToken()
	if err != nil {
		return false, err
	}
	if tok.Kind() != '{' {
		return false, errors.New("expected JSON object")
	}

	skipFrame := false
	hasTools, hasInput, hasToolChoice := false, false, false
	var rawResp jsontext.Value
	scopeNeeds := hasInherited

	for dec.PeekKind() != '}' {
		kTok, err := dec.ReadToken()
		if err != nil {
			return false, err
		}
		switch kTok.String() {
		case "type":
			if dec.PeekKind() == '"' {
				vTok, err := dec.ReadToken()
				if err != nil {
					return false, err
				}
				trimmed := strings.TrimSpace(vTok.String())
				if trimmed != "" && trimmed != "response.create" {
					skipFrame = true
				}
			} else if err := dec.SkipValue(); err != nil {
				return false, err
			}
		case "tools":
			hasTools = true
			if scopeNeeds || skipFrame || dec.PeekKind() != '[' {
				if err := dec.SkipValue(); err != nil {
					return false, err
				}
				continue
			}
			matched, err := scanToolsArrayAdaptation(dec, raw, needCustom, needNamespace, needSearch)
			if err != nil {
				return false, err
			}
			if matched {
				scopeNeeds = true
			}
		case "input":
			hasInput = true
			if scopeNeeds || skipFrame {
				if err := dec.SkipValue(); err != nil {
					return false, err
				}
				continue
			}
			matched, err := scanInputMemberAdaptation(dec, needCustom, needNamespace, needSearch)
			if err != nil {
				return false, err
			}
			if matched {
				scopeNeeds = true
			}
		case "tool_choice":
			hasToolChoice = true
			if scopeNeeds || skipFrame || dec.PeekKind() != '{' {
				if err := dec.SkipValue(); err != nil {
					return false, err
				}
				continue
			}
			matched, err := scanToolChoiceObjectAdaptation(dec, raw, needCustom, needNamespace, needSearch)
			if err != nil {
				return false, err
			}
			if matched {
				scopeNeeds = true
			}
		case "response":
			if !skipFrame && !hasTools && !hasInput && !hasToolChoice && dec.PeekKind() == '{' {
				// Slice the nested response object directly out of raw via
				// dec.InputOffset() while validating nested syntax and duplicate keys.
				val, err := readBorrowedDecoderValue(dec, raw)
				if err != nil {
					return false, err
				}
				rawResp = val
			} else if err := dec.SkipValue(); err != nil {
				return false, err
			}
		default:
			if err := dec.SkipValue(); err != nil {
				return false, err
			}
		}
	}
	if _, err := dec.ReadToken(); err != nil {
		return false, err
	}
	if skipFrame {
		return false, nil
	}
	if !hasTools && !hasInput && !hasToolChoice && len(rawResp) > 0 {
		if hasInherited {
			return true, nil
		}
		return scanNestedResponseScopeAdaptation(rawResp, needCustom, needNamespace, needSearch)
	}
	return scopeNeeds, nil
}

// scanNestedResponseScopeAdaptation inspects a borrowed nested WebSocket
// response.create object for tools, input, or tool_choice entries requiring
// client-tool lowering.
func scanNestedResponseScopeAdaptation(
	rawResp jsontext.Value,
	needCustom, needNamespace, needSearch bool,
) (bool, error) {
	dec := newZeroCopyDecoder(rawResp)
	tok, err := dec.ReadToken()
	if err != nil {
		return false, err
	}
	if tok.Kind() != '{' {
		return false, errors.New("expected JSON object")
	}
	matched := false
	for dec.PeekKind() != '}' {
		kTok, err := dec.ReadToken()
		if err != nil {
			return false, err
		}
		switch kTok.String() {
		case "tools":
			if matched || dec.PeekKind() != '[' {
				if err := dec.SkipValue(); err != nil {
					return false, err
				}
				continue
			}
			hit, err := scanToolsArrayAdaptation(dec, rawResp, needCustom, needNamespace, needSearch)
			if err != nil {
				return false, err
			}
			matched = matched || hit
		case "input":
			if matched {
				if err := dec.SkipValue(); err != nil {
					return false, err
				}
				continue
			}
			hit, err := scanInputMemberAdaptation(dec, needCustom, needNamespace, needSearch)
			if err != nil {
				return false, err
			}
			matched = matched || hit
		case "tool_choice":
			if matched || dec.PeekKind() != '{' {
				if err := dec.SkipValue(); err != nil {
					return false, err
				}
				continue
			}
			hit, err := scanToolChoiceObjectAdaptation(dec, rawResp, needCustom, needNamespace, needSearch)
			if err != nil {
				return false, err
			}
			matched = matched || hit
		default:
			if err := dec.SkipValue(); err != nil {
				return false, err
			}
		}
	}
	if _, err := dec.ReadToken(); err != nil {
		return false, err
	}
	return matched, nil
}

// scanToolsArrayAdaptation streams a tools[] or namespace children[] JSON array
// on dec backed by raw and reports whether any tool declaration requires
// lowering. Remaining array elements are skipped after a match so full JSON
// validation still runs.
func scanToolsArrayAdaptation(
	dec *jsontext.Decoder,
	raw []byte,
	needCustom, needNamespace, needSearch bool,
) (bool, error) {
	tok, err := dec.ReadToken()
	if err != nil {
		return false, err
	}
	if tok.Kind() != '[' {
		return false, errors.New("expected JSON array")
	}
	matched := false
	for dec.PeekKind() != ']' {
		if matched || dec.PeekKind() != '{' {
			if err := dec.SkipValue(); err != nil {
				return false, err
			}
			continue
		}
		hit, err := scanToolDeclObjectAdaptation(dec, raw, needCustom, needNamespace, needSearch)
		if err != nil {
			return false, err
		}
		if hit {
			matched = true
		}
	}
	if _, err := dec.ReadToken(); err != nil {
		return false, err
	}
	return matched, nil
}

// scanToolDeclObjectAdaptation inspects one tool declaration JSON object on dec
// backed by raw without cloning parameter schemas. When custom or client_search
// lowering is active, it recurses into borrowed namespace child subslices of raw.
func scanToolDeclObjectAdaptation(
	dec *jsontext.Decoder,
	raw []byte,
	needCustom, needNamespace, needSearch bool,
) (bool, error) {
	if _, err := dec.ReadToken(); err != nil {
		return false, err
	}
	var typ string
	hasBoolDeferLoading := false
	var rawToolsField, rawChildrenField jsontext.Value
	for dec.PeekKind() != '}' {
		kTok, err := dec.ReadToken()
		if err != nil {
			return false, err
		}
		switch kTok.String() {
		case "type":
			if dec.PeekKind() == '"' {
				vTok, err := dec.ReadToken()
				if err != nil {
					return false, err
				}
				typ = strings.TrimSpace(vTok.String())
			} else if err := dec.SkipValue(); err != nil {
				return false, err
			}
		case "defer_loading":
			if kind := dec.PeekKind(); kind == 't' || kind == 'f' {
				hasBoolDeferLoading = true
			}
			if err := dec.SkipValue(); err != nil {
				return false, err
			}
		case "tools":
			if (needCustom || needSearch) && dec.PeekKind() == '[' {
				val, err := readBorrowedDecoderValue(dec, raw)
				if err != nil {
					return false, err
				}
				rawToolsField = val
			} else if err := dec.SkipValue(); err != nil {
				return false, err
			}
		case "children":
			if (needCustom || needSearch) && dec.PeekKind() == '[' {
				val, err := readBorrowedDecoderValue(dec, raw)
				if err != nil {
					return false, err
				}
				rawChildrenField = val
			} else if err := dec.SkipValue(); err != nil {
				return false, err
			}
		default:
			if err := dec.SkipValue(); err != nil {
				return false, err
			}
		}
	}
	if _, err := dec.ReadToken(); err != nil {
		return false, err
	}
	if (needCustom && typ == "custom") ||
		(needSearch && (typ == "tool_search" || hasBoolDeferLoading)) ||
		(needNamespace && typ == "namespace") {
		return true, nil
	}
	if typ == "namespace" && (needCustom || needSearch) {
		childrenRaw := rawToolsField
		if len(childrenRaw) == 0 {
			childrenRaw = rawChildrenField
		}
		if len(childrenRaw) > 0 {
			return scanToolsArrayAdaptation(newZeroCopyDecoder(childrenRaw), childrenRaw, needCustom, false, needSearch)
		}
	}
	return false, nil
}

// scanInputMemberAdaptation streams a top-level or nested input value on dec,
// inspecting array elements or a single input item object while skipping scalar
// message bodies and nested content payloads in place.
func scanInputMemberAdaptation(
	dec *jsontext.Decoder,
	needCustom, needNamespace, needSearch bool,
) (bool, error) {
	switch dec.PeekKind() {
	case '[':
		if _, err := dec.ReadToken(); err != nil {
			return false, err
		}
		matched := false
		for dec.PeekKind() != ']' {
			if matched || dec.PeekKind() != '{' {
				if err := dec.SkipValue(); err != nil {
					return false, err
				}
				continue
			}
			hit, err := scanInputItemObjectAdaptation(dec, needCustom, needNamespace, needSearch)
			if err != nil {
				return false, err
			}
			if hit {
				matched = true
			}
		}
		if _, err := dec.ReadToken(); err != nil {
			return false, err
		}
		return matched, nil
	case '{':
		return scanInputItemObjectAdaptation(dec, needCustom, needNamespace, needSearch)
	default:
		return false, dec.SkipValue()
	}
}

// scanInputItemObjectAdaptation inspects only type and namespace presence on one
// input item object while skipping content, arguments, outputs, and reasoning
// payloads in place without allocating per-item slices or maps.
func scanInputItemObjectAdaptation(
	dec *jsontext.Decoder,
	needCustom, needNamespace, needSearch bool,
) (bool, error) {
	if _, err := dec.ReadToken(); err != nil {
		return false, err
	}
	var typ string
	hasNS := false
	for dec.PeekKind() != '}' {
		kTok, err := dec.ReadToken()
		if err != nil {
			return false, err
		}
		switch kTok.String() {
		case "type":
			if dec.PeekKind() == '"' {
				vTok, err := dec.ReadToken()
				if err != nil {
					return false, err
				}
				typ = vTok.String()
			} else if err := dec.SkipValue(); err != nil {
				return false, err
			}
		case "namespace":
			hasNS = true
			if err := dec.SkipValue(); err != nil {
				return false, err
			}
		default:
			if err := dec.SkipValue(); err != nil {
				return false, err
			}
		}
	}
	if _, err := dec.ReadToken(); err != nil {
		return false, err
	}
	switch strings.TrimSpace(typ) {
	case "custom_tool_call":
		return needCustom || (needNamespace && hasNS), nil
	case "custom_tool_call_output":
		return needCustom, nil
	case "tool_search_call", "tool_search_output":
		return needSearch, nil
	case "additional_tools":
		return needNamespace || needCustom || needSearch, nil
	case "function_call":
		return needNamespace && hasNS, nil
	default:
		return false, nil
	}
}

// scanToolChoiceObjectAdaptation inspects an object-shaped tool_choice value on
// dec backed by raw for custom, tool_search, or namespaced selectors requiring
// lowering. Flat and nested allowed_tools subslices of raw are checked after the
// outer object finishes decoding.
func scanToolChoiceObjectAdaptation(
	dec *jsontext.Decoder,
	raw []byte,
	needCustom, needNamespace, needSearch bool,
) (bool, error) {
	if _, err := dec.ReadToken(); err != nil {
		return false, err
	}
	var typ string
	hasNS := false
	var rawToolsList, rawAllowedWrap jsontext.Value
	for dec.PeekKind() != '}' {
		kTok, err := dec.ReadToken()
		if err != nil {
			return false, err
		}
		switch kTok.String() {
		case "type":
			if dec.PeekKind() == '"' {
				vTok, err := dec.ReadToken()
				if err != nil {
					return false, err
				}
				typ = strings.TrimSpace(vTok.String())
			} else if err := dec.SkipValue(); err != nil {
				return false, err
			}
		case "namespace":
			hasNS = true
			if err := dec.SkipValue(); err != nil {
				return false, err
			}
		case "tools":
			if dec.PeekKind() == '[' {
				val, err := readBorrowedDecoderValue(dec, raw)
				if err != nil {
					return false, err
				}
				rawToolsList = val
			} else if err := dec.SkipValue(); err != nil {
				return false, err
			}
		case "allowed_tools":
			if dec.PeekKind() == '{' {
				val, err := readBorrowedDecoderValue(dec, raw)
				if err != nil {
					return false, err
				}
				rawAllowedWrap = val
			} else if err := dec.SkipValue(); err != nil {
				return false, err
			}
		default:
			if err := dec.SkipValue(); err != nil {
				return false, err
			}
		}
	}
	if _, err := dec.ReadToken(); err != nil {
		return false, err
	}
	if (needCustom && typ == "custom") ||
		(needSearch && typ == "tool_search") ||
		(needNamespace && (typ == "namespace" || hasNS)) {
		return true, nil
	}
	if typ == "allowed_tools" {
		if len(rawToolsList) > 0 {
			matched, err := scanAllowedToolsArrayAdaptation(newZeroCopyDecoder(rawToolsList), needCustom, needNamespace, needSearch)
			if err != nil || matched {
				return matched, err
			}
		}
		if len(rawAllowedWrap) > 0 {
			return scanAllowedToolsWrapperAdaptation(newZeroCopyDecoder(rawAllowedWrap), needCustom, needNamespace, needSearch)
		}
	}
	return false, nil
}

// scanAllowedToolsWrapperAdaptation inspects a nested allowed_tools wrapper
// object for a tools[] selector array requiring lowering.
func scanAllowedToolsWrapperAdaptation(
	dec *jsontext.Decoder,
	needCustom, needNamespace, needSearch bool,
) (bool, error) {
	if _, err := dec.ReadToken(); err != nil {
		return false, err
	}
	matched := false
	for dec.PeekKind() != '}' {
		kTok, err := dec.ReadToken()
		if err != nil {
			return false, err
		}
		if kTok.String() == "tools" && !matched && dec.PeekKind() == '[' {
			hit, err := scanAllowedToolsArrayAdaptation(dec, needCustom, needNamespace, needSearch)
			if err != nil {
				return false, err
			}
			matched = matched || hit
			continue
		}
		if err := dec.SkipValue(); err != nil {
			return false, err
		}
	}
	if _, err := dec.ReadToken(); err != nil {
		return false, err
	}
	return matched, nil
}

// scanAllowedToolsArrayAdaptation streams an allowed_tools JSON array on dec and
// reports whether any entry targets a custom, tool_search, or namespaced tool.
func scanAllowedToolsArrayAdaptation(
	dec *jsontext.Decoder,
	needCustom, needNamespace, needSearch bool,
) (bool, error) {
	if _, err := dec.ReadToken(); err != nil {
		return false, err
	}
	matched := false
	for dec.PeekKind() != ']' {
		if matched || dec.PeekKind() != '{' {
			if err := dec.SkipValue(); err != nil {
				return false, err
			}
			continue
		}
		if _, err := dec.ReadToken(); err != nil {
			return false, err
		}
		var eType string
		hasNS := false
		for dec.PeekKind() != '}' {
			kTok, err := dec.ReadToken()
			if err != nil {
				return false, err
			}
			switch kTok.String() {
			case "type":
				if dec.PeekKind() == '"' {
					vTok, err := dec.ReadToken()
					if err != nil {
						return false, err
					}
					eType = strings.TrimSpace(vTok.String())
				} else if err := dec.SkipValue(); err != nil {
					return false, err
				}
			case "namespace":
				hasNS = true
				if err := dec.SkipValue(); err != nil {
					return false, err
				}
			default:
				if err := dec.SkipValue(); err != nil {
					return false, err
				}
			}
		}
		if _, err := dec.ReadToken(); err != nil {
			return false, err
		}
		if (needCustom && eType == "custom") ||
			(needSearch && eType == "tool_search") ||
			(needNamespace && (eType == "namespace" || hasNS)) {
			matched = true
		}
	}
	if _, err := dec.ReadToken(); err != nil {
		return false, err
	}
	return matched, nil
}
