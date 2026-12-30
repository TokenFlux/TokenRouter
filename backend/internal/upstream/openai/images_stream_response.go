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

	"github.com/tidwall/sjson"

	"github.com/TokenFlux/TokenRouter/internal/protocol/codec/images"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	wire "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
	"github.com/TokenFlux/TokenRouter/internal/protocol/wirejson"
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

// imageLineReader owns physical lines until the reader hands them to the
// consumer. A CR ends its line immediately, even at a network boundary.
type imageLineReader struct {
	reader *bufio.Reader
	skipLF bool
}

// ImagesStreamResult retains the validated native stream for JSON delivery.
type ImagesStreamResult struct{ images.StreamDecoder }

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
	data := make([]map[string]json.RawMessage, 0, len(r.Items))
	for _, file := range r.Items {
		fields := file.Fields
		item := map[string]json.RawMessage{}
		for _, key := range []string{"b64_json", "url", "revised_prompt", "size"} {
			if value, ok := fields[key]; ok {
				item[key] = value
			}
		}
		if strings.EqualFold(responseFormat, "url") && len(item["url"]) == 0 {
			item["url"], _ = json.Marshal("data:" + ir.ImageMIME(file.Format) + ";base64," + string(file.Encoded))
			delete(item, "b64_json")
		}
		data = append(data, item)
	}
	created := r.CreatedAt
	if created <= 0 {
		created = time.Now().Unix()
	}
	root := map[string]any{"created": created, "data": data}
	if len(r.Items) > 0 {
		for _, key := range []string{"background", "output_format", "quality", "size", "model", "safety_identifier"} {
			if value, ok := r.Items[0].Fields[key]; ok {
				root[key] = json.RawMessage(value)
			}
		}
	}
	if len(r.UsageRaw) > 0 {
		root["usage"] = json.RawMessage(r.UsageRaw)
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
		reader := newImageLineReader(resp.Body)
		for {
			line, err := reader.readLine(limit)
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
		event, err := result.Decode(sse.Frame{Event: eventName, Data: payload}, response.CheckEncoded, emit != nil)
		eventName = ""
		response.HasUsage = result.HasUsage
		if err != nil {
			if _, ok := errors.AsType[*upstream.ImageFailure](err); ok {
				return err
			}
			return upstream.InvalidImageResponse(err.Error())
		}
		if event.Done {
			finished = true
			return nil
		}
		if event.Failure {
			if event.NeedsType {
				payload, _ = sjson.SetBytes(payload, "type", event.Name)
			}
			if event.Name != "error" {
				if e := OpenAIImagesUpstreamErrorFromSSEPayload(payload); e != nil {
					return e
				}
			}
			value := wirejson.ParseView(payload)
			if inner := value.Get("error"); inner.IsObject() {
				value = inner
			}
			return OpenAIImagesUpstreamErrorFromGJSON(value, "")
		}
		if event.Duplicate || event.Preview && emit == nil {
			return nil
		}
		item := event.Item
		if len(item.Raw) > 0 {
			normalized := item.Raw
			// Buffered consumers own downloads and file validation for both
			// JSON and SSE. Only public delivery needs inline normalization.
			if len(item.Encoded) == 0 && (options.Consume == nil || emit != nil) {
				normalized, err = imageStreamBase64(item, options.FetchImage)
				if err != nil {
					return err
				}
			}
			if event.Nested {
				for key, value := range wirejson.ParseView(payload).Map() {
					if key != "item" && key != "output" {
						normalized, _ = sjson.SetRawBytes(normalized, key, []byte(value.Raw))
					}
				}
			}
			payload = normalized
		}
		if event.Nested || event.NeedsType {
			payload, _ = sjson.SetBytes(payload, "type", event.Name)
		}
		if int64(len(payload)) > limit {
			return upstream.ImageOverflow("convert")
		}
		if len(item.Raw) > 0 {
			if event.Nested || len(item.Encoded) == 0 {
				item, err = images.DecodeItem(payload)
				if err != nil {
					return upstream.InvalidImageResponse(err.Error())
				}
				if _, err := response.CheckEncoded(item.Encoded); err != nil {
					return err
				}
			}
			if !event.Preview {
				retained += int64(len(payload))
				if retained > limit {
					return upstream.ImageOverflow("convert")
				}
				result.Append(item)
			}
		}
		if emit != nil {
			emit(event.Name, payload)
		}
		return nil
	}
	for !finished {
		select {
		case <-ctx.Done():
			if options.OnInterrupted != nil {
				options.OnInterrupted()
			}
			return result, ctx.Err()
		case <-idleC:
			if time.Since(time.Unix(0, lastRead.Load())) >= idle {
				if options.OnInterrupted != nil {
					options.OnInterrupted()
				}
				return result, imagesProtocolError("Upstream image stream timed out")
			}
		case <-heartbeatC:
			heartbeat()
		case line, ok := <-lines:
			if !ok {
				// EOF is accepted only between frames. Retaining a partial JSON event
				// would otherwise turn a truncated response into a successful image.
				if len(data) > 0 {
					if options.OnInterrupted != nil {
						options.OnInterrupted()
					}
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
				if options.OnInterrupted != nil {
					options.OnInterrupted()
				}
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
	return result, upstream.RequireImageCount(options.ExpectedImages, min(result.Counter.Count(), len(result.Items)))
}

// imageStreamBase64 retrieves a URL-only payload after recording the completion.
func imageStreamBase64(image images.Item, fetch func(string) (string, error)) ([]byte, error) {
	if fetch == nil {
		return nil, upstream.ImageDownloadFailure()
	}
	encoded, err := fetch(string(image.URL))
	if err != nil || strings.TrimSpace(encoded) == "" {
		return nil, upstream.ImageDownloadFailure()
	}
	return sjson.SetBytes(image.Raw, "b64_json", encoded)
}

// ReadImagesBufferedResponse returns JSON for native JSON or SSE responses
// destined for HTTP delivery or provider previews. The caller owns response
// closure and checks HTTP status before invoking this reader.
func ReadImagesBufferedResponse(ctx context.Context, resp *http.Response, options ImageResponseOptions, responseFormat string) ([]byte, ImagesStreamResult, error) {
	if !IsEventStreamResponse(resp.Header) {
		body, err := options.read(resp)
		var doc *images.Document
		if err == nil {
			doc, err = options.inspect(body)
		}
		if err == nil {
			err = upstream.RequireImageCount(options.ExpectedImages, len(doc.Items))
		}
		if err == nil {
			body, _, err = validateGIFImagesResponse(doc, options)
		}
		return body, ImagesStreamResult{}, err
	}
	result, err := ReadImagesSSE(ctx, resp, options, nil, nil)
	if err != nil {
		return nil, result, err
	}
	body, err := result.JSON(responseFormat)
	if err != nil {
		return nil, result, err
	}
	// Files were validated during observation. The generated envelope still
	// needs its own limit after URL-format and usage expansion.
	if int64(len(body)) > imageResponseReadLimit(options) {
		return nil, result, upstream.ImageOverflow("convert")
	}
	if result.HasGIF || options.ExpectedGIF {
		doc, inspectErr := options.inspect(body)
		if inspectErr != nil {
			return nil, result, inspectErr
		}
		body, result.Usage.ImageFrameCount, err = validateGIFImagesResponse(doc, options)
	}
	return body, result, err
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
	var result ImagesStreamResult
	result.Counter = wire.NewOpenAIImageOutputCounter()
	doc, err := options.inspect(body)
	if err != nil {
		return result, err
	}
	result.Counter.AddJSONResponse(body)
	result.Usage, result.HasUsage, result.UsageRaw = doc.Usage, doc.HasUsage, doc.UsageRaw
	result.CreatedAt = doc.CreatedAt
	if err := upstream.RequireImageCount(options.ExpectedImages, len(doc.Items)); err != nil {
		return result, err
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
		item, err := images.DecodeItem(payload)
		if err != nil {
			return result, upstream.InvalidImageResponse(err.Error())
		}
		result.Append(item)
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

func newImageLineReader(r io.Reader) *imageLineReader {
	return &imageLineReader{reader: bufio.NewReader(r)}
}

// imageLineEnd reports the byte after one LF, CR or CRLF delimiter.
// Zero means the current fragment contains no complete physical line.
func imageLineEnd(data []byte) int {
	// Search in bounded blocks so bare CR streams remain linear even
	// when there is no LF in the remaining input.
	const blockSize = 4 << 10
	for start := 0; start < len(data); {
		end := start + min(len(data)-start, blockSize)
		chunk := data[start:end]
		lf := bytes.IndexByte(chunk, '\n')
		if lf >= 0 {
			chunk = chunk[:lf]
		}
		if cr := bytes.IndexByte(chunk, '\r'); cr >= 0 {
			next := start + cr + 1
			if next < len(data) && data[next] == '\n' {
				return next + 1
			}
			return next
		}
		if lf >= 0 {
			return start + lf + 1
		}
		start = end
	}
	return 0
}

// readLine bounds allocation even when the upstream never terminates
// a line. The data prefix and line endings are outside the JSON budget.
func (r *imageLineReader) readLine(limit int64) ([]byte, error) {
	var storage bytes.Buffer
	var readErr error
	for {
		if r.reader.Buffered() == 0 {
			if _, err := r.reader.Peek(1); err != nil {
				readErr = err
				break
			}
		}
		fragment, _ := r.reader.Peek(r.reader.Buffered())
		if r.skipLF {
			r.skipLF = false
			if fragment[0] == '\n' {
				_, _ = r.reader.Discard(1)
				continue
			}
		}
		end := imageLineEnd(fragment)
		if end > 0 {
			r.skipLF = end == len(fragment) && fragment[end-1] == '\r'
			fragment = fragment[:end]
		} else if storage.Len() == 0 {
			// Include framing when the file is an exact power of two.
			const framingBytes = 128
			storage.Grow(r.reader.Size() + framingBytes)
		}
		_, _ = storage.Write(fragment)
		_, _ = r.reader.Discard(len(fragment))
		// A split prefix such as "data" is not chargeable payload yet.
		if end > 0 || int64(storage.Len()-len("data: ")) > limit {
			break
		}
	}
	line := storage.Bytes()
	payload := bytes.TrimRight(line, "\r\n")
	if rest, ok := bytes.CutPrefix(payload, []byte("data:")); ok {
		payload = bytes.TrimPrefix(rest, []byte(" "))
	}
	if int64(len(payload)) > limit {
		return line, upstream.ImageOverflow("event")
	}
	return line, readErr
}
