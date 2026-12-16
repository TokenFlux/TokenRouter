package openai

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	wire "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// images_stream_response.go collects native Images events and delivers complete
// frames to streaming or buffered consumers. The same reader serves gateway,
// creative, and provider-test requests so an endpoint's transport capability
// does not change which completion and failure evidence those callers observe.
// Completed images are counted before URL delivery conversion, and cumulative
// usage observations replace earlier observations instead of being added.
//
// A bounded reader goroutine keeps upstream arrival separate from downstream
// output and heartbeat timers. The caller closes the response body immediately
// after return to release a pending scan. Partial images never enter the final
// JSON result, and buffered consumers skip preview validation and downloads.
// Errors and truncated streams retain observed completions for settlement,
// while callers choose whether their own output has been committed.

// ImagesStreamResult retains completed image fields and upstream accounting.
// Images contain only completed outputs; Counter observes their original fields
// before URL conversion, while Usage and UsageRaw track cumulative usage.
type ImagesStreamResult struct {
	Images    []map[string][]byte            // borrowed completed image payload fields
	Counter   *wire.OpenAIImageOutputCounter // distinct upstream image observations
	Usage     wire.ForwardUsage              // cumulative observed token usage
	UsageRaw  json.RawMessage                // latest upstream usage object
	CreatedAt int64                          // first completed creation timestamp
}

// imagesReadLine transfers one bounded line to the synchronous event consumer.
type imagesReadLine struct {
	line []byte // owned physical SSE line, including its delimiter
	err  error  // terminal read error
}

// JSON constructs a buffered Images response from retained completion events.
// URL format uses the existing data-URL convention when only Base64 is available.
// Callers check the reader error before delivering this document to a client.
//
// Per-image encoded content, revised prompts, and sizes remain separate, while
// other response metadata comes from the first completed image. The latest raw
// usage object describes the request and is attached once to the response.
// A missing positive creation timestamp uses the current Unix time. Existing
// upstream URLs remain usable when the client requests URL output; Base64-only
// entries use data URLs.
func (r ImagesStreamResult) JSON(responseFormat string) ([]byte, error) {
	data := make([]map[string]json.RawMessage, 0, len(r.Images))
	for _, fields := range r.Images {
		item := map[string]json.RawMessage{}
		for _, key := range []string{"b64_json", "url", "revised_prompt", "size"} {
			if value, ok := fields[key]; ok {
				item[key] = value
			}
		}
		if strings.EqualFold(responseFormat, "url") && len(item["url"]) == 0 {
			var encoded, format string
			_ = json.Unmarshal(fields["b64_json"], &encoded)
			_ = json.Unmarshal(fields["output_format"], &format)
			item["url"], _ = json.Marshal("data:" + OpenAIImageOutputMIMEType(format) + ";base64," + encoded)
			delete(item, "b64_json")
		}
		data = append(data, item)
	}
	created := r.CreatedAt
	if created <= 0 {
		created = time.Now().Unix()
	}
	root := map[string]any{"created": created, "data": data}
	if len(r.Images) > 0 {
		for _, key := range []string{"background", "output_format", "quality", "size", "model", "safety_identifier"} {
			if value, ok := r.Images[0][key]; ok {
				root[key] = json.RawMessage(value)
			}
		}
	}
	if len(r.UsageRaw) > 0 {
		root["usage"] = r.UsageRaw
	}
	return json.Marshal(root)
}

// ReadImagesSSE consumes native Images events and optionally emits normalized
// frames and heartbeats. ExpectedImages defaults to one; ReadLimit bounds each
// frame and the retained completed-image payloads. Emit callbacks remain on the
// calling goroutine and must absorb client write errors when draining is needed.
// A nil emit skips preview image fields and downloads while retaining frame
// validation, error detection, and cumulative usage observations.
//
// Completion accounting precedes URL downloads and downstream delivery, so
// delivery failures do not erase generated-image evidence. Repeated completions
// update usage but emit and retain each image once. A successful finish requires
// the requested count and complete frames; an error event or a failed read is
// terminal even after some images have arrived. The caller owns resp.Body and
// closes it on every return, including cancellation and idle timeout.
func ReadImagesSSE(ctx context.Context, resp *http.Response, options ImageResponseOptions, emit func(string, []byte), heartbeat func()) (result ImagesStreamResult, failure error) {
	result.Counter = wire.NewOpenAIImageOutputCounter()
	limit := imageResponseReadLimit(options)
	expected := max(1, options.ExpectedImages)
	lines := make(chan imagesReadLine)
	response := options.response()
	done := make(chan struct{})
	defer close(done)
	var lastRead atomic.Int64
	lastRead.Store(time.Now().UnixNano())
	// A bounded queue leaves parsing and output on one goroutine. Closing done
	// releases queued sends; the response owner closes Body to interrupt scanning.
	go func() {
		defer close(lines)
		reader := bufio.NewReader(resp.Body)
		for {
			line, err := readImageLine(reader, limit)
			if len(line) > 0 || err != nil && err != io.EOF {
				lastRead.Store(time.Now().UnixNano())
				select {
				case lines <- imagesReadLine{line: line, err: err}:
				case <-done:
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	var idle, keepalive time.Duration
	if options.StreamInterval != nil {
		idle = options.StreamInterval()
	}
	if options.KeepaliveInterval != nil && heartbeat != nil {
		keepalive = options.KeepaliveInterval()
	}
	var idleC, heartbeatC <-chan time.Time
	if idle > 0 {
		ticker := time.NewTicker(idle)
		defer ticker.Stop()
		idleC = ticker.C
	}
	if keepalive > 0 {
		ticker := time.NewTicker(keepalive)
		defer ticker.Stop()
		heartbeatC = ticker.C
	}
	var data, plainJSON []byte
	seenSSE := false
	eventName := ""
	retained := int64(0)
	finished := false
	process := func() error {
		if len(data) == 0 {
			eventName = ""
			return nil
		}
		payload := bytes.TrimSpace(data)
		data = nil
		name := eventName
		eventName = ""
		if string(payload) == "[DONE]" {
			finished = true
			return nil
		}
		if len(payload) == 0 || payload[0] != '{' || !gjson.ValidBytes(payload) {
			return upstream.InvalidImageResponse("Upstream image stream contains invalid JSON")
		}
		// An SSE error label remains authoritative when the payload's type names
		// an error category, such as server_error, rather than the event family.
		if name != "error" {
			if kind := gjson.GetBytes(payload, "type").String(); kind != "" {
				name = kind
			} else if name != "" {
				payload, _ = sjson.SetBytes(payload, "type", name)
			}
		}
		root := gjson.ParseBytes(payload)
		if wire.MergeImageResponseUsage(&result.Usage, payload) {
			response.HasUsage = true
		}
		if usage := root.Get("usage"); usage.IsObject() {
			result.UsageRaw = json.RawMessage(usage.Raw)
		}
		if eventErr := OpenAIImagesUpstreamErrorFromSSEPayload(payload); eventErr != nil && name != "error" {
			return eventErr
		}
		if name == "error" || root.Get("error").IsObject() {
			value := root.Get("error")
			if !value.IsObject() {
				value = root
			}
			return OpenAIImagesUpstreamErrorFromGJSON(value, "")
		}
		completed := name == "image_generation.completed" || name == "image_edit.completed"
		partial := name == "image_generation.partial_image" || name == "image_edit.partial_image"
		if completed || partial {
			image := root
			if item := root.Get("item"); item.IsObject() {
				image = item
			} else if item := root.Get("output"); item.IsObject() {
				image = item
			}
			if _, err := response.CheckEncoded([]byte(image.Get("b64_json").Str)); err != nil {
				return err
			}
			if partial && emit == nil {
				return nil
			}
			if !validImagesDataItem(image) {
				return upstream.InvalidImageResponse("Upstream image event contains no image data")
			}
			// The event label and validated image fields establish completion here.
			// Only an existing image identity may suppress delivery, not generic event filters.
			if completed && !result.Counter.AddCompletedImage(image) {
				return nil
			}
			// Observe generated output before fetching its delivery bytes. A failed
			// public URL download must not cause another generation or erase accounting.
			normalized := payload
			if image.Raw != root.Raw || strings.TrimSpace(image.Get("b64_json").Str) == "" {
				var err error
				normalized, err = imageStreamBase64(image, options.FetchImage)
				if err != nil {
					return err
				}
			}
			if image.Raw != root.Raw {
				for key, value := range root.Map() {
					if key != "item" && key != "output" {
						normalized, _ = sjson.SetRawBytes(normalized, key, []byte(value.Raw))
					}
				}
			}
			if image.Raw != root.Raw || root.Get("type").Str != name {
				normalized, _ = sjson.SetBytes(normalized, "type", name)
			}
			payload = normalized
			if int64(len(payload)) > limit {
				return upstream.ImageOverflow("convert")
			}
			if image.Get("b64_json").Str == "" {
				if _, err := response.CheckEncoded([]byte(gjson.GetBytes(payload, "b64_json").Str)); err != nil {
					return err
				}
			}
			if completed {
				retained += int64(len(payload))
				if retained > limit {
					return upstream.ImageOverflow("convert")
				}
				if err := result.retainCompletion(payload); err != nil {
					return err
				}
				if result.CreatedAt == 0 {
					result.CreatedAt = gjson.GetBytes(payload, "created_at").Int()
				}
			}
		}
		if emit != nil {
			emit(name, payload)
		}
		return nil
	}
	for !finished {
		select {
		case <-ctx.Done():
			return result, ctx.Err()
		case <-idleC:
			if time.Since(time.Unix(0, lastRead.Load())) >= idle {
				return result, imagesProtocolError("Upstream image stream timed out")
			}
		case <-heartbeatC:
			heartbeat()
		case line, ok := <-lines:
			if !ok {
				// EOF is accepted only between frames. Retaining a partial JSON event
				// would otherwise turn a truncated response into a successful image.
				if len(data) > 0 {
					return result, upstream.InvalidImageResponse("Upstream image stream ended within an event")
				}
				finished = true
				continue
			}
			response.BytesRead += int64(len(line.line))
			if failure, ok := errors.AsType[*upstream.ImageFailure](line.err); ok {
				return result, failure
			}
			if line.err != nil && line.err != io.EOF {
				if errors.Is(line.err, context.Canceled) || errors.Is(line.err, context.DeadlineExceeded) {
					return result, line.err
				}
				return result, imagesProtocolError("Failed to read upstream image stream")
			}
			raw := bytes.TrimRight(line.line, "\r\n")
			if len(plainJSON) > 0 || (!seenSSE && bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{"))) {
				if int64(len(plainJSON)+len(line.line)) > limit {
					return result, upstream.ImageOverflow("read")
				}
				plainJSON = append(plainJSON, line.line...)
				continue
			}
			if len(bytes.TrimSpace(raw)) == 0 {
				if err := process(); err != nil {
					return result, err
				}
			} else if value, ok := bytes.CutPrefix(raw, []byte("data:")); ok {
				seenSSE = true
				value = bytes.TrimLeft(value, " \t")
				if len(data) > 0 {
					if int64(len(data))+1+int64(len(value)) > limit {
						return result, upstream.ImageOverflow("event")
					}
					data = append(data, '\n')
					data = append(data, value...)
				} else {
					// A physical frame owns its line buffer, so single-line Base64 data
					// can pass straight through without a second full-sized allocation.
					data = value
				}
			} else if value, ok := wire.ExtractSSEEventLine(string(raw)); ok {
				seenSSE = true
				eventName = value
			}
		}
	}
	if len(plainJSON) > 0 {
		return readImagesMislabeledJSON(plainJSON, options, emit)
	}
	if result.Counter.Count() < expected || len(result.Images) < expected {
		return result, imagesProtocolError("Upstream image stream ended before all requested images completed")
	}
	return result, nil
}

// imageStreamBase64 supplies encoded image data required by Images SSE events.
// Existing Base64 is retained. URL-only results require the caller's protected
// downloader, and a missing or failed download is a terminal delivery error.
func imageStreamBase64(image gjson.Result, fetch func(string) (string, error)) ([]byte, error) {
	if strings.TrimSpace(image.Get("b64_json").String()) != "" {
		return []byte(image.Raw), nil
	}
	if fetch == nil {
		return nil, upstream.ImageDownloadFailure()
	}
	encoded, err := fetch(image.Get("url").String())
	if err != nil || strings.TrimSpace(encoded) == "" {
		return nil, upstream.ImageDownloadFailure()
	}
	return sjson.SetBytes([]byte(image.Raw), "b64_json", encoded)
}

// ReadImagesBufferedResponse returns JSON for native JSON or SSE responses
// destined for HTTP delivery or provider previews. The caller owns response
// closure and checks HTTP status before invoking this reader.
func ReadImagesBufferedResponse(ctx context.Context, resp *http.Response, options ImageResponseOptions, responseFormat string) ([]byte, ImagesStreamResult, error) {
	if !IsEventStreamResponse(resp.Header) {
		body, err := options.read(resp)
		if err == nil {
			_, err = options.inspect(body)
		}
		if err == nil {
			body, _, err = validateGIFImagesResponse(body, options)
		}
		return body, ImagesStreamResult{}, err
	}
	result, err := ReadImagesSSE(ctx, resp, options, nil, nil)
	if err != nil {
		return nil, result, err
	}
	body, err := result.JSON(responseFormat)
	if err == nil {
		doc, checkErr := options.inspect(body)
		if checkErr != nil {
			return nil, result, checkErr
		}
		if doc.HasGIF || options.ExpectedGIF {
			body, result.Usage.ImageFrameCount, err = validateGIFImagesResponse(body, options)
			if err == nil {
				_, err = options.inspect(body)
			}
		}
	}
	return body, result, err
}

// completionDocument borrows the original validated event fields. Each event
// has passed the per-file check and all retained events share a byte budget.
// A consumer sees only final images after the complete stream succeeds.
func (r *ImagesStreamResult) completionDocument() *upstream.ImageDocument {
	doc := &upstream.ImageDocument{CreatedAt: r.CreatedAt}
	for i, fields := range r.Images {
		if i == 0 {
			doc.Model = string(upstream.ImageJSONString(fields["model"]))
		}
		doc.Items = append(doc.Items, upstream.ImageItemFromFields(fields))
	}
	return doc
}

// readImagesMislabeledJSON converts a complete JSON document mislabeled as SSE.
// Validation finishes before emission, and accounting observes the document
// before URL conversion. Buffered callers receive the same completed entries;
// streaming callers receive normalized events through the optional emit callback.
//
// Every image is validated before any download starts, and all downloads finish
// before an event is emitted. Download failure therefore retains the original
// document's image count and usage while delivering no partial success. The
// retained normalized payloads share the response byte budget with native SSE
// aggregation so URL expansion cannot bypass its memory bound.
func readImagesMislabeledJSON(body []byte, options ImageResponseOptions, emit func(string, []byte)) (ImagesStreamResult, error) {
	result := ImagesStreamResult{Counter: wire.NewOpenAIImageOutputCounter()}
	doc, err := options.inspect(body)
	if err != nil {
		return result, err
	}
	result.Counter.AddJSONResponse(body)
	options.response().HasUsage = wire.MergeImageResponseUsage(&result.Usage, body)
	result.CreatedAt = gjson.GetBytes(body, "created").Int()
	if usage := gjson.GetBytes(body, "usage"); usage.IsObject() {
		result.UsageRaw = json.RawMessage(usage.Raw)
	}
	eventName := "image_generation.completed"
	if options.EventPrefix == "image_edit" {
		eventName = "image_edit.completed"
	}
	options.RequireBase64 = true
	payloads, err := imageCompletions(doc, options, eventName, result.CreatedAt)
	if err != nil {
		return result, err
	}
	for _, payload := range payloads {
		if err := result.retainCompletion(payload); err != nil {
			return result, err
		}
	}
	if len(result.Images) < max(1, options.ExpectedImages) {
		return result, imagesProtocolError("Upstream image JSON contains fewer images than requested")
	}
	for _, payload := range payloads {
		if emit != nil {
			emit(eventName, payload)
		}
	}
	return result, nil
}

// imageResponseReadLimit returns the configured positive image response budget.
func imageResponseReadLimit(options ImageResponseOptions) int64 {
	return options.response().ResponseLimitBytes
}

// readImageLine bounds allocation even when the upstream never terminates
// a line. The data prefix and CRLF are framing, outside the JSON byte budget.
func readImageLine(reader *bufio.Reader, limit int64) ([]byte, error) {
	var line []byte
	for {
		fragment, err := reader.ReadSlice('\n')
		line = append(line, fragment...)
		payload := bytes.TrimSuffix(bytes.TrimSuffix(line, []byte("\n")), []byte("\r"))
		if rest, ok := bytes.CutPrefix(payload, []byte("data:")); ok {
			payload = bytes.TrimPrefix(rest, []byte(" "))
		}
		if int64(len(payload)) > limit {
			return line, upstream.ImageOverflow("event")
		}
		if err != bufio.ErrBufferFull {
			return line, err
		}
	}
}

// retainCompletion indexes only fields needed by buffered delivery. Spans
// borrow the immutable event until aggregation completes.
func (r *ImagesStreamResult) retainCompletion(payload []byte) error {
	fields, err := upstream.ImageJSONFields(payload, "b64_json", "url", "revised_prompt", "size", "background", "output_format", "quality", "model", "safety_identifier")
	if err != nil {
		return err
	}
	r.Images = append(r.Images, fields)
	return nil
}
