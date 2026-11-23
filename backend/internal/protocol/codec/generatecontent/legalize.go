package generatecontent

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
)

// legalize.go normalizes IR system instructions and multi-turn conversations into
// strictly valid Google Gemini GenerateContent contents arrays while recording
// original-coordinate ir.Loss entries for every relocated, repaired, lowered,
// dropped, inlined, or reordered element.
//
// System and developer messages fold into systemInstruction with
// LossSystemRelocated, adjacent assistant turns merge before pairing, and
// unanswered tool_call items or orphan tool_result items prune with
// LossToolPairingRepaired. Paired functionResponse parts reorder into call
// invocation order within contiguous runs (recording LossPartsReordered when
// changed) and relocate nested media into sibling user parts (recording
// LossMediaRelocated). Unsigned historical reasoning drops on standard Gemini or
// downgrades to visible text while stripping thinkingConfig under the
// antigravity_claude replay scheme, and step-initial unsigned functionCall parts
// receive Dialect.PlaceholderToken when required (4b05d79a5).

const (
	// customToolWrapperSchemaJSON defines the {"input": "..."} wrapper schema
	// used when a standalone Gemini request encodes an unlowered custom tool.
	customToolWrapperSchemaJSON = `{"type":"object","properties":{"input":{"type":"string","description":"The raw input for this tool, passed through verbatim."}},"required":["input"]}`

	// clientSearchProxyName and clientSearchProxySchemaJSON define the function
	// proxy used when a standalone Gemini request encodes an unlowered tool_search tool.
	clientSearchProxyName       = "tool_search"
	clientSearchProxySchemaJSON = `{"type":"object","properties":{"query":{"type":"string","description":"Search query for tools or connectors to load."},"limit":{"type":"integer","description":"Maximum number of tool groups to return."}},"required":["query"]}`

	// defaultGeminiToolNameMaxBytes bounds Gemini FunctionDeclaration names to
	// Google's 64-byte identifier limit when Dialect leaves ToolNameMaxBytes unset.
	defaultGeminiToolNameMaxBytes = 64
)

// geminiIdentPattern matches legal Gemini FunctionDeclaration names
// (ASCII letter or underscore start followed by up to 63 identifier bytes).
var geminiIdentPattern = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_.:-]*$`)

// trackedReqPart pairs one source ir.Part with its original IR path coordinate.
type trackedReqPart struct {
	part      ir.Part // source IR part value
	path      string  // original IR coordinate such as "messages[2].parts[1]"
	origOrder int     // zero-based sequence index within the turn
}

// trackedCallCandidate holds a validated assistant functionCall awaiting pairing.
type trackedCallCandidate struct {
	callID           string                    // non-empty correlation identifier
	wireID           string                    // wire "id" written on functionCall ("" for gemcall_)
	name             string                    // sanitized Gemini FunctionDeclaration name
	lowered          bool                      // whether resolveGeminiCallableName recorded LossToolLowered
	args             jsontext.Value            // validated JSON object bytes
	signature        string                    // explicit ReplayToken data when signed
	unsigned         bool                      // whether Call.Unsigned forbids placeholder injection
	partUnknown      map[string]jsontext.Value // preserved outer Part.Extra members
	callUnknown      map[string]jsontext.Value // preserved nested functionCall Extra members
	path             string                    // original IR part coordinate
	origOrder        int                       // zero-based sequence index within the turn
	invocationSerial int                       // monotonic call serial across the conversation
}

// trackedResultSlot holds one split tool_result item during pairing resolution.
type trackedResultSlot struct {
	partPath    string                    // original IR path of the PartToolResult
	msgPath     string                    // original IR path of owning RoleTool message
	stageIdx    int                       // index inside stages slice
	msgUnknown  map[string]jsontext.Value // preserved Extra from owning RoleTool message
	part        ir.Part                   // source PartToolResult
	result      ir.ToolResult             // cloned tool result with linked ToolRef
	wireID      string                    // wire "id" matched from paired call
	wireName    string                    // sanitized Gemini function name
	callLowered bool                      // whether paired call recorded LossToolLowered
	callSerial  int                       // paired call invocationSerial for ordering
	claimed     bool                      // true once paired to an assistant functionCall
	dropped     bool                      // true when invalidated by a pruned call
}

// stageTurn represents one intermediate user, assistant, or tool turn before pairing.
type stageTurn struct {
	role           ir.Role                   // RoleUser, RoleAssistant, or RoleTool
	firstMsgPath   string                    // original IR path of first merged message
	extraOwnerPath string                    // original IR path owning unknown when non-empty
	unknown        map[string]jsontext.Value // preserved same-origin Message.Extra members
	items          []stageAssistantItem      // ordered parts and call candidates on assistant turns
	seenCallIDs    map[string]bool           // deduplicates call IDs within one assistant turn
	userParts      []trackedReqPart          // ordered parts on user turns
	toolSlot       *trackedResultSlot        // single tool_result slot when role is RoleTool
	nextItemOrder  int                       // monotonic item ordinal within merged assistant turn
}

// stageAssistantItem holds either a non-call assistant part or a validated call candidate.
type stageAssistantItem struct {
	isCall bool                 // true when cand is active; false when part is active
	part   trackedReqPart       // non-call assistant part
	cand   trackedCallCandidate // validated assistant functionCall candidate
}

// legalizedConversation bundles the legalized system parts, contents turns, and
// whether antigravity_claude downgraded any unsigned historical reasoning block.
type legalizedConversation struct {
	systemParts      []jsontext.Value // serialized systemInstruction.parts entries
	contents         []wireContent    // alternating legalized user and model turns
	strippedThinking bool             // true when antigravity_claude inlined unsigned thinking
}

// stagedOutTurn holds serialized Gemini parts before final adjacent same-role merging.
type stagedOutTurn struct {
	role         string                    // "user" or "model"
	irRole       ir.Role                   // originating IR Role (RoleUser, RoleTool, RoleAssistant)
	msgPath      string                    // original IR message coordinate
	extraMsgPath string                    // original IR message coordinate owning unknown
	parts        []jsontext.Value          // non-empty serialized Gemini Part objects
	unknown      map[string]jsontext.Value // preserved same-origin Content Extra members
}

// legalizeRequestConversation converts req.System and req.Messages into Gemini
// systemInstruction parts and alternating user/model contents turns without
// mutating caller-owned slices.
func legalizeRequestConversation(
	req *ir.Request,
	dialect ir.Dialect,
	maxNameBytes int,
	losses *[]ir.Loss,
) (legalizedConversation, error) {
	var out legalizedConversation
	if len(req.Messages) == 0 {
		return out, errors.New("encode generatecontent request: messages must be non-empty")
	}

	callToolIndex := indexRequestCallRefs(req.Messages)

	for i, p := range req.System {
		sPath := fmt.Sprintf("system[%d]", i)
		rawPart, ok, err := encodeSystemOrUserPart(p, sPath, losses)
		if err != nil {
			return out, err
		}
		if ok {
			out.systemParts = append(out.systemParts, rawPart)
		}
	}

	var stages []stageTurn
	invalidCallIDs := make(map[string]bool)
	nextCallSerial := 1

	for mIdx, msg := range req.Messages {
		mPath := fmt.Sprintf("messages[%d]", mIdx)
		if msg.ID != "" {
			*losses = append(*losses, ir.Loss{
				Kind: ir.LossIDRewritten,
				Path: mPath + ".id",
			})
		}

		if msg.Role == ir.RoleSystem || msg.Role == ir.RoleDeveloper {
			*losses = append(*losses, ir.Loss{
				Kind: ir.LossSystemRelocated,
				Path: mPath,
			})
			dropMessageExtraOnRelocate(msg.Extra, mPath, losses)
			for pIdx, p := range msg.Parts {
				pPath := fmt.Sprintf("%s.parts[%d]", mPath, pIdx)
				rawPart, ok, err := encodeRelocatedSystemPart(p, pPath, losses)
				if err != nil {
					return out, err
				}
				if ok {
					out.systemParts = append(out.systemParts, rawPart)
				}
			}
			continue
		}

		msgUnknown := restoreOrDropExtra(msg.Extra, mPath, losses)

		if msg.Role == ir.RoleTool {
			for pIdx, p := range msg.Parts {
				pPath := fmt.Sprintf("%s.parts[%d]", mPath, pIdx)
				if p.Kind != ir.PartToolResult || p.Result == nil {
					continue
				}
				if p.ID != "" {
					*losses = append(*losses, ir.Loss{Kind: ir.LossIDRewritten, Path: pPath + ".id"})
				}
				clonedPart := p.Clone()
				resCopy := *clonedPart.Result
				if resCopy.Tool == (ir.ToolRef{}) && resCopy.CallID != "" {
					if ref, ok := callToolIndex[resCopy.CallID]; ok {
						resCopy.Tool = ref
					}
				}
				var slotUnknown map[string]jsontext.Value
				if pIdx == 0 {
					slotUnknown = msgUnknown
				}
				slot := &trackedResultSlot{
					partPath:   pPath,
					msgPath:    mPath,
					stageIdx:   len(stages),
					msgUnknown: slotUnknown,
					part:       p,
					result:     resCopy,
				}
				stages = append(stages, stageTurn{
					role:         ir.RoleTool,
					firstMsgPath: mPath,
					toolSlot:     slot,
				})
			}
			continue
		}

		if msg.Role == ir.RoleAssistant {
			var target *stageTurn
			if len(stages) > 0 && stages[len(stages)-1].role == ir.RoleAssistant {
				target = &stages[len(stages)-1]
				dropExtraOnMergedAssistantStage(target, msgUnknown, mPath, losses)
			} else {
				var ownerPath string
				if len(msgUnknown) > 0 {
					ownerPath = mPath
				}
				stages = append(stages, stageTurn{
					role:           ir.RoleAssistant,
					firstMsgPath:   mPath,
					extraOwnerPath: ownerPath,
					unknown:        msgUnknown,
					seenCallIDs:    make(map[string]bool),
				})
				target = &stages[len(stages)-1]
			}

			for pIdx, p := range msg.Parts {
				pPath := fmt.Sprintf("%s.parts[%d]", mPath, pIdx)
				order := target.nextItemOrder
				target.nextItemOrder++
				if p.Kind == ir.PartToolCall && p.Call != nil {
					cand, keep, err := prepareCallCandidate(p, pPath, order, maxNameBytes, &nextCallSerial, target.seenCallIDs, invalidCallIDs, losses)
					if err != nil {
						return out, err
					}
					if keep {
						target.items = append(target.items, stageAssistantItem{
							isCall: true,
							cand:   cand,
						})
					}
					continue
				}
				target.items = append(target.items, stageAssistantItem{
					isCall: false,
					part: trackedReqPart{
						part:      p,
						path:      pPath,
						origOrder: order,
					},
				})
			}
			continue
		}

		// User turns accumulate parts in original appearance order.
		uParts := make([]trackedReqPart, len(msg.Parts))
		for pIdx, p := range msg.Parts {
			uParts[pIdx] = trackedReqPart{
				part:      p,
				path:      fmt.Sprintf("%s.parts[%d]", mPath, pIdx),
				origOrder: pIdx,
			}
		}
		stages = append(stages, stageTurn{
			role:         ir.RoleUser,
			firstMsgPath: mPath,
			unknown:      msgUnknown,
			userParts:    uParts,
		})
	}

	outContents, stripped, err := pairAndSerializeStages(stages, dialect, maxNameBytes, invalidCallIDs, losses)
	if err != nil {
		return out, err
	}
	if len(outContents) == 0 {
		return out, errors.New("encode generatecontent request: no conversation parts survived legalization")
	}
	out.contents = outContents
	out.strippedThinking = stripped
	return out, nil
}

// indexRequestCallRefs builds a read-only CallID-to-ToolRef map mimicking ir.Link
// without mutating the caller's ir.Request struct.
func indexRequestCallRefs(msgs []ir.Message) map[string]ir.ToolRef {
	seen := make(map[string]ir.ToolRef)
	for mIdx := range msgs {
		for pIdx := range msgs[mIdx].Parts {
			p := &msgs[mIdx].Parts[pIdx]
			if p.Kind == ir.PartToolCall && p.Call != nil && p.Call.CallID != "" {
				if p.Call.Tool != (ir.ToolRef{}) {
					seen[p.Call.CallID] = p.Call.Tool
				}
			}
		}
	}
	return seen
}

// dropMessageExtraOnRelocate records LossExtraDropped when a relocated system or
// developer message carried non-zero Extra metadata.
func dropMessageExtraOnRelocate(extra ir.Extra, mPath string, losses *[]ir.Loss) {
	if !extra.IsZero() {
		*losses = append(*losses, ir.Loss{
			Kind: ir.LossExtraDropped,
			Path: mPath,
		})
	}
}

// dropExtraOnMergedAssistantStage clears Message.Extra on both merged
// RoleAssistant turns and records LossExtraDropped so VerifyEssence coalescing holds.
func dropExtraOnMergedAssistantStage(
	target *stageTurn,
	msgUnknown map[string]jsontext.Value,
	mPath string,
	losses *[]ir.Loss,
) {
	if len(target.unknown) > 0 {
		*losses = append(*losses, ir.Loss{
			Kind: ir.LossExtraDropped,
			Path: target.extraOwnerPath,
		})
		target.unknown = nil
		target.extraOwnerPath = ""
	}
	if len(msgUnknown) > 0 {
		*losses = append(*losses, ir.Loss{
			Kind: ir.LossExtraDropped,
			Path: mPath,
		})
	}
}

// prepareCallCandidate validates and lowers an assistant PartToolCall before
// pairing against following RoleTool slots. Hosted tool calls drop as opaque
// items while malformed JSON arguments prune with LossToolPairingRepaired.
func prepareCallCandidate(
	p ir.Part,
	pPath string,
	order int,
	maxNameBytes int,
	nextSerial *int,
	seenInTurn map[string]bool,
	invalidCallIDs map[string]bool,
	losses *[]ir.Loss,
) (trackedCallCandidate, bool, error) {
	call := p.Call
	if call.Tool.Kind == ir.ToolHosted {
		if p.ID != "" {
			*losses = append(*losses, ir.Loss{Kind: ir.LossIDRewritten, Path: pPath + ".id"})
		}
		if p.Cache != nil {
			*losses = append(*losses, ir.Loss{Kind: ir.LossCacheMarkDropped, Path: pPath})
		}
		_ = restoreOrDropExtra(p.Extra, pPath, losses)
		*losses = append(*losses, ir.Loss{
			Kind:   ir.LossOpaqueItemDropped,
			Path:   pPath,
			Detail: call.Tool.Name,
		})
		if call.CallID != "" {
			invalidCallIDs[call.CallID] = true
		}
		return trackedCallCandidate{}, false, nil
	}

	if call.CallID != "" && seenInTurn[call.CallID] {
		*losses = append(*losses, ir.Loss{
			Kind:   ir.LossToolPairingRepaired,
			Path:   pPath,
			Detail: "duplicate_call_id_in_turn",
		})
		return trackedCallCandidate{}, false, nil
	}

	argsBytes, ok, err := buildGeminiCallArgs(*call)
	if err != nil {
		return trackedCallCandidate{}, false, err
	}
	if !ok {
		if call.CallID != "" {
			invalidCallIDs[call.CallID] = true
		}
		*losses = append(*losses, ir.Loss{
			Kind:   ir.LossToolPairingRepaired,
			Path:   pPath,
			Detail: "invalid_tool_arguments",
		})
		return trackedCallCandidate{}, false, nil
	}

	if p.ID != "" {
		*losses = append(*losses, ir.Loss{Kind: ir.LossIDRewritten, Path: pPath + ".id"})
	}
	if p.Cache != nil {
		*losses = append(*losses, ir.Loss{Kind: ir.LossCacheMarkDropped, Path: pPath})
	}

	serial := *nextSerial
	*nextSerial++

	callID := call.CallID
	wireID := callID
	if callID == "" {
		callID = fmt.Sprintf("call_%d", serial)
		wireID = callID
		*losses = append(*losses, ir.Loss{
			Kind: ir.LossIDRewritten,
			Path: pPath + ".call_id",
		})
	} else if strings.HasPrefix(callID, namelessCallIDPrefix) {
		// Omit wire "id" on calls that originated from nameless Gemini wire
		// functionCall parts so same-protocol round trips stay byte-identical.
		wireID = ""
	}

	seenInTurn[callID] = true
	lossesBefore := len(*losses)
	fnName := resolveGeminiCallableName(call.Tool, maxNameBytes, pPath, losses)
	wasLowered := len(*losses) > lossesBefore

	var sig string
	if call.Token != nil {
		sig = extractGeminiSignature(call.Token, pPath, losses)
	}

	partUnknown := restoreOrDropExtra(p.Extra, pPath, losses)
	callUnknown, _ := extractSubObjectUnknown(partUnknown, "functionCall", "id", "name", "args")
	delete(partUnknown, "functionCall")
	stripModeledPartKeys(partUnknown)

	return trackedCallCandidate{
		callID:           callID,
		wireID:           wireID,
		name:             fnName,
		lowered:          wasLowered,
		args:             argsBytes,
		signature:        sig,
		unsigned:         call.Unsigned,
		partUnknown:      partUnknown,
		callUnknown:      callUnknown,
		path:             pPath,
		origOrder:        order,
		invocationSerial: serial,
	}, true, nil
}

// buildGeminiCallArgs normalizes ToolCall.Arguments into a single JSON object,
// wrapping custom free-form strings inside {"input": "..."}.
func buildGeminiCallArgs(call ir.ToolCall) (jsontext.Value, bool, error) {
	if call.Tool.Kind == ir.ToolCustom {
		raw, err := marshalDeterministic(map[string]string{"input": call.Arguments})
		if err != nil {
			return nil, false, err
		}
		return jsontext.Value(raw), true, nil
	}
	trimmed := strings.TrimSpace(call.Arguments)
	if trimmed == "" {
		return jsontext.Value("{}"), true, nil
	}
	if !isValidSingleJSONObject([]byte(trimmed)) {
		return nil, false, nil
	}
	return compactRawJSON(jsontext.Value(trimmed)), true, nil
}

// extractGeminiSignature returns tok.Data when tok.Scheme is empty (including
// gateway-sealed trc1 carrier strings) or ir.SchemeGemini; tokens explicitly
// tagged with another provider scheme drop and record LossReplayTokenDropped.
func extractGeminiSignature(tok *ir.ReplayToken, pPath string, losses *[]ir.Loss) string {
	if tok == nil || tok.Data == "" {
		return ""
	}
	if tok.Scheme != "" && tok.Scheme != ir.SchemeGemini {
		*losses = append(*losses, ir.Loss{
			Kind: ir.LossReplayTokenDropped,
			Path: pPath,
		})
		return ""
	}
	return tok.Data
}

// pairAndSerializeStages pairs assistant functionCall candidates with immediately
// following RoleTool slots, prunes orphans, reorders paired results into call
// order, and coalesces adjacent same-role turns.
func pairAndSerializeStages(
	stages []stageTurn,
	dialect ir.Dialect,
	maxNameBytes int,
	invalidCallIDs map[string]bool,
	losses *[]ir.Loss,
) ([]wireContent, bool, error) {
	var staged []stagedOutTurn
	strippedThinking := false
	finalModelStepOrd := 0
	finalModelCallCount := 0

	i := 0
	for i < len(stages) {
		st := &stages[i]
		switch st.role {
		case ir.RoleAssistant:
			var resultWindow []*trackedResultSlot
			scan := i + 1
			for scan < len(stages) && stages[scan].role != ir.RoleAssistant {
				if stages[scan].role == ir.RoleTool && stages[scan].toolSlot != nil {
					resultWindow = append(resultWindow, stages[scan].toolSlot)
				}
				scan++
			}

			mergesIntoPrevModel := len(staged) > 0 && staged[len(staged)-1].role == geminiRoleModel
			effectiveStepOrd := finalModelStepOrd + 1
			effectiveCallBase := 0
			if mergesIntoPrevModel {
				effectiveStepOrd = finalModelStepOrd
				effectiveCallBase = finalModelCallCount
			}

			matchedCalls := make(map[int]bool)
			survivingCallCount := 0
			for idx := range st.items {
				if !st.items[idx].isCall {
					continue
				}
				cand := &st.items[idx].cand
				var matchedSlot *trackedResultSlot
				for _, slot := range resultWindow {
					if !slot.claimed && !slot.dropped && slot.result.CallID != "" && slot.result.CallID == cand.callID {
						matchedSlot = slot
						break
					}
				}
				if matchedSlot == nil {
					*losses = append(*losses, ir.Loss{
						Kind:   ir.LossToolPairingRepaired,
						Path:   cand.path,
						Detail: "unanswered_tool_call",
					})
					continue
				}
				matchedSlot.claimed = true
				matchedSlot.wireID = cand.wireID
				matchedSlot.wireName = cand.name
				matchedSlot.callLowered = cand.lowered
				matchedSlot.callSerial = cand.invocationSerial
				matchedCalls[idx] = true

				// When wire "id" stays omitted on a nameless gemcall_ invocation,
				// check whether step merging, call pruning, or name sanitization
				// changes the deterministic CallID derived on re-decoding.
				if cand.wireID == "" {
					redecodedID := deriveNamelessCallID(
						effectiveStepOrd,
						effectiveCallBase+survivingCallCount,
						cand.name,
						string(cand.args),
					)
					if redecodedID != cand.callID {
						*losses = append(*losses,
							ir.Loss{Kind: ir.LossIDRewritten, Path: cand.path + ".call_id"},
							ir.Loss{Kind: ir.LossIDRewritten, Path: matchedSlot.partPath + ".call_id"},
						)
					}
				}
				survivingCallCount++
			}

			modelParts, turnStripped, err := serializeAssistantTurnItems(st.items, matchedCalls, dialect, losses)
			if err != nil {
				return nil, false, err
			}
			if turnStripped {
				strippedThinking = true
			}
			if len(modelParts) > 0 {
				if mergesIntoPrevModel {
					finalModelCallCount += survivingCallCount
				} else {
					finalModelStepOrd++
					finalModelCallCount = survivingCallCount
				}
				cleanedUnknown := stripModeledContentKeys(st.unknown)
				var ownerPath string
				if len(cleanedUnknown) > 0 {
					ownerPath = st.extraOwnerPath
					if ownerPath == "" {
						ownerPath = st.firstMsgPath
					}
				}
				staged = append(staged, stagedOutTurn{
					role:         geminiRoleModel,
					irRole:       ir.RoleAssistant,
					msgPath:      st.firstMsgPath,
					extraMsgPath: ownerPath,
					parts:        modelParts,
					unknown:      cleanedUnknown,
				})
			} else if len(st.unknown) > 0 {
				ownerPath := st.extraOwnerPath
				if ownerPath == "" {
					ownerPath = st.firstMsgPath
				}
				*losses = append(*losses, ir.Loss{
					Kind: ir.LossExtraDropped,
					Path: ownerPath,
				})
			}
			i++

		case ir.RoleTool:
			// Process a contiguous run of RoleTool stages together so paired
			// functionResponse parts reorder into call invocation order when needed.
			runEnd := i
			var runSlots []*trackedResultSlot
			for runEnd < len(stages) && stages[runEnd].role == ir.RoleTool {
				if stages[runEnd].toolSlot != nil {
					runSlots = append(runSlots, stages[runEnd].toolSlot)
				}
				runEnd++
			}
			userTurns, err := serializeToolResultRun(runSlots, maxNameBytes, invalidCallIDs, losses)
			if err != nil {
				return nil, false, err
			}
			staged = append(staged, userTurns...)
			i = runEnd

		case ir.RoleUser:
			var uParts []jsontext.Value
			for _, tp := range st.userParts {
				rawPart, ok, err := encodeSystemOrUserPart(tp.part, tp.path, losses)
				if err != nil {
					return nil, false, err
				}
				if ok {
					uParts = append(uParts, rawPart)
				}
			}
			if len(uParts) > 0 {
				cleanedUnknown := stripModeledContentKeys(st.unknown)
				var ownerPath string
				if len(cleanedUnknown) > 0 {
					ownerPath = st.firstMsgPath
				}
				staged = append(staged, stagedOutTurn{
					role:         geminiRoleUser,
					irRole:       ir.RoleUser,
					msgPath:      st.firstMsgPath,
					extraMsgPath: ownerPath,
					parts:        uParts,
					unknown:      cleanedUnknown,
				})
			} else if len(st.unknown) > 0 {
				*losses = append(*losses, ir.Loss{
					Kind: ir.LossExtraDropped,
					Path: st.firstMsgPath,
				})
			}
			i++
		}
	}

	// Merge adjacent same-role turns while reporting LossExtraDropped if two
	// merged turns both carried Content.Extra maps, then re-verify pairing if an
	// assistant turn emptied between two user turns.
	merged := coalesceStagedOutTurns(staged, losses)
	return merged, strippedThinking, nil
}

// serializeAssistantTurnItems encodes surviving assistant reasoning, text, media,
// opaque, and paired functionCall items while enforcing step-first placeholder
// signatures (4b05d79a5) and antigravity_claude unsigned thinking inlining.
func serializeAssistantTurnItems(
	items []stageAssistantItem,
	matchedCalls map[int]bool,
	dialect ir.Dialect,
	losses *[]ir.Loss,
) ([]jsontext.Value, bool, error) {
	var parts []jsontext.Value
	strippedThinking := false
	inFunctionStep := false

	for idx, item := range items {
		if item.isCall {
			if !matchedCalls[idx] {
				continue
			}
			cand := item.cand
			sig := cand.signature
			// Inject Dialect.PlaceholderToken only on the first functionCall of each
			// contiguous function step when unsigned and not marked Unsigned (4b05d79a5).
			if sig == "" && !inFunctionStep && !cand.unsigned && dialect.PlaceholderToken != "" {
				sig = dialect.PlaceholderToken
			}
			inFunctionStep = true

			fc := &wireFunctionCall{
				ID:      cand.wireID,
				Name:    cand.name,
				Args:    cand.args,
				Unknown: cand.callUnknown,
			}
			raw, err := marshalDeterministic(wirePart{
				ThoughtSignature: sig,
				FunctionCall:     fc,
				Unknown:          cand.partUnknown,
			})
			if err != nil {
				return nil, false, err
			}
			parts = append(parts, jsontext.Value(raw))
			continue
		}

		inFunctionStep = false
		tp := item.part
		switch tp.part.Kind {
		case ir.PartReasoning:
			rawPart, keep, inlined, err := encodeAssistantReasoningPart(tp.part, tp.path, dialect, losses)
			if err != nil {
				return nil, false, err
			}
			if inlined {
				strippedThinking = true
			}
			if keep {
				parts = append(parts, rawPart)
			}

		default:
			rawPart, keep, err := encodeSystemOrUserPart(tp.part, tp.path, losses)
			if err != nil {
				return nil, false, err
			}
			if keep {
				parts = append(parts, rawPart)
			}
		}
	}
	return parts, strippedThinking, nil
}

// encodeAssistantReasoningPart encodes a historical assistant PartReasoning as
// thought:true when signed, downgrades it to visible text under
// antigravity_claude when unsigned, or drops unsigned reasoning with Loss.
func encodeAssistantReasoningPart(
	p ir.Part,
	pPath string,
	dialect ir.Dialect,
	losses *[]ir.Loss,
) (jsontext.Value, bool, bool, error) {
	if p.ID != "" {
		*losses = append(*losses, ir.Loss{Kind: ir.LossIDRewritten, Path: pPath + ".id"})
	}
	if p.Cache != nil {
		*losses = append(*losses, ir.Loss{Kind: ir.LossCacheMarkDropped, Path: pPath})
	}
	if p.Reasoning == nil {
		_ = restoreOrDropExtra(p.Extra, pPath, losses)
		return nil, false, false, nil
	}

	joined := strings.Join(p.Reasoning.Segments, "")
	var sig string
	if p.Reasoning.Token != nil {
		sig = extractGeminiSignature(p.Reasoning.Token, pPath, losses)
	}

	// Signed Gemini thoughts replay with thought:true and thoughtSignature; raw
	// non-carrier redacted_thinking blocks have no Gemini wire flag and drop cleanly.
	if p.Reasoning.Redacted {
		carrier, isCarrier := ir.ParseCarrier(sig)
		if !isCarrier || !carrier.Redacted {
			_ = restoreOrDropExtra(p.Extra, pPath, losses)
			if sig != "" {
				*losses = append(*losses, ir.Loss{Kind: ir.LossReplayTokenDropped, Path: pPath})
			}
			if sig == "" || len(p.Reasoning.Segments) > 0 {
				*losses = append(*losses, ir.Loss{Kind: ir.LossReasoningTextDropped, Path: pPath})
			}
			return nil, false, false, nil
		}
	}
	if sig != "" {
		if p.Reasoning.Redacted && joined != "" {
			*losses = append(*losses, ir.Loss{Kind: ir.LossReasoningTextDropped, Path: pPath})
			joined = ""
		}
		unknown := restoreOrDropExtra(p.Extra, pPath, losses)
		stripModeledPartKeys(unknown)
		txt := joined
		raw, err := marshalDeterministic(wirePart{
			Text:             &txt,
			Thought:          true,
			ThoughtSignature: sig,
			Unknown:          unknown,
		})
		if err != nil {
			return nil, false, false, err
		}
		return jsontext.Value(raw), true, false, nil
	}

	// Unsigned historical thinking under antigravity_claude downgrades to plain
	// text and strips thinkingConfig for the entire outgoing request.
	if dialect.ReplayScheme == ir.SchemeAntigravityClaude {
		inlinedText := strings.Join(p.Reasoning.Segments, "")
		unknown := restoreOrDropExtra(p.Extra, pPath, losses)
		stripModeledPartKeys(unknown)
		if strings.TrimSpace(inlinedText) == "" {
			*losses = append(*losses, ir.Loss{
				Kind: ir.LossReasoningTextDropped,
				Path: pPath,
			})
			return nil, false, true, nil
		}
		*losses = append(*losses, ir.Loss{
			Kind: ir.LossReasoningTextInlined,
			Path: pPath,
		})
		raw, err := marshalDeterministic(wirePart{
			Text:    &inlinedText,
			Unknown: unknown,
		})
		if err != nil {
			return nil, false, true, err
		}
		return jsontext.Value(raw), true, true, nil
	}

	// Standard Gemini omits unsigned historical reasoning blocks so thinking
	// models never reject unsigned thought parts.
	_ = restoreOrDropExtra(p.Extra, pPath, losses)
	*losses = append(*losses, ir.Loss{
		Kind: ir.LossReasoningTextDropped,
		Path: pPath,
	})
	return nil, false, false, nil
}

// serializeToolResultRun prunes unclaimed orphan tool_result slots, sorts
// surviving paired slots into call invocation order (reporting LossPartsReordered
// when reordered), and relocates nested media parts into a sibling user turn.
func serializeToolResultRun(
	slots []*trackedResultSlot,
	maxNameBytes int,
	invalidCallIDs map[string]bool,
	losses *[]ir.Loss,
) ([]stagedOutTurn, error) {
	var surviving []*trackedResultSlot
	var inheritedUnknown map[string]jsontext.Value
	var extraOwnerPath string
	var firstMsgPath string

	for _, slot := range slots {
		if !slot.claimed || slot.dropped || invalidCallIDs[slot.result.CallID] {
			*losses = append(*losses, ir.Loss{
				Kind:   ir.LossToolPairingRepaired,
				Path:   slot.partPath,
				Detail: "orphan_tool_result",
			})
			if len(slot.msgUnknown) > 0 {
				*losses = append(*losses, ir.Loss{
					Kind: ir.LossExtraDropped,
					Path: slot.msgPath,
				})
			}
			continue
		}
		if firstMsgPath == "" {
			firstMsgPath = slot.msgPath
		}
		if len(slot.msgUnknown) > 0 {
			// Multiple RoleTool messages coalescing into one run cannot keep
			// per-message Extra; single-message runs retain Extra when tool-only.
			if len(surviving) == 0 && len(inheritedUnknown) == 0 {
				inheritedUnknown = slot.msgUnknown
				extraOwnerPath = slot.msgPath
			} else {
				if len(inheritedUnknown) > 0 {
					*losses = append(*losses, ir.Loss{
						Kind: ir.LossExtraDropped,
						Path: extraOwnerPath,
					})
					inheritedUnknown = nil
					extraOwnerPath = ""
				}
				*losses = append(*losses, ir.Loss{
					Kind: ir.LossExtraDropped,
					Path: slot.msgPath,
				})
			}
		} else if len(surviving) > 0 && slot.msgPath != firstMsgPath && len(inheritedUnknown) > 0 {
			*losses = append(*losses, ir.Loss{
				Kind: ir.LossExtraDropped,
				Path: extraOwnerPath,
			})
			inheritedUnknown = nil
			extraOwnerPath = ""
		}
		surviving = append(surviving, slot)
	}

	if len(surviving) == 0 {
		return nil, nil
	}

	// Check whether paired results arrived out of assistant invocation order.
	reordered := false
	for idx := 1; idx < len(surviving); idx++ {
		if surviving[idx].callSerial < surviving[idx-1].callSerial {
			reordered = true
			break
		}
	}
	if reordered {
		slices.SortStableFunc(surviving, func(a, b *trackedResultSlot) int {
			return a.callSerial - b.callSerial
		})
		seenMsgPaths := make(map[string]bool)
		for _, slot := range surviving {
			if !seenMsgPaths[slot.msgPath] {
				seenMsgPaths[slot.msgPath] = true
				*losses = append(*losses, ir.Loss{
					Kind: ir.LossPartsReordered,
					Path: slot.msgPath,
				})
			}
		}
	}

	var respParts []jsontext.Value
	var relocatedMedia []jsontext.Value

	for _, slot := range surviving {
		p := slot.part
		if p.Cache != nil {
			*losses = append(*losses, ir.Loss{Kind: ir.LossCacheMarkDropped, Path: slot.partPath})
		}
		if slot.callLowered || slot.result.Tool.Kind == ir.ToolCustom || slot.result.Tool.Kind == ir.ToolClientSearch || slot.result.Tool.Namespace != "" {
			*losses = append(*losses, ir.Loss{
				Kind:   ir.LossToolLowered,
				Path:   slot.partPath,
				Detail: string(slot.result.Tool.Kind),
			})
		}
		name := slot.wireName
		if name == "" {
			name = sanitizeGeminiToolName(slot.result.Tool.Name, maxNameBytes)
			if name == "" {
				name = "tool"
			}
		}

		respObj, mediaParts, err := buildFunctionResponsePayload(slot.result, slot.partPath, losses)
		if err != nil {
			return nil, err
		}
		relocatedMedia = append(relocatedMedia, mediaParts...)

		partUnknown := restoreOrDropExtra(p.Extra, slot.partPath, losses)
		frUnknown, _ := extractSubObjectUnknown(partUnknown, "functionResponse", "id", "name", "response")
		delete(partUnknown, "functionResponse")
		var sig string
		if rawSig, ok := partUnknown["thoughtSignature"]; ok {
			if decodedSig, isStr := tryDecodeJSONString(rawSig); isStr {
				sig = decodedSig
			}
			delete(partUnknown, "thoughtSignature")
		}
		stripModeledPartKeys(partUnknown)

		rawPart, err := marshalDeterministic(wirePart{
			ThoughtSignature: sig,
			FunctionResponse: &wireFunctionResponse{
				ID:       slot.wireID,
				Name:     name,
				Response: respObj,
				Unknown:  frUnknown,
			},
			Unknown: partUnknown,
		})
		if err != nil {
			return nil, err
		}
		respParts = append(respParts, jsontext.Value(rawPart))
	}

	cleanedInherited := stripModeledContentKeys(inheritedUnknown)
	if len(relocatedMedia) > 0 && len(cleanedInherited) > 0 {
		// Relocated media creates a trailing RoleUser run on re-decoding, which
		// would capture Content.Extra away from the RoleTool turn unless dropped.
		*losses = append(*losses, ir.Loss{
			Kind: ir.LossExtraDropped,
			Path: extraOwnerPath,
		})
		cleanedInherited = nil
		extraOwnerPath = ""
	}
	parts := append(respParts, relocatedMedia...)
	irRole := ir.RoleTool
	return []stagedOutTurn{{
		role:         geminiRoleUser,
		irRole:       irRole,
		msgPath:      firstMsgPath,
		extraMsgPath: extraOwnerPath,
		parts:        parts,
		unknown:      cleanedInherited,
	}}, nil
}

// buildFunctionResponsePayload builds the required JSON object for
// functionResponse.response and extracts any nested media parts for sibling
// user-turn relocation with LossMediaRelocated.
func buildFunctionResponsePayload(
	res ir.ToolResult,
	pPath string,
	losses *[]ir.Loss,
) (jsontext.Value, []jsontext.Value, error) {
	var textPieces []string
	var relocatedMedia []jsontext.Value
	recordedMediaLoss := false

	for cIdx, child := range res.Content {
		cPath := fmt.Sprintf("%s.result.content[%d]", pPath, cIdx)
		switch child.Kind {
		case ir.PartText:
			if child.ID != "" {
				*losses = append(*losses, ir.Loss{Kind: ir.LossIDRewritten, Path: cPath + ".id"})
			}
			if child.Cache != nil {
				*losses = append(*losses, ir.Loss{Kind: ir.LossCacheMarkDropped, Path: cPath})
			}
			_ = restoreOrDropExtra(child.Extra, cPath, losses)
			textPieces = append(textPieces, child.Text)

		case ir.PartMedia:
			mediaVal, ok, err := encodeMediaPart(child, cPath, losses)
			if err != nil {
				return nil, nil, err
			}
			if ok {
				if !recordedMediaLoss {
					recordedMediaLoss = true
					*losses = append(*losses, ir.Loss{
						Kind: ir.LossMediaRelocated,
						Path: pPath,
					})
				}
				relocatedMedia = append(relocatedMedia, mediaVal)
			}
		}
	}

	joined := strings.Join(textPieces, "\n")

	if res.IsError {
		errText := joined
		// Substitute emptyToolErrorFallback only when no text part was supplied
		// while preserving explicit empty error strings if present.
		if len(textPieces) == 0 {
			errText = ""
		}
		rawObj, err := marshalDeterministic(map[string]string{"error": errText})
		if err != nil {
			return nil, nil, err
		}
		return jsontext.Value(rawObj), relocatedMedia, nil
	}

	// Preserve structured JSON object tool outputs directly unless they match the
	// reserved single-key {"error":"..."} or {"result":"..."} envelopes.
	trimmedJoined := strings.TrimSpace(joined)
	if len(textPieces) == 1 && isValidSingleJSONObject([]byte(trimmedJoined)) && !isReservedResponseEnvelope([]byte(trimmedJoined)) {
		return compactRawJSON(jsontext.Value(trimmedJoined)), relocatedMedia, nil
	}

	rawObj, err := marshalDeterministic(map[string]string{"result": joined})
	if err != nil {
		return nil, nil, err
	}
	return jsontext.Value(rawObj), relocatedMedia, nil
}

// isReservedResponseEnvelope reports whether objBytes is a 1-key {"error":string},
// 1-key {"result":string}, or 2-key {"error":string,"is_error":true} object that
// unwrapFunctionResponseObject would unwrap on re-decoding.
func isReservedResponseEnvelope(objBytes []byte) bool {
	var m map[string]jsontext.Value
	if unmarshalJSONObject(objBytes, &m) != nil {
		return false
	}
	if len(m) == 1 {
		if v, ok := m["error"]; ok {
			_, isStr := tryDecodeJSONString(v)
			return isStr
		}
		if v, ok := m["result"]; ok {
			_, isStr := tryDecodeJSONString(v)
			return isStr
		}
	}
	if len(m) == 2 {
		vErr, hasErr := m["error"]
		vFlag, hasFlag := m["is_error"]
		if hasErr && hasFlag && bytes.Equal(bytes.TrimSpace(vFlag), []byte("true")) {
			_, isStr := tryDecodeJSONString(vErr)
			return isStr
		}
	}
	return false
}

// encodeRelocatedSystemPart converts a Part from a relocated system or developer
// message into a systemInstruction part, dropping reasoning or tool parts that
// cannot appear in systemInstruction.
func encodeRelocatedSystemPart(p ir.Part, pPath string, losses *[]ir.Loss) (jsontext.Value, bool, error) {
	switch p.Kind {
	case ir.PartReasoning:
		if p.ID != "" {
			*losses = append(*losses, ir.Loss{Kind: ir.LossIDRewritten, Path: pPath + ".id"})
		}
		if p.Cache != nil {
			*losses = append(*losses, ir.Loss{Kind: ir.LossCacheMarkDropped, Path: pPath})
		}
		_ = restoreOrDropExtra(p.Extra, pPath, losses)
		if p.Reasoning != nil {
			if p.Reasoning.Token != nil {
				*losses = append(*losses, ir.Loss{Kind: ir.LossReplayTokenDropped, Path: pPath})
			}
			if p.Reasoning.Token == nil || len(p.Reasoning.Segments) > 0 {
				*losses = append(*losses, ir.Loss{Kind: ir.LossReasoningTextDropped, Path: pPath})
			}
		}
		return nil, false, nil
	default:
		return encodeSystemOrUserPart(p, pPath, losses)
	}
}

// encodeSystemOrUserPart serializes a PartText, PartRefusal, PartMedia, or
// PartOpaque into a Gemini wirePart JSON value while recording any incurred losses.
func encodeSystemOrUserPart(p ir.Part, pPath string, losses *[]ir.Loss) (jsontext.Value, bool, error) {
	switch p.Kind {
	case ir.PartText, ir.PartRefusal:
		if p.ID != "" {
			*losses = append(*losses, ir.Loss{Kind: ir.LossIDRewritten, Path: pPath + ".id"})
		}
		if len(p.Annotations) > 0 {
			*losses = append(*losses, ir.Loss{Kind: ir.LossAnnotationDropped, Path: pPath + ".annotations"})
		}
		if p.Cache != nil {
			*losses = append(*losses, ir.Loss{Kind: ir.LossCacheMarkDropped, Path: pPath})
		}
		if p.Kind == ir.PartRefusal {
			*losses = append(*losses, ir.Loss{Kind: ir.LossRefusalInlined, Path: pPath})
		}
		unknown := restoreOrDropExtra(p.Extra, pPath, losses)
		var sig string
		if rawSig, ok := unknown["thoughtSignature"]; ok {
			if decodedSig, isStr := tryDecodeJSONString(rawSig); isStr {
				sig = decodedSig
			}
			delete(unknown, "thoughtSignature")
		}
		stripModeledPartKeys(unknown)
		txt := p.Text
		raw, err := marshalDeterministic(wirePart{
			Text:             &txt,
			ThoughtSignature: sig,
			Unknown:          unknown,
		})
		if err != nil {
			return nil, false, err
		}
		return jsontext.Value(raw), true, nil

	case ir.PartMedia:
		return encodeMediaPart(p, pPath, losses)

	case ir.PartOpaque:
		if p.ID != "" {
			*losses = append(*losses, ir.Loss{Kind: ir.LossIDRewritten, Path: pPath + ".id"})
		}
		if p.Cache != nil {
			*losses = append(*losses, ir.Loss{Kind: ir.LossCacheMarkDropped, Path: pPath})
		}
		_ = restoreOrDropExtra(p.Extra, pPath, losses)
		if p.Opaque != nil && p.Opaque.Origin == protocol.ProtocolGeminiGenerateContent {
			return compactRawJSON(p.Opaque.Raw), true, nil
		}
		detail := ""
		if p.Opaque != nil {
			detail = p.Opaque.Type
		}
		*losses = append(*losses, ir.Loss{
			Kind:   ir.LossOpaqueItemDropped,
			Path:   pPath,
			Detail: detail,
		})
		return nil, false, nil

	default:
		return nil, false, nil
	}
}

// encodeMediaPart serializes an ir.PartMedia into Gemini inlineData (for base64
// payloads) or fileData (for URL and file_id sources), recording LossMediaUnsupported
// when base64 MIME metadata is empty and cannot be inferred.
func encodeMediaPart(p ir.Part, pPath string, losses *[]ir.Loss) (jsontext.Value, bool, error) {
	if p.ID != "" {
		*losses = append(*losses, ir.Loss{Kind: ir.LossIDRewritten, Path: pPath + ".id"})
	}
	if p.Cache != nil {
		*losses = append(*losses, ir.Loss{Kind: ir.LossCacheMarkDropped, Path: pPath})
	}
	if p.Media == nil || strings.TrimSpace(p.Media.Data) == "" {
		_ = restoreOrDropExtra(p.Extra, pPath, losses)
		*losses = append(*losses, ir.Loss{
			Kind:   ir.LossMediaUnsupported,
			Path:   pPath,
			Detail: "empty_media",
		})
		return nil, false, nil
	}

	partUnknown := restoreOrDropExtra(p.Extra, pPath, losses)
	var sig string
	if rawSig, ok := partUnknown["thoughtSignature"]; ok {
		if decodedSig, isStr := tryDecodeJSONString(rawSig); isStr {
			sig = decodedSig
		}
		delete(partUnknown, "thoughtSignature")
	}

	mime := strings.TrimSpace(p.Media.MIME)
	if p.Media.Source == ir.MediaSourceBase64 {
		if mime == "" {
			mime = defaultModalityMIME(p.Media.Type)
		}
		inlineUnknown, _ := extractSubObjectUnknown(partUnknown, "inlineData", "mimeType", "data")
		delete(partUnknown, "inlineData")
		stripModeledPartKeys(partUnknown)
		raw, err := marshalDeterministic(wirePart{
			ThoughtSignature: sig,
			InlineData: &wireInlineData{
				MimeType: mime,
				Data:     p.Media.Data,
				Unknown:  inlineUnknown,
			},
			Unknown: partUnknown,
		})
		if err != nil {
			return nil, false, err
		}
		return jsontext.Value(raw), true, nil
	}

	fileUnknown, _ := extractSubObjectUnknown(partUnknown, "fileData", "mimeType", "fileUri")
	delete(partUnknown, "fileData")
	stripModeledPartKeys(partUnknown)
	raw, err := marshalDeterministic(wirePart{
		ThoughtSignature: sig,
		FileData: &wireFileData{
			MimeType: mime,
			FileURI:  p.Media.Data,
			Unknown:  fileUnknown,
		},
		Unknown: partUnknown,
	})
	if err != nil {
		return nil, false, err
	}
	return jsontext.Value(raw), true, nil
}

// defaultModalityMIME supplies a canonical fallback MIME type when a cross-protocol
// base64 Media part lacks an explicit MIME string.
func defaultModalityMIME(t ir.MediaType) string {
	switch t {
	case ir.MediaImage:
		return "image/png"
	case ir.MediaAudio:
		return "audio/wav"
	case ir.MediaVideo:
		return "video/mp4"
	default:
		return "application/pdf"
	}
}

// coalesceStagedOutTurns merges consecutive turns sharing the same Gemini wire
// role ("user" or "model"). Split RoleTool+RoleUser runs from one Gemini user
// turn keep the first RoleUser run's Content.Extra, whereas coalescing two
// same-IR-role turns drops Content.Extra with LossExtraDropped so VerifyEssence
// turn coalescing and splitDecodedUserTurn re-decoding stay aligned.
func coalesceStagedOutTurns(turns []stagedOutTurn, losses *[]ir.Loss) []wireContent {
	type mergedState struct {
		wire         wireContent
		sawUserRun   bool
		sawToolRun   bool
		sawModelRun  bool
		extraMsgPath string
	}
	var merged []mergedState

	for _, t := range turns {
		if len(t.parts) == 0 {
			continue
		}
		if len(merged) > 0 && merged[len(merged)-1].wire.Role == t.role {
			prev := &merged[len(merged)-1]
			prev.wire.Parts = append(prev.wire.Parts, t.parts...)

			sameIRRole := (t.irRole == ir.RoleUser && prev.sawUserRun) ||
				(t.irRole == ir.RoleTool && prev.sawToolRun) ||
				(t.irRole == ir.RoleAssistant && prev.sawModelRun)

			switch {
			case sameIRRole:
				if len(prev.wire.Unknown) > 0 {
					*losses = append(*losses, ir.Loss{
						Kind: ir.LossExtraDropped,
						Path: prev.extraMsgPath,
					})
					prev.wire.Unknown = nil
					prev.extraMsgPath = ""
				}
				if len(t.unknown) > 0 {
					*losses = append(*losses, ir.Loss{
						Kind: ir.LossExtraDropped,
						Path: t.extraMsgPath,
					})
				}

			case t.irRole == ir.RoleUser && !prev.sawUserRun:
				// Tool run followed by the first RoleUser run: drop any tool-owned
				// Extra (since splitDecodedUserTurn binds Content.Extra to RoleUser)
				// and keep the first RoleUser run's Extra.
				if len(prev.wire.Unknown) > 0 {
					*losses = append(*losses, ir.Loss{
						Kind: ir.LossExtraDropped,
						Path: prev.extraMsgPath,
					})
					prev.wire.Unknown = nil
					prev.extraMsgPath = ""
				}
				if len(t.unknown) > 0 {
					prev.wire.Unknown = t.unknown
					prev.extraMsgPath = t.extraMsgPath
				}

			case t.irRole == ir.RoleTool && prev.sawUserRun:
				// User run followed by a RoleTool run: keep the preceding first
				// RoleUser run's Extra and drop any Extra on the trailing RoleTool run.
				if len(t.unknown) > 0 {
					*losses = append(*losses, ir.Loss{
						Kind: ir.LossExtraDropped,
						Path: t.extraMsgPath,
					})
				}
			}

			switch t.irRole {
			case ir.RoleUser:
				prev.sawUserRun = true
			case ir.RoleTool:
				prev.sawToolRun = true
			case ir.RoleAssistant:
				prev.sawModelRun = true
			}
			continue
		}

		merged = append(merged, mergedState{
			wire: wireContent{
				Role:    t.role,
				Parts:   t.parts,
				Unknown: t.unknown,
			},
			sawUserRun:   t.irRole == ir.RoleUser,
			sawToolRun:   t.irRole == ir.RoleTool,
			sawModelRun:  t.irRole == ir.RoleAssistant,
			extraMsgPath: t.extraMsgPath,
		})
	}

	out := make([]wireContent, len(merged))
	for i, m := range merged {
		out[i] = m.wire
	}
	return out
}

// resolveGeminiCallableName resolves a ToolRef into a valid Gemini identifier
// within maxNameBytes, recording LossToolLowered when custom, client_search, or
// namespaced tools flatten into plain Gemini function names.
func resolveGeminiCallableName(ref ir.ToolRef, maxNameBytes int, path string, losses *[]ir.Loss) string {
	lowered := false
	rawName := ref.Name
	switch ref.Kind {
	case ir.ToolClientSearch:
		lowered = true
		if strings.TrimSpace(rawName) == "" {
			rawName = clientSearchProxyName
		}
	case ir.ToolCustom:
		lowered = true
	}
	if ref.Namespace != "" {
		lowered = true
		rawName = ref.Namespace + "__" + rawName
	}
	sanitized := sanitizeGeminiToolName(rawName, maxNameBytes)
	if sanitized != rawName {
		lowered = true
	}
	if lowered && losses != nil && path != "" {
		*losses = append(*losses, ir.Loss{
			Kind:   ir.LossToolLowered,
			Path:   path,
			Detail: string(ref.Kind),
		})
	}
	return sanitized
}

// sanitizeGeminiToolName ensures name satisfies ^[a-zA-Z_][a-zA-Z0-9_.:-]{0,maxBytes-1}$
// using deterministic SHA-256 truncation when exceeding maxBytes.
func sanitizeGeminiToolName(name string, maxBytes int) string {
	if maxBytes <= 0 || maxBytes > defaultGeminiToolNameMaxBytes {
		maxBytes = defaultGeminiToolNameMaxBytes
	}
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return "tool"
	}
	if !geminiIdentPattern.MatchString(trimmed) {
		var sb strings.Builder
		for i := range len(trimmed) {
			ch := trimmed[i]
			validStart := (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || ch == '_'
			validCont := validStart || (ch >= '0' && ch <= '9') || ch == '.' || ch == ':' || ch == '-'
			if i == 0 {
				if validStart {
					_ = sb.WriteByte(ch)
				} else if validCont {
					_ = sb.WriteByte('_')
					_ = sb.WriteByte(ch)
				} else {
					_ = sb.WriteByte('_')
				}
			} else if validCont {
				_ = sb.WriteByte(ch)
			} else {
				_ = sb.WriteByte('_')
			}
		}
		trimmed = sb.String()
	}
	if len(trimmed) <= maxBytes {
		return trimmed
	}
	sum := sha256.Sum256([]byte(name))
	suffix := "__" + hex.EncodeToString(sum[:4])
	if maxBytes <= len(suffix)+1 {
		return trimmed[:maxBytes]
	}
	prefixLen := maxBytes - len(suffix)
	return trimmed[:prefixLen] + suffix
}

// stripModeledPartKeys removes modeled Gemini Part member names from unknown so
// json:",embed" serialization never emits duplicate keys.
func stripModeledPartKeys(unknown map[string]jsontext.Value) {
	for _, k := range []string{
		"text",
		"thought",
		"thoughtSignature",
		"inlineData",
		"fileData",
		"functionCall",
		"functionResponse",
	} {
		delete(unknown, k)
	}
}

// stripModeledContentKeys removes "role" and "parts" from a Content Unknown map.
func stripModeledContentKeys(unknown map[string]jsontext.Value) map[string]jsontext.Value {
	if len(unknown) == 0 {
		return nil
	}
	delete(unknown, "role")
	delete(unknown, "parts")
	if len(unknown) == 0 {
		return nil
	}
	return unknown
}
