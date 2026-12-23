package provider

import (
	"bytes"
	"errors"
	"io"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/TokenFlux/TokenRouter/internal/pkg/logredact"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
	"github.com/TokenFlux/TokenRouter/internal/upstream/deepseek"
	"github.com/TokenFlux/TokenRouter/internal/upstream/gemini"
	"github.com/TokenFlux/TokenRouter/internal/upstream/grok"
	upstreamopenai "github.com/TokenFlux/TokenRouter/internal/upstream/openai"
	"github.com/TokenFlux/TokenRouter/internal/upstream/qoder"
	"github.com/TokenFlux/TokenRouter/internal/usage"
)

// system_usage_stream.go extracts accounting evidence from bounded test
// response frames while leaving preview parsing independent. Cumulative
// snapshots replace earlier observations instead of adding the same tokens
// repeatedly. Messages input excludes cache buckets already, whereas OpenAI
// input includes them; the shared protocol parsers retain each convention until
// the final usage row receives disjoint input and cache quantities.
//
// Completion evidence and usage presence remain separate. A successful reply
// can lack usage, and a failed reply can carry real billable tokens. Oversized
// frames and interrupted reads retain known counters but prevent a complete
// usage claim. Frame bytes exist only until parsing and are never persisted;
// the observer retains model identifiers, numeric counters, and status flags.

// systemUsageObserver retains bounded parsing state for one model exchange.
// Its owner serializes reads and invokes apply only after all reading stops.
type systemUsageObserver struct {
	buffer        []byte              // incomplete transient frame bytes
	sse           bool                // response uses SSE framing
	wire          protocol.ProtocolID // upstream envelope, independent of selected provider
	decoder       *sse.Decoder        // SSE framing state shared with the preview reader
	qoderObserved bool                // valid COSY content or usage before a clean EOF
	identified    bool                // inspected the first nonblank response byte
	discarding    bool                // nonstreaming document exceeded the byte limit
	image         bool                // dedicated image generation endpoint
	ended         bool                // original reader reached EOF or error
	terminal      bool                // protocol completion was observed
	failed        bool                // response carries failure evidence
	truncated     bool                // parsing or reading was incomplete
	seenInput     bool                // explicit valid input count observed
	seenOutput    bool                // explicit valid output count observed
	seenUsage     bool                // explicit usage counters were observed
	openAI        bool                // input includes cache subcategories
	tokens        protocol.TokenUsage // latest normalized protocol counters
	imageInput    int                 // observed image input subset
	servedQuality string              // Quality explicitly observed on a media receipt.
	imageCount    int                 // observed completed image quantity
	responseTier  string              // observed upstream billing tier
	responseModel string              // observed upstream model identity
	// deepSeekTool, contentType, httpStatus, responseBytes, ttsHead,
	// requestedTTSChars, and deepSeekUnits coordinate standalone DeepSeek tool
	// observation so verified binary TTS audio and operation-priced JSON replies
	// record units without copying informational token counters.
	deepSeekTool      string  // standalone DeepSeek tool kind or empty
	contentType       string  // observed upstream Content-Type header
	httpStatus        int     // observed upstream HTTP status code
	responseBytes     int     // observed response payload byte count
	ttsHead           []byte  // leading TTS bytes for error-envelope detection
	requestedTTSChars int     // requested TTS Unicode rune count
	deepSeekUnits     float64 // verified billable DeepSeek tool units
}

// consume accepts arbitrary transport chunks. SSE parsing recovers at the next
// blank delimiter after overflow. A buffered JSON document has no such boundary.
// @project-doc docs/operations/provider_maintenance.md#provider_probe_usage
func (o *systemUsageObserver) consume(data []byte) {
	if o.deepSeekTool == "tts" {
		// Binary WAV audio is never parsed as JSON; retain at most 64 prefix bytes
		// so finish can reject JSON or HTML error bodies disguised as HTTP 200.
		if len(o.ttsHead) < 64 {
			need := min(64-len(o.ttsHead), len(data))
			o.ttsHead = append(o.ttsHead, data[:need]...)
		}
		o.responseBytes += len(data)
		return
	}
	// Some compatibility endpoints send JSON to streaming callers, or
	// label a live SSE response as JSON. Inspect the actual first field.
	if !o.identified && o.deepSeekTool == "" {
		if start := bytes.TrimSpace(data); len(start) > 0 {
			o.identified = true
			o.sse = start[0] != '{' && start[0] != '['
		}
	}
	if !o.sse {
		// Whitespace may have arrived alone while the transport still
		// suggested SSE. A subsequent JSON document owns completion.
		o.decoder = nil
		if o.discarding {
			return
		}
		if len(o.buffer)+len(data) > systemUsageFrameLimit {
			// A single JSON document cannot resume at an interior byte boundary;
			// release its content while keeping already observed numeric evidence.
			o.truncated, o.discarding = true, true
			o.buffer = nil
			return
		}
		o.buffer = append(o.buffer, data...)
		return
	}
	if o.decoder == nil {
		o.decoder = sse.NewDecoder(sse.ReaderOptions{MaxFrameBytes: systemUsageFrameLimit, EmitEmptyErrorEvent: true})
		// A mislabeled JSON response can start with whitespace in a prior
		// read. Preserve those bytes when identifying it as SSE.
		if len(o.buffer) != 0 {
			if err := o.decoder.Feed(o.buffer, o.observeFrame); err != nil {
				o.truncated = true
			}
			o.buffer = nil
		}
	}
	if err := o.decoder.Feed(data, o.observeFrame); err != nil {
		o.truncated = true
	}
}

// finish handles the final bytes after the caller consumes a read returning
// both data and an error. An interrupted stream can still carry a valid JSON
// usage frame, but its counters are necessarily partial. A nonstreaming body
// must reach clean EOF and contain a recognizable response envelope.
func (o *systemUsageObserver) finish(err error) {
	o.ended = true
	if o.deepSeekTool != "" {
		if !errors.Is(err, io.EOF) {
			o.truncated = true
		} else if o.deepSeekTool == "tts" {
			if o.httpStatus == 200 && o.responseBytes > 0 && !deepseek.IsNonAudioTTSPayload(o.contentType, o.ttsHead) {
				o.terminal = true
				o.seenUsage = true
				o.deepSeekUnits = float64(o.requestedTTSChars)
			} else if o.httpStatus == 200 {
				o.failed = true
			}
		} else if !o.discarding && len(bytes.TrimSpace(o.buffer)) > 0 {
			o.observeDeepSeekToolJSON(o.buffer)
		}
		o.ttsHead = nil
		o.buffer = nil
		return
	}
	if !errors.Is(err, io.EOF) {
		o.truncated = true
	}
	if o.decoder != nil {
		frame, emitted, decodeErr := o.decoder.Finish(err)
		o.decoder = nil
		if decodeErr != nil {
			o.truncated = true
		}
		if emitted {
			o.observeFrame(frame)
		}
	} else if !o.sse && errors.Is(err, io.EOF) && !o.discarding && len(bytes.TrimSpace(o.buffer)) > 0 {
		o.frame("", o.buffer)
		if gjson.ValidBytes(o.buffer) {
			data := gjson.ParseBytes(o.buffer)
			o.terminal = o.terminal || data.Get("choices").IsArray() || data.Get("content").IsArray() || data.Get("output").IsArray() || data.Get("candidates").IsArray() || data.Get("answers").IsObject() || o.failed || (o.image && o.imageCount > 0)
		}
	}
	if errors.Is(err, io.EOF) && o.qoderObserved {
		o.terminal = true
	}
	o.buffer = nil
}

// observeFrame accepts a complete SSE event. A bare named error is a failure
// even without a JSON diagnostic.
func (o *systemUsageObserver) observeFrame(frame sse.Frame) {
	if strings.TrimSpace(frame.Event) == "error" {
		o.failed = true
	}
	o.frame(frame.Event, bytes.TrimSpace(frame.Data))
}

// frame extracts terminal evidence, model identity, and cumulative usage.
// Shared OpenAI, Gemini, and Qoder decoders own their protocol-specific counter
// rules; Messages updates preserve input from message_start through message_delta.
//
// Input and output presence are checked before accepting generic usage so an
// empty usage object cannot become an explicit free request. Errors do not erase
// earlier counters. Gemini's response wrapper is removed before its shared
// decoder runs, and image outputs are counted independently of token presence.
func (o *systemUsageObserver) frame(event string, raw []byte) {
	if len(raw) == 0 {
		return
	}
	if bytes.Equal(raw, []byte("[DONE]")) {
		if o.wire != protocol.ProtocolOpenAIResponses {
			o.terminal = true
		}
		return
	}
	data, facts, valid := protocol.ParseEvent(o.wire, event, raw)
	if !valid {
		o.truncated = true
		return
	}
	typeName := facts.Type
	o.failed = o.failed || facts.Failed || facts.Incomplete
	o.terminal = o.terminal || facts.Completed || facts.Failed || facts.Incomplete || typeName == "image_generation.completed"
	// The storage field permits sixteen characters. Restricting protocol tier
	// labels to sixteen bytes also fits that bound without storing malformed objects.
	for _, path := range []string{"response.service_tier", "service_tier"} {
		if value := data.Get(path); value.Type == gjson.String && len(value.Str) <= 16 && value.Str != "" {
			o.responseTier = value.Str
			break
		}
	}
	// Accept bounded string metadata only. A malformed model object must not
	// copy response content into the expense record or exceed its database field.
	for _, path := range []string{"model", "response.model", "message.model", "modelVersion"} {
		if value := data.Get(path); value.Type == gjson.String && value.Str != "" {
			o.responseModel = logredact.TruncateUTF8Value(value.Str, 200)
			break
		}
	}
	if o.wire == protocol.ProtocolQoderChat {
		if events, err := qoder.ParseSSELine("data: " + string(raw)); err == nil {
			o.qoderObserved = o.qoderObserved || len(events) > 0
			for _, event := range events {
				if event.HasUsage {
					qoder.MergeQoderUsageEvent(&o.tokens, event)
					o.seenUsage = true
					o.seenInput, o.seenOutput = true, true
				}
				o.terminal = o.terminal || event.IsDone
			}
		} else {
			o.failed = true
		}
		return
	}
	if data.Get("response.usageMetadata").Exists() || data.Get("response.candidates").Exists() {
		data = data.Get("response")
		raw = []byte(data.Raw)
	}
	if parsed := gemini.ExtractGeminiUsage(raw); parsed != nil {
		o.tokens = *parsed
		o.seenUsage = true
		o.seenInput = data.Get("usageMetadata.promptTokenCount").Exists()
		o.seenOutput = data.Get("usageMetadata.candidatesTokenCount").Exists()
	}
	data.Get("candidates").ForEach(func(_, candidate gjson.Result) bool {
		candidate.Get("content.parts").ForEach(func(_, part gjson.Result) bool {
			if strings.HasPrefix(part.Get("inlineData.mimeType").String(), "image/") && part.Get("inlineData.data").String() != "" {
				o.imageCount++
			}
			return true
		})
		return true
	})
	if o.wire == protocol.ProtocolAnthropicMessages || typeName == "message_start" || typeName == "message_delta" || typeName == "message" {
		value := data.Get("usage")
		if typeName == "message_start" {
			value = data.Get("message.usage")
		}
		o.messagesUsage(value)
	} else if !data.Get("usageMetadata").Exists() {
		value := data.Get("usage")
		if !value.IsObject() {
			value = data.Get("response.usage")
		}
		if value.Get("input_tokens").Exists() || value.Get("prompt_tokens").Exists() || value.Get("output_tokens").Exists() || value.Get("completion_tokens").Exists() {
			if parsed, ok := openai.ExtractOpenAIUsageFromJSONBytes(raw); ok && systemValidTokenCounts(value) {
				// Sparse output snapshots must preserve the previously observed input
				// and its cache buckets; explicit totals still replace that dimension.
				if value.Get("input_tokens").Exists() || value.Get("prompt_tokens").Exists() {
					o.tokens.InputTokens = parsed.InputTokens
					o.tokens.CacheReadInputTokens = parsed.CacheReadInputTokens
					o.tokens.CacheCreationInputTokens = parsed.CacheCreationInputTokens
					o.imageInput = parsed.ImageInputTokens
					o.seenInput = true
				}
				if value.Get("output_tokens").Exists() || value.Get("completion_tokens").Exists() {
					o.tokens.OutputTokens = parsed.OutputTokens
					o.tokens.ImageOutputTokens = parsed.ImageOutputTokens
					o.seenOutput = true
				}
				o.openAI, o.seenUsage = true, true
			}
		}
	}
	if o.image {
		// Complete hosted-image usage replaces the carrier model observation as
		// one unit, matching normal image forwarding without mixing token records.
		if imageUsage, ok := upstreamopenai.OpenAIImagesToolUsageFromGJSON(data.Get("response.tool_usage.image_gen")); ok {
			o.tokens = protocol.TokenUsage{InputTokens: imageUsage.InputTokens, OutputTokens: imageUsage.OutputTokens, ImageOutputTokens: imageUsage.ImageOutputTokens}
			o.imageInput = imageUsage.ImageInputTokens
			o.seenUsage, o.seenInput, o.seenOutput, o.openAI = true, true, true, true
		}
		output := data.Get("response.output")
		if !output.Exists() {
			output = data.Get("output")
		}
		count := 0
		output.ForEach(func(_, item gjson.Result) bool {
			if item.Get("type").String() == "image_generation_call" && item.Get("result").String() != "" {
				count++
			}
			return true
		})
		o.imageCount = max(o.imageCount, count)
	}
	if o.image && data.Get("data").IsArray() {
		o.servedQuality = grok.ServedImageQuality(raw)
		o.imageCount = len(data.Get("data").Array())
	}
	if typeName == "image_generation.completed" || typeName == "response.image_generation_call.completed" {
		o.imageCount = max(o.imageCount, 1)
	}
}

// messagesUsage merges Anthropic counters from cumulative stream snapshots.
// Present nonnegative numeric fields replace their individual stored values;
// omitted or unaccepted fields retain the evidence supplied by earlier frames.
// Input from message_start therefore survives an output-only message_delta,
// and repeated output totals are not added together. The two presence flags
// distinguish explicit zero totals from missing dimensions. A reported fast
// speed also supplies the priority billing tier used by shared cost calculation.
func (o *systemUsageObserver) messagesUsage(value gjson.Result) {
	if strings.EqualFold(value.Get("speed").String(), "fast") {
		o.responseTier = "priority"
	}
	for _, field := range []struct {
		path        string // protocol counter field path
		destination *int   // retained normalized counter
	}{
		{"input_tokens", &o.tokens.InputTokens},
		{"output_tokens", &o.tokens.OutputTokens},
		{"cache_creation_input_tokens", &o.tokens.CacheCreationInputTokens},
		{"cache_read_input_tokens", &o.tokens.CacheReadInputTokens},
		{"cache_creation.ephemeral_5m_input_tokens", &o.tokens.CacheCreation5mTokens},
		{"cache_creation.ephemeral_1h_input_tokens", &o.tokens.CacheCreation1hTokens},
	} {
		if counter := value.Get(field.path); counter.Exists() && counter.Type == gjson.Number && counter.Int() >= 0 {
			if field.path == "input_tokens" {
				o.seenInput = true
			}
			if field.path == "output_tokens" {
				o.seenOutput = true
			}
			*field.destination = int(counter.Int())
			o.seenUsage = true
		}
	}
}

// observeDeepSeekToolJSON extracts operation completion and billable units from
// a standalone DeepSeek Search, Fetch, OCR, or ASR HTTP 200 JSON response
// without copying OCR's informational token usage into token billing columns.
func (o *systemUsageObserver) observeDeepSeekToolJSON(raw []byte) {
	if !gjson.ValidBytes(raw) {
		o.truncated = true
		return
	}
	data := gjson.ParseBytes(raw)
	errField := data.Get("error")
	if !data.IsObject() || protocol.HasErrorValue(errField) {
		o.failed = true
		return
	}
	if o.httpStatus != 200 {
		return
	}
	switch o.deepSeekTool {
	case "search":
		results := data.Get("results")
		if results.Exists() && results.IsArray() {
			o.terminal = true
			o.seenUsage = true
			if len(results.Array()) > 0 {
				o.deepSeekUnits = 1
			}
		}
	case "fetch":
		o.terminal = true
		o.seenUsage = true
		if strings.TrimSpace(data.Get("content").String()) != "" {
			o.deepSeekUnits = 1
		}
	case "ocr":
		if pages, ok := deepseek.ParsePositiveToolInt(data.Get("page_count"), deepseek.MaxToolOCRPages); ok {
			o.terminal = true
			o.seenUsage = true
			o.deepSeekUnits = float64(pages)
		}
	case "asr":
		if durationMS, ok := deepseek.ParseNonNegativeToolFloat(data.Get("duration_ms"), deepseek.MaxToolASRDurationMS); ok {
			o.terminal = true
			o.seenUsage = true
			// Convert observed ASR audio milliseconds into fractional billed hours.
			o.deepSeekUnits = durationMS / 3_600_000.0
		}
	}
}

// apply transfers measured counters and completeness to the exclusively owned
// row. OpenAI cache counts are removed from inclusive input once, while the
// other protocol decoders already supply disjoint input buckets. A valid terminal
// reply remains successful if the caller cancels afterward; HTTP or protocol
// failures cannot become successful rows even when tokens were observed. Complete
// usage requires both input and output evidence at a terminal response, whereas
// interrupted streams preserve partial counters without implying zero expense.
func (o *systemUsageObserver) apply(row *usage.UsageLog, canceled error) {
	if o.deepSeekTool != "" {
		if row.SystemUsage.HTTPStatus >= 200 && row.SystemUsage.HTTPStatus < 300 && o.terminal && !o.failed && !o.truncated {
			row.SystemUsage.Outcome = "success"
			row.SystemUsage.UsageState = "complete"
			row.SystemUsage.DeepSeekUnits = o.deepSeekUnits
		} else if canceled != nil {
			row.SystemUsage.Outcome = "canceled"
		}
		return
	}
	row.InputTokens = max(o.tokens.InputTokens, 0)
	row.OutputTokens = max(o.tokens.OutputTokens, 0)
	row.CacheReadTokens = max(o.tokens.CacheReadInputTokens, 0)
	row.CacheCreationTokens = max(o.tokens.CacheCreationInputTokens, 0)
	if o.openAI {
		// OpenAI reports cache work inside aggregate input. The pricing row uses
		// disjoint buckets so cached input is charged once at its own rate.
		row.InputTokens = max(row.InputTokens-row.CacheReadTokens-row.CacheCreationTokens, 0)
	}
	row.CacheCreation5mTokens = max(o.tokens.CacheCreation5mTokens, 0)
	row.CacheCreation1hTokens = max(o.tokens.CacheCreation1hTokens, 0)
	row.ImageInputTokens = max(o.imageInput, 0)
	row.ImageOutputTokens = max(o.tokens.ImageOutputTokens, 0)
	row.ImageCount = o.imageCount
	if row.ImageUsage != nil && o.servedQuality != "" {
		row.ImageUsage.Quality = o.servedQuality
		row.ImageUsage.Source = "response"
	}
	if o.responseTier != "" {
		row.ServiceTier = &o.responseTier
	}
	if o.responseModel != "" {
		row.UpstreamResponseModel = &o.responseModel
	}
	if row.SystemUsage.HTTPStatus >= 200 && row.SystemUsage.HTTPStatus < 300 && o.terminal && !o.failed && !o.truncated {
		row.SystemUsage.Outcome = "success"
	} else if canceled != nil {
		row.SystemUsage.Outcome = "canceled"
	}
	if o.seenUsage {
		row.SystemUsage.UsageState = "partial"
		// A full JSON document can carry complete cost evidence without
		// proving that the requested operation succeeded.
		if (o.terminal || !o.sse && o.ended) && !o.truncated && o.seenInput && o.seenOutput {
			row.SystemUsage.UsageState = "complete"
		}
	}
}

// systemValidTokenCounts rejects malformed or negative generic token totals.
// A present zero remains valid evidence, while missing dimensions are retained
// separately by the observer and cannot establish complete usage.
func systemValidTokenCounts(value gjson.Result) bool {
	for _, key := range []string{"input_tokens", "prompt_tokens", "output_tokens", "completion_tokens"} {
		counter := value.Get(key)
		if counter.Exists() && (counter.Type != gjson.Number || counter.Int() < 0 || counter.Float() != float64(counter.Int())) {
			return false
		}
	}
	return true
}
