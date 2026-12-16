package openai

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	wire "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/upstream"
)

// images_json_response.go validates native Images JSON and converts buffered
// results into completed SSE events for clients that requested streaming.
// A successful HTTP status can contain a structured error or incomplete image
// data. The complete document and every data-array entry are validated before
// any completion is delivered, preventing an error document from becoming a
// successful image or a malformed later entry from following an earlier success.
//
// Image counts, dimensions, and usage come from the buffered document once.
// Delivery failure leaves those observations available for settlement because
// the upstream has already returned the complete result. Each data entry emits
// one completion, and the final completion carries total usage once. The caller
// stops waiting heartbeats before invoking this synchronous writer and owns
// response-body cleanup and terminal error presentation.

// WriteImagesJSONStreaming validates a standard Images document and emits one
// eventName completion per data entry. The caller supplies a completed bounded
// body, a stopped waiting heartbeat, and an output context with header callbacks.
// A structured upstream error or invalid document returns a typed image error
// before output so the executor can choose JSON or an in-stream error.
//
// Every entry needs a nonempty string URL or Base64 field. Counts and sizes are
// retained even after a client write fails; only the last completion includes
// total usage. Entries remain separate images as in the JSON data array, and
// converted events are not fed back into the billing counter.
func WriteImagesJSONStreaming(
	body []byte,
	resp *http.Response,
	c *upstream.OutputContext,
	options ImageResponseOptions,
	eventName string,
) (wire.ForwardUsage, int, []string, error) {
	doc, err := options.inspect(body)
	if err != nil {
		return wire.ForwardUsage{}, 0, nil, err
	}
	usage, observed := wire.ExtractNativeImageUsage(body)
	options.response().HasUsage = observed
	sizes := make([]string, 0, len(doc.Items))
	defaultSize := gjson.GetBytes(body, "size").String()
	for _, item := range doc.Items {
		size := gjson.GetBytes(item.Raw, "size").String()
		if size == "" {
			size = defaultSize
		}
		if size != "" {
			sizes = append(sizes, size)
		}
	}
	createdAt := gjson.GetBytes(body, "created").Int()
	if createdAt <= 0 {
		createdAt = time.Now().Unix()
	}
	payloads, err := imageCompletions(doc, options, eventName, createdAt)
	if err != nil {
		return usage, len(doc.Items), sizes, err
	}
	options.ResponseHeaders(c.Writer.Header(), resp.Header)
	c.Writer.Header().Del("Content-Length")
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")
	c.Status(http.StatusOK)
	flusher := c.Writer
	clientDisconnected := false
	// All images were observed before output began. Stop delivery on failure
	// while returning the whole document's count and usage for completion.
	for _, payload := range payloads {
		if !TryWriteImagesStreamEvent(c, options, flusher, &clientDisconnected, nil, eventName, payload) {
			break
		}
	}
	if !clientDisconnected {
		// The complete buffered result has already supplied accounting. The final
		// marker ends client parsing and carries no additional image or token usage.
		c.NextEvent(false, false)
		if _, err := fmt.Fprint(c.Writer, "data: [DONE]\n\n"); err == nil {
			flusher.Flush()
		}
	}
	return usage, len(doc.Items), sizes, nil
}

// imageCompletions resolves all URLs and validates the full series before
// delivery. Keep Base64 outside the metadata marshal to avoid two additional
// document-sized copies. Each event owns a compact JSON string value.
func imageCompletions(doc *upstream.ImageDocument, options ImageResponseOptions, eventName string, createdAt int64) ([][]byte, error) {
	budget := options.response()
	remaining := budget.ResponseLimitBytes
	payloads := make([][]byte, 0, len(doc.Items))
	for index, item := range doc.Items {
		meta := map[string]any{"type": eventName, "created_at": createdAt}
		for _, key := range []string{"background", "output_format", "quality", "size", "model", "url", "revised_prompt"} {
			value := gjson.GetBytes(item.Raw, key)
			if key == "url" || key == "revised_prompt" {
				if value.Type != gjson.String || value.Str == "" {
					continue
				}
			} else if !value.Exists() {
				value = gjson.GetBytes(doc.Body, key)
			}
			if value.Exists() {
				meta[key] = json.RawMessage(value.Raw)
			}
		}
		if index == len(doc.Items)-1 {
			if usage := gjson.GetBytes(doc.Body, "usage"); usage.IsObject() {
				meta["usage"] = json.RawMessage(usage.Raw)
			}
		}
		encoded := item.Encoded
		if len(encoded) == 0 && options.RequireBase64 {
			if options.FetchImage == nil {
				return nil, upstream.ImageDownloadFailure()
			}
			fetched, err := options.FetchImage(string(item.URL))
			if err != nil || strings.TrimSpace(fetched) == "" {
				return nil, upstream.ImageDownloadFailure()
			}
			encoded = []byte(fetched)
			if _, err := budget.CheckEncoded(encoded); err != nil {
				return nil, err
			}
		}
		header, err := json.Marshal(meta)
		if err != nil {
			return nil, imagesProtocolError("Failed to encode upstream image completion")
		}
		payload := header
		if len(encoded) > 0 {
			const prefix = `,"b64_json":`
			// Untrusted strings still require JSON quoting, including escaped line breaks.
			length := int64(len(header)) + int64(len(prefix)) + int64(len(encoded)) + 2
			if length > remaining {
				return nil, upstream.ImageOverflow("convert")
			}
			payload = make([]byte, 0, int(length))
			payload = append(payload, header[:len(header)-1]...)
			payload = append(payload, prefix...)
			if bytes.IndexFunc(encoded, needsImageEscape) < 0 {
				payload = append(payload, '"')
				payload = append(payload, encoded...)
				payload = append(payload, '"')
			} else {
				quoted, err := json.Marshal(string(encoded))
				if err != nil {
					return nil, err
				}
				payload = append(payload, quoted...)
			}
			payload = append(payload, '}')
		}
		remaining -= int64(len(payload))
		if remaining < 0 {
			return nil, upstream.ImageOverflow("convert")
		}
		payloads = append(payloads, payload)
	}
	return payloads, nil
}

// needsImageEscape excludes control, escape and non-ASCII characters from raw insertion.
func needsImageEscape(r rune) bool { return r < ' ' || r > '~' || r == '"' || r == '\\' }

// imagesProtocolError classifies invalid native responses as terminal image
// failures. The image loop ends these failures before another generation can run.
// The executor attaches request identity before presenting this failure.
func imagesProtocolError(message string) *OpenAIImagesUpstreamError {
	return &OpenAIImagesUpstreamError{
		StatusCode: http.StatusBadGateway,
		ErrorType:  "upstream_error",
		Code:       "invalid_upstream_response",
		Message:    message,
	}
}

// validImagesDataItem checks native image content fields before recording output.
// Both optional representations must be strings or null when present, and at
// least one must contain nonblank image data or a download URL.
func validImagesDataItem(image gjson.Result) bool {
	encoded := image.Get("b64_json")
	url := image.Get("url")
	return image.IsObject() &&
		(!encoded.Exists() || encoded.Type == gjson.String || encoded.Type == gjson.Null) &&
		(!url.Exists() || url.Type == gjson.String || url.Type == gjson.Null) &&
		(strings.TrimSpace(encoded.Str) != "" || strings.TrimSpace(url.Str) != "")
}
