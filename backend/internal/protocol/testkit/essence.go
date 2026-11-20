package testkit

import (
	"encoding/json/v2"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
)

// essence.go implements per-LossKind semantic summary projections and pair
// verification for conversion laws Q4 and S4. Encoders may drop, approximate,
// relocate, or reorder IR content only when they emit a matching ir.Loss record;
// applying those reported losses to the source EssenceDoc must reconcile every
// difference against the decoded target EssenceDoc.
//
// Each LossKind maps to a focused handler in lossDispatch. Pure omissions clear
// or delete the targeted summary element directly on the source EssenceDoc,
// while approximation, lowering, relocation, and reordering handlers enforce
// structural preservation invariants across the source-and-target pair before
// normalizing the permitted variation to a shared sentinel.

const (
	// approximatedHashSentinel, loweredToolSentinel, and rewrittenIDSentinel
	// mark fields whose exact wire representation is allowed to change under an
	// explicit approximation, lowering, or ID-rewrite Loss after structural
	// preconditions have been verified.
	approximatedHashSentinel = "<approximated_schema>"
	loweredToolSentinel      = "<lowered_tool>"
	loweredArgsSentinel      = "<lowered_arguments>"
	rewrittenIDSentinel      = "<rewritten_id>"
)

// lossDispatch binds each known ir.LossKind to its pair-aware Essence handler.
var lossDispatch = buildLossDispatch()

// lossPairHandler applies one ir.Loss to src and optionally reconciles matching
// approximated or relocated state on dst when hasDst is true.
type lossPairHandler func(src, dst *ir.EssenceDoc, hasDst bool, loss ir.Loss) error

// irPathStep represents one segment in an IR path such as "messages[3].parts[1]".
type irPathStep struct {
	field    string // member name such as "messages" or "parts"
	hasIndex bool   // whether an array index suffix [n] was present
	index    int    // zero-based array index when hasIndex is true
}

// SupportedLossKinds returns all ir.LossKind values handled by ApplyLoss and
// VerifyEssence in deterministic lexical order.
func SupportedLossKinds() []ir.LossKind {
	kinds := make([]ir.LossKind, 0, len(lossDispatch))
	for k := range lossDispatch {
		kinds = append(kinds, k)
	}
	slices.Sort(kinds)
	return kinds
}

// ApplyLoss returns an independent copy of doc after applying a single Loss
// entry without mutating caller-owned slices or nested pointers. Unknown
// LossKind values or out-of-range IR paths return descriptive errors.
func ApplyLoss(doc ir.EssenceDoc, loss ir.Loss) (ir.EssenceDoc, error) {
	return ApplyLosses(doc, []ir.Loss{loss})
}

// ApplyLosses returns an independent copy of doc after sequentially applying
// every Loss in losses and removing any messages left without parts. Unknown
// LossKind values or invalid IR paths abort and return an error.
func ApplyLosses(doc ir.EssenceDoc, losses []ir.Loss) (ir.EssenceDoc, error) {
	cloned, err := cloneEssenceDoc(doc)
	if err != nil {
		return ir.EssenceDoc{}, err
	}
	for i, loss := range losses {
		handler, ok := lossDispatch[loss.Kind]
		if !ok {
			return ir.EssenceDoc{}, fmt.Errorf("loss[%d]: unsupported LossKind %q", i, loss.Kind)
		}
		if err := handler(&cloned, nil, false, loss); err != nil {
			return ir.EssenceDoc{}, fmt.Errorf("loss[%d] (%s at %q): %w", i, loss.Kind, loss.Path, err)
		}
	}
	cleanupEmptyMessages(&cloned)
	return cloned, nil
}

// VerifyEssence reconciles cloned copies of src and dst under encoder-reported
// losses and returns any remaining unexplained JSON-path differences.
//
// Each loss handler mutates only the targeted IR path on the cloned documents.
// Approximation, lowering, relocation, and reordering handlers verify structural
// preconditions across both sides (such as non-empty target SchemaHash values
// on schema_approximated and identical part multisets on parts_reordered)
// before masking permitted wire differences.
//
// Precondition failures or unknown LossKind values return a non-nil error,
// whereas unreported semantic changes appear in the returned JSONDiffItem slice.
func VerifyEssence(src, dst ir.EssenceDoc, losses []ir.Loss) ([]JSONDiffItem, error) {
	normSrc, err := cloneEssenceDoc(src)
	if err != nil {
		return nil, err
	}
	normDst, err := cloneEssenceDoc(dst)
	if err != nil {
		return nil, err
	}
	for i, loss := range losses {
		handler, ok := lossDispatch[loss.Kind]
		if !ok {
			return nil, fmt.Errorf("loss[%d]: unsupported LossKind %q", i, loss.Kind)
		}
		if err := handler(&normSrc, &normDst, true, loss); err != nil {
			return nil, fmt.Errorf("loss[%d] (%s at %q): %w", i, loss.Kind, loss.Path, err)
		}
	}
	cleanupEmptyMessages(&normSrc)
	cleanupEmptyMessages(&normDst)

	srcBytes, err := json.Marshal(normSrc, json.Deterministic(true))
	if err != nil {
		return nil, err
	}
	dstBytes, err := json.Marshal(normDst, json.Deterministic(true))
	if err != nil {
		return nil, err
	}
	return JSONDiff(srcBytes, dstBytes)
}

// buildLossDispatch constructs the complete table of 22 LossKind handlers.
func buildLossDispatch() map[ir.LossKind]lossPairHandler {
	return map[ir.LossKind]lossPairHandler{
		ir.LossExtraDropped:             applyExtraDropped,
		ir.LossOpaqueItemDropped:        applyOpaqueItemDropped,
		ir.LossReplayTokenDropped:       applyReplayTokenDropped,
		ir.LossReasoningTextDropped:     applyReasoningTextDropped,
		ir.LossReasoningTextInlined:     applyReasoningTextInlined,
		ir.LossCacheMarkDropped:         applyCacheMarkDropped,
		ir.LossMediaUnsupported:         applyMediaUnsupported,
		ir.LossMediaRelocated:           applyMediaRelocated,
		ir.LossToolLowered:              applyToolLowered,
		ir.LossToolChoiceApproximated:   applyToolChoiceApproximated,
		ir.LossHostedToolDropped:        applyHostedToolDropped,
		ir.LossSchemaApproximated:       applySchemaApproximated,
		ir.LossSystemRelocated:          applySystemRelocated,
		ir.LossPartsReordered:           applyPartsReordered,
		ir.LossToolPairingRepaired:      applyToolPairingRepaired,
		ir.LossSamplingDropped:          applySamplingDropped,
		ir.LossStopDropped:              applyStopDropped,
		ir.LossAnnotationDropped:        applyAnnotationDropped,
		ir.LossOutputFormatApproximated: applyOutputFormatApproximated,
		ir.LossClientMarkerDropped:      applyClientMarkerDropped,
		ir.LossCandidateCountIgnored:    applyCandidateCountIgnored,
		ir.LossIDRewritten:              applyIDRewritten,
	}
}

// cloneEssenceDoc produces a deep copy of doc via JSON v2 round-trip so loss
// handlers never mutate caller-owned slices or pointers.
func cloneEssenceDoc(doc ir.EssenceDoc) (ir.EssenceDoc, error) {
	raw, err := json.Marshal(doc)
	if err != nil {
		return ir.EssenceDoc{}, err
	}
	var copyDoc ir.EssenceDoc
	if err := json.Unmarshal(raw, &copyDoc); err != nil {
		return ir.EssenceDoc{}, err
	}
	return copyDoc, nil
}

// parseIRPath splits a dotted/indexed IR path into validated irPathStep tokens.
func parseIRPath(raw string) ([]irPathStep, error) {
	trimmed := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "$"))
	trimmed = strings.TrimPrefix(trimmed, ".")
	if trimmed == "" {
		return nil, nil
	}
	segments := strings.Split(trimmed, ".")
	steps := make([]irPathStep, 0, len(segments))
	for _, seg := range segments {
		if seg == "" {
			return nil, fmt.Errorf("empty segment in path %q", raw)
		}
		openIdx := strings.IndexByte(seg, '[')
		if openIdx < 0 {
			steps = append(steps, irPathStep{field: seg})
			continue
		}
		if !strings.HasSuffix(seg, "]") {
			return nil, fmt.Errorf("malformed index segment %q in path %q", seg, raw)
		}
		idxStr := seg[openIdx+1 : len(seg)-1]
		idx, err := strconv.Atoi(idxStr)
		if err != nil || idx < 0 {
			return nil, fmt.Errorf("invalid array index %q in path %q", idxStr, raw)
		}
		steps = append(steps, irPathStep{
			field:    seg[:openIdx],
			hasIndex: true,
			index:    idx,
		})
	}
	return steps, nil
}

// locatePartSliceAndIndex resolves paths pointing to an EssencePart inside
// system[i], parts[i], messages[m].parts[i], or messages[m].parts[p].result.content[i].
func locatePartSliceAndIndex(doc *ir.EssenceDoc, steps []irPathStep) (*[]ir.EssencePart, int, error) {
	switch {
	case len(steps) == 1 && steps[0].field == "system" && steps[0].hasIndex:
		if steps[0].index >= len(doc.System) {
			return nil, 0, fmt.Errorf("system index %d out of range (%d)", steps[0].index, len(doc.System))
		}
		return &doc.System, steps[0].index, nil
	case len(steps) == 1 && steps[0].field == "parts" && steps[0].hasIndex:
		if steps[0].index >= len(doc.Parts) {
			return nil, 0, fmt.Errorf("parts index %d out of range (%d)", steps[0].index, len(doc.Parts))
		}
		return &doc.Parts, steps[0].index, nil
	case len(steps) >= 2 && steps[0].field == "messages" && steps[0].hasIndex && steps[1].field == "parts" && steps[1].hasIndex:
		mIdx := steps[0].index
		pIdx := steps[1].index
		if mIdx >= len(doc.Messages) {
			return nil, 0, fmt.Errorf("messages index %d out of range (%d)", mIdx, len(doc.Messages))
		}
		if pIdx >= len(doc.Messages[mIdx].Parts) {
			return nil, 0, fmt.Errorf("messages[%d].parts index %d out of range (%d)", mIdx, pIdx, len(doc.Messages[mIdx].Parts))
		}
		if len(steps) == 2 {
			return &doc.Messages[mIdx].Parts, pIdx, nil
		}
		if len(steps) == 4 && steps[2].field == "result" && !steps[2].hasIndex && steps[3].field == "content" && steps[3].hasIndex {
			res := doc.Messages[mIdx].Parts[pIdx].Result
			if res == nil {
				return nil, 0, fmt.Errorf("messages[%d].parts[%d] has nil result", mIdx, pIdx)
			}
			cIdx := steps[3].index
			if cIdx >= len(res.Content) {
				return nil, 0, fmt.Errorf("result.content index %d out of range (%d)", cIdx, len(res.Content))
			}
			return &res.Content, cIdx, nil
		}
	}
	return nil, 0, fmt.Errorf("path does not address an EssencePart")
}

// applyExtraDropped clears HasExtra on the root document, message, tool,
// annotation, or part identified by loss.Path.
func applyExtraDropped(src, _ *ir.EssenceDoc, _ bool, loss ir.Loss) error {
	steps, err := parseIRPath(loss.Path)
	if err != nil {
		return err
	}
	if len(steps) > 0 && steps[len(steps)-1].field == "extra" && !steps[len(steps)-1].hasIndex {
		steps = steps[:len(steps)-1]
	}
	if len(steps) == 0 {
		src.HasExtra = false
		return nil
	}
	if len(steps) == 1 && steps[0].field == "messages" && steps[0].hasIndex {
		if steps[0].index >= len(src.Messages) {
			return fmt.Errorf("messages index %d out of range", steps[0].index)
		}
		src.Messages[steps[0].index].HasExtra = false
		return nil
	}
	if len(steps) == 1 && steps[0].field == "tools" && steps[0].hasIndex {
		if steps[0].index >= len(src.Tools) {
			return fmt.Errorf("tools index %d out of range", steps[0].index)
		}
		src.Tools[steps[0].index].HasExtra = false
		return nil
	}
	if len(steps) >= 2 && steps[len(steps)-1].field == "annotations" && steps[len(steps)-1].hasIndex {
		partSteps := steps[:len(steps)-1]
		slicePtr, pIdx, err := locatePartSliceAndIndex(src, partSteps)
		if err != nil {
			return err
		}
		aIdx := steps[len(steps)-1].index
		if aIdx >= len((*slicePtr)[pIdx].Annotations) {
			return fmt.Errorf("annotations index %d out of range", aIdx)
		}
		(*slicePtr)[pIdx].Annotations[aIdx].HasExtra = false
		return nil
	}
	slicePtr, idx, err := locatePartSliceAndIndex(src, steps)
	if err != nil {
		return err
	}
	(*slicePtr)[idx].HasExtra = false
	return nil
}

// applyOpaqueItemDropped removes an opaque part or hosted tool at loss.Path.
func applyOpaqueItemDropped(src, _ *ir.EssenceDoc, _ bool, loss ir.Loss) error {
	steps, err := parseIRPath(loss.Path)
	if err != nil {
		return err
	}
	if len(steps) == 1 && steps[0].field == "tools" && steps[0].hasIndex {
		if steps[0].index >= len(src.Tools) {
			return fmt.Errorf("tools index %d out of range", steps[0].index)
		}
		src.Tools = slices.Delete(src.Tools, steps[0].index, steps[0].index+1)
		return nil
	}
	slicePtr, idx, err := locatePartSliceAndIndex(src, steps)
	if err != nil {
		return err
	}
	if (*slicePtr)[idx].Kind != ir.PartOpaque {
		return fmt.Errorf("part kind is %q, want %q", (*slicePtr)[idx].Kind, ir.PartOpaque)
	}
	*slicePtr = slices.Delete(*slicePtr, idx, idx+1)
	return nil
}

// applyReplayTokenDropped clears Token on a reasoning or tool_call part and
// deletes empty reasoning parts that carried only a redacted/signature token.
func applyReplayTokenDropped(src, _ *ir.EssenceDoc, _ bool, loss ir.Loss) error {
	steps, err := parseIRPath(loss.Path)
	if err != nil {
		return err
	}
	steps = trimTrailingFieldSteps(steps, "token", "reasoning", "call")
	slicePtr, idx, err := locatePartSliceAndIndex(src, steps)
	if err != nil {
		return err
	}
	part := &(*slicePtr)[idx]
	switch {
	case part.Reasoning != nil:
		part.Reasoning.Token = nil
		part.Reasoning.Redacted = false
		if len(part.Reasoning.Segments) == 0 {
			*slicePtr = slices.Delete(*slicePtr, idx, idx+1)
		}
		return nil
	case part.Call != nil:
		part.Call.Token = nil
		return nil
	default:
		return fmt.Errorf("part kind %q has neither reasoning nor call token", part.Kind)
	}
}

// applyReasoningTextDropped clears visible reasoning segments and deletes the
// reasoning part when no continuity token remains.
func applyReasoningTextDropped(src, _ *ir.EssenceDoc, _ bool, loss ir.Loss) error {
	steps, err := parseIRPath(loss.Path)
	if err != nil {
		return err
	}
	steps = trimTrailingFieldSteps(steps, "segments", "reasoning")
	slicePtr, idx, err := locatePartSliceAndIndex(src, steps)
	if err != nil {
		return err
	}
	part := &(*slicePtr)[idx]
	if part.Kind != ir.PartReasoning || part.Reasoning == nil {
		return fmt.Errorf("part kind is %q, want reasoning", part.Kind)
	}
	part.Reasoning.Segments = nil
	part.Reasoning.Summary = false
	if part.Reasoning.Token == nil {
		*slicePtr = slices.Delete(*slicePtr, idx, idx+1)
	}
	return nil
}

// applyReasoningTextInlined converts a reasoning part into a visible text part
// joining its segments, matching targets that inline unsigned historical thinking.
func applyReasoningTextInlined(src, _ *ir.EssenceDoc, _ bool, loss ir.Loss) error {
	steps, err := parseIRPath(loss.Path)
	if err != nil {
		return err
	}
	steps = trimTrailingFieldSteps(steps, "reasoning")
	slicePtr, idx, err := locatePartSliceAndIndex(src, steps)
	if err != nil {
		return err
	}
	part := &(*slicePtr)[idx]
	if part.Kind != ir.PartReasoning || part.Reasoning == nil {
		return fmt.Errorf("part kind is %q, want reasoning", part.Kind)
	}
	joined := strings.Join(part.Reasoning.Segments, "\n")
	*part = ir.EssencePart{
		Kind:     ir.PartText,
		ID:       part.ID,
		Text:     joined,
		CacheTTL: part.CacheTTL,
		HasExtra: part.HasExtra,
	}
	return nil
}

// applyCacheMarkDropped clears CacheTTL on a part or tool declaration.
func applyCacheMarkDropped(src, _ *ir.EssenceDoc, _ bool, loss ir.Loss) error {
	steps, err := parseIRPath(loss.Path)
	if err != nil {
		return err
	}
	steps = trimTrailingFieldSteps(steps, "cache")
	if len(steps) == 1 && steps[0].field == "tools" && steps[0].hasIndex {
		if steps[0].index >= len(src.Tools) {
			return fmt.Errorf("tools index %d out of range", steps[0].index)
		}
		src.Tools[steps[0].index].CacheTTL = ""
		return nil
	}
	slicePtr, idx, err := locatePartSliceAndIndex(src, steps)
	if err != nil {
		return err
	}
	(*slicePtr)[idx].CacheTTL = ""
	return nil
}

// applyMediaUnsupported removes an unsupported media part at loss.Path.
func applyMediaUnsupported(src, _ *ir.EssenceDoc, _ bool, loss ir.Loss) error {
	steps, err := parseIRPath(loss.Path)
	if err != nil {
		return err
	}
	steps = trimTrailingFieldSteps(steps, "media")
	slicePtr, idx, err := locatePartSliceAndIndex(src, steps)
	if err != nil {
		return err
	}
	if (*slicePtr)[idx].Kind != ir.PartMedia {
		return fmt.Errorf("part kind is %q, want media", (*slicePtr)[idx].Kind)
	}
	*slicePtr = slices.Delete(*slicePtr, idx, idx+1)
	return nil
}

// applyMediaRelocated moves media parts out of a tool_result's Content into the
// immediately following user message while verifying content-hash preservation.
func applyMediaRelocated(src, dst *ir.EssenceDoc, hasDst bool, loss ir.Loss) error {
	steps, err := parseIRPath(loss.Path)
	if err != nil {
		return err
	}
	if len(steps) < 2 || steps[0].field != "messages" || !steps[0].hasIndex || steps[1].field != "parts" || !steps[1].hasIndex {
		return fmt.Errorf("media_relocated requires messages[m].parts[p] path")
	}
	mIdx := steps[0].index
	pIdx := steps[1].index
	if mIdx >= len(src.Messages) || pIdx >= len(src.Messages[mIdx].Parts) {
		return fmt.Errorf("path %q out of range", loss.Path)
	}
	res := src.Messages[mIdx].Parts[pIdx].Result
	if res == nil {
		return fmt.Errorf("messages[%d].parts[%d] is not a tool_result", mIdx, pIdx)
	}

	var moved []ir.EssencePart
	kept := make([]ir.EssencePart, 0, len(res.Content))
	for _, cPart := range res.Content {
		if cPart.Kind == ir.PartMedia {
			moved = append(moved, cPart)
		} else {
			kept = append(kept, cPart)
		}
	}
	if len(moved) == 0 {
		return fmt.Errorf("no media parts to relocate in %q", loss.Path)
	}
	res.Content = kept

	// Insert or append moved media into the immediately following user turn,
	// stripping any synthetic attribution text part added on dst alongside them.
	nextIdx := mIdx + 1
	if nextIdx < len(src.Messages) && src.Messages[nextIdx].Role == ir.RoleUser {
		src.Messages[nextIdx].Parts = append(slices.Clone(moved), src.Messages[nextIdx].Parts...)
	} else {
		userMsg := ir.EssenceMessage{Role: ir.RoleUser, Parts: moved}
		src.Messages = slices.Insert(src.Messages, nextIdx, userMsg)
	}
	if hasDst {
		stripRelocatedMediaAttributionOnDst(dst, moved)
	}
	return nil
}

// stripRelocatedMediaAttributionOnDst removes synthetic "[Tool output image...]"
// attribution text parts adjacent to relocated media hashes on dst so the media
// payload itself is compared strictly without tripping on attribution labels.
func stripRelocatedMediaAttributionOnDst(dst *ir.EssenceDoc, moved []ir.EssencePart) {
	hashes := make(map[string]bool, len(moved))
	for _, m := range moved {
		if m.Media != nil && m.Media.ContentHash != "" {
			hashes[m.Media.ContentHash] = true
		}
	}
	for mIdx := range dst.Messages {
		if dst.Messages[mIdx].Role != ir.RoleUser {
			continue
		}
		hasMatchingMedia := false
		for _, p := range dst.Messages[mIdx].Parts {
			if p.Kind == ir.PartMedia && p.Media != nil && hashes[p.Media.ContentHash] {
				hasMatchingMedia = true
				break
			}
		}
		if !hasMatchingMedia {
			continue
		}
		filtered := make([]ir.EssencePart, 0, len(dst.Messages[mIdx].Parts))
		for _, p := range dst.Messages[mIdx].Parts {
			if p.Kind == ir.PartText && strings.Contains(strings.ToLower(p.Text), "tool") && strings.Contains(p.Text, "[") {
				continue
			}
			filtered = append(filtered, p)
		}
		dst.Messages[mIdx].Parts = filtered
	}
}

// applyToolLowered normalizes lowered custom, namespaced, or client_search tools
// and historical tool calls/results to function shape while checking that dst
// produced a valid non-empty function declaration or invocation.
func applyToolLowered(src, dst *ir.EssenceDoc, hasDst bool, loss ir.Loss) error {
	steps, err := parseIRPath(loss.Path)
	if err != nil {
		return err
	}
	if len(steps) == 1 && steps[0].field == "tools" && steps[0].hasIndex {
		tIdx := steps[0].index
		if tIdx >= len(src.Tools) {
			return fmt.Errorf("tools index %d out of range", tIdx)
		}
		src.Tools[tIdx].Kind = ir.ToolFunction
		src.Tools[tIdx].Namespace = ""
		src.Tools[tIdx].Name = loweredToolSentinel
		src.Tools[tIdx].FormatHash = ""
		src.Tools[tIdx].SchemaHash = approximatedHashSentinel
		if hasDst && tIdx < len(dst.Tools) {
			if dst.Tools[tIdx].Kind != ir.ToolFunction || dst.Tools[tIdx].Name == "" {
				return fmt.Errorf("dst.Tools[%d] must be a named function tool after tool_lowered", tIdx)
			}
			dst.Tools[tIdx].Name = loweredToolSentinel
			dst.Tools[tIdx].SchemaHash = approximatedHashSentinel
			dst.Tools[tIdx].Description = src.Tools[tIdx].Description
		}
		return nil
	}

	slicePtr, idx, err := locatePartSliceAndIndex(src, steps)
	if err != nil {
		return err
	}
	part := &(*slicePtr)[idx]
	callOrdinal := countPartKindOrdinal(*slicePtr, idx, ir.PartToolCall)
	wasCustom := false
	if part.Call != nil {
		wasCustom = part.Call.Tool.Kind == ir.ToolCustom
		part.Call.Tool = ir.ToolRef{Kind: ir.ToolFunction, Name: loweredToolSentinel}
		if wasCustom {
			part.Call.Arguments = loweredArgsSentinel
		}
	}
	if part.Result != nil && part.Result.Tool.Name != "" {
		part.Result.Tool = ir.ToolRef{Kind: ir.ToolFunction, Name: loweredToolSentinel}
	}
	if hasDst {
		if dPart := locateMatchingDstPart(dst, steps, part.Kind, callOrdinal); dPart != nil {
			if dPart.Call != nil {
				if dPart.Call.Tool.Kind != ir.ToolFunction || dPart.Call.Tool.Name == "" {
					return fmt.Errorf("dst call at %q must be a named function call", loss.Path)
				}
				dPart.Call.Tool = ir.ToolRef{Kind: ir.ToolFunction, Name: loweredToolSentinel}
				if wasCustom {
					dPart.Call.Arguments = loweredArgsSentinel
				}
			}
			if dPart.Result != nil && dPart.Result.Tool.Name != "" {
				dPart.Result.Tool = ir.ToolRef{Kind: ir.ToolFunction, Name: loweredToolSentinel}
			}
		}
	}
	return nil
}

// applyToolChoiceApproximated normalizes ToolChoice when a target protocol
// approximates allowed_tools or named tool constraints.
func applyToolChoiceApproximated(src, dst *ir.EssenceDoc, hasDst bool, _ ir.Loss) error {
	src.ToolChoice = nil
	if hasDst {
		dst.ToolChoice = nil
	}
	return nil
}

// applyHostedToolDropped removes hosted tool declarations at loss.Path.
func applyHostedToolDropped(src, _ *ir.EssenceDoc, _ bool, loss ir.Loss) error {
	steps, err := parseIRPath(loss.Path)
	if err != nil {
		return err
	}
	if len(steps) == 1 && steps[0].field == "tools" {
		if steps[0].hasIndex {
			if steps[0].index >= len(src.Tools) {
				return fmt.Errorf("tools index %d out of range", steps[0].index)
			}
			if src.Tools[steps[0].index].Kind != ir.ToolHosted {
				return fmt.Errorf("tools[%d] kind is %q, want hosted", steps[0].index, src.Tools[steps[0].index].Kind)
			}
			src.Tools = slices.Delete(src.Tools, steps[0].index, steps[0].index+1)
			return nil
		}
		filtered := make([]ir.EssenceTool, 0, len(src.Tools))
		for _, t := range src.Tools {
			if t.Kind != ir.ToolHosted {
				filtered = append(filtered, t)
			}
		}
		src.Tools = filtered
		return nil
	}
	return fmt.Errorf("hosted_tool_dropped requires tools or tools[i] path")
}

// applySchemaApproximated masks SchemaHash on the targeted tool or structured
// output after checking that dst preserved a non-empty schema hash.
func applySchemaApproximated(src, dst *ir.EssenceDoc, hasDst bool, loss ir.Loss) error {
	steps, err := parseIRPath(loss.Path)
	if err != nil {
		return err
	}
	steps = trimTrailingFieldSteps(steps, "input_schema", "schema")
	if len(steps) == 1 && steps[0].field == "tools" && steps[0].hasIndex {
		idx := steps[0].index
		if idx >= len(src.Tools) {
			return fmt.Errorf("tools index %d out of range", idx)
		}
		src.Tools[idx].SchemaHash = approximatedHashSentinel
		if hasDst {
			if idx >= len(dst.Tools) || dst.Tools[idx].SchemaHash == "" {
				return fmt.Errorf("dst.Tools[%d] missing schema hash after schema_approximated", idx)
			}
			dst.Tools[idx].SchemaHash = approximatedHashSentinel
			// Antigravity/Gemini schema approximation may append constraint hints to description.
			dst.Tools[idx].Description = src.Tools[idx].Description
		}
		return nil
	}
	if len(steps) == 1 && steps[0].field == "output" && !steps[0].hasIndex {
		if src.Output == nil {
			return fmt.Errorf("src.Output is nil")
		}
		src.Output.SchemaHash = approximatedHashSentinel
		if hasDst {
			if dst.Output == nil || dst.Output.SchemaHash == "" {
				return fmt.Errorf("dst.Output missing schema hash after schema_approximated")
			}
			dst.Output.SchemaHash = approximatedHashSentinel
		}
		return nil
	}
	return fmt.Errorf("schema_approximated requires tools[i] or output path")
}

// applySystemRelocated folds all system and developer messages plus top-level
// System parts into canonical System text order so cross-protocol system placement
// differences reconcile only when instruction texts match in order.
func applySystemRelocated(src, dst *ir.EssenceDoc, hasDst bool, _ ir.Loss) error {
	foldSystemIntoTopLevel(src)
	if hasDst {
		foldSystemIntoTopLevel(dst)
	}
	return nil
}

// foldSystemIntoTopLevel extracts system/developer turns from doc.Messages into
// doc.System and joins contiguous plain text system parts for role-independent comparison.
func foldSystemIntoTopLevel(doc *ir.EssenceDoc) {
	var collected []string
	for _, p := range doc.System {
		if p.Text != "" {
			collected = append(collected, p.Text)
		}
	}
	kept := make([]ir.EssenceMessage, 0, len(doc.Messages))
	for _, m := range doc.Messages {
		if m.Role == ir.RoleSystem || m.Role == ir.RoleDeveloper {
			for _, p := range m.Parts {
				if p.Text != "" {
					collected = append(collected, p.Text)
				}
			}
			continue
		}
		kept = append(kept, m)
	}
	doc.Messages = kept
	if len(collected) == 0 {
		doc.System = nil
		return
	}
	doc.System = []ir.EssencePart{{
		Kind: ir.PartText,
		Text: strings.Join(collected, "\n"),
	}}
}

// applyPartsReordered canonicalizes part ordering inside a message or response
// so reordering is accepted only when the multiset of parts stays identical.
func applyPartsReordered(src, dst *ir.EssenceDoc, hasDst bool, loss ir.Loss) error {
	steps, err := parseIRPath(loss.Path)
	if err != nil {
		return err
	}
	steps = trimTrailingFieldSteps(steps, "parts")
	if len(steps) == 0 {
		sortPartsDeterministically(src.Parts)
		if hasDst {
			sortPartsDeterministically(dst.Parts)
		}
		return nil
	}
	if len(steps) == 1 && steps[0].field == "messages" && steps[0].hasIndex {
		idx := steps[0].index
		if idx >= len(src.Messages) {
			return fmt.Errorf("messages index %d out of range", idx)
		}
		sortPartsDeterministically(src.Messages[idx].Parts)
		if hasDst && idx < len(dst.Messages) {
			sortPartsDeterministically(dst.Messages[idx].Parts)
		}
		return nil
	}
	return fmt.Errorf("parts_reordered requires root parts or messages[i] path")
}

// sortPartsDeterministically sorts parts by serialized JSON representation so
// multiset-equal part slices compare identical while any missing/altered part still fails.
func sortPartsDeterministically(parts []ir.EssencePart) {
	slices.SortFunc(parts, func(a, b ir.EssencePart) int {
		ab, _ := json.Marshal(a, json.Deterministic(true))
		bb, _ := json.Marshal(b, json.Deterministic(true))
		return strings.Compare(string(ab), string(bb))
	})
}

// applyToolPairingRepaired removes an unmatched orphan tool_call or tool_result
// at loss.Path (and any matching synthetic placeholder on dst).
func applyToolPairingRepaired(src, dst *ir.EssenceDoc, hasDst bool, loss ir.Loss) error {
	steps, err := parseIRPath(loss.Path)
	if err != nil {
		return err
	}
	slicePtr, idx, err := locatePartSliceAndIndex(src, steps)
	if err != nil {
		return err
	}
	removed := (*slicePtr)[idx]
	*slicePtr = slices.Delete(*slicePtr, idx, idx+1)

	if hasDst {
		callID := ""
		if removed.Call != nil {
			callID = removed.Call.CallID
		} else if removed.Result != nil {
			callID = removed.Result.CallID
		}
		if callID != "" {
			removeSyntheticCallIDFromDoc(dst, callID)
		}
	}
	return nil
}

// removeSyntheticCallIDFromDoc removes repaired synthetic tool_call/tool_result
// entries matching callID when an encoder repaired pairing via stub synthesis.
func removeSyntheticCallIDFromDoc(doc *ir.EssenceDoc, callID string) {
	for mIdx := range doc.Messages {
		filtered := make([]ir.EssencePart, 0, len(doc.Messages[mIdx].Parts))
		for _, p := range doc.Messages[mIdx].Parts {
			if p.Call != nil && p.Call.CallID == callID {
				continue
			}
			if p.Result != nil && p.Result.CallID == callID {
				continue
			}
			filtered = append(filtered, p)
		}
		doc.Messages[mIdx].Parts = filtered
	}
}

// applySamplingDropped clears the dropped sampling field named by loss.Path or loss.Detail.
func applySamplingDropped(src, _ *ir.EssenceDoc, _ bool, loss ir.Loss) error {
	field := strings.TrimSpace(loss.Detail)
	if field == "" {
		steps, err := parseIRPath(loss.Path)
		if err != nil {
			return err
		}
		if len(steps) == 2 && steps[0].field == "sampling" {
			field = steps[1].field
		} else if len(steps) == 1 {
			field = steps[0].field
		}
	}
	switch field {
	case "sampling", "":
		src.Sampling = ir.Sampling{CandidateCount: src.Sampling.CandidateCount}
	case "temperature":
		src.Sampling.Temperature = nil
	case "top_p":
		src.Sampling.TopP = nil
	case "top_k":
		src.Sampling.TopK = nil
	case "seed":
		src.Sampling.Seed = nil
	case "frequency_penalty":
		src.Sampling.FrequencyPenalty = nil
	case "presence_penalty":
		src.Sampling.PresencePenalty = nil
	default:
		return fmt.Errorf("unrecognized sampling field %q", field)
	}
	return nil
}

// applyStopDropped clears custom Stop sequences on src when omitted by the target.
func applyStopDropped(src, _ *ir.EssenceDoc, _ bool, _ ir.Loss) error {
	src.Stop = nil
	return nil
}

// applyAnnotationDropped clears structured Annotations on the targeted part.
func applyAnnotationDropped(src, _ *ir.EssenceDoc, _ bool, loss ir.Loss) error {
	steps, err := parseIRPath(loss.Path)
	if err != nil {
		return err
	}
	steps = trimTrailingFieldSteps(steps, "annotations")
	slicePtr, idx, err := locatePartSliceAndIndex(src, steps)
	if err != nil {
		return err
	}
	(*slicePtr)[idx].Annotations = nil
	return nil
}

// applyOutputFormatApproximated clears approximated OutputFormat subfields or
// reconciles downgraded structured output settings.
func applyOutputFormatApproximated(src, dst *ir.EssenceDoc, hasDst bool, loss ir.Loss) error {
	if src.Output == nil {
		return nil
	}
	switch strings.TrimSpace(loss.Detail) {
	case "verbosity":
		src.Output.Verbosity = ""
		if *src.Output == (ir.EssenceOutputFormat{}) {
			src.Output = nil
		}
	case "strict":
		src.Output.Strict = nil
	default:
		src.Output = nil
		if hasDst {
			dst.Output = nil
		}
	}
	return nil
}

// applyClientMarkerDropped deletes the stripped client marker text part at loss.Path.
func applyClientMarkerDropped(src, _ *ir.EssenceDoc, _ bool, loss ir.Loss) error {
	steps, err := parseIRPath(loss.Path)
	if err != nil {
		return err
	}
	slicePtr, idx, err := locatePartSliceAndIndex(src, steps)
	if err != nil {
		return err
	}
	*slicePtr = slices.Delete(*slicePtr, idx, idx+1)
	return nil
}

// applyCandidateCountIgnored clears Sampling.CandidateCount on src when ignored by the target.
func applyCandidateCountIgnored(src, _ *ir.EssenceDoc, _ bool, _ ir.Loss) error {
	src.Sampling.CandidateCount = nil
	return nil
}

// applyIDRewritten normalizes rewritten item IDs or tool CallIDs while keeping
// call-to-result pairing indices aligned across src and dst.
func applyIDRewritten(src, dst *ir.EssenceDoc, hasDst bool, loss ir.Loss) error {
	steps, err := parseIRPath(loss.Path)
	if err != nil {
		return err
	}
	steps = trimTrailingFieldSteps(steps, "id", "call_id")
	if len(steps) == 1 && steps[0].field == "messages" && steps[0].hasIndex {
		idx := steps[0].index
		if idx >= len(src.Messages) {
			return fmt.Errorf("messages index %d out of range", idx)
		}
		src.Messages[idx].ID = rewrittenIDSentinel
		if hasDst && idx < len(dst.Messages) {
			dst.Messages[idx].ID = rewrittenIDSentinel
		}
		return nil
	}
	slicePtr, idx, err := locatePartSliceAndIndex(src, steps)
	if err != nil {
		return err
	}
	part := &(*slicePtr)[idx]
	partKind := part.Kind
	kindOrdinal := countPartKindOrdinal(*slicePtr, idx, partKind)
	if part.Call != nil {
		oldID := part.Call.CallID
		rewriteCallIDAcrossDoc(src, oldID, rewrittenIDSentinel)
	} else if part.Result != nil {
		part.Result.CallID = rewrittenIDSentinel
	} else {
		part.ID = rewrittenIDSentinel
	}
	if hasDst {
		if dPart := locateMatchingDstPart(dst, steps, partKind, kindOrdinal); dPart != nil {
			if dPart.Call != nil {
				if dPart.Call.CallID == "" {
					return fmt.Errorf("dst call at %q has empty rewritten call_id", loss.Path)
				}
				rewriteCallIDAcrossDoc(dst, dPart.Call.CallID, rewrittenIDSentinel)
			} else if dPart.Result != nil {
				dPart.Result.CallID = rewrittenIDSentinel
			} else {
				dPart.ID = rewrittenIDSentinel
			}
		}
	}
	return nil
}

// countPartKindOrdinal returns how many parts before idx in parts share kind.
func countPartKindOrdinal(parts []ir.EssencePart, idx int, kind ir.PartKind) int {
	ordinal := 0
	for i := range idx {
		if parts[i].Kind == kind {
			ordinal++
		}
	}
	return ordinal
}

// locateMatchingDstPart resolves steps on dst, falling back to the ordinal-th
// part of wantKind inside the same part slice when target legalization reordered
// message parts across kinds.
func locateMatchingDstPart(dst *ir.EssenceDoc, steps []irPathStep, wantKind ir.PartKind, ordinal int) *ir.EssencePart {
	if dstSlice, dIdx, dErr := locatePartSliceAndIndex(dst, steps); dErr == nil {
		if (*dstSlice)[dIdx].Kind == wantKind {
			return &(*dstSlice)[dIdx]
		}
		seen := 0
		for i := range *dstSlice {
			if (*dstSlice)[i].Kind == wantKind {
				if seen == ordinal {
					return &(*dstSlice)[i]
				}
				seen++
			}
		}
	}
	// If earlier messages were folded by system_relocated, resolve messages[m] from
	// the trailing non-system offset when possible.
	if len(steps) == 2 && steps[0].field == "messages" && steps[0].hasIndex && steps[1].field == "parts" && steps[1].hasIndex {
		if steps[0].index < len(dst.Messages) {
			parts := dst.Messages[steps[0].index].Parts
			seen := 0
			for i := range parts {
				if parts[i].Kind == wantKind {
					if seen == ordinal {
						return &dst.Messages[steps[0].index].Parts[i]
					}
					seen++
				}
			}
		}
	}
	return nil
}

// rewriteCallIDAcrossDoc replaces matching tool CallIDs and correlated Result
// CallIDs across doc so call-to-result pairing stays intact after normalization.
func rewriteCallIDAcrossDoc(doc *ir.EssenceDoc, oldID, newID string) {
	if oldID == "" {
		return
	}
	for mIdx := range doc.Messages {
		for pIdx := range doc.Messages[mIdx].Parts {
			p := &doc.Messages[mIdx].Parts[pIdx]
			if p.Call != nil && p.Call.CallID == oldID {
				p.Call.CallID = newID
			}
			if p.Result != nil && p.Result.CallID == oldID {
				p.Result.CallID = newID
			}
		}
	}
	for pIdx := range doc.Parts {
		if doc.Parts[pIdx].Call != nil && doc.Parts[pIdx].Call.CallID == oldID {
			doc.Parts[pIdx].Call.CallID = newID
		}
	}
}

// trimTrailingFieldSteps strips optional terminal field names such as ".token"
// or ".input_schema" so callers can report either element paths or leaf field paths.
func trimTrailingFieldSteps(steps []irPathStep, names ...string) []irPathStep {
	for len(steps) > 0 && !steps[len(steps)-1].hasIndex && slices.Contains(names, steps[len(steps)-1].field) {
		steps = steps[:len(steps)-1]
	}
	return steps
}

// cleanupEmptyMessages removes messages whose Parts slice became empty after
// dropping opaque, media, or reasoning parts, and clears empty top-level slices.
func cleanupEmptyMessages(doc *ir.EssenceDoc) {
	if len(doc.System) == 0 {
		doc.System = nil
	}
	if len(doc.Tools) == 0 {
		doc.Tools = nil
	}
	if len(doc.Parts) == 0 {
		doc.Parts = nil
	}
	kept := make([]ir.EssenceMessage, 0, len(doc.Messages))
	for _, m := range doc.Messages {
		if len(m.Parts) == 0 {
			continue
		}
		kept = append(kept, m)
	}
	if len(kept) == 0 {
		doc.Messages = nil
	} else {
		doc.Messages = kept
	}
}
