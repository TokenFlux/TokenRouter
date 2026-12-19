package convert

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
)

// native_replay.go unpacks matching gateway trc1 continuity envelopes and
// removes foreign or mismatched-account envelopes inside native Anthropic
// Messages, OpenAI Responses HTTP, Responses WebSocket, and Google Gemini
// GenerateContent request payloads. Clients that ran turn N through
// cross-protocol conversion carry trc1 envelopes in their conversation history;
// if turn N+1 routes to a native passthrough provider, forwarding raw trc1
// strings upstream would fail cryptographic signature or encrypted_content validation.
//
// PrepareNativeReplay short-circuits via bytes.Contains and a token-path-only
// jsontext.Decoder scan so any payload without an envelope on protocol token
// paths returns its exact input byte slice untouched, even when user text,
// tool results, or WS session.update frames contain literal "trc1:" substrings
// or invalid UTF-8 bytes. When a token-path envelope is present, surgical
// ordered-member rewriting preserves untouched JSON members and large integers
// verbatim while enforcing Messages and Gemini empty-turn placeholders,
// passback thinking retention, active tool-loop thinking downgrades, Gemini
// step-first functionCall placeholder injection, and Responses summary-only retention.

const (
	// removedAssistantPlaceholderText fills an assistant or model turn emptied
	// after foreign thinking blocks are removed on Messages or Gemini GenerateContent.
	removedAssistantPlaceholderText = "(assistant content removed)" // non-empty fallback text preventing 400 errors
)

// PrepareNativeReplay opens matching trc1 continuity envelopes or removes
// incompatible envelopes inside a native Messages, Responses HTTP/WebSocket, or
// Gemini GenerateContent request body. Payloads without a valid trc1 envelope
// at protocol token paths return body unchanged with nil losses and nil error.
//
// When token-path envelopes are modified, untouched JSON members, key order,
// and arbitrary-precision numbers remain verbatim while emptied Messages or
// Gemini assistant turns receive fallback text placeholders and active tool
// loops lacking a leading thinking block downgrade remaining thinking blocks cleanly.
func PrepareNativeReplay(route Route, body []byte) ([]byte, []ir.Loss, error) {
	rewritten, losses, _, err := PrepareNativeReplayWithStatus(route, body)
	return rewritten, losses, err
}

// PrepareNativeReplayWithStatus unpacks matching trc1 continuity envelopes or
// strips foreign envelopes identically to PrepareNativeReplay and reports via
// applied whether at least one valid trc1 envelope was found and rewritten at a
// protocol token path. Matching envelopes unpacked without loss still report
// applied == true, whereas literal "trc1:" substrings in user text or non-create
// WebSocket frames return applied == false with body untouched.
func PrepareNativeReplayWithStatus(route Route, body []byte) ([]byte, []ir.Loss, bool, error) {
	target := route.Upstream
	if target == "" {
		target = route.Client
	}
	switch target {
	case protocol.ProtocolAnthropicMessages,
		protocol.ProtocolOpenAIResponses,
		protocol.ProtocolResponsesWebSocket,
		protocol.ProtocolGeminiGenerateContent:
	default:
		return body, nil, false, nil
	}

	if !bytes.Contains(body, []byte(ir.CarrierPrefix)) {
		return body, nil, false, nil
	}

	hasCarrier, err := scanNativeTokenPaths(target, body)
	if err != nil {
		return nil, nil, false, err
	}
	if !hasCarrier {
		return body, nil, false, nil
	}

	switch target {
	case protocol.ProtocolAnthropicMessages:
		rewritten, losses, rewriteErr := rewriteNativeMessagesBody(body, route.Dialect)
		if rewriteErr != nil {
			return nil, nil, false, rewriteErr
		}
		return rewritten, losses, true, nil

	case protocol.ProtocolGeminiGenerateContent:
		rewritten, losses, rewriteErr := rewriteNativeGeminiBody(body, route.Dialect)
		if rewriteErr != nil {
			return nil, nil, false, rewriteErr
		}
		return rewritten, losses, true, nil

	default:
		rewritten, losses, rewriteErr := rewriteNativeResponsesBody(body, route.Dialect)
		if rewriteErr != nil {
			return nil, nil, false, rewriteErr
		}
		return rewritten, losses, true, nil
	}
}

// scanNativeTokenPaths inspects only protocol signature and encrypted_content
// JSON paths using jsontext.Decoder with invalid UTF-8 tolerated, reporting
// whether at least one valid trc1 carrier envelope exists on those paths.
// Non-token frames and missing message arrays return (false, nil), while
// malformed JSON envelopes return a wrapped decode error.
func scanNativeTokenPaths(target protocol.ProtocolID, body []byte) (bool, error) {
	members, err := wirejson.ParseOrderedObject(body)
	if err != nil {
		return false, fmt.Errorf("prepare native replay: %w", err)
	}

	if target == protocol.ProtocolAnthropicMessages {
		rawMsgs, ok := members.Find("messages")
		if !ok {
			return false, nil
		}
		return scanMessagesArrayForCarrier(rawMsgs)
	}

	if target == protocol.ProtocolGeminiGenerateContent {
		if rawContents, ok := members.Find("contents"); ok {
			found, err := scanGeminiContentsForCarrier(rawContents)
			if err != nil || found {
				return found, err
			}
		}
		for _, reqKey := range []string{"generateContentRequest", "generate_content_request"} {
			if rawReq, ok := members.Find(reqKey); ok && rawReq.Kind() == '{' {
				reqMembers, err := wirejson.ParseOrderedObject(rawReq)
				if err != nil {
					return false, fmt.Errorf("prepare native replay %s envelope: %w", reqKey, err)
				}
				if nestedContents, ok := reqMembers.Find("contents"); ok {
					found, err := scanGeminiContentsForCarrier(nestedContents)
					if err != nil || found {
						return found, err
					}
				}
			}
		}
		return false, nil
	}

	if rawType, hasType := members.Find("type"); hasType {
		var frameType string
		if err := unmarshalPermissive(rawType, &frameType); err == nil {
			trimmed := strings.TrimSpace(frameType)
			if trimmed != "" && trimmed != "response.create" {
				return false, nil
			}
		}
	}

	if rawInput, ok := members.Find("input"); ok {
		found, err := scanResponsesInputForCarrier(rawInput)
		if err != nil || found {
			return found, err
		}
	}
	if rawResp, ok := members.Find("response"); ok && rawResp.Kind() == '{' {
		respMembers, err := wirejson.ParseOrderedObject(rawResp)
		if err != nil {
			return false, fmt.Errorf("prepare native replay response envelope: %w", err)
		}
		if nestedInput, ok := respMembers.Find("input"); ok {
			return scanResponsesInputForCarrier(nestedInput)
		}
	}
	return false, nil
}

// scanMessagesArrayForCarrier checks assistant content[*].thinking.signature and
// content[*].redacted_thinking.data inside rawMsgs for a valid trc1 carrier.
func scanMessagesArrayForCarrier(rawMsgs jsontext.Value) (bool, error) {
	if len(rawMsgs) == 0 || rawMsgs.Kind() != '[' {
		return false, nil
	}
	elems, err := wirejson.ParseRawArray(rawMsgs)
	if err != nil {
		return false, err
	}
	for _, elem := range elems {
		if elem.Kind() != '{' {
			continue
		}
		mMembers, err := wirejson.ParseOrderedObject(elem)
		if err != nil {
			return false, err
		}
		role, _ := mMembers.String("role")
		if role != "assistant" {
			continue
		}
		rawContent, ok := mMembers.Find("content")
		if !ok || rawContent.Kind() != '[' {
			continue
		}
		blocks, err := wirejson.ParseRawArray(rawContent)
		if err != nil {
			return false, err
		}
		for _, blk := range blocks {
			if blk.Kind() != '{' {
				continue
			}
			bMembers, err := wirejson.ParseOrderedObject(blk)
			if err != nil {
				return false, err
			}
			bType, _ := bMembers.String("type")
			switch bType {
			case "thinking":
				if sig, ok := bMembers.String("signature"); ok {
					if _, valid := ir.ParseCarrier(sig); valid {
						return true, nil
					}
				}
			case "redacted_thinking":
				if data, ok := bMembers.String("data"); ok {
					if _, valid := ir.ParseCarrier(data); valid {
						return true, nil
					}
				}
			}
		}
	}
	return false, nil
}

// scanResponsesInputForCarrier checks input[*] items with type=="reasoning" for
// an encrypted_content string that parses via ir.ParseCarrier.
func scanResponsesInputForCarrier(rawInput jsontext.Value) (bool, error) {
	if len(rawInput) == 0 || rawInput.Kind() != '[' {
		return false, nil
	}
	items, err := wirejson.ParseRawArray(rawInput)
	if err != nil {
		return false, err
	}
	for _, item := range items {
		if item.Kind() != '{' {
			continue
		}
		iMembers, err := wirejson.ParseOrderedObject(item)
		if err != nil {
			return false, err
		}
		iType, _ := iMembers.String("type")
		if iType != "reasoning" {
			continue
		}
		if enc, ok := iMembers.String("encrypted_content"); ok {
			if _, valid := ir.ParseCarrier(enc); valid {
				return true, nil
			}
		}
	}
	return false, nil
}

// scanGeminiContentsForCarrier checks model-role contents[*].parts[*]
// thoughtSignature and thought_signature fields inside rawContents for a valid
// trc1 carrier envelope. Non-array rawContents values or non-model turns return
// (false, nil), while malformed JSON arrays or objects return a parse error.
func scanGeminiContentsForCarrier(rawContents jsontext.Value) (bool, error) {
	if len(rawContents) == 0 || rawContents.Kind() != '[' {
		return false, nil
	}
	turns, err := wirejson.ParseRawArray(rawContents)
	if err != nil {
		return false, err
	}
	for _, turn := range turns {
		if turn.Kind() != '{' {
			continue
		}
		tMembers, err := wirejson.ParseOrderedObject(turn)
		if err != nil {
			return false, err
		}
		role, _ := tMembers.String("role")
		if role != "model" {
			continue
		}
		rawParts, ok := tMembers.Find("parts")
		if !ok || rawParts.Kind() != '[' {
			continue
		}
		parts, err := wirejson.ParseRawArray(rawParts)
		if err != nil {
			return false, err
		}
		for _, part := range parts {
			if part.Kind() != '{' {
				continue
			}
			pMembers, err := wirejson.ParseOrderedObject(part)
			if err != nil {
				return false, err
			}
			for _, sigKey := range []string{"thoughtSignature", "thought_signature"} {
				if sig, ok := pMembers.String(sigKey); ok {
					if _, valid := ir.ParseCarrier(sig); valid {
						return true, nil
					}
				}
			}
		}
	}
	return false, nil
}

// rewriteNativeGeminiBody unpacks matching trc1 carriers and strips incompatible
// carriers across model-turn thoughtSignature and thought_signature fields in a
// native Gemini GenerateContent or countTokens request body while preserving key
// order and large integers.
//
// Foreign thought=true parts drop on standard Gemini dialects (inserting a
// non-empty placeholder text part if an entire model turn becomes empty) or
// inline as plain text while suppressing generationConfig.thinkingConfig under
// SchemeAntigravityClaude. Step-leading functionCall or function_call parts that
// lose a foreign carrier or lack a signature in a rewritten turn receive
// dialect.PlaceholderToken when non-empty so strict Gemini signature checks
// succeed without float64 re-encoding.
func rewriteNativeGeminiBody(body []byte, dialect Dialect) ([]byte, []ir.Loss, error) {
	rootMembers, err := wirejson.ParseOrderedObject(body)
	if err != nil {
		return nil, nil, err
	}

	var losses []ir.Loss
	anyWrapperChanged := false
	for _, reqKey := range []string{"generateContentRequest", "generate_content_request"} {
		if rawReq, hasReq := rootMembers.Find(reqKey); hasReq && rawReq.Kind() == '{' {
			// Rewrite nested countTokens request envelopes (even when Protobuf default
			// serialization also emitted an empty outer contents array) while keeping
			// outer countTokens members intact.
			rewrittenInner, innerLosses, innerErr := rewriteNativeGeminiBody(rawReq, dialect)
			if innerErr != nil {
				return nil, nil, innerErr
			}
			losses = append(losses, innerLosses...)
			if !bytes.Equal(rewrittenInner, rawReq) {
				rootMembers = rootMembers.Set(reqKey, jsontext.Value(rewrittenInner))
				anyWrapperChanged = true
			}
		}
	}

	rawContents, ok := rootMembers.Find("contents")
	if !ok || rawContents.Kind() != '[' {
		if !anyWrapperChanged {
			return body, nil, nil
		}
		outBytes, encErr := rootMembers.Encode()
		if encErr != nil {
			return nil, nil, encErr
		}
		return outBytes, losses, nil
	}
	turns, err := wirejson.ParseRawArray(rawContents)
	if err != nil {
		return nil, nil, err
	}

	rebuiltTurns := make([]jsontext.Value, len(turns))
	anyTurnChanged := false
	strippedAntigravityClaudeThinking := false

	for mIdx, turn := range turns {
		if turn.Kind() != '{' {
			rebuiltTurns[mIdx] = turn
			continue
		}
		tMembers, err := wirejson.ParseOrderedObject(turn)
		if err != nil {
			return nil, nil, err
		}
		role, _ := tMembers.String("role")
		rawParts, hasParts := tMembers.Find("parts")
		if role != "model" || !hasParts || rawParts.Kind() != '[' {
			rebuiltTurns[mIdx] = turn
			continue
		}

		parts, err := wirejson.ParseRawArray(rawParts)
		if err != nil {
			return nil, nil, err
		}
		turnChanged := false
		inFunctionStep := false
		keptParts := make([]jsontext.Value, 0, len(parts))

		for pIdx, part := range parts {
			if part.Kind() != '{' {
				inFunctionStep = false
				keptParts = append(keptParts, part)
				continue
			}
			pMembers, err := wirejson.ParseOrderedObject(part)
			if err != nil {
				return nil, nil, err
			}
			pPath := fmt.Sprintf("contents[%d].parts[%d]", mIdx, pIdx)
			_, hasCamelFC := pMembers.Find("functionCall")
			_, hasSnakeFC := pMembers.Find("function_call")
			hasFC := hasCamelFC || hasSnakeFC
			thPtr := readMemberBoolPtr(pMembers, "thought")
			isThought := thPtr != nil && *thPtr
			sigKey := "thoughtSignature"
			sig, hasSig := pMembers.String("thoughtSignature")
			if !hasSig {
				if snakeSig, okSnake := pMembers.String("thought_signature"); okSnake {
					sig = snakeSig
					hasSig = true
					sigKey = "thought_signature"
				}
			}
			carrier, valid := ir.ParseCarrier(sig)

			if hasFC {
				if !hasSig || !valid {
					if sig == "" && !inFunctionStep && dialect.PlaceholderToken != "" {
						// Inject the step-leading placeholder token onto unsigned
						// functionCall parts emitted by converted non-Gemini turns.
						pMembers = pMembers.Delete("thought_signature")
						pMembers = pMembers.SetString("thoughtSignature", dialect.PlaceholderToken)
						rebuiltPart, encErr := pMembers.Encode()
						if encErr != nil {
							return nil, nil, encErr
						}
						keptParts = append(keptParts, rebuiltPart)
						turnChanged = true
					} else {
						keptParts = append(keptParts, part)
					}
					inFunctionStep = true
					continue
				}

				turnChanged = true
				if carrier.Scheme != ir.SchemePlain &&
					carrier.Data != "" &&
					schemeAndProviderMatch(carrier.Scheme, carrier.ProviderID, dialect) {
					pMembers = pMembers.SetString(sigKey, carrier.Data)
				} else {
					if carrier.Scheme != ir.SchemePlain {
						losses = append(losses, ir.Loss{Kind: ir.LossReplayTokenDropped, Path: pPath})
					}
					if !inFunctionStep && dialect.PlaceholderToken != "" {
						pMembers = pMembers.SetString(sigKey, dialect.PlaceholderToken)
					} else {
						pMembers = pMembers.Delete("thoughtSignature")
						pMembers = pMembers.Delete("thought_signature")
					}
				}
				rebuiltPart, encErr := pMembers.Encode()
				if encErr != nil {
					return nil, nil, encErr
				}
				keptParts = append(keptParts, rebuiltPart)
				inFunctionStep = true
				continue
			}

			inFunctionStep = false

			if isThought {
				if !hasSig || !valid {
					keptParts = append(keptParts, part)
					continue
				}
				turnChanged = true
				if carrier.Scheme != ir.SchemePlain &&
					carrier.Data != "" &&
					schemeAndProviderMatch(carrier.Scheme, carrier.ProviderID, dialect) {
					pMembers = pMembers.SetString(sigKey, carrier.Data)
					if carrier.Redacted {
						pMembers = pMembers.SetString("text", "")
					} else if carrier.Text != "" {
						pMembers = pMembers.SetString("text", carrier.Text)
					}
					rebuiltPart, encErr := pMembers.Encode()
					if encErr != nil {
						return nil, nil, encErr
					}
					keptParts = append(keptParts, rebuiltPart)
					continue
				}

				if carrier.Scheme != ir.SchemePlain {
					losses = append(losses, ir.Loss{Kind: ir.LossReplayTokenDropped, Path: pPath})
				}
				origText, _ := pMembers.String("text")
				visibleText := origText
				if !carrier.Redacted && carrier.Text != "" {
					visibleText = carrier.Text
				}
				if carrier.Redacted {
					visibleText = ""
				}

				if dialect.ReplayScheme == ir.SchemeAntigravityClaude {
					strippedAntigravityClaudeThinking = true
					if strings.TrimSpace(visibleText) == "" {
						if origText != "" || carrier.Text != "" {
							losses = append(losses, ir.Loss{Kind: ir.LossReasoningTextDropped, Path: pPath})
						}
						continue
					}
					pMembers = pMembers.Delete("thought")
					pMembers = pMembers.Delete("thoughtSignature")
					pMembers = pMembers.Delete("thought_signature")
					pMembers = pMembers.SetString("text", visibleText)
					rebuiltPart, encErr := pMembers.Encode()
					if encErr != nil {
						return nil, nil, encErr
					}
					keptParts = append(keptParts, rebuiltPart)
					losses = append(losses, ir.Loss{Kind: ir.LossReasoningTextInlined, Path: pPath})
					continue
				}

				if origText != "" || carrier.Text != "" {
					losses = append(losses, ir.Loss{Kind: ir.LossReasoningTextDropped, Path: pPath})
				}
				continue
			}

			if !hasSig || !valid {
				keptParts = append(keptParts, part)
				continue
			}
			turnChanged = true
			if carrier.Scheme != ir.SchemePlain &&
				carrier.Data != "" &&
				schemeAndProviderMatch(carrier.Scheme, carrier.ProviderID, dialect) {
				pMembers = pMembers.SetString(sigKey, carrier.Data)
				rebuiltPart, encErr := pMembers.Encode()
				if encErr != nil {
					return nil, nil, encErr
				}
				keptParts = append(keptParts, rebuiltPart)
				continue
			}

			if carrier.Scheme != ir.SchemePlain {
				losses = append(losses, ir.Loss{Kind: ir.LossReplayTokenDropped, Path: pPath})
			}
			pMembers = pMembers.Delete("thoughtSignature")
			pMembers = pMembers.Delete("thought_signature")
			if len(pMembers) == 0 {
				continue
			}
			if txt, hasTxt := pMembers.String("text"); hasTxt && txt == "" && len(pMembers) == 1 {
				continue
			}
			rebuiltPart, encErr := pMembers.Encode()
			if encErr != nil {
				return nil, nil, encErr
			}
			keptParts = append(keptParts, rebuiltPart)
		}

		if !turnChanged {
			rebuiltTurns[mIdx] = turn
			continue
		}
		anyTurnChanged = true
		if len(keptParts) == 0 {
			// Supply a non-empty fallback text part when carrier removal empties a
			// model turn so Gemini endpoints never reject an empty parts array.
			placeholder, encErr := wirejson.OrderedObject{
				{Name: "text", Value: wirejson.MarshalString(removedAssistantPlaceholderText)},
			}.Encode()
			if encErr != nil {
				return nil, nil, encErr
			}
			keptParts = []jsontext.Value{placeholder}
		}
		encParts, err := wirejson.EncodeRawArray(keptParts)
		if err != nil {
			return nil, nil, err
		}
		tMembers = tMembers.Set("parts", encParts)
		rebuiltTurn, err := tMembers.Encode()
		if err != nil {
			return nil, nil, err
		}
		rebuiltTurns[mIdx] = rebuiltTurn
	}

	if !anyTurnChanged {
		if !anyWrapperChanged {
			return body, nil, nil
		}
		outBytes, encErr := rootMembers.Encode()
		if encErr != nil {
			return nil, nil, encErr
		}
		return outBytes, losses, nil
	}
	if strippedAntigravityClaudeThinking {
		// Suppress thinkingConfig when Antigravity Claude downgraded an unsigned
		// historical thought block to plain text so Claude thinking validation passes.
		rootMembers, err = stripGeminiThinkingConfigMembers(rootMembers)
		if err != nil {
			return nil, nil, err
		}
	}

	encContents, err := wirejson.EncodeRawArray(rebuiltTurns)
	if err != nil {
		return nil, nil, err
	}
	rootMembers = rootMembers.Set("contents", encContents)
	outBytes, err := rootMembers.Encode()
	if err != nil {
		return nil, nil, err
	}
	return outBytes, losses, nil
}

// stripGeminiThinkingConfigMembers removes thinkingConfig and thinking_config
// from generationConfig or generation_config inside rootMembers. Empty outer
// generation config objects are deleted when no sibling settings remain, and
// malformed nested generationConfig objects return a parse error.
func stripGeminiThinkingConfigMembers(rootMembers wirejson.OrderedObject) (wirejson.OrderedObject, error) {
	for _, gcKey := range []string{"generationConfig", "generation_config"} {
		rawGC, ok := rootMembers.Find(gcKey)
		if !ok || rawGC.Kind() != '{' {
			continue
		}
		gcMembers, err := wirejson.ParseOrderedObject(rawGC)
		if err != nil {
			return nil, err
		}
		prevLen := len(gcMembers)
		gcMembers = gcMembers.Delete("thinkingConfig")
		gcMembers = gcMembers.Delete("thinking_config")
		if len(gcMembers) == prevLen {
			continue
		}
		if len(gcMembers) == 0 {
			rootMembers = rootMembers.Delete(gcKey)
			continue
		}
		encGC, err := gcMembers.Encode()
		if err != nil {
			return nil, err
		}
		rootMembers = rootMembers.Set(gcKey, encGC)
	}
	return rootMembers, nil
}

// rewriteNativeMessagesBody unpacks or removes trc1 carriers in a native
// Anthropic Messages request body while preserving member order and raw numbers.
func rewriteNativeMessagesBody(body []byte, dialect Dialect) ([]byte, []ir.Loss, error) {
	rootMembers, err := wirejson.ParseOrderedObject(body)
	if err != nil {
		return nil, nil, err
	}
	rawMsgs, ok := rootMembers.Find("messages")
	if !ok || rawMsgs.Kind() != '[' {
		return body, nil, nil
	}
	msgElems, err := wirejson.ParseRawArray(rawMsgs)
	if err != nil {
		return nil, nil, err
	}

	passback := dialect.ReasoningHistory == HistoryToolTurns
	var losses []ir.Loss
	rebuiltMsgs := make([]jsontext.Value, len(msgElems))

	for mIdx, elem := range msgElems {
		if elem.Kind() != '{' {
			rebuiltMsgs[mIdx] = elem
			continue
		}
		mMembers, err := wirejson.ParseOrderedObject(elem)
		if err != nil {
			return nil, nil, err
		}
		role, _ := mMembers.String("role")
		rawContent, hasContent := mMembers.Find("content")
		if role != "assistant" || !hasContent || rawContent.Kind() != '[' {
			rebuiltMsgs[mIdx] = elem
			continue
		}

		blocks, err := wirejson.ParseRawArray(rawContent)
		if err != nil {
			return nil, nil, err
		}
		msgChanged := false
		keptBlocks := make([]jsontext.Value, 0, len(blocks))

		for bIdx, blk := range blocks {
			if blk.Kind() != '{' {
				keptBlocks = append(keptBlocks, blk)
				continue
			}
			bMembers, err := wirejson.ParseOrderedObject(blk)
			if err != nil {
				return nil, nil, err
			}
			bType, _ := bMembers.String("type")
			pPath := fmt.Sprintf("messages[%d].parts[%d]", mIdx, bIdx)

			switch bType {
			case "thinking":
				sig, hasSig := bMembers.String("signature")
				carrier, valid := ir.ParseCarrier(sig)
				if !hasSig || !valid {
					keptBlocks = append(keptBlocks, blk)
					continue
				}
				msgChanged = true
				if schemeAndProviderMatch(carrier.Scheme, carrier.ProviderID, dialect) {
					if carrier.Redacted {
						rebuiltBlk, err := buildRedactedBlockFromThinking(bMembers, carrier.Data)
						if err != nil {
							return nil, nil, err
						}
						keptBlocks = append(keptBlocks, rebuiltBlk)
					} else {
						bMembers = bMembers.SetString("signature", carrier.Data)
						if carrier.Text != "" {
							bMembers = bMembers.SetString("thinking", carrier.Text)
						}
						rebuiltBlk, err := bMembers.Encode()
						if err != nil {
							return nil, nil, err
						}
						keptBlocks = append(keptBlocks, rebuiltBlk)
					}
					continue
				}

				if carrier.Scheme != ir.SchemePlain {
					losses = append(losses, ir.Loss{Kind: ir.LossReplayTokenDropped, Path: pPath})
				}
				if passback && carrier.Text != "" {
					bMembers = bMembers.SetString("thinking", carrier.Text)
					bMembers = bMembers.Delete("signature")
					rebuiltBlk, err := bMembers.Encode()
					if err != nil {
						return nil, nil, err
					}
					keptBlocks = append(keptBlocks, rebuiltBlk)
					continue
				}
				origThinking, _ := bMembers.String("thinking")
				if origThinking != "" || carrier.Text != "" {
					losses = append(losses, ir.Loss{Kind: ir.LossReasoningTextDropped, Path: pPath})
				}

			case "redacted_thinking":
				dataStr, hasData := bMembers.String("data")
				carrier, valid := ir.ParseCarrier(dataStr)
				if !hasData || !valid {
					keptBlocks = append(keptBlocks, blk)
					continue
				}
				msgChanged = true
				if schemeAndProviderMatch(carrier.Scheme, carrier.ProviderID, dialect) {
					if !carrier.Redacted && carrier.Text != "" {
						rebuiltBlk, err := buildThinkingBlockFromRedacted(bMembers, carrier.Text, carrier.Data)
						if err != nil {
							return nil, nil, err
						}
						keptBlocks = append(keptBlocks, rebuiltBlk)
					} else {
						bMembers = bMembers.SetString("data", carrier.Data)
						rebuiltBlk, err := bMembers.Encode()
						if err != nil {
							return nil, nil, err
						}
						keptBlocks = append(keptBlocks, rebuiltBlk)
					}
					continue
				}

				if carrier.Scheme != ir.SchemePlain {
					losses = append(losses, ir.Loss{Kind: ir.LossReplayTokenDropped, Path: pPath})
				}
				if passback && carrier.Text != "" {
					rebuiltBlk, err := buildThinkingBlockFromRedacted(bMembers, carrier.Text, "")
					if err != nil {
						return nil, nil, err
					}
					keptBlocks = append(keptBlocks, rebuiltBlk)
					continue
				}

			default:
				keptBlocks = append(keptBlocks, blk)
			}
		}

		if !msgChanged {
			rebuiltMsgs[mIdx] = elem
			continue
		}
		if len(keptBlocks) == 0 {
			// Supply a non-empty placeholder text block when carrier deletion empties
			// an assistant turn so Anthropic endpoints do not reject content:[].
			placeholder, err := marshalTextPlaceholderBlock(removedAssistantPlaceholderText)
			if err != nil {
				return nil, nil, err
			}
			keptBlocks = []jsontext.Value{placeholder}
		}
		encodedContent, err := wirejson.EncodeRawArray(keptBlocks)
		if err != nil {
			return nil, nil, err
		}
		mMembers = mMembers.Set("content", encodedContent)
		rebuiltMsg, err := mMembers.Encode()
		if err != nil {
			return nil, nil, err
		}
		rebuiltMsgs[mIdx] = rebuiltMsg
	}

	disableTopThinking := false
	if !passback && isMessagesThinkingEnabled(rootMembers) {
		needsDowngrade, err := nativeToolLoopLacksLeadingThinking(rebuiltMsgs)
		if err != nil {
			return nil, nil, err
		}
		if needsDowngrade {
			// Downgrade remaining thinking blocks to plain text; top-level thinking
			// and dependent clear_thinking_20251015 edits are removed together once
			// messages are serialized via the shared protocol helper.
			disableTopThinking = true
			rebuiltMsgs, err = downgradeRemainingMessagesThinking(rebuiltMsgs, &losses)
			if err != nil {
				return nil, nil, err
			}
		}
	}

	encodedMsgs, err := wirejson.EncodeRawArray(rebuiltMsgs)
	if err != nil {
		return nil, nil, err
	}
	rootMembers = rootMembers.Set("messages", encodedMsgs)
	outBytes, err := rootMembers.Encode()
	if err != nil {
		return nil, nil, err
	}
	if disableTopThinking {
		stripped, ok := protocol.DisableMessagesThinkingBytes(outBytes)
		if !ok {
			return nil, nil, errors.New("strip top-level thinking from native Messages request")
		}
		outBytes = stripped
	}
	return outBytes, losses, nil
}

// isMessagesThinkingEnabled reports whether rootMembers sets thinking.type to "enabled" or "adaptive".
func isMessagesThinkingEnabled(rootMembers wirejson.OrderedObject) bool {
	rawTh, ok := rootMembers.Find("thinking")
	if !ok || rawTh.Kind() != '{' {
		return false
	}
	thMembers, err := wirejson.ParseOrderedObject(rawTh)
	if err != nil {
		return false
	}
	thType, _ := thMembers.String("type")
	return thType == "enabled" || thType == "adaptive"
}

// nativeToolLoopLacksLeadingThinking reports whether the final two messages in
// msgs form an active [assistant(tool_use), user(tool_result)] loop whose
// assistant turn no longer begins with a thinking or redacted_thinking block.
func nativeToolLoopLacksLeadingThinking(msgs []jsontext.Value) (bool, error) {
	if len(msgs) < 2 {
		return false, nil
	}
	lastUser := msgs[len(msgs)-1]
	lastAsst := msgs[len(msgs)-2]
	if lastUser.Kind() != '{' || lastAsst.Kind() != '{' {
		return false, nil
	}

	uMembers, err := wirejson.ParseOrderedObject(lastUser)
	if err != nil {
		return false, err
	}
	if role, _ := uMembers.String("role"); role != "user" {
		return false, nil
	}
	hasToolResult, _, _, err := inspectNativeMessageBlocks(uMembers)
	if err != nil || !hasToolResult {
		return false, err
	}

	aMembers, err := wirejson.ParseOrderedObject(lastAsst)
	if err != nil {
		return false, err
	}
	if role, _ := aMembers.String("role"); role != "assistant" {
		return false, nil
	}
	_, hasToolUse, startsWithThinking, err := inspectNativeMessageBlocks(aMembers)
	if err != nil {
		return false, err
	}
	return hasToolUse && !startsWithThinking, nil
}

// inspectNativeMessageBlocks inspects content[] inside msgMembers for tool_result,
// tool_use, and leading thinking/redacted_thinking blocks.
func inspectNativeMessageBlocks(msgMembers wirejson.OrderedObject) (bool, bool, bool, error) {
	rawContent, ok := msgMembers.Find("content")
	if !ok || rawContent.Kind() != '[' {
		return false, false, false, nil
	}
	blocks, err := wirejson.ParseRawArray(rawContent)
	if err != nil {
		return false, false, false, err
	}
	hasToolResult := false
	hasToolUse := false
	startsWithThinking := false
	for idx, blk := range blocks {
		if blk.Kind() != '{' {
			continue
		}
		bMembers, err := wirejson.ParseOrderedObject(blk)
		if err != nil {
			return false, false, false, err
		}
		bType, _ := bMembers.String("type")
		if idx == 0 && (bType == "thinking" || bType == "redacted_thinking") {
			startsWithThinking = true
		}
		switch bType {
		case "tool_result":
			hasToolResult = true
		case "tool_use":
			hasToolUse = true
		}
	}
	return hasToolResult, hasToolUse, startsWithThinking, nil
}

// downgradeRemainingMessagesThinking converts any surviving assistant thinking
// blocks in msgs into ordinary text blocks and removes surviving redacted_thinking
// blocks via jsontext without float64 re-parsing.
func downgradeRemainingMessagesThinking(msgs []jsontext.Value, losses *[]ir.Loss) ([]jsontext.Value, error) {
	out := make([]jsontext.Value, len(msgs))
	for mIdx, elem := range msgs {
		if elem.Kind() != '{' {
			out[mIdx] = elem
			continue
		}
		mMembers, err := wirejson.ParseOrderedObject(elem)
		if err != nil {
			return nil, err
		}
		role, _ := mMembers.String("role")
		rawContent, hasContent := mMembers.Find("content")
		if role != "assistant" || !hasContent || rawContent.Kind() != '[' {
			out[mIdx] = elem
			continue
		}

		blocks, err := wirejson.ParseRawArray(rawContent)
		if err != nil {
			return nil, err
		}
		changed := false
		var newBlocks []jsontext.Value
		for bIdx, blk := range blocks {
			if blk.Kind() != '{' {
				newBlocks = append(newBlocks, blk)
				continue
			}
			bMembers, err := wirejson.ParseOrderedObject(blk)
			if err != nil {
				return nil, err
			}
			bType, _ := bMembers.String("type")
			pPath := fmt.Sprintf("messages[%d].parts[%d]", mIdx, bIdx)
			switch bType {
			case "thinking":
				changed = true
				thinkText, _ := bMembers.String("thinking")
				if thinkText != "" {
					txtBlk, err := buildTextBlockFromThinking(bMembers, thinkText)
					if err != nil {
						return nil, err
					}
					newBlocks = append(newBlocks, txtBlk)
					*losses = append(*losses, ir.Loss{Kind: ir.LossReasoningTextInlined, Path: pPath})
				} else {
					*losses = append(*losses, ir.Loss{Kind: ir.LossReasoningTextDropped, Path: pPath})
				}
			case "redacted_thinking":
				changed = true
				*losses = append(*losses, ir.Loss{Kind: ir.LossReplayTokenDropped, Path: pPath})
			default:
				newBlocks = append(newBlocks, blk)
			}
		}

		if !changed {
			out[mIdx] = elem
			continue
		}
		if len(newBlocks) == 0 {
			placeholder, err := marshalTextPlaceholderBlock(removedAssistantPlaceholderText)
			if err != nil {
				return nil, err
			}
			newBlocks = []jsontext.Value{placeholder}
		}
		encContent, err := wirejson.EncodeRawArray(newBlocks)
		if err != nil {
			return nil, err
		}
		mMembers = mMembers.Set("content", encContent)
		rebuilt, err := mMembers.Encode()
		if err != nil {
			return nil, err
		}
		out[mIdx] = rebuilt
	}
	return out, nil
}

// rewriteNativeResponsesBody unpacks matching trc1 carriers and strips
// mismatched carriers inside HTTP Responses or WS response.create payloads.
func rewriteNativeResponsesBody(body []byte, dialect Dialect) ([]byte, []ir.Loss, error) {
	rootMembers, err := wirejson.ParseOrderedObject(body)
	if err != nil {
		return nil, nil, err
	}

	var losses []ir.Loss
	changed := false
	topStoreFalse := isStoreExplicitlyFalse(rootMembers)

	if rawInput, ok := rootMembers.Find("input"); ok && rawInput.Kind() == '[' {
		rebuiltInput, inChanged, inLosses, err := rewriteNativeResponsesInputArray(rawInput, dialect, topStoreFalse)
		if err != nil {
			return nil, nil, err
		}
		if inChanged {
			rootMembers = rootMembers.Set("input", rebuiltInput)
			changed = true
			losses = append(losses, inLosses...)
		}
	}

	if rawResp, ok := rootMembers.Find("response"); ok && rawResp.Kind() == '{' {
		respMembers, err := wirejson.ParseOrderedObject(rawResp)
		if err != nil {
			return nil, nil, err
		}
		nestedStoreFalse := topStoreFalse || isStoreExplicitlyFalse(respMembers)
		if nestedInput, hasIn := respMembers.Find("input"); hasIn && nestedInput.Kind() == '[' {
			rebuiltNested, nChanged, nLosses, err := rewriteNativeResponsesInputArray(nestedInput, dialect, nestedStoreFalse)
			if err != nil {
				return nil, nil, err
			}
			if nChanged {
				respMembers = respMembers.Set("input", rebuiltNested)
				encodedResp, err := respMembers.Encode()
				if err != nil {
					return nil, nil, err
				}
				rootMembers = rootMembers.Set("response", encodedResp)
				changed = true
				losses = append(losses, nLosses...)
			}
		}
	}

	if !changed {
		return body, nil, nil
	}
	outBytes, err := rootMembers.Encode()
	if err != nil {
		return nil, nil, err
	}
	return outBytes, losses, nil
}

// rewriteNativeResponsesInputArray rewrites reasoning items carrying trc1
// envelopes inside rawInput via the shared Responses reasoning stripping rule:
// items with non-empty visible summary/content and an associated assistant
// follower drop encrypted_content and literal null content (plus synthetic IDs
// when storeFalse is true), while empty or dangling items are omitted.
func rewriteNativeResponsesInputArray(
	rawInput jsontext.Value,
	dialect Dialect,
	storeFalse bool,
) (jsontext.Value, bool, []ir.Loss, error) {
	items, err := wirejson.ParseRawArray(rawInput)
	if err != nil {
		return nil, false, nil, err
	}

	var losses []ir.Loss
	changed := false
	kept := make([]jsontext.Value, 0, len(items))

	for idx, item := range items {
		if item.Kind() != '{' {
			kept = append(kept, item)
			continue
		}
		iMembers, err := wirejson.ParseOrderedObject(item)
		if err != nil {
			return nil, false, nil, err
		}
		iType, _ := iMembers.String("type")
		if iType != "reasoning" {
			kept = append(kept, item)
			continue
		}
		encStr, hasEnc := iMembers.String("encrypted_content")
		carrier, valid := ir.ParseCarrier(encStr)
		if !hasEnc || !valid {
			kept = append(kept, item)
			continue
		}

		changed = true
		iPath := fmt.Sprintf("input[%d]", idx)
		if schemeAndProviderMatch(carrier.Scheme, carrier.ProviderID, dialect) {
			iMembers = iMembers.SetString("encrypted_content", carrier.Data)
			rebuilt, err := iMembers.Encode()
			if err != nil {
				return nil, false, nil, err
			}
			kept = append(kept, rebuilt)
			continue
		}

		if carrier.Scheme != ir.SchemePlain {
			losses = append(losses, ir.Loss{Kind: ir.LossReplayTokenDropped, Path: iPath})
		}
		hasFollower := protocol.ResponsesReasoningHasFollower(items, idx)
		rebuilt, _, keep, err := protocol.StripResponsesReasoningReplayState(item, storeFalse, hasFollower)
		if err != nil {
			return nil, false, nil, err
		}
		if keep {
			kept = append(kept, rebuilt)
			continue
		}
		if carrier.Scheme == ir.SchemePlain && carrier.Text != "" {
			losses = append(losses, ir.Loss{Kind: ir.LossReasoningTextDropped, Path: iPath})
		}
	}

	if !changed {
		return rawInput, false, nil, nil
	}
	encoded, err := wirejson.EncodeRawArray(kept)
	if err != nil {
		return nil, false, nil, err
	}
	return encoded, true, losses, nil
}

// isStoreExplicitlyFalse reports whether members contains a boolean false value under "store".
func isStoreExplicitlyFalse(members wirejson.OrderedObject) bool {
	rawStore, ok := members.Find("store")
	return ok && rawStore.Kind() == 'f'
}

// buildRedactedBlockFromThinking constructs a redacted_thinking block preserving optional cache_control.
func buildRedactedBlockFromThinking(src wirejson.OrderedObject, data string) (jsontext.Value, error) {
	out := wirejson.OrderedObject{
		{Name: "type", Value: wirejson.MarshalString("redacted_thinking")},
		{Name: "data", Value: wirejson.MarshalString(data)},
	}
	if cc, ok := src.Find("cache_control"); ok {
		out = append(out, wirejson.Member{Name: "cache_control", Value: cc})
	}
	return out.Encode()
}

// buildThinkingBlockFromRedacted constructs a thinking block from a redacted_thinking carrier.
func buildThinkingBlockFromRedacted(src wirejson.OrderedObject, thinkingText, signature string) (jsontext.Value, error) {
	out := wirejson.OrderedObject{
		{Name: "type", Value: wirejson.MarshalString("thinking")},
		{Name: "thinking", Value: wirejson.MarshalString(thinkingText)},
	}
	if signature != "" {
		out = append(out, wirejson.Member{Name: "signature", Value: wirejson.MarshalString(signature)})
	}
	if cc, ok := src.Find("cache_control"); ok {
		out = append(out, wirejson.Member{Name: "cache_control", Value: cc})
	}
	return out.Encode()
}

// buildTextBlockFromThinking downgrades a thinking block into a plain text block preserving cache_control.
func buildTextBlockFromThinking(src wirejson.OrderedObject, text string) (jsontext.Value, error) {
	out := wirejson.OrderedObject{
		{Name: "type", Value: wirejson.MarshalString("text")},
		{Name: "text", Value: wirejson.MarshalString(text)},
	}
	if cc, ok := src.Find("cache_control"); ok {
		out = append(out, wirejson.Member{Name: "cache_control", Value: cc})
	}
	return out.Encode()
}

// marshalTextPlaceholderBlock serializes a Messages text content block containing placeholder.
func marshalTextPlaceholderBlock(placeholder string) (jsontext.Value, error) {
	return wirejson.OrderedObject{
		{Name: "type", Value: wirejson.MarshalString("text")},
		{Name: "text", Value: wirejson.MarshalString(placeholder)},
	}.Encode()
}

// newZeroCopyDecoder constructs a jsontext.Decoder backed directly by a
// capacity-clipped view of raw so streaming scans avoid intermediate io.Reader
// buffer copies while tolerating invalid UTF-8 bytes. Capacity clipping prevents
// internal buffer growth from appending into raw's spare capacity while callers
// keep raw unchanged for the decoder's lifetime.
func newZeroCopyDecoder(raw []byte) *jsontext.Decoder {
	return jsontext.NewDecoder(bytes.NewBuffer(slices.Clip(raw)), jsontext.AllowInvalidUTF8(true))
}

// unmarshalPermissive decodes raw into dst with invalid UTF-8 tolerated and duplicate keys rejected.
func unmarshalPermissive(raw []byte, dst any) error {
	return json.Unmarshal(raw, dst, jsontext.AllowInvalidUTF8(true))
}
