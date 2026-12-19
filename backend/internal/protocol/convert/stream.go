package convert

import (
	"bytes"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	protocolqoder "github.com/TokenFlux/TokenRouter/internal/protocol/qoder"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
)

// stream.go implements incremental SSE frame conversion from an upstream wire
// protocol to a client wire protocol for one Exchange attempt. Each upstream
// frame decodes into sequential IR events, stamps upstream token schemes,
// restores lowered client tool calls, seals cross-protocol trc1 continuity
// envelopes, updates stream Summary telemetry, and encodes client SSE frames
// annotated with structured Semantic and Terminal flags.
//
// Upstream frames can arrive fragmented or terminate abruptly, so Stream holds
// per-attempt decoder, raiser, sealer, encoder, and outputObserver state until
// Close runs once. Response-side losses accumulate locally during streaming and
// commit onto the owning Exchange at closure so concurrent readers of
// Exchange.Losses never observe half-written stream slices.

// Summary captures stream lifecycle metadata, terminal completion state,
// client-visible merged token usage, usage validity evidence, and content
// presence flags observed by Stream or Buffer.
type Summary struct {
	ID          string              // upstream or synthesized response identifier
	Model       string              // upstream reported model identifier
	ServiceTier string              // latest non-empty processing service tier
	Finish      ir.Finish           // terminal completion reason and stop sequence
	Usage       *ir.Usage           // client-visible merged token usage snapshot
	UsageState  protocol.UsageState // validated usage counter presence across frames
	Started     bool                // true once EventResponseStart was observed
	Terminated  bool                // true once EventResponseEnd or EventError was observed
	HasContent  bool                // true when text, reasoning, refusal, or tool call occurred
	HasText     bool                // true when visible PartText content occurred
	HasToolCall bool                // true when at least one non-hosted PartToolCall occurred
	Err         *ir.StreamError     // terminal error details when stream ended via EventError
}

// summaryTracker maintains detached Summary telemetry and outputObserver flags
// shared between Stream and Buffer so callers do not re-parse raw SSE frames.
type summaryTracker struct {
	summary  Summary        // accumulated metadata, usage, usage state, and finish state
	observer outputObserver // structured Semantic/Terminal and content tracker
}

// Stream converts incoming upstream SSE frames into outgoing client SSE frames
// for a single Exchange attempt. Callers serialize Write, Drain, and Close calls on one Stream.
type Stream struct {
	exchange *Exchange            // owning Exchange holding route, codecs, and ToolMap
	decoder  StreamDecoder        // upstream protocol SSE frame decoder
	encoder  StreamEncoder        // client protocol IR event encoder
	raiser   *toolStreamRaiser    // stateful lowered tool identity restorer
	sealer   *streamCarrierSealer // stateful trc1 continuity envelope sealer
	tracker  summaryTracker       // accumulated metadata, usage, usage state, and content flags
	losses   []ir.Loss            // cumulative response-side Loss entries
	closed   bool                 // whether Close has already been invoked
}

// newStream allocates a fresh Stream bound to ex.
func newStream(ex *Exchange) *Stream {
	return &Stream{
		exchange: ex,
		decoder:  ex.upCodec.NewStreamDecoder(),
		encoder:  ex.clientCodec.NewStreamEncoder(ex.clientView()),
		raiser:   newToolStreamRaiser(ex.toolMap),
		sealer:   newStreamCarrierSealer(ex.route, ex.calls, ex.runtime),
	}
}

// Write decodes one upstream SSE frame and returns zero or more converted
// client SSE frames with Semantic and Terminal flags populated. Writes after
// Close return nil without emitting further frames.
func (s *Stream) Write(frame sse.Frame) ([]sse.Frame, error) {
	if s.closed {
		return nil, nil
	}
	if s.exchange.upstreamErr != nil {
		return nil, s.exchange.upstreamErr
	}
	events, err := s.decoder.Decode(frame)
	if err != nil {
		s.tracker.observeFrame(s.exchange.route.Upstream, frame.Data, err, false)
		return nil, err
	}
	frames, err := s.processEvents(events)
	if err != nil {
		return nil, err
	}
	s.tracker.observeFrame(s.exchange.route.Upstream, frame.Data, nil, hasUsageEvent(events))
	s.drainDecoderRevisions()
	return frames, nil
}

// Drain decodes one upstream SSE frame and updates Summary telemetry (including
// Usage, UsageState, model, and termination flags) without encoding client SSE
// frames. Streaming readers that do not need post-disconnect sealing or encoder
// losses use Drain after downstream disconnect to collect trailing billing usage
// without re-parsing wire frames separately; readers that preserve conversion
// losses after disconnect should call Write and discard the returned frames.
func (s *Stream) Drain(frame sse.Frame) error {
	if s.closed {
		return nil
	}
	if s.exchange.upstreamErr != nil {
		return s.exchange.upstreamErr
	}
	events, err := s.decoder.Decode(frame)
	if err != nil {
		s.tracker.observeFrame(s.exchange.route.Upstream, frame.Data, err, false)
		return err
	}
	emittedUsage := false
	for _, ev := range events {
		if ev.Kind == ir.EventUsage && ev.Usage != nil {
			emittedUsage = true
		}
		s.tracker.recordEvent(ev, true)
	}
	s.tracker.observeFrame(s.exchange.route.Upstream, frame.Data, nil, emittedUsage)
	s.drainDecoderRevisions()
	return nil
}

// Close finalizes the upstream stream decoder (passing nil on normal EOF or a
// non-nil transport/timeout cause on abnormal disconnect) and flushes any
// trailing client completion or error frames. Accumulated response-side losses
// commit onto the owning Exchange even if tail encoding fails, and repeated
// Close calls return nil without duplicating losses.
func (s *Stream) Close(cause error) ([]sse.Frame, error) {
	if s.closed {
		return nil, nil
	}
	s.closed = true
	if s.exchange.upstreamErr != nil {
		return nil, s.exchange.upstreamErr
	}
	// Commit accumulated response-side losses onto the owning Exchange on every
	// exit path so abnormal stream terminations still preserve observed losses.
	defer func() {
		s.exchange.appendLosses(s.losses)
	}()
	tail := s.decoder.Close(cause)
	frames, err := s.processEvents(tail)
	if err != nil {
		return nil, err
	}
	s.drainDecoderRevisions()
	return frames, nil
}

// Summary returns a detached snapshot of response metadata, finish reason,
// client-visible Usage, UsageState, and content flags observed so far on s.
// Nested Usage and StreamError pointers are deep-cloned so callers can inspect them safely.
func (s *Stream) Summary() Summary {
	return s.tracker.snapshot()
}

// Losses returns a detached slice of all response-side ir.Loss records emitted
// so far on s. Mutating the returned slice never alters s's internal loss log.
func (s *Stream) Losses() []ir.Loss {
	return slices.Clone(s.losses)
}

// processEvents runs token tagging, optional upstream tool-name reverse mapping,
// tool raising, carrier sealing, summary observation, and client frame encoding
// across events in arrival order. Empty event slices return (nil, nil), and
// incurred losses accumulate on s.losses.
func (s *Stream) processEvents(events []ir.Event) ([]sse.Frame, error) {
	if len(events) == 0 {
		return nil, nil
	}
	tagUpstreamEventTokens(events, s.exchange.route.Dialect)
	mapped := mapUpstreamEventToolNames(events, s.exchange.mapUpstreamToolName)
	raised := s.raiser.Raise(mapped)
	sealed, err := s.sealer.sealEvents(raised, &s.losses)
	if err != nil {
		return nil, err
	}

	var out []sse.Frame
	for _, ev := range sealed {
		s.tracker.recordEvent(ev, false)
		batch, encLosses, err := s.encoder.Encode(ev)
		if err != nil {
			return nil, err
		}
		s.tracker.observer.observeAndAnnotate(ev, batch)
		if len(encLosses) > 0 {
			s.losses = remapResponseLosses(s.losses, encLosses, s.sealer.outPartToOrig)
		}
		if len(batch) > 0 {
			out = append(out, batch...)
		}
	}
	return out, nil
}

// hasUsageEvent reports whether events contains at least one non-nil EventUsage.
func hasUsageEvent(events []ir.Event) bool {
	for _, ev := range events {
		if ev.Kind == ir.EventUsage && ev.Usage != nil {
			return true
		}
	}
	return false
}

// drainDecoderRevisions applies any late tool-call signature revisions buffered
// by s.decoder onto s.sealer's CallMemory after event sealing completes. Decoders
// that do not implement lateToolSignatureDrainer are skipped without allocation.
func (s *Stream) drainDecoderRevisions() {
	if drainer, ok := s.decoder.(lateToolSignatureDrainer); ok {
		s.sealer.applyLateToolSignatures(drainer.drainLateToolSignatures())
	}
}

// snapshot returns a detached copy of t's accumulated Summary fields.
func (t *summaryTracker) snapshot() Summary {
	out := t.summary
	out.Usage = t.summary.Usage.Clone()
	if t.summary.Err != nil {
		errCopy := *t.summary.Err
		out.Err = &errCopy
	}
	out.HasContent = t.observer.hasContent
	out.HasText = t.observer.hasText
	out.HasToolCall = t.observer.hasToolCall
	return out
}

// recordEvent updates t.summary metadata, usage, finish, and error fields from ev.
// When observeContent is true, outputObserver tracks content presence without
// annotating encoded SSE frames.
func (t *summaryTracker) recordEvent(ev ir.Event, observeContent bool) {
	if observeContent {
		t.observer.observeAndAnnotate(ev, nil)
	}
	switch ev.Kind {
	case ir.EventResponseStart:
		t.summary.Started = true
		if ev.Response != nil {
			if ev.Response.ID != "" {
				t.summary.ID = ev.Response.ID
			}
			if ev.Response.Model != "" {
				t.summary.Model = ev.Response.Model
			}
			if ev.Response.ServiceTier != "" {
				t.summary.ServiceTier = ev.Response.ServiceTier
			}
		}

	case ir.EventUsage:
		if ev.Usage != nil {
			t.summary.Usage = ev.Usage.Clone()
			if ev.Usage.HasObservedTokens() {
				t.summary.UsageState = max(t.summary.UsageState, protocol.UsageValid)
			}
		}

	case ir.EventResponseEnd:
		t.summary.Terminated = true
		if ev.Finish != nil {
			t.summary.Finish = *ev.Finish
		}
		if ev.ServiceTier != "" {
			t.summary.ServiceTier = ev.ServiceTier
		}

	case ir.EventError:
		t.summary.Terminated = true
		if t.summary.Finish.Reason == "" {
			t.summary.Finish = ir.Finish{Reason: ir.FinishError}
		}
		if ev.Err != nil {
			cp := *ev.Err
			t.summary.Err = &cp
		}
	}
}

// observeFrame reconciles monotonic UsageState for frames whose usage evidence
// cannot be inferred from a positive EventUsage snapshot alone (explicit zeros,
// empty usage objects, or rejected/invalid counters), and captures the first
// inner model declaration on Qoder SSE wrappers whose codec wire struct omits
// the field. Ordinary content deltas skip JSON scanning via literal fast paths.
func (t *summaryTracker) observeFrame(proto protocol.ProtocolID, data []byte, decodeErr error, emittedUsage bool) {
	if proto == protocol.ProtocolQoderChat && t.summary.Model == "" && bytes.Contains(data, []byte("model")) {
		if decodeErr == nil || !isQoderAPIError(decodeErr) {
			if model := extractQoderInnerModel(data); model != "" {
				t.summary.Model = model
			}
		}
	}

	if emittedUsage {
		if proto == protocol.ProtocolQoderChat {
			t.summary.UsageState = max(t.summary.UsageState, protocol.UsageValid)
			return
		}
		if t.summary.UsageState < protocol.UsageValid {
			if state := inspectFrameUsageState(proto, data); state != protocol.UsageMissing {
				t.summary.UsageState = max(t.summary.UsageState, state)
			}
		}
		return
	}

	if t.summary.UsageState >= protocol.UsageValid {
		return
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return
	}
	hasUsageKeyword := containsASCIIFold(trimmed, "usage")
	if decodeErr != nil {
		if hasUsageKeyword || (proto == protocol.ProtocolAnthropicMessages && wirejson.ValidateUsageEnvelope(trimmed) != nil) {
			t.summary.UsageState = max(t.summary.UsageState, protocol.UsageInvalid)
		}
		return
	}
	if !hasUsageKeyword {
		return
	}
	if state := inspectFrameUsageState(proto, trimmed); state != protocol.UsageMissing {
		t.summary.UsageState = max(t.summary.UsageState, state)
	}
}

// isQoderAPIError reports whether err carries a wrapped Qoder HTTP APIError.
func isQoderAPIError(err error) bool {
	_, ok := errors.AsType[*protocolqoder.APIError](err)
	return ok
}

// extractQoderInnerModel reads the trimmed inner "model" field from a Qoder
// COSY SSE wrapper JSON object without retaining invalid UTF-8 errors.
func extractQoderInnerModel(data []byte) string {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' || bytes.Equal(trimmed, []byte("[DONE]")) {
		return ""
	}
	var wrapper struct {
		Body string `json:"body,omitzero"`
	}
	if jsonv2.Unmarshal(trimmed, &wrapper, jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true)) != nil {
		return ""
	}
	if wrapper.Body == "" || wrapper.Body == "[DONE]" || wrapper.Body[0] != '{' {
		return ""
	}
	var inner struct {
		Model string `json:"model,omitzero"`
	}
	if jsonv2.Unmarshal([]byte(wrapper.Body), &inner, jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true)) != nil {
		return ""
	}
	return strings.TrimSpace(inner.Model)
}

// containsASCIIFold reports whether data contains the lowercase ASCII needle
// case-insensitively without allocating.
func containsASCIIFold(data []byte, needle string) bool {
	n := len(needle)
	if n == 0 || len(data) < n {
		return false
	}
	first := needle[0]
	for i := 0; i <= len(data)-n; i++ {
		if toLowerASCII(data[i]) != first {
			continue
		}
		matched := true
		for j := 1; j < n; j++ {
			if toLowerASCII(data[i+j]) != needle[j] {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

// toLowerASCII folds an uppercase ASCII byte to lowercase, leaving other bytes intact.
func toLowerASCII(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

// inspectFrameUsageState extracts the usage-bearing JSON member for proto from
// data using jsontext and returns its UsageState matching protocol.InspectUsage.
// Explicit JSON null usage fields return UsageMissing because OpenAI Chat
// streaming chunks routinely include "usage": null before the final frame.
func inspectFrameUsageState(proto protocol.ProtocolID, data []byte) protocol.UsageState {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return protocol.UsageMissing
	}
	dec := jsontext.NewDecoder(bytes.NewReader(trimmed), jsontext.AllowInvalidUTF8(true))
	tok, err := dec.ReadToken()
	if err != nil || tok.Kind() != '{' {
		return protocol.UsageInvalid
	}
	state := protocol.UsageMissing
	for dec.PeekKind() != '}' {
		kTok, kErr := dec.ReadToken()
		if kErr != nil {
			return max(state, protocol.UsageInvalid)
		}
		key := kTok.String()
		val, vErr := dec.ReadValue()
		if vErr != nil {
			return max(state, protocol.UsageInvalid)
		}
		switch key {
		case "usage":
			if proto != protocol.ProtocolGeminiGenerateContent {
				state = mergeUsageEvidence(state, inspectUsageValueState(val))
			}
		case "usageMetadata":
			if proto == protocol.ProtocolGeminiGenerateContent {
				state = mergeUsageEvidence(state, inspectUsageValueState(val))
			}
		case "message":
			if proto == protocol.ProtocolAnthropicMessages {
				if nested, ok := findJSONObjectMember(val, "usage"); ok {
					state = mergeUsageEvidence(state, inspectUsageValueState(nested))
				}
			}
		case "response":
			switch proto {
			case protocol.ProtocolOpenAIResponses:
				if nested, ok := findJSONObjectMember(val, "usage"); ok {
					state = mergeUsageEvidence(state, inspectUsageValueState(nested))
				}
			case protocol.ProtocolGeminiGenerateContent:
				if nested, ok := findJSONObjectMember(val, "usageMetadata"); ok {
					state = mergeUsageEvidence(state, inspectUsageValueState(nested))
				}
			}
		}
	}
	return state
}

// mergeUsageEvidence combines two UsageState values so an invalid sibling does
// not hide an already-valid snapshot, matching protocol.UsageState ordering.
func mergeUsageEvidence(cur, next protocol.UsageState) protocol.UsageState {
	return max(cur, next)
}

// findJSONObjectMember returns the raw JSON value for targetKey inside a JSON
// object value raw, or (nil, false) when raw is not an object or omits targetKey.
func findJSONObjectMember(raw jsontext.Value, targetKey string) (jsontext.Value, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, false
	}
	dec := jsontext.NewDecoder(bytes.NewReader(trimmed), jsontext.AllowInvalidUTF8(true))
	tok, err := dec.ReadToken()
	if err != nil || tok.Kind() != '{' {
		return nil, false
	}
	for dec.PeekKind() != '}' {
		kTok, kErr := dec.ReadToken()
		if kErr != nil {
			return nil, false
		}
		if kTok.String() == targetKey {
			val, vErr := dec.ReadValue()
			if vErr != nil {
				return nil, false
			}
			return val.Clone(), true
		}
		if dec.SkipValue() != nil {
			return nil, false
		}
	}
	return nil, false
}

// inspectUsageValueState validates recognized token counters inside a single
// usage JSON value, returning UsageMissing for empty/null/counterless objects,
// UsageInvalid for non-object values or invalid counters, and UsageValid when
// every present recognized counter parses as a nonnegative integer.
func inspectUsageValueState(raw jsontext.Value) protocol.UsageState {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return protocol.UsageMissing
	}
	if trimmed[0] != '{' {
		return protocol.UsageInvalid
	}
	dec := jsontext.NewDecoder(bytes.NewReader(trimmed), jsontext.AllowInvalidUTF8(true))
	tok, err := dec.ReadToken()
	if err != nil || tok.Kind() != '{' {
		return protocol.UsageInvalid
	}
	state := protocol.UsageMissing
	for dec.PeekKind() != '}' {
		kTok, kErr := dec.ReadToken()
		if kErr != nil {
			return protocol.UsageInvalid
		}
		key := kTok.String()
		val, vErr := dec.ReadValue()
		if vErr != nil {
			return protocol.UsageInvalid
		}
		switch key {
		case "promptTokenCount", "candidatesTokenCount", "totalTokenCount", "cachedContentTokenCount", "thoughtsTokenCount",
			"input_tokens", "output_tokens", "total_tokens", "prompt_tokens", "completion_tokens",
			"cache_creation_input_tokens", "cache_read_input_tokens", "cached_tokens",
			"prompt_cache_hit_tokens", "prompt_cache_miss_tokens":
			cs := parseUsageCounterState(val)
			if cs == protocol.UsageInvalid {
				return protocol.UsageInvalid
			}
			state = cs
		case "cache_creation", "input_tokens_details", "output_tokens_details", "prompt_tokens_details", "completion_tokens_details":
			ds := inspectUsageDetailObjectState(val)
			if ds == protocol.UsageInvalid {
				return protocol.UsageInvalid
			}
			if ds != protocol.UsageMissing {
				state = ds
			}
		}
	}
	return state
}

// inspectUsageDetailObjectState validates nested usage breakdown objects.
func inspectUsageDetailObjectState(raw jsontext.Value) protocol.UsageState {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return protocol.UsageMissing
	}
	if trimmed[0] != '{' {
		return protocol.UsageInvalid
	}
	dec := jsontext.NewDecoder(bytes.NewReader(trimmed), jsontext.AllowInvalidUTF8(true))
	tok, err := dec.ReadToken()
	if err != nil || tok.Kind() != '{' {
		return protocol.UsageInvalid
	}
	state := protocol.UsageMissing
	for dec.PeekKind() != '}' {
		kTok, kErr := dec.ReadToken()
		if kErr != nil {
			return protocol.UsageInvalid
		}
		key := kTok.String()
		val, vErr := dec.ReadValue()
		if vErr != nil {
			return protocol.UsageInvalid
		}
		switch key {
		case "ephemeral_5m_input_tokens", "ephemeral_1h_input_tokens", "cached_tokens",
			"image_tokens", "reasoning_tokens", "cache_creation_input_tokens":
			cs := parseUsageCounterState(val)
			if cs == protocol.UsageInvalid {
				return protocol.UsageInvalid
			}
			state = cs
		}
	}
	return state
}

// parseUsageCounterState checks that val is a JSON number or decimal string
// fitting a signed nonnegative platform int, matching protocol.InspectUsage.
func parseUsageCounterState(val jsontext.Value) protocol.UsageState {
	trimmed := bytes.TrimSpace(val)
	if len(trimmed) == 0 {
		return protocol.UsageInvalid
	}
	raw := string(trimmed)
	switch trimmed[0] {
	case '"':
		if jsonv2.Unmarshal(trimmed, &raw, jsontext.AllowInvalidUTF8(true)) != nil {
			return protocol.UsageInvalid
		}
	case '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
	default:
		return protocol.UsageInvalid
	}
	if _, err := strconv.ParseUint(raw, 10, strconv.IntSize-1); err != nil {
		return protocol.UsageInvalid
	}
	return protocol.UsageValid
}
