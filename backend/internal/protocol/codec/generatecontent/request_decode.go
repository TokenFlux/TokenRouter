package generatecontent

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
)

// request_decode.go decodes Google Gemini GenerateContent JSON request bodies
// into validated IR Request structures. Gemini embeds tool execution outputs as
// functionResponse parts inside user contents turns, accepts Protobuf JSON
// snake_case aliases alongside canonical camelCase names, and allows
// functionCall and functionResponse parts to omit explicit call identifiers,
// whereas IR places tool results in dedicated RoleTool turns correlated by
// non-empty CallID strings.
//
// Decoding normalizes recognized Protobuf JSON snake_case request aliases out
// of embedded Unknown maps before structural validation and splits mixed user
// turns into contiguous RoleTool and RoleUser message runs so same-protocol
// round trips reconstruct the exact wire part order. Omitted functionCall IDs
// receive deterministic SHA-256 identifiers derived from model-turn ordinal,
// call ordinal within the model turn, function name, and canonical JSON
// arguments; both explicit and derived model call IDs register in pendingCalls
// so subsequent nameless functionResponse parts pair in turn order after
// reserving any explicit functionResponse IDs present in that user turn.

// pendingModelCall tracks an unclaimed model functionCall (with either an
// explicit wire ID or a derived gemcall_ ID) awaiting correlation with a
// subsequent user functionResponse that omits functionResponse.id.
type pendingModelCall struct {
	name    string // FunctionDeclaration name invoked by the call
	callID  string // explicit wire ID or deterministic gemcall_ identifier
	claimed bool   // whether an explicit or nameless functionResponse claimed callID
}

// decodedGenConfig bundles the IR fields extracted from generationConfig.
type decodedGenConfig struct {
	image           *ir.ImageOptions    // explicitly requested image output
	sampling        ir.Sampling         // decoded temperature, topP, topK, seed, penalties, candidateCount
	maxOutputTokens *int64              // decoded positive maxOutputTokens cap
	stop            []string            // decoded stopSequences slice
	reasoning       *ir.ReasoningConfig // decoded thinkingConfig settings
	output          *ir.OutputFormat    // decoded responseMimeType and schema settings
	extra           jsontext.Value      // preserved unmodeled generationConfig members or "{}"
}

// DecodeRequest parses a Google Gemini GenerateContent JSON request body into a
// validated ir.Request. Malformed JSON, duplicate object member names, missing
// or empty contents arrays, invalid generationConfig bounds, non-object tool
// schemas or arguments, or IR structural violations return a descriptive error.
func DecodeRequest(body []byte) (*ir.Request, error) {
	return decodeRequest(body, false)
}

func decodeRequest(body []byte, imageOnly bool) (*ir.Request, error) {
	var raw wireInboundRequest
	if err := unmarshalJSONObject(body, &raw); err != nil {
		return nil, fmt.Errorf("decode generatecontent request: %w", err)
	}
	if err := normalizeInboundRequestSnakeAliases(&raw); err != nil {
		return nil, fmt.Errorf("decode generatecontent request: %w", err)
	}
	if raw.Contents == nil || len(*raw.Contents) == 0 {
		return nil, errors.New("decode generatecontent request: contents must be a non-empty array")
	}

	topUnknown := cloneValueMap(raw.Unknown)

	sysParts, sysExtra, err := decodeSystemInstruction(raw.SystemInstruction)
	if err != nil {
		return nil, err
	}
	if len(sysExtra) > 0 {
		topUnknown = insertRawMember(topUnknown, "systemInstruction", sysExtra)
	}

	msgs, err := decodeRequestContents(*raw.Contents)
	if err != nil {
		return nil, err
	}

	tools, err := decodeGeminiTools(raw.Tools)
	if err != nil {
		return nil, err
	}

	toolChoice, tcExtra, err := decodeToolConfigField(raw.ToolConfig, hasMixedDecodedTools(tools))
	if err != nil {
		return nil, err
	}
	if len(tcExtra) > 0 {
		topUnknown = insertRawMember(topUnknown, "toolConfig", tcExtra)
	}

	genDecoded, err := decodeGenerationConfigField(raw.GenerationConfig, imageOnly)
	if err != nil {
		return nil, err
	}
	if len(genDecoded.extra) > 0 {
		topUnknown = insertRawMember(topUnknown, "generationConfig", genDecoded.extra)
	}

	req := &ir.Request{
		Image:           genDecoded.image,
		System:          sysParts,
		Messages:        msgs,
		Tools:           tools,
		ToolChoice:      toolChoice,
		Sampling:        genDecoded.sampling,
		MaxOutputTokens: genDecoded.maxOutputTokens,
		Stop:            genDecoded.stop,
		Reasoning:       genDecoded.reasoning,
		Output:          genDecoded.output,
		Extra:           toExtra(topUnknown),
	}
	if req.Image != nil {
		if req.ImageIntent().Edit {
			req.Image.Operation = "edit"
		}
		if req.Reasoning != nil {
			req.Image.ThinkingLevel = req.Reasoning.Effort
		}
	}
	if err := ir.Validate(req); err != nil {
		return nil, fmt.Errorf("validate decoded generatecontent request: %w", err)
	}
	return req, nil
}

// decodeSystemInstruction parses top-level systemInstruction into System parts
// alongside any unmodeled systemInstruction fields (such as "role":"user").
// Absent or null values return nil slices, while reasoning or tool parts inside
// systemInstruction return an error so ir.Validate system rules hold.
func decodeSystemInstruction(raw jsontext.Value) ([]ir.Part, jsontext.Value, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil, nil
	}
	var sys wireSystemInstruction
	if err := unmarshalJSONObject(trimmed, &sys); err != nil {
		return nil, nil, fmt.Errorf("decode systemInstruction: %w", err)
	}
	if len(sys.Parts) == 0 {
		return nil, nil, errors.New("decode systemInstruction: parts must be a non-empty array")
	}

	parts := make([]ir.Part, 0, len(sys.Parts))
	for i, rawPart := range sys.Parts {
		p, err := decodeSystemPart(rawPart)
		if err != nil {
			return nil, nil, fmt.Errorf("systemInstruction.parts[%d]: %w", i, err)
		}
		parts = append(parts, p)
	}

	extraRaw, err := marshalUnknownMap(sys.Unknown)
	if err != nil {
		return nil, nil, fmt.Errorf("decode systemInstruction extra: %w", err)
	}
	return parts, extraRaw, nil
}

// decodeSystemPart parses one Part inside systemInstruction into an IR system
// Part. Only text, inlineData, fileData, and opaque vendor branches are
// permitted; thought, functionCall, and functionResponse parts return an error.
func decodeSystemPart(raw jsontext.Value) (ir.Part, error) {
	p, isToolResult, err := decodeContentPart(raw, geminiRoleUser, 0, 0, nil)
	if err != nil {
		return ir.Part{}, err
	}
	if isToolResult || p.Kind == ir.PartReasoning || p.Kind == ir.PartToolCall || p.Kind == ir.PartToolResult {
		return ir.Part{}, fmt.Errorf("%s part is not allowed inside systemInstruction", p.Kind)
	}
	return p, nil
}

// decodeRequestContents parses the top-level contents array into ordered IR
// Messages while validating speaker roles and non-empty part slices. Omitted
// content.role strings default to "user", whereas roles other than "user" and
// "model" or functionResponse parts inside model turns return an error.
//
// Each model turn increments modelStepOrdinal and collects both explicit and
// derived functionCall entries in pendingCalls so nameless functionResponse
// parts in the immediately following user turn correlate in invocation order by
// function name. Mixed user turns containing both functionResponse and ordinary
// user parts split into contiguous RoleTool and RoleUser messages via
// splitDecodedUserTurn.
func decodeRequestContents(rawContents []jsontext.Value) ([]ir.Message, error) {
	var messages []ir.Message
	var pendingCalls []pendingModelCall
	modelStepOrdinal := 0

	for cIdx, rawTurn := range rawContents {
		var turn wireInboundContent
		if err := unmarshalJSONObject(rawTurn, &turn); err != nil {
			return nil, fmt.Errorf("contents[%d]: %w", cIdx, err)
		}
		role := strings.TrimSpace(turn.Role)
		// Default omitted content.role values to "user" when no functionCall is
		// present; explicit roles other than "user" and "model" fail immediately.
		if role == "" {
			role = geminiRoleUser
		}
		if role != geminiRoleUser && role != geminiRoleModel {
			return nil, fmt.Errorf("contents[%d].role: unsupported role %q", cIdx, turn.Role)
		}
		if turn.Parts == nil || len(*turn.Parts) == 0 {
			return nil, fmt.Errorf("contents[%d].parts: must be a non-empty array", cIdx)
		}

		turnExtra := toExtra(turn.Unknown)

		if role == geminiRoleModel {
			modelStepOrdinal++
			pendingCalls = nil
			callOrdinal := 0
			modelParts := make([]ir.Part, 0, len(*turn.Parts))
			for pIdx, rawPart := range *turn.Parts {
				p, isToolResult, err := decodeContentPart(rawPart, geminiRoleModel, modelStepOrdinal, callOrdinal, nil)
				if err != nil {
					return nil, fmt.Errorf("contents[%d].parts[%d]: %w", cIdx, pIdx, err)
				}
				if isToolResult {
					return nil, fmt.Errorf("contents[%d].parts[%d]: functionResponse is not allowed in model turn", cIdx, pIdx)
				}
				if p.Kind == ir.PartToolCall && p.Call != nil {
					callOrdinal++
					if p.Call.CallID != "" {
						// Track both explicit upstream IDs (replayed after cross-protocol
						// Turn 1 responses) and derived gemcall_ IDs so standard Gemini
						// SDKs omitting functionResponse.id still pair on Turn 2.
						pendingCalls = append(pendingCalls, pendingModelCall{
							name:   p.Call.Tool.Name,
							callID: p.Call.CallID,
						})
					}
				}
				modelParts = append(modelParts, p)
			}
			messages = append(messages, ir.Message{
				Role:  ir.RoleAssistant,
				Parts: modelParts,
				Extra: turnExtra,
			})
			continue
		}

		// Split user turns into contiguous runs of RoleTool (functionResponse)
		// and RoleUser (text, media, opaque) parts while attaching Content.Extra
		// to the first emitted user run (or first tool run when tool-only).
		userMsgs, err := splitDecodedUserTurn(cIdx, *turn.Parts, turnExtra, &pendingCalls)
		if err != nil {
			return nil, err
		}
		messages = append(messages, userMsgs...)
		pendingCalls = nil
	}
	return messages, nil
}

// splitDecodedUserTurn partitions a Gemini "user" Content turn's parts into
// alternating contiguous RoleTool and RoleUser IR messages without reordering
// parts. Explicit functionResponse.id values reserve their matching
// pendingCalls slots before nameless responses claim remaining calls by name,
// and non-zero turnExtra attaches to the first emitted RoleUser run (or to
// runs[0] on tool-only turns) so same-protocol round trips restore Content.Extra.
func splitDecodedUserTurn(
	cIdx int,
	rawParts []jsontext.Value,
	turnExtra ir.Extra,
	pendingCalls *[]pendingModelCall,
) ([]ir.Message, error) {
	var runs []ir.Message
	resultOrdinal := 0
	if pendingCalls != nil && len(*pendingCalls) > 0 {
		reserveExplicitFunctionResponseIDs(rawParts, *pendingCalls)
	}

	for pIdx, rawPart := range rawParts {
		p, isToolResult, err := decodeContentPart(rawPart, geminiRoleUser, cIdx, resultOrdinal, pendingCalls)
		if err != nil {
			return nil, fmt.Errorf("contents[%d].parts[%d]: %w", cIdx, pIdx, err)
		}
		targetRole := ir.RoleUser
		if isToolResult {
			resultOrdinal++
			targetRole = ir.RoleTool
		}
		if len(runs) > 0 && runs[len(runs)-1].Role == targetRole {
			runs[len(runs)-1].Parts = append(runs[len(runs)-1].Parts, p)
		} else {
			runs = append(runs, ir.Message{
				Role:  targetRole,
				Parts: []ir.Part{p},
			})
		}
	}

	if !turnExtra.IsZero() && len(runs) > 0 {
		attached := false
		for i := range runs {
			if runs[i].Role == ir.RoleUser {
				runs[i].Extra = turnExtra
				attached = true
				break
			}
		}
		if !attached {
			runs[0].Extra = turnExtra
		}
	}
	return runs, nil
}

// decodeContentPart parses one Gemini Part JSON object inside contents[turnOrd].
// It enforces mutual exclusion across modeled Part union branches and falls
// back to PartOpaque for unmodeled Gemini branches such as executableCode.
func decodeContentPart(
	raw jsontext.Value,
	wireRole string,
	turnOrd int,
	itemOrd int,
	pendingCalls *[]pendingModelCall,
) (ir.Part, bool, error) {
	trimmed := bytes.TrimSpace(raw)
	var wp wirePart
	if err := unmarshalJSONObject(trimmed, &wp); err != nil {
		return ir.Part{}, false, err
	}
	if err := normalizePartSnakeAliases(&wp); err != nil {
		return ir.Part{}, false, err
	}

	branches := 0
	if wp.Text != nil {
		branches++
	}
	if wp.InlineData != nil {
		branches++
	}
	if wp.FileData != nil {
		branches++
	}
	if wp.FunctionCall != nil {
		branches++
	}
	if wp.FunctionResponse != nil {
		branches++
	}
	if branches > 1 {
		return ir.Part{}, false, errors.New("part must not set multiple content union branches")
	}

	if branches == 0 {
		if wp.Thought {
			// A thought:true part with omitted text represents a signature-only or
			// empty thought block on model turns.
			if wireRole != geminiRoleModel {
				return ir.Part{}, false, errors.New("thought part is only allowed in model turns")
			}
			var tok *ir.ReplayToken
			if wp.ThoughtSignature != "" {
				tok = &ir.ReplayToken{Data: wp.ThoughtSignature}
			}
			return ir.Part{
				Kind: ir.PartReasoning,
				Reasoning: &ir.Reasoning{
					Summary: true,
					Token:   tok,
				},
				Extra: toExtra(wp.Unknown),
			}, false, nil
		}
		return decodeOpaquePart(trimmed, wp.Unknown)
	}

	switch {
	case wp.Text != nil:
		return decodeTextOrThoughtPart(wp, wireRole)
	case wp.InlineData != nil:
		if wp.Thought && wireRole == geminiRoleModel {
			wp.Thought = false
			p, err := decodeInlineDataPart(wp)
			if err != nil {
				return ir.Part{}, false, err
			}
			p.Media.Stage = ir.ImageThought
			return p, false, nil
		}
		p, err := decodeInlineDataPart(wp)
		return p, false, err
	case wp.FileData != nil:
		p, err := decodeFileDataPart(wp)
		return p, false, err
	case wp.FunctionCall != nil:
		if wireRole != geminiRoleModel {
			return ir.Part{}, false, errors.New("functionCall is only allowed in model turns")
		}
		p, err := decodeFunctionCallPart(wp, turnOrd, itemOrd)
		return p, false, err
	case wp.FunctionResponse != nil:
		if wireRole != geminiRoleUser {
			return ir.Part{}, false, errors.New("functionResponse is only allowed in user turns")
		}
		p, err := decodeFunctionResponsePart(wp, turnOrd, itemOrd, pendingCalls)
		return p, true, err
	default:
		return ir.Part{}, false, errors.New("unreachable part branch")
	}
}

// decodeTextOrThoughtPart converts a Gemini text or thought-text wirePart into
// PartReasoning (when Thought is true) or PartText. Thought parts outside model
// turns return an error, assistant plain-text parts store wire thoughtSignature
// values inside Part.Token, and non-model plain-text parts retain unmodeled
// thoughtSignature fields inside Part.Extra for lossless same-protocol replay.
func decodeTextOrThoughtPart(wp wirePart, wireRole string) (ir.Part, bool, error) {
	txt := *wp.Text
	if wp.Thought {
		if wireRole != geminiRoleModel {
			return ir.Part{}, false, errors.New("thought part is only allowed in model turns")
		}
		var segs []string
		if txt != "" {
			segs = []string{txt}
		}
		var tok *ir.ReplayToken
		if wp.ThoughtSignature != "" {
			tok = &ir.ReplayToken{Data: wp.ThoughtSignature}
		}
		return ir.Part{
			Kind: ir.PartReasoning,
			Reasoning: &ir.Reasoning{
				Segments: segs,
				Summary:  true,
				Token:    tok,
			},
			Extra: toExtra(wp.Unknown),
		}, false, nil
	}

	if wireRole == geminiRoleModel {
		var tok *ir.ReplayToken
		if wp.ThoughtSignature != "" {
			tok = &ir.ReplayToken{Data: wp.ThoughtSignature}
		}
		return ir.Part{
			Kind:  ir.PartText,
			Text:  txt,
			Token: tok,
			Extra: toExtra(wp.Unknown),
		}, false, nil
	}

	unknown := cloneValueMap(wp.Unknown)
	// Non-model text parts cannot carry assistant ReplayTokens; retain any wire
	// thoughtSignature inside Part.Extra so same-protocol round trips keep it verbatim.
	if wp.ThoughtSignature != "" {
		sigRaw, err := marshalDeterministic(wp.ThoughtSignature)
		if err != nil {
			return ir.Part{}, false, err
		}
		unknown = insertRawMember(unknown, "thoughtSignature", jsontext.Value(sigRaw))
	}
	return ir.Part{
		Kind:  ir.PartText,
		Text:  txt,
		Extra: toExtra(unknown),
	}, false, nil
}

// decodeInlineDataPart converts a Gemini inlineData wirePart into a base64
// PartMedia and preserves nested inlineData vendor extensions inside Part.Extra.
// Setting thought=true or leaving mimeType or data blank returns an error.
func decodeInlineDataPart(wp wirePart) (ir.Part, error) {
	if wp.Thought {
		return ir.Part{}, errors.New("inlineData part cannot set thought=true")
	}
	mime := strings.TrimSpace(wp.InlineData.MimeType)
	if mime == "" {
		return ir.Part{}, errors.New("inlineData requires non-empty mimeType")
	}
	if strings.TrimSpace(wp.InlineData.Data.Encoded) == "" {
		return ir.Part{}, errors.New("inlineData requires non-empty data")
	}
	unknown, err := mergeNestedPartUnknown(wp.Unknown, wp.ThoughtSignature, "inlineData", wp.InlineData.Unknown)
	if err != nil {
		return ir.Part{}, err
	}
	return ir.Part{
		Kind: ir.PartMedia,
		Media: &ir.Media{
			Type:   classifyMimeModality(mime, ""),
			MIME:   mime,
			Source: ir.MediaSourceBase64,
			Data:   wp.InlineData.Data.Encoded,
		},
		Extra: toExtra(unknown),
	}, nil
}

// decodeFileDataPart converts a Gemini fileData wirePart into a URL or file_id
// PartMedia and preserves nested fileData vendor extensions inside Part.Extra.
// Setting thought=true or leaving fileUri blank returns an error, while omitted
// mimeType values infer modality from fileUri suffixes.
func decodeFileDataPart(wp wirePart) (ir.Part, error) {
	if wp.Thought {
		return ir.Part{}, errors.New("fileData part cannot set thought=true")
	}
	uri := wp.FileData.FileURI
	if strings.TrimSpace(uri) == "" {
		return ir.Part{}, errors.New("fileData requires non-empty fileUri")
	}
	media := fileMedia(wp.FileData.MimeType, uri)
	unknown, err := mergeNestedPartUnknown(wp.Unknown, wp.ThoughtSignature, "fileData", wp.FileData.Unknown)
	if err != nil {
		return ir.Part{}, err
	}
	return ir.Part{
		Kind:  ir.PartMedia,
		Media: &media, Extra: toExtra(unknown),
	}, nil
}

func fileMedia(mime, uri string) ir.Media {
	return ir.Media{Type: classifyMimeModality(mime, uri), MIME: strings.TrimSpace(mime), Source: classifyFileURISource(uri), Data: uri}
}

// classifyFileURISource maps HTTP, HTTPS, Cloud Storage ("gs://"), and inline
// data URIs onto MediaSourceURL. Bare Gemini Files API resource identifiers
// without those URI prefixes fall back to MediaSourceFileID.
func classifyFileURISource(uri string) string {
	lower := strings.ToLower(strings.TrimSpace(uri))
	if strings.HasPrefix(lower, "http://") ||
		strings.HasPrefix(lower, "https://") ||
		strings.HasPrefix(lower, "gs://") ||
		strings.HasPrefix(lower, "data:") {
		return ir.MediaSourceURL
	}
	return ir.MediaSourceFileID
}

// classifyMimeModality selects MediaImage, MediaAudio, MediaVideo, or
// MediaDocument from mime when non-empty. Omitted mime strings inspect known
// file extensions on uri and default to MediaDocument when unrecognized.
func classifyMimeModality(mime, uri string) ir.MediaType {
	lower := strings.ToLower(strings.TrimSpace(mime))
	switch {
	case strings.HasPrefix(lower, "image/"):
		return ir.MediaImage
	case strings.HasPrefix(lower, "audio/"):
		return ir.MediaAudio
	case strings.HasPrefix(lower, "video/"):
		return ir.MediaVideo
	case lower != "":
		return ir.MediaDocument
	}
	lowerURI := strings.ToLower(strings.TrimSpace(uri))
	switch {
	case strings.HasSuffix(lowerURI, ".png"),
		strings.HasSuffix(lowerURI, ".jpg"),
		strings.HasSuffix(lowerURI, ".jpeg"),
		strings.HasSuffix(lowerURI, ".gif"),
		strings.HasSuffix(lowerURI, ".webp"):
		return ir.MediaImage
	case strings.HasSuffix(lowerURI, ".mp3"),
		strings.HasSuffix(lowerURI, ".wav"),
		strings.HasSuffix(lowerURI, ".ogg"):
		return ir.MediaAudio
	case strings.HasSuffix(lowerURI, ".mp4"),
		strings.HasSuffix(lowerURI, ".mov"),
		strings.HasSuffix(lowerURI, ".webm"):
		return ir.MediaVideo
	default:
		return ir.MediaDocument
	}
}

// decodeFunctionCallPart converts a Gemini functionCall wirePart into an IR
// PartToolCall and stores any wire thoughtSignature inside Call.Token.Data.
// Omitted wire IDs derive a deterministic gemcall_ CallID from modelStepOrd and
// callOrd, whereas blank names, thought=true, or non-object args return an error.
func decodeFunctionCallPart(wp wirePart, modelStepOrd, callOrd int) (ir.Part, error) {
	if wp.Thought {
		return ir.Part{}, errors.New("functionCall part cannot set thought=true")
	}
	fc := wp.FunctionCall
	if strings.TrimSpace(fc.Name) == "" {
		return ir.Part{}, errors.New("functionCall requires non-empty name")
	}
	argsStr, err := normalizeInboundCallArgs(fc.Args)
	if err != nil {
		return ir.Part{}, err
	}

	callID := fc.ID
	if callID == "" {
		callID = deriveNamelessCallID(modelStepOrd, callOrd, fc.Name, argsStr)
	}

	var tok *ir.ReplayToken
	if wp.ThoughtSignature != "" {
		tok = &ir.ReplayToken{Data: wp.ThoughtSignature}
	}

	unknown, err := mergeNestedPartUnknown(wp.Unknown, "", "functionCall", fc.Unknown)
	if err != nil {
		return ir.Part{}, err
	}

	return ir.Part{
		Kind: ir.PartToolCall,
		Call: &ir.ToolCall{
			CallID:    callID,
			Tool:      ir.ToolRef{Kind: ir.ToolFunction, Name: fc.Name},
			Arguments: argsStr,
			Token:     tok,
		},
		Extra: toExtra(unknown),
	}, nil
}

// normalizeInboundCallArgs validates rawArgs on an incoming request functionCall
// and returns its canonicalized JSON object string. Omitted or null rawArgs
// default to "{}", whereas arrays, scalars, or duplicate keys return an error.
func normalizeInboundCallArgs(rawArgs jsontext.Value) (string, error) {
	trimmed := bytes.TrimSpace(rawArgs)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return "{}", nil
	}
	if !isValidSingleJSONObject(trimmed) {
		return "", errors.New("functionCall.args must be a JSON object")
	}
	return string(compactRawJSON(trimmed)), nil
}

// deriveNamelessCallID computes a deterministic gemcall_ identifier from the
// 1-based model step ordinal, 0-based call ordinal, function name, and
// key-sorted canonical JSON arguments. Canonicalizing object member order keeps
// derived IDs invariant to wire map serialization order while preserving Law Q2.
func deriveNamelessCallID(stepOrd, callOrd int, name, canonicalArgs string) string {
	normArgs := canonicalArgs
	var obj map[string]jsontext.Value
	if unmarshalJSONObject([]byte(canonicalArgs), &obj) == nil {
		if det, err := marshalDeterministic(obj); err == nil {
			normArgs = string(det)
		}
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "call:%d:%d:%s:%s", stepOrd, callOrd, name, normArgs))
	return namelessCallIDPrefix + hex.EncodeToString(sum[:6])
}

// deriveOrphanResultCallID computes a deterministic gemcall_ identifier for a
// nameless functionResponse part that matched no unclaimed preceding model call.
// Hashing turnOrd, resOrd, name, and canonicalResp keeps orphan IDs distinct
// from paired call hashes and stable across repeated decodes.
func deriveOrphanResultCallID(turnOrd, resOrd int, name, canonicalResp string) string {
	sum := sha256.Sum256(fmt.Appendf(nil, "resp:%d:%d:%s:%s", turnOrd, resOrd, name, canonicalResp))
	return namelessCallIDPrefix + hex.EncodeToString(sum[:6])
}

// decodeFunctionResponsePart converts a Gemini functionResponse wirePart into an
// IR PartToolResult while preserving outer and nested vendor extensions in Extra.
// Setting thought=true, leaving functionResponse.name blank, or supplying a
// non-object response payload returns an error.
//
// When functionResponse.id is omitted, decodeFunctionResponsePart claims the
// earliest unclaimed entry in pendingCalls with a matching function name so
// parallel nameless calls to the same tool pair in invocation order. Unmatched
// nameless responses fall back to deriveOrphanResultCallID and retain a direct
// Result.Tool reference, while unwrapFunctionResponseObject extracts plain-text
// and error wrappers.
func decodeFunctionResponsePart(
	wp wirePart,
	turnOrd int,
	resOrd int,
	pendingCalls *[]pendingModelCall,
) (ir.Part, error) {
	if wp.Thought {
		return ir.Part{}, errors.New("functionResponse part cannot set thought=true")
	}
	fr := wp.FunctionResponse
	if strings.TrimSpace(fr.Name) == "" {
		return ir.Part{}, errors.New("functionResponse requires non-empty name")
	}
	respTrim := bytes.TrimSpace(fr.Response)
	if !isValidSingleJSONObject(respTrim) {
		return ir.Part{}, errors.New("functionResponse.response must be a JSON object")
	}

	compactedResp := string(compactRawJSON(respTrim))
	callID := fr.ID
	matchedPending := false
	if callID == "" && pendingCalls != nil {
		for i := range *pendingCalls {
			pc := &(*pendingCalls)[i]
			if !pc.claimed && pc.name == fr.Name {
				pc.claimed = true
				callID = pc.callID
				matchedPending = true
				break
			}
		}
	}
	if callID == "" {
		callID = deriveOrphanResultCallID(turnOrd, resOrd, fr.Name, compactedResp)
	}

	contentParts, isErr := unwrapFunctionResponseObject(respTrim, compactedResp)

	unknown, err := mergeNestedPartUnknown(wp.Unknown, wp.ThoughtSignature, "functionResponse", fr.Unknown)
	if err != nil {
		return ir.Part{}, err
	}

	var fallbackTool ir.ToolRef
	// Leave Result.Tool empty only for nameless gemcall_ pairs (whose re-encoded
	// functionResponse omits wire "id"), while explicit-ID and orphan responses
	// populate Result.Tool directly so Law Q2 round-trips reach a fixed point.
	if !matchedPending || !strings.HasPrefix(callID, namelessCallIDPrefix) {
		fallbackTool = ir.ToolRef{Kind: ir.ToolFunction, Name: fr.Name}
	}

	return ir.Part{
		Kind: ir.PartToolResult,
		Result: &ir.ToolResult{
			CallID:  callID,
			Tool:    fallbackTool,
			Content: contentParts,
			IsError: isErr,
		},
		Extra: toExtra(unknown),
	}, nil
}

// unwrapFunctionResponseObject extracts ToolResult.Content parts and IsError
// status from a validated functionResponse.response JSON object. Single-key
// {"error":"<string>"} (or {"error":"<string>","is_error":true}) envelopes return
// IsError=true text and {"content":"<string>"} or {"result":"<string>"} wrappers
// return IsError=false text, whereas structured multi-key objects remain intact
// as compacted JSON text.
func unwrapFunctionResponseObject(trimmed []byte, compacted string) ([]ir.Part, bool) {
	var rawMap map[string]jsontext.Value
	if unmarshalJSONObject(trimmed, &rawMap) == nil {
		if len(rawMap) == 1 {
			if rawErr, ok := rawMap["error"]; ok {
				if errText, isStr := tryDecodeJSONString(rawErr); isStr {
					return singleTextSlice(errText), true
				}
			}
			for _, wrapKey := range []string{"content", "result"} {
				if rawVal, ok := rawMap[wrapKey]; ok {
					if valText, isStr := tryDecodeJSONString(rawVal); isStr {
						return singleTextSlice(valText), false
					}
				}
			}
		} else if len(rawMap) == 2 {
			rawErr, hasErr := rawMap["error"]
			rawFlag, hasFlag := rawMap["is_error"]
			if hasErr && hasFlag && bytes.Equal(bytes.TrimSpace(rawFlag), []byte("true")) {
				if errText, isStr := tryDecodeJSONString(rawErr); isStr {
					return singleTextSlice(errText), true
				}
			}
		}
	}
	return []ir.Part{{Kind: ir.PartText, Text: compacted}}, false
}

// tryDecodeJSONString unmarshals raw as a JSON string literal and reports
// whether decoding succeeded. Empty slices, non-string JSON tokens, or invalid
// string escapes return ("", false) without raising an error.
func tryDecodeJSONString(raw jsontext.Value) (string, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '"' {
		return "", false
	}
	var s string
	if unmarshalJSONValue(trimmed, &s) != nil {
		return "", false
	}
	return s, true
}

// singleTextSlice builds a non-nil ToolResult.Content slice from unwrapped text s.
// Empty strings return an allocated zero-length slice rather than a blank PartText
// so ir.Validate and re-encoding preserve empty tool outputs cleanly.
func singleTextSlice(s string) []ir.Part {
	if s == "" {
		return []ir.Part{}
	}
	return []ir.Part{{Kind: ir.PartText, Text: s}}
}

// mergeNestedPartUnknown clones partUnknown and inserts optional non-call
// thoughtSig strings plus serialized branchUnknown members under branchKey. When
// all inputs are empty, it returns (nil, nil) without allocating an Extra map.
func mergeNestedPartUnknown(
	partUnknown map[string]jsontext.Value,
	thoughtSig string,
	branchKey string,
	branchUnknown map[string]jsontext.Value,
) (map[string]jsontext.Value, error) {
	merged := cloneValueMap(partUnknown)
	if thoughtSig != "" {
		sigBytes, err := marshalDeterministic(thoughtSig)
		if err != nil {
			return nil, err
		}
		merged = insertRawMember(merged, "thoughtSignature", jsontext.Value(sigBytes))
	}
	if len(branchUnknown) > 0 {
		nestedBytes, err := marshalUnknownMap(branchUnknown)
		if err != nil {
			return nil, err
		}
		merged = insertRawMember(merged, branchKey, nestedBytes)
	}
	return merged, nil
}

// decodeOpaquePart wraps an unmodeled non-empty Gemini Part union object (such
// as executableCode or codeExecutionResult) into a PartOpaque item. Empty `{}`
// or whitespace-only branch keys return an error so OpaqueItem.Type is valid.
func decodeOpaquePart(trimmed []byte, unknown map[string]jsontext.Value) (ir.Part, bool, error) {
	if len(unknown) == 0 {
		return ir.Part{}, false, errors.New("empty Gemini part object has no union branch")
	}
	var keys []string
	for k := range unknown {
		if strings.TrimSpace(k) != "" {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return ir.Part{}, false, errors.New("opaque Gemini part requires a non-blank branch key")
	}
	slices.Sort(keys)
	typ := keys[0]
	for _, preferred := range []string{"executableCode", "codeExecutionResult", "videoMetadata"} {
		if _, ok := unknown[preferred]; ok {
			typ = preferred
			break
		}
	}
	return ir.Part{
		Kind: ir.PartOpaque,
		Opaque: &ir.OpaqueItem{
			Origin: protocol.ProtocolGeminiGenerateContent,
			Type:   typ,
			Raw:    compactRawJSON(trimmed),
		},
	}, false, nil
}

// decodeGeminiTools parses the top-level Gemini tools array into ordered IR
// function and hosted Tool declarations. Empty tool slices return (nil, nil),
// whereas empty tool objects, non-object built-in configs, or blank hosted keys
// return an error.
func decodeGeminiTools(rawTools []jsontext.Value) ([]ir.Tool, error) {
	if len(rawTools) == 0 {
		return nil, nil
	}
	var out []ir.Tool
	for tIdx, rawEntry := range rawTools {
		var entry wireToolEntry
		if err := unmarshalJSONObject(rawEntry, &entry); err != nil {
			return nil, fmt.Errorf("tools[%d]: %w", tIdx, err)
		}
		if err := normalizeToolEntrySnakeAliases(&entry); err != nil {
			return nil, fmt.Errorf("tools[%d]: %w", tIdx, err)
		}

		sawMember := false
		if entry.FunctionDeclarations != nil {
			sawMember = true
			for dIdx, rawDecl := range *entry.FunctionDeclarations {
				fnTool, err := decodeFunctionDeclaration(rawDecl)
				if err != nil {
					return nil, fmt.Errorf("tools[%d].functionDeclarations[%d]: %w", tIdx, dIdx, err)
				}
				out = append(out, fnTool)
			}
		}

		for _, builtIn := range []struct {
			key string         // canonical or snake_case wire tool member name
			val jsontext.Value // raw configuration JSON value
		}{
			{"googleSearch", entry.GoogleSearch},
			{"google_search", entry.GoogleSearchSnake},
			{"codeExecution", entry.CodeExecution},
			{"urlContext", entry.URLContext},
		} {
			valTrim := bytes.TrimSpace(builtIn.val)
			if len(valTrim) == 0 || bytes.Equal(valTrim, []byte("null")) {
				continue
			}
			if !isValidSingleJSONObject(valTrim) {
				return nil, fmt.Errorf("tools[%d].%s: must be a JSON object", tIdx, builtIn.key)
			}
			sawMember = true
			hostedRaw, err := marshalDeterministic(map[string]jsontext.Value{
				builtIn.key: compactRawJSON(valTrim),
			})
			if err != nil {
				return nil, err
			}
			out = append(out, ir.Tool{
				Kind: ir.ToolHosted,
				Name: builtIn.key,
				Hosted: &ir.OpaqueItem{
					Origin: protocol.ProtocolGeminiGenerateContent,
					Type:   builtIn.key,
					Raw:    jsontext.Value(hostedRaw),
				},
			})
		}

		if len(entry.Unknown) > 0 {
			sawMember = true
			keys := make([]string, 0, len(entry.Unknown))
			for k := range entry.Unknown {
				if strings.TrimSpace(k) == "" {
					return nil, fmt.Errorf("tools[%d]: hosted tool key must be non-blank", tIdx)
				}
				keys = append(keys, k)
			}
			slices.Sort(keys)
			for _, k := range keys {
				singleRaw, err := marshalDeterministic(map[string]jsontext.Value{
					k: compactRawJSON(entry.Unknown[k]),
				})
				if err != nil {
					return nil, err
				}
				out = append(out, ir.Tool{
					Kind: ir.ToolHosted,
					Name: k,
					Hosted: &ir.OpaqueItem{
						Origin: protocol.ProtocolGeminiGenerateContent,
						Type:   k,
						Raw:    jsontext.Value(singleRaw),
					},
				})
			}
		}

		if !sawMember {
			return nil, fmt.Errorf("tools[%d]: empty tool declaration object", tIdx)
		}
	}
	return out, nil
}

// decodeFunctionDeclaration parses one Gemini FunctionDeclaration into an
// ir.Tool while preserving unmodeled fields inside Tool.Extra. Declarations
// must carry a non-empty name and at most one JSON-object schema across
// parameters and parametersJsonSchema, returning an error on violations.
func decodeFunctionDeclaration(raw jsontext.Value) (ir.Tool, error) {
	var decl wireFunctionDeclaration
	if err := unmarshalJSONObject(raw, &decl); err != nil {
		return ir.Tool{}, err
	}
	if err := normalizeFunctionDeclSnakeAliases(&decl); err != nil {
		return ir.Tool{}, err
	}
	if strings.TrimSpace(decl.Name) == "" {
		return ir.Tool{}, errors.New("functionDeclaration requires non-empty name")
	}

	paramsTrim := bytes.TrimSpace(decl.Parameters)
	jsonSchemaTrim := bytes.TrimSpace(decl.ParametersJSONSchema)
	hasParams := len(paramsTrim) > 0 && !bytes.Equal(paramsTrim, []byte("null"))
	hasJSONSchema := len(jsonSchemaTrim) > 0 && !bytes.Equal(jsonSchemaTrim, []byte("null"))
	if hasParams && hasJSONSchema {
		return ir.Tool{}, errors.New("functionDeclaration cannot set both parameters and parametersJsonSchema")
	}

	var schema jsontext.Value
	unknown := cloneValueMap(decl.Unknown)
	if hasParams {
		if !isValidSingleJSONObject(paramsTrim) {
			return ir.Tool{}, errors.New("functionDeclaration.parameters must be a JSON object")
		}
		schema = compactRawJSON(paramsTrim)
	} else if hasJSONSchema {
		if !isValidSingleJSONObject(jsonSchemaTrim) {
			return ir.Tool{}, errors.New("functionDeclaration.parametersJsonSchema must be a JSON object")
		}
		schema = compactRawJSON(jsonSchemaTrim)
	}

	return ir.Tool{
		Kind:        ir.ToolFunction,
		Name:        decl.Name,
		Description: decl.Description,
		InputSchema: schema,
		Extra:       toExtra(unknown),
	}, nil
}

// hasMixedDecodedTools reports whether tools contains both callable function
// declarations and built-in googleSearch or codeExecution declarations.
func hasMixedDecodedTools(tools []ir.Tool) bool {
	hasFunc := false
	hasBuiltIn := false
	for _, t := range tools {
		if t.Kind == ir.ToolFunction {
			hasFunc = true
		} else if t.Kind == ir.ToolHosted && t.Hosted != nil {
			switch t.Hosted.Type {
			case "googleSearch", "google_search", "codeExecution":
				hasBuiltIn = true
			}
		}
	}
	return hasFunc && hasBuiltIn
}

// decodeToolConfigField parses the top-level Gemini toolConfig JSON value into
// an optional ir.ToolChoice and Extra bytes for topUnknown["toolConfig"].
// Omitted or null raw values return (nil, nil, nil), whereas non-object JSON,
// blank allowedFunctionNames, or unsupported modes return an error.
//
// Mode "VALIDATED" maps to ToolChoiceAuto while recording `"mode":"VALIDATED"`
// in Extra for same-protocol round trips, and mode "ANY" selects ToolChoiceTool
// when allowedFunctionNames names a single function or ToolChoiceRequired
// otherwise. An explicit includeServerSideToolInvocations=true is omitted from
// Extra when hasMixedTools already implies it, and empty `{}` objects return
// `jsontext.Value("{}")` so empty wrappers stay distinct from absent fields.
func decodeToolConfigField(raw jsontext.Value, hasMixedTools bool) (*ir.ToolChoice, jsontext.Value, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil, nil
	}
	var tc wireToolConfig
	if err := unmarshalJSONObject(trimmed, &tc); err != nil {
		return nil, nil, fmt.Errorf("decode toolConfig: %w", err)
	}
	if err := normalizeToolConfigSnakeAliases(&tc); err != nil {
		return nil, nil, fmt.Errorf("decode toolConfig: %w", err)
	}

	tcUnknown := cloneValueMap(tc.Unknown)
	derivedServerSideTrue := hasMixedTools && tc.IncludeServerSideToolInvocations != nil && *tc.IncludeServerSideToolInvocations
	if tc.IncludeServerSideToolInvocations != nil && !derivedServerSideTrue {
		flagBytes, err := marshalDeterministic(*tc.IncludeServerSideToolInvocations)
		if err != nil {
			return nil, nil, err
		}
		tcUnknown = insertRawMember(tcUnknown, "includeServerSideToolInvocations", jsontext.Value(flagBytes))
	}

	var choice *ir.ToolChoice
	fccTrim := bytes.TrimSpace(tc.FunctionCallingConfig)
	if len(fccTrim) > 0 && !bytes.Equal(fccTrim, []byte("null")) {
		var fcc wireFunctionCallingConfig
		if err := unmarshalJSONObject(fccTrim, &fcc); err != nil {
			return nil, nil, fmt.Errorf("decode toolConfig.functionCallingConfig: %w", err)
		}
		if err := normalizeFunctionCallingConfigSnakeAliases(&fcc); err != nil {
			return nil, nil, fmt.Errorf("decode toolConfig.functionCallingConfig: %w", err)
		}
		fccUnknown := cloneValueMap(fcc.Unknown)

		allowed := make([]ir.ToolRef, 0, len(fcc.AllowedFunctionNames))
		for _, fn := range fcc.AllowedFunctionNames {
			if strings.TrimSpace(fn) == "" {
				return nil, nil, errors.New("allowedFunctionNames entries must be non-empty")
			}
			allowed = append(allowed, ir.ToolRef{Kind: ir.ToolFunction, Name: fn})
		}

		mode := strings.ToUpper(strings.TrimSpace(fcc.Mode))
		switch mode {
		case "":
			if len(allowed) > 0 {
				choice = &ir.ToolChoice{
					Mode:         ir.ToolChoiceAuto,
					AllowedTools: allowed,
				}
			} else if len(fccUnknown) == 0 {
				fccUnknown = insertRawMember(fccUnknown, "__empty", jsontext.Value("true"))
			}
		case "AUTO", "VALIDATED":
			if mode == "VALIDATED" {
				fccUnknown = insertRawMember(fccUnknown, "mode", jsontext.Value(`"VALIDATED"`))
			}
			choice = &ir.ToolChoice{
				Mode:         ir.ToolChoiceAuto,
				AllowedTools: allowed,
			}
		case "NONE":
			choice = &ir.ToolChoice{
				Mode:         ir.ToolChoiceNone,
				AllowedTools: allowed,
			}
		case "ANY":
			if len(allowed) == 1 {
				choice = &ir.ToolChoice{
					Mode: ir.ToolChoiceTool,
					Tool: allowed[0],
				}
			} else {
				choice = &ir.ToolChoice{
					Mode:         ir.ToolChoiceRequired,
					AllowedTools: allowed,
				}
			}
		default:
			return nil, nil, fmt.Errorf("unsupported functionCallingConfig.mode %q", fcc.Mode)
		}

		if _, hasEmpty := fccUnknown["__empty"]; hasEmpty {
			delete(fccUnknown, "__empty")
			if len(fccUnknown) == 0 {
				tcUnknown = insertRawMember(tcUnknown, "functionCallingConfig", jsontext.Value("{}"))
			}
		}
		if len(fccUnknown) > 0 {
			fccExtra, err := marshalUnknownMap(fccUnknown)
			if err != nil {
				return nil, nil, err
			}
			tcUnknown = insertRawMember(tcUnknown, "functionCallingConfig", fccExtra)
		}
	}

	if len(tcUnknown) > 0 {
		extraRaw, err := marshalUnknownMap(tcUnknown)
		if err != nil {
			return nil, nil, err
		}
		return choice, extraRaw, nil
	}
	if choice == nil && !derivedServerSideTrue {
		return nil, jsontext.Value("{}"), nil
	}
	return choice, nil, nil
}

// decodeGenerationConfigField parses generationConfig into Sampling,
// MaxOutputTokens, Stop, Reasoning, OutputFormat, and preserved Extra bytes.
// Omitted or null values return a zero decodedGenConfig, empty `{}` wrappers
// record `res.extra = "{}"`, and non-positive maxOutputTokens/candidateCount or
// negative topK values return an error.
func decodeGenerationConfigField(raw jsontext.Value, imageOnly bool) (decodedGenConfig, error) {
	var res decodedGenConfig
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		if imageOnly {
			res.image = &ir.ImageOptions{Operation: "generate", N: 1}
		}
		return res, nil
	}
	var gc wireGenerationConfig
	if err := unmarshalJSONObject(trimmed, &gc); err != nil {
		return res, fmt.Errorf("decode generationConfig: %w", err)
	}
	if err := normalizeGenerationConfigSnakeAliases(&gc); err != nil {
		return res, fmt.Errorf("decode generationConfig: %w", err)
	}

	if gc.MaxOutputTokens != nil {
		if *gc.MaxOutputTokens <= 0 {
			return res, fmt.Errorf("generationConfig.maxOutputTokens must be positive, got %d", *gc.MaxOutputTokens)
		}
		v := *gc.MaxOutputTokens
		res.maxOutputTokens = &v
	}
	if gc.TopK != nil && *gc.TopK < 0 {
		return res, fmt.Errorf("generationConfig.topK must be nonnegative, got %d", *gc.TopK)
	}
	if gc.CandidateCount != nil && *gc.CandidateCount <= 0 {
		return res, fmt.Errorf("generationConfig.candidateCount must be positive, got %d", *gc.CandidateCount)
	}

	res.sampling = ir.Sampling{
		Temperature:      cloneFloat64Ptr(gc.Temperature),
		TopP:             cloneFloat64Ptr(gc.TopP),
		TopK:             cloneInt64Ptr(gc.TopK),
		Seed:             cloneInt64Ptr(gc.Seed),
		FrequencyPenalty: cloneFloat64Ptr(gc.FrequencyPenalty),
		PresencePenalty:  cloneFloat64Ptr(gc.PresencePenalty),
		CandidateCount:   cloneInt64Ptr(gc.CandidateCount),
	}
	if len(gc.StopSequences) > 0 {
		res.stop = slices.Clone(gc.StopSequences)
	}

	gcUnknown := cloneValueMap(gc.Unknown)
	explicit, infer := imageOutput(gc.ResponseModalities, gc.ImageConfig != nil)
	if explicit || infer && imageOnly {
		res.image = &ir.ImageOptions{Operation: "generate", N: 1, ResponseModalities: gc.ResponseModalities}
		if gc.CandidateCount != nil {
			res.image.N = int(*gc.CandidateCount)
		}
		if im := gc.ImageConfig; im != nil {
			res.image.Size = im.ImageSize
			res.image.AspectRatio = im.AspectRatio
			res.image.Background = strings.ToLower(im.Background)
			if len(im.Unknown) > 0 {
				extra, err := marshalUnknownMap(im.Unknown)
				if err != nil {
					return res, err
				}
				gcUnknown = insertRawMember(gcUnknown, "imageConfig", extra)
			}
		}
	} else if gc.ResponseModalities != nil {
		rawModalities, err := marshalDeterministic(gc.ResponseModalities)
		if err != nil {
			return res, err
		}
		gcUnknown = insertRawMember(gcUnknown, "responseModalities", rawModalities)
		if gc.ImageConfig != nil {
			rawImage, err := marshalDeterministic(gc.ImageConfig)
			if err != nil {
				return res, err
			}
			gcUnknown = insertRawMember(gcUnknown, "imageConfig", rawImage)
		}
	}

	outFmt, keepMimeInExtra, err := decodeGenerationOutputFormat(gc.ResponseMimeType, gc.ResponseSchema, gc.ResponseJSONSchema)
	if err != nil {
		return res, err
	}
	res.output = outFmt
	if keepMimeInExtra && gc.ResponseMimeType != "" {
		mimeBytes, err := marshalDeterministic(gc.ResponseMimeType)
		if err != nil {
			return res, err
		}
		gcUnknown = insertRawMember(gcUnknown, "responseMimeType", jsontext.Value(mimeBytes))
	}

	reasoning, thExtra, err := decodeThinkingConfigField(gc.ThinkingConfig)
	if err != nil {
		return res, err
	}
	res.reasoning = reasoning
	if len(thExtra) > 0 {
		gcUnknown = insertRawMember(gcUnknown, "thinkingConfig", thExtra)
	}

	if len(gcUnknown) > 0 {
		extraBytes, err := marshalUnknownMap(gcUnknown)
		if err != nil {
			return res, err
		}
		res.extra = extraBytes
		return res, nil
	}

	modeledSet := res.image != nil || res.maxOutputTokens != nil ||
		len(res.stop) > 0 ||
		res.reasoning != nil ||
		res.output != nil ||
		res.sampling != (ir.Sampling{})
	if !modeledSet {
		res.extra = jsontext.Value("{}")
	}
	return res, nil
}

// decodeGenerationOutputFormat maps responseMimeType, responseSchema, and
// responseJsonSchema onto ir.OutputFormat and reports whether mime must stay in
// Extra as an unmodeled custom MIME type. Setting both schema fields, pairing a
// schema with a non-JSON MIME type, or passing a non-object schema returns an error.
func decodeGenerationOutputFormat(
	mime string,
	respSchema jsontext.Value,
	respJSONSchema jsontext.Value,
) (*ir.OutputFormat, bool, error) {
	schemaTrim := bytes.TrimSpace(respSchema)
	jsonSchemaTrim := bytes.TrimSpace(respJSONSchema)
	hasSchema := len(schemaTrim) > 0 && !bytes.Equal(schemaTrim, []byte("null"))
	hasJSONSchema := len(jsonSchemaTrim) > 0 && !bytes.Equal(jsonSchemaTrim, []byte("null"))
	if hasSchema && hasJSONSchema {
		return nil, false, errors.New("generationConfig cannot set both responseSchema and responseJsonSchema")
	}

	trimmedMime := strings.TrimSpace(mime)
	if hasSchema || hasJSONSchema {
		if trimmedMime != "" && trimmedMime != "application/json" {
			return nil, false, fmt.Errorf("responseSchema requires responseMimeType \"application/json\", got %q", mime)
		}
		chosen := schemaTrim
		if hasJSONSchema {
			chosen = jsonSchemaTrim
		}
		if !isValidSingleJSONObject(chosen) {
			return nil, false, errors.New("generationConfig response schema must be a JSON object")
		}
		return &ir.OutputFormat{
			Kind:   "json_schema",
			Schema: compactRawJSON(chosen),
		}, false, nil
	}

	switch trimmedMime {
	case "":
		return nil, false, nil
	case "application/json":
		return &ir.OutputFormat{Kind: "json_object"}, false, nil
	case "text/plain":
		return &ir.OutputFormat{Kind: "text"}, false, nil
	default:
		return nil, true, nil
	}
}

// decodeThinkingConfigField parses generationConfig.thinkingConfig into an
// optional ir.ReasoningConfig and Extra bytes for unmodeled fields. Omitted or
// null values return (nil, nil, nil), whereas budgets below -1 or configs
// setting both thinkingBudget and thinkingLevel return an error.
//
// Budgets of 0, -1, and positive counts map onto "disabled", "adaptive", and
// "enabled" modes respectively, while includeThoughts=true populates
// Summary="auto" (and Mode="enabled" when unset). Explicit includeThoughts=false
// values and empty `{}` wrappers persist in extraBytes so same-protocol round
// trips remain byte-identical without activating cross-protocol thinking.
func decodeThinkingConfigField(raw jsontext.Value) (*ir.ReasoningConfig, jsontext.Value, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil, nil
	}
	var tc wireThinkingConfig
	if err := unmarshalJSONObject(trimmed, &tc); err != nil {
		return nil, nil, fmt.Errorf("decode generationConfig.thinkingConfig: %w", err)
	}
	if err := normalizeThinkingConfigSnakeAliases(&tc); err != nil {
		return nil, nil, fmt.Errorf("decode generationConfig.thinkingConfig: %w", err)
	}
	if tc.ThinkingBudget != nil && *tc.ThinkingBudget < -1 {
		return nil, nil, fmt.Errorf("thinkingConfig.thinkingBudget must be >= -1, got %d", *tc.ThinkingBudget)
	}
	if tc.ThinkingBudget != nil && strings.TrimSpace(tc.ThinkingLevel) != "" {
		return nil, nil, errors.New("thinkingConfig cannot set both thinkingBudget and thinkingLevel")
	}

	thUnknown := cloneValueMap(tc.Unknown)
	rc := &ir.ReasoningConfig{}
	hasRC := false

	if tc.ThinkingBudget != nil {
		b := *tc.ThinkingBudget
		rc.BudgetTokens = &b
		hasRC = true
		switch b {
		case 0:
			rc.Mode = "disabled"
		case -1:
			rc.Mode = "adaptive"
		default:
			rc.Mode = "enabled"
		}
	}

	if strings.TrimSpace(tc.ThinkingLevel) != "" {
		effort := strings.ToLower(strings.TrimSpace(tc.ThinkingLevel))
		rc.Mode = "enabled"
		rc.Effort = effort
		hasRC = true
	}

	if tc.IncludeThoughts != nil {
		if *tc.IncludeThoughts {
			rc.Summary = "auto"
			if rc.Mode == "" {
				rc.Mode = "enabled"
			}
			hasRC = true
		} else {
			thUnknown = insertRawMember(thUnknown, "includeThoughts", jsontext.Value("false"))
		}
	}

	var extraBytes jsontext.Value
	if len(thUnknown) > 0 {
		var err error
		extraBytes, err = marshalUnknownMap(thUnknown)
		if err != nil {
			return nil, nil, err
		}
	} else if !hasRC {
		extraBytes = jsontext.Value("{}")
	}

	if !hasRC {
		return nil, extraBytes, nil
	}
	return rc, extraBytes, nil
}

// cloneFloat64Ptr returns a fresh heap copy of p or nil when p is nil.
func cloneFloat64Ptr(p *float64) *float64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// cloneInt64Ptr returns a fresh heap copy of p or nil when p is nil.
func cloneInt64Ptr(p *int64) *int64 {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// reserveExplicitFunctionResponseIDs pre-marks pending model calls matched by
// explicit functionResponse.id fields in rawParts in place. Reserving explicit
// IDs first prevents earlier nameless functionResponse parts in the same user
// turn from claiming call IDs owned by later explicit responses.
func reserveExplicitFunctionResponseIDs(rawParts []jsontext.Value, pending []pendingModelCall) {
	for _, rawPart := range rawParts {
		var wp wirePart
		// Defer malformed JSON or conflicting alias errors to the main sequential
		// decodeContentPart loop so failures report their exact contents[i].parts[j] index.
		if unmarshalJSONObject(bytes.TrimSpace(rawPart), &wp) != nil {
			continue
		}
		if normalizePartSnakeAliases(&wp) != nil || wp.FunctionResponse == nil || wp.FunctionResponse.ID == "" {
			continue
		}
		for i := range pending {
			if !pending[i].claimed && pending[i].callID == wp.FunctionResponse.ID {
				pending[i].claimed = true
				break
			}
		}
	}
}

// consumeRawSnakeAlias extracts a Protobuf JSON snake_case raw member from
// unknown into dst when present and deletes snakeKey so canonical camelCase
// re-encoding does not retain duplicate Extra members. Setting both camelCase
// and snake_case spellings in the same object returns a conflict error.
func consumeRawSnakeAlias(
	unknown map[string]jsontext.Value,
	snakeKey string,
	camelName string,
	dst *jsontext.Value,
) error {
	if len(unknown) == 0 {
		return nil
	}
	rawVal, ok := unknown[snakeKey]
	if !ok {
		return nil
	}
	if len(*dst) > 0 {
		return fmt.Errorf("conflicting %s and %s fields", camelName, snakeKey)
	}
	delete(unknown, snakeKey)
	*dst = rawVal
	return nil
}

// consumeTypedSnakeAlias decodes a Protobuf JSON snake_case member from unknown
// into dst when present and removes snakeKey from unknown. Null JSON values
// clear snakeKey while leaving dst at its zero value, whereas conflicting
// camelCase and snake_case members or type mismatches return an error.
func consumeTypedSnakeAlias[T any](
	unknown map[string]jsontext.Value,
	snakeKey string,
	camelName string,
	hasCamel bool,
	dst *T,
) error {
	if len(unknown) == 0 {
		return nil
	}
	rawVal, ok := unknown[snakeKey]
	if !ok {
		return nil
	}
	if hasCamel {
		return fmt.Errorf("conflicting %s and %s fields", camelName, snakeKey)
	}
	delete(unknown, snakeKey)
	trimmed := bytes.TrimSpace(rawVal)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	if err := unmarshalJSONValue(trimmed, dst); err != nil {
		return fmt.Errorf("%s: %w", snakeKey, err)
	}
	return nil
}

// normalizeInboundRequestSnakeAliases promotes top-level Protobuf JSON
// snake_case fields (system_instruction, tool_config, generation_config) from
// raw.Unknown onto raw in place. Setting both camelCase and snake_case spellings
// for the same field returns a conflict error.
func normalizeInboundRequestSnakeAliases(raw *wireInboundRequest) error {
	if len(raw.Unknown) == 0 {
		return nil
	}
	if err := consumeRawSnakeAlias(raw.Unknown, "system_instruction", "systemInstruction", &raw.SystemInstruction); err != nil {
		return err
	}
	if err := consumeRawSnakeAlias(raw.Unknown, "tool_config", "toolConfig", &raw.ToolConfig); err != nil {
		return err
	}
	return consumeRawSnakeAlias(raw.Unknown, "generation_config", "generationConfig", &raw.GenerationConfig)
}

// normalizePartSnakeAliases promotes part-level and nested media Protobuf JSON
// snake_case fields (thought_signature, inline_data, file_data, function_call,
// function_response, mime_type, file_uri) onto wp in place. Dual-case conflicts
// or invalid snake_case value types return an error before union-branch checks run.
func normalizePartSnakeAliases(wp *wirePart) error {
	if len(wp.Unknown) > 0 {
		if err := consumeTypedSnakeAlias(wp.Unknown, "thought_signature", "thoughtSignature", wp.ThoughtSignature != "", &wp.ThoughtSignature); err != nil {
			return err
		}
		if err := consumeTypedSnakeAlias(wp.Unknown, "inline_data", "inlineData", wp.InlineData != nil, &wp.InlineData); err != nil {
			return err
		}
		if err := consumeTypedSnakeAlias(wp.Unknown, "file_data", "fileData", wp.FileData != nil, &wp.FileData); err != nil {
			return err
		}
		if err := consumeTypedSnakeAlias(wp.Unknown, "function_call", "functionCall", wp.FunctionCall != nil, &wp.FunctionCall); err != nil {
			return err
		}
		if err := consumeTypedSnakeAlias(wp.Unknown, "function_response", "functionResponse", wp.FunctionResponse != nil, &wp.FunctionResponse); err != nil {
			return err
		}
	}
	if wp.InlineData != nil && len(wp.InlineData.Unknown) > 0 {
		if err := consumeTypedSnakeAlias(wp.InlineData.Unknown, "mime_type", "mimeType", wp.InlineData.MimeType != "", &wp.InlineData.MimeType); err != nil {
			return fmt.Errorf("inlineData.%w", err)
		}
	}
	if wp.FileData != nil && len(wp.FileData.Unknown) > 0 {
		if err := consumeTypedSnakeAlias(wp.FileData.Unknown, "mime_type", "mimeType", wp.FileData.MimeType != "", &wp.FileData.MimeType); err != nil {
			return fmt.Errorf("fileData.%w", err)
		}
		if err := consumeTypedSnakeAlias(wp.FileData.Unknown, "file_uri", "fileUri", wp.FileData.FileURI != "", &wp.FileData.FileURI); err != nil {
			return fmt.Errorf("fileData.%w", err)
		}
	}
	return nil
}

// normalizeToolEntrySnakeAliases promotes snake_case tool entry fields
// (function_declarations, code_execution, url_context) from entry.Unknown onto
// entry in place. Mixed googleSearch/google_search or camelCase/snake_case
// duplicates return a conflict error.
func normalizeToolEntrySnakeAliases(entry *wireToolEntry) error {
	if len(entry.GoogleSearch) > 0 && len(entry.GoogleSearchSnake) > 0 {
		return errors.New("conflicting googleSearch and google_search fields")
	}
	if len(entry.Unknown) == 0 {
		return nil
	}
	if err := consumeTypedSnakeAlias(entry.Unknown, "function_declarations", "functionDeclarations", entry.FunctionDeclarations != nil, &entry.FunctionDeclarations); err != nil {
		return err
	}
	if err := consumeRawSnakeAlias(entry.Unknown, "code_execution", "codeExecution", &entry.CodeExecution); err != nil {
		return err
	}
	return consumeRawSnakeAlias(entry.Unknown, "url_context", "urlContext", &entry.URLContext)
}

// normalizeFunctionDeclSnakeAliases promotes parameters_json_schema from
// decl.Unknown onto decl.ParametersJSONSchema in place and deletes the
// snake_case key from decl.Unknown. Providing both parametersJsonSchema and
// parameters_json_schema in the same function declaration returns a conflict error.
func normalizeFunctionDeclSnakeAliases(decl *wireFunctionDeclaration) error {
	return consumeRawSnakeAlias(decl.Unknown, "parameters_json_schema", "parametersJsonSchema", &decl.ParametersJSONSchema)
}

// normalizeToolConfigSnakeAliases promotes function_calling_config and
// include_server_side_tool_invocations from tc.Unknown onto tc in place while
// removing consumed keys. Conflicting camelCase and snake_case members or
// non-boolean flag values return a descriptive validation error.
func normalizeToolConfigSnakeAliases(tc *wireToolConfig) error {
	if len(tc.Unknown) == 0 {
		return nil
	}
	if err := consumeRawSnakeAlias(tc.Unknown, "function_calling_config", "functionCallingConfig", &tc.FunctionCallingConfig); err != nil {
		return err
	}
	return consumeTypedSnakeAlias(
		tc.Unknown,
		"include_server_side_tool_invocations",
		"includeServerSideToolInvocations",
		tc.IncludeServerSideToolInvocations != nil,
		&tc.IncludeServerSideToolInvocations,
	)
}

// normalizeFunctionCallingConfigSnakeAliases promotes allowed_function_names
// from fcc.Unknown onto fcc.AllowedFunctionNames in place and removes the
// consumed alias key. Dual-case camelCase and snake_case conflicts or non-array
// JSON values return a validation error.
func normalizeFunctionCallingConfigSnakeAliases(fcc *wireFunctionCallingConfig) error {
	return consumeTypedSnakeAlias(fcc.Unknown, "allowed_function_names", "allowedFunctionNames", fcc.AllowedFunctionNames != nil, &fcc.AllowedFunctionNames)
}

// normalizeGenerationConfigSnakeAliases promotes Protobuf JSON snake_case
// generationConfig fields (sampling, output limits, structured output schemas,
// and thinking_config) from gc.Unknown onto gc in place. Conflicting camelCase
// and snake_case spellings or invalid scalar types return an error.
func normalizeGenerationConfigSnakeAliases(gc *wireGenerationConfig) error {
	if err := consumeTypedSnakeAlias(gc.Unknown, "image_config", "imageConfig", gc.ImageConfig != nil, &gc.ImageConfig); err != nil {
		return err
	}
	if err := consumeTypedSnakeAlias(gc.Unknown, "response_modalities", "responseModalities", gc.ResponseModalities != nil, &gc.ResponseModalities); err != nil {
		return err
	}
	if im := gc.ImageConfig; im != nil {
		if err := consumeTypedSnakeAlias(im.Unknown, "image_size", "imageSize", im.ImageSize != "", &im.ImageSize); err != nil {
			return err
		}
		if err := consumeTypedSnakeAlias(im.Unknown, "aspect_ratio", "aspectRatio", im.AspectRatio != "", &im.AspectRatio); err != nil {
			return err
		}
	}
	if len(gc.Unknown) == 0 {
		return nil
	}
	if err := consumeTypedSnakeAlias(gc.Unknown, "top_p", "topP", gc.TopP != nil, &gc.TopP); err != nil {
		return err
	}
	if err := consumeTypedSnakeAlias(gc.Unknown, "top_k", "topK", gc.TopK != nil, &gc.TopK); err != nil {
		return err
	}
	if err := consumeTypedSnakeAlias(gc.Unknown, "candidate_count", "candidateCount", gc.CandidateCount != nil, &gc.CandidateCount); err != nil {
		return err
	}
	if err := consumeTypedSnakeAlias(gc.Unknown, "max_output_tokens", "maxOutputTokens", gc.MaxOutputTokens != nil, &gc.MaxOutputTokens); err != nil {
		return err
	}
	if err := consumeTypedSnakeAlias(gc.Unknown, "stop_sequences", "stopSequences", gc.StopSequences != nil, &gc.StopSequences); err != nil {
		return err
	}
	if err := consumeTypedSnakeAlias(gc.Unknown, "presence_penalty", "presencePenalty", gc.PresencePenalty != nil, &gc.PresencePenalty); err != nil {
		return err
	}
	if err := consumeTypedSnakeAlias(gc.Unknown, "frequency_penalty", "frequencyPenalty", gc.FrequencyPenalty != nil, &gc.FrequencyPenalty); err != nil {
		return err
	}
	if err := consumeTypedSnakeAlias(gc.Unknown, "response_mime_type", "responseMimeType", gc.ResponseMimeType != "", &gc.ResponseMimeType); err != nil {
		return err
	}
	if err := consumeRawSnakeAlias(gc.Unknown, "response_schema", "responseSchema", &gc.ResponseSchema); err != nil {
		return err
	}
	if err := consumeRawSnakeAlias(gc.Unknown, "response_json_schema", "responseJsonSchema", &gc.ResponseJSONSchema); err != nil {
		return err
	}
	return consumeRawSnakeAlias(gc.Unknown, "thinking_config", "thinkingConfig", &gc.ThinkingConfig)
}

// normalizeThinkingConfigSnakeAliases promotes thinking_budget, thinking_level,
// and include_thoughts from tc.Unknown onto tc in place. Setting both camelCase
// and snake_case variants or supplying invalid types returns an error.
func normalizeThinkingConfigSnakeAliases(tc *wireThinkingConfig) error {
	if len(tc.Unknown) == 0 {
		return nil
	}
	if err := consumeTypedSnakeAlias(tc.Unknown, "thinking_budget", "thinkingBudget", tc.ThinkingBudget != nil, &tc.ThinkingBudget); err != nil {
		return err
	}
	if err := consumeTypedSnakeAlias(tc.Unknown, "thinking_level", "thinkingLevel", tc.ThinkingLevel != "", &tc.ThinkingLevel); err != nil {
		return err
	}
	return consumeTypedSnakeAlias(tc.Unknown, "include_thoughts", "includeThoughts", tc.IncludeThoughts != nil, &tc.IncludeThoughts)
}
