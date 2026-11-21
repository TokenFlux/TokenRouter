package convert

import (
	"bytes"
	"encoding/json/jsontext"
	"io"
	"slices"
	"strings"
	"sync"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
)

// exchange.go coordinates one client-to-upstream protocol conversion attempt,
// encapsulating request decoding, continuity carrier unpacking, client marker
// stripping, tool lowering, dialect normalization, target request encoding, and
// response/stream/buffer factory construction behind a narrow byte-oriented API.
//
// Retaining an untouched snapshot of the decoded client ir.Request alongside
// the mutated upstream working copy lets response and stream encoders echo
// original client tool declarations, response formatting, and include_usage
// flags accurately. UpstreamRequest runs the transformation pipeline once via
// sync.Once, caching deterministic upstream wire bytes and remapped
// original-coordinate ir.Loss records for subsequent inspection.

// Route pairs the client-facing wire protocol, upstream wire protocol, and
// target endpoint Dialect for one conversion attempt.
type Route struct {
	Client   protocol.ProtocolID // client ingress wire protocol
	Upstream protocol.ProtocolID // target upstream wire protocol
	Dialect  Dialect             // upstream endpoint capabilities and parameter rules
}

// Options configures client model echoing, deterministic runtime callbacks,
// stateful CallMemory bindings, and WebSocket inherited tool maps for NewExchange.
type Options struct {
	Route       Route      // client protocol, upstream protocol, and target dialect
	ClientModel string     // model name presented back to the client; empty uses request model
	Runtime     Runtime    // wall-clock and response-side ID callbacks
	Calls       CallMemory // optional stateful upstream call identity memory
	Tools       *ToolMap   // optional inherited tool map from an earlier WS turn
}

// RequestInfo exposes pre-stripping client request metadata inspected by
// gateway routing, billing, and telemetry before upstream dispatch.
type RequestInfo struct {
	Model        string // model name parsed from the client request
	Stream       bool   // whether the client requested streaming SSE delivery
	IncludeUsage bool   // whether Chat stream_options.include_usage was enabled
	Effort       string // raw client reasoning effort recorded before StripEffort
}

// Exchange owns the decoded client request, lowered ToolMap, cached upstream
// wire bytes, and response conversion state for a single upstream attempt.
type Exchange struct {
	route        Route         // resolved route with protocol-defaulted Dialect
	clientCodec  clientCodec   // registered client codec for response/stream encoding
	upCodec      upstreamCodec // registered upstream codec for request/response handling
	clientModel  string        // model name echoed to the client
	runtime      Runtime       // response-side clock and ID callbacks
	calls        CallMemory    // optional upstream tool-call binding memory
	inheritedMap *ToolMap      // cloned inherited ToolMap from Options.Tools
	origReq      *ir.Request   // immutable decoded client request for ClientView echoing
	info         RequestInfo   // pre-stripping client request metadata

	// reqOnce guards one-time execution of prepareUpstreamRequest; mu protects
	// appending response or buffer losses onto recordedLosses after request encoding.
	reqOnce        sync.Once  // ensures UpstreamRequest encodes at most once
	upstreamBytes  []byte     // cached deterministic upstream request JSON bytes
	upstreamErr    error      // cached error from upstream request preparation
	toolMap        *ToolMap   // lowered ToolMap produced during request preparation
	mu             sync.Mutex // guards recordedLosses across request and response stages
	recordedLosses []ir.Loss  // cumulative Loss records in original coordinates
}

// NeedsConversion reports whether route requires cross-protocol IR conversion.
func NeedsConversion(route Route) bool {
	return route.Client != route.Upstream
}

// NewExchange decodes and validates clientBody for one upstream conversion
// attempt configured by opts. Cursor requests arriving on Chat Completions
// without "messages" but with top-level "input" decode through OpenAI Responses
// while keeping Chat Completions as the client response view.
func NewExchange(clientBody []byte, opts Options) (*Exchange, error) {
	cCodec, err := lookupClientCodec(opts.Route.Client)
	if err != nil {
		return nil, err
	}
	uCodec, err := lookupUpstreamCodec(opts.Route.Upstream)
	if err != nil {
		return nil, err
	}

	decodeCodec := cCodec
	cursorChatInput := false
	if opts.Route.Client == protocol.ProtocolOpenAIChatCompletions &&
		isResponsesShapedChatBody(clientBody) {
		// Decode Cursor's input-shaped /v1/chat/completions requests via the
		// Responses request decoder while retaining Chat response framing.
		respCodec, lookupErr := lookupClientCodec(protocol.ProtocolOpenAIResponses)
		if lookupErr != nil {
			return nil, lookupErr
		}
		decodeCodec = respCodec
		cursorChatInput = true
	}

	decoded, err := decodeCodec.DecodeRequest(clientBody)
	if err != nil {
		return nil, err
	}
	if cursorChatInput {
		supplementCursorChatControls(decoded, clientBody)
	}
	if err := ir.Validate(decoded); err != nil {
		return nil, err
	}

	info := RequestInfo{
		Model:        decoded.Model,
		Stream:       decoded.Stream,
		IncludeUsage: decoded.IncludeUsage != nil && *decoded.IncludeUsage,
	}
	if decoded.Reasoning != nil {
		info.Effort = strings.TrimSpace(decoded.Reasoning.Effort)
	}

	effRoute := opts.Route
	effRoute.Dialect = resolveEffectiveDialect(opts.Route)

	clientModel := opts.ClientModel
	if clientModel == "" {
		clientModel = decoded.Model
	}

	return &Exchange{
		route:        effRoute,
		clientCodec:  cCodec,
		upCodec:      uCodec,
		clientModel:  clientModel,
		runtime:      opts.Runtime,
		calls:        opts.Calls,
		inheritedMap: opts.Tools.Clone(),
		origReq:      decoded,
		info:         info,
	}, nil
}

// UpstreamRequest runs the request IR transformation pipeline once and encodes
// deterministic upstream wire JSON bytes. Every invocation returns an
// independent cloned byte slice so caller mutations never corrupt cached state.
func (x *Exchange) UpstreamRequest() ([]byte, error) {
	x.ensureUpstreamPrepared()
	if x.upstreamErr != nil {
		return nil, x.upstreamErr
	}
	return bytes.Clone(x.upstreamBytes), nil
}

// Losses returns a detached copy of all ir.Loss entries recorded so far by
// UpstreamRequest and any completed Response or Buffer conversions on x.
func (x *Exchange) Losses() []ir.Loss {
	x.ensureUpstreamPrepared()
	x.mu.Lock()
	defer x.mu.Unlock()
	return slices.Clone(x.recordedLosses)
}

// ToolMap returns an independent copy of the lowered ToolMap constructed for x,
// or nil when no client tool lowering was needed.
func (x *Exchange) ToolMap() *ToolMap {
	x.ensureUpstreamPrepared()
	return x.toolMap.Clone()
}

// Info returns pre-stripping Model, Stream, IncludeUsage, and Effort metadata
// captured immediately after decoding the client request.
func (x *Exchange) Info() RequestInfo {
	return x.info
}

// Response converts a complete buffered upstream JSON response body into client
// wire JSON bytes, restoring lowered tool identities and sealing trc1
// continuity carriers. Incurred response-side ir.Loss entries append onto
// Exchange.Losses for post-conversion inspection.
func (x *Exchange) Response(upstreamBody []byte) ([]byte, error) {
	x.ensureUpstreamPrepared()
	if x.upstreamErr != nil {
		return nil, x.upstreamErr
	}

	resp, err := x.upCodec.DecodeResponse(upstreamBody)
	if err != nil {
		return nil, err
	}
	tagUpstreamResponseTokens(resp, x.route.Dialect)
	raiseResponseTools(resp, x.toolMap)

	var respLosses []ir.Loss
	if err := sealResponseCarriers(resp, x.route, x.calls, x.runtime, &respLosses); err != nil {
		return nil, err
	}
	encoded, encLosses, err := x.clientCodec.EncodeResponse(resp, x.clientView())
	if err != nil {
		return nil, err
	}
	respLosses = append(respLosses, encLosses...)
	x.appendLosses(respLosses)
	return encoded, nil
}

// Stream opens a stateful streaming converter that translates upstream SSE
// frames into client SSE frames for this Exchange.
func (x *Exchange) Stream() *Stream {
	x.ensureUpstreamPrepared()
	return newStream(x)
}

// Buffer opens a streaming-to-buffered accumulator that folds upstream SSE
// frames into a single client JSON response body for this Exchange.
func (x *Exchange) Buffer() *Buffer {
	x.ensureUpstreamPrepared()
	return newBuffer(x)
}

// ensureUpstreamPrepared executes x's request IR transformation and upstream
// encoding pipeline once.
func (x *Exchange) ensureUpstreamPrepared() {
	x.reqOnce.Do(func() {
		work := x.origReq.Clone()
		coords := newSourceCoords(work)

		var pipelineLosses []ir.Loss
		carrierLosses, recalledSlots := openCarriers(work, coords, x.calls)
		pipelineLosses = append(pipelineLosses, carrierLosses...)

		markerLosses := stripClientMarkers(work, coords, x.route)
		pipelineLosses = append(pipelineLosses, markerLosses...)

		tm, toolLosses, err := lowerTools(work, coords, x.route, x.inheritedMap)
		if err != nil {
			x.upstreamErr = err
			return
		}
		x.toolMap = tm
		pipelineLosses = append(pipelineLosses, toolLosses...)

		tokenLosses := selectReplayTokens(work, coords, x.route, recalledSlots)
		pipelineLosses = append(pipelineLosses, tokenLosses...)

		dialectLosses, err := applyDialectRequestAdjustments(work, x.route)
		if err != nil {
			x.upstreamErr = err
			return
		}
		pipelineLosses = append(pipelineLosses, dialectLosses...)

		ir.Link(work)

		encoded, encLosses, err := x.upCodec.EncodeRequest(work, x.route.Dialect)
		if err != nil {
			x.upstreamErr = err
			return
		}

		combined := remapEncoderLosses(pipelineLosses, encLosses, coords)
		x.upstreamBytes = encoded
		x.mu.Lock()
		x.recordedLosses = combined
		x.mu.Unlock()
	})
}

// appendLosses appends additional response or buffer losses under x.mu.
func (x *Exchange) appendLosses(extra []ir.Loss) {
	if len(extra) == 0 {
		return
	}
	x.mu.Lock()
	x.recordedLosses = append(x.recordedLosses, extra...)
	x.mu.Unlock()
}

// clientView constructs the ClientView passed to response and stream encoders.
func (x *Exchange) clientView() ClientView {
	return ClientView{
		Model:   x.clientModel,
		Request: x.origReq,
		Runtime: x.runtime,
	}
}

// isResponsesShapedChatBody reports whether body is a JSON object containing a
// top-level "input" member without a top-level "messages" member.
func isResponsesShapedChatBody(body []byte) bool {
	dec := jsontext.NewDecoder(bytes.NewReader(body), jsontext.AllowInvalidUTF8(true))
	tok, err := dec.ReadToken()
	if err != nil || tok.Kind() != '{' {
		return false
	}
	sawMessages := false
	sawInput := false
	for dec.PeekKind() != '}' {
		kTok, err := dec.ReadToken()
		if err != nil {
			return false
		}
		switch kTok.String() {
		case "messages":
			sawMessages = true
		case "input":
			sawInput = true
		}
		if err := dec.SkipValue(); err != nil {
			return false
		}
	}
	if _, err := dec.ReadToken(); err != nil {
		return false
	}
	if _, err := dec.ReadToken(); err != io.EOF {
		return false
	}
	return !sawMessages && sawInput
}

// supplementCursorChatControls extracts Chat-specific stream_options.include_usage
// and reasoning_effort fields from an input-shaped Cursor Chat Completions body
// and removes consumed Chat keys from decoded.Extra so Law Q4 and Chat stream
// usage tail chunks stay aligned.
func supplementCursorChatControls(decoded *ir.Request, clientBody []byte) {
	members, err := parseOrderedObject(clientBody)
	if err != nil {
		return
	}
	if decoded.IncludeUsage == nil {
		if rawSO, ok := findRawMember(members, "stream_options"); ok && rawSO.Kind() == '{' {
			if soMembers, err := parseOrderedObject(rawSO); err == nil {
				if inc := readMemberBoolPtr(soMembers, "include_usage"); inc != nil {
					decoded.IncludeUsage = inc
				}
			}
		}
	}
	if decoded.Reasoning == nil || decoded.Reasoning.Effort == "" {
		if effStr, ok := readMemberString(members, "reasoning_effort"); ok && strings.TrimSpace(effStr) != "" {
			if decoded.Reasoning == nil {
				decoded.Reasoning = &ir.ReasoningConfig{}
			}
			decoded.Reasoning.Effort = strings.TrimSpace(effStr)
		}
	}
}
