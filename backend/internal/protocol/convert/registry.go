package convert

import (
	"fmt"

	"github.com/TokenFlux/TokenRouter/internal/protocol"
	"github.com/TokenFlux/TokenRouter/internal/protocol/codec/chat"
	"github.com/TokenFlux/TokenRouter/internal/protocol/codec/messages"
	"github.com/TokenFlux/TokenRouter/internal/protocol/codec/responses"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
	"github.com/TokenFlux/TokenRouter/internal/protocol/sse"
)

// registry.go defines the consumer-owned clientCodec and upstreamCodec
// interfaces and binds protocol identifiers to concrete codec implementations
// through explicit lookup tables without package init side effects. Keeping
// interface ownership inside convert lets leaf codec packages return their own
// concrete StreamDecoder and StreamEncoder structs without circular imports.

var (
	// clientCodecs and upstreamCodecs register the active Stage 1 text protocol
	// codecs explicitly so Exchange and mockupstream resolve codecs without init.
	clientCodecs = map[protocol.ProtocolID]clientCodec{
		protocol.ProtocolAnthropicMessages:     messagesCodecAdapter{},
		protocol.ProtocolOpenAIResponses:       responsesCodecAdapter{},
		protocol.ProtocolOpenAIChatCompletions: chatCodecAdapter{},
	}
	upstreamCodecs = map[protocol.ProtocolID]upstreamCodec{
		protocol.ProtocolAnthropicMessages:     messagesCodecAdapter{},
		protocol.ProtocolOpenAIResponses:       responsesCodecAdapter{},
		protocol.ProtocolOpenAIChatCompletions: chatCodecAdapter{},
	}
)

// StreamDecoder incrementally decodes upstream SSE frames into canonical sequential IR events.
type StreamDecoder interface {
	// Decode parses one upstream SSE frame into zero or more sequential IR events.
	Decode(frame sse.Frame) ([]ir.Event, error)
	// Close flushes trailing events at EOF when cause is nil or emits abnormal
	// part closures and a terminal EventError when cause is non-nil.
	Close(cause error) []ir.Event
}

// StreamEncoder incrementally encodes canonical sequential IR events into client SSE frames.
type StreamEncoder interface {
	// Encode converts one sequential IR event into zero or more client SSE frames
	// alongside any incurred information-loss records.
	Encode(event ir.Event) ([]sse.Frame, []ir.Loss, error)
}

// clientCodec defines the request-decoding and response-encoding half required
// for a wire protocol to act on the client-facing side of an Exchange.
type clientCodec interface {
	// DecodeRequest parses a raw client request JSON body into a validated ir.Request.
	DecodeRequest(body []byte) (*ir.Request, error)
	// EncodeResponse serializes a buffered ir.Response into client wire JSON bytes.
	EncodeResponse(resp *ir.Response, view ClientView) ([]byte, []ir.Loss, error)
	// NewStreamEncoder allocates a per-stream encoder configured with view.
	NewStreamEncoder(view ClientView) StreamEncoder
}

// upstreamCodec defines the request-encoding and response-decoding half required
// for a wire protocol to act on the upstream-facing side of an Exchange.
type upstreamCodec interface {
	// EncodeRequest serializes req into deterministic upstream wire JSON bytes under dialect.
	EncodeRequest(req *ir.Request, dialect Dialect) ([]byte, []ir.Loss, error)
	// DecodeResponse parses a buffered upstream JSON response body into an ir.Response.
	DecodeResponse(body []byte) (*ir.Response, error)
	// NewStreamDecoder allocates a per-stream decoder for upstream SSE frames.
	NewStreamDecoder() StreamDecoder
}

// messagesCodecAdapter bridges messages.Codec concrete stream types to convert interfaces.
type messagesCodecAdapter struct {
	messages.Codec // embedded stateless Anthropic Messages codec
}

// responsesCodecAdapter bridges responses.Codec concrete stream types to convert interfaces.
type responsesCodecAdapter struct {
	responses.Codec // embedded stateless OpenAI Responses codec
}

// chatCodecAdapter bridges chat.Codec concrete stream types to convert interfaces.
type chatCodecAdapter struct {
	chat.Codec // embedded stateless OpenAI Chat Completions codec
}

// NewStreamDecoder allocates a fresh Anthropic Messages upstream StreamDecoder.
func (messagesCodecAdapter) NewStreamDecoder() StreamDecoder {
	return messages.NewStreamDecoder()
}

// NewStreamEncoder allocates a fresh Anthropic Messages client StreamEncoder bound to view.
func (messagesCodecAdapter) NewStreamEncoder(view ClientView) StreamEncoder {
	return messages.NewStreamEncoder(view)
}

// NewStreamDecoder allocates a fresh OpenAI Responses upstream StreamDecoder.
func (responsesCodecAdapter) NewStreamDecoder() StreamDecoder {
	return responses.NewStreamDecoder()
}

// NewStreamEncoder allocates a fresh OpenAI Responses client StreamEncoder bound to view.
func (responsesCodecAdapter) NewStreamEncoder(view ClientView) StreamEncoder {
	return responses.NewStreamEncoder(view)
}

// NewStreamDecoder allocates a fresh OpenAI Chat Completions upstream StreamDecoder.
func (chatCodecAdapter) NewStreamDecoder() StreamDecoder {
	return chat.NewStreamDecoder()
}

// NewStreamEncoder allocates a fresh OpenAI Chat Completions client StreamEncoder bound to view.
func (chatCodecAdapter) NewStreamEncoder(view ClientView) StreamEncoder {
	return chat.NewStreamEncoder(view)
}

// HasClientCodec reports whether proto has a registered client-side codec in convert.
func HasClientCodec(proto protocol.ProtocolID) bool {
	_, ok := clientCodecs[proto]
	return ok
}

// HasUpstreamCodec reports whether proto has a registered upstream-side codec in convert.
func HasUpstreamCodec(proto protocol.ProtocolID) bool {
	_, ok := upstreamCodecs[proto]
	return ok
}

// DecodeRequest parses a raw JSON request body into a validated ir.Request
// using the registered client codec for proto. Unregistered protocol
// identifiers or malformed wire payloads return a descriptive error.
func DecodeRequest(proto protocol.ProtocolID, body []byte) (*ir.Request, error) {
	c, err := lookupClientCodec(proto)
	if err != nil {
		return nil, err
	}
	return c.DecodeRequest(body)
}

// EncodeRequest serializes req into deterministic target wire JSON bytes using
// the registered upstream codec for proto under dialect. Unregistered protocol
// identifiers or invalid IR trees return an error without partial output.
func EncodeRequest(proto protocol.ProtocolID, req *ir.Request, dialect Dialect) ([]byte, []ir.Loss, error) {
	u, err := lookupUpstreamCodec(proto)
	if err != nil {
		return nil, nil, err
	}
	return u.EncodeRequest(req, dialect)
}

// DecodeResponse parses a buffered upstream JSON response body into a validated
// ir.Response using the registered upstream codec for proto. Unregistered
// protocol identifiers or malformed response payloads return an error.
func DecodeResponse(proto protocol.ProtocolID, body []byte) (*ir.Response, error) {
	u, err := lookupUpstreamCodec(proto)
	if err != nil {
		return nil, err
	}
	return u.DecodeResponse(body)
}

// EncodeResponse serializes resp into deterministic client wire JSON bytes
// using the registered client codec for proto and view. Unregistered protocol
// identifiers or nil responses return a descriptive error.
func EncodeResponse(proto protocol.ProtocolID, resp *ir.Response, view ClientView) ([]byte, []ir.Loss, error) {
	c, err := lookupClientCodec(proto)
	if err != nil {
		return nil, nil, err
	}
	return c.EncodeResponse(resp, view)
}

// NewStreamDecoder allocates a fresh stateful upstream StreamDecoder instance
// for proto so callers can incrementally decode SSE frames. Unregistered
// protocol identifiers return a descriptive lookup error instead of a nil
// interface value.
func NewStreamDecoder(proto protocol.ProtocolID) (StreamDecoder, error) {
	u, err := lookupUpstreamCodec(proto)
	if err != nil {
		return nil, err
	}
	return u.NewStreamDecoder(), nil
}

// NewStreamEncoder allocates a fresh stateful client StreamEncoder for proto
// configured with view. Unregistered protocol identifiers return a descriptive
// lookup error instead of a nil interface value.
func NewStreamEncoder(proto protocol.ProtocolID, view ClientView) (StreamEncoder, error) {
	c, err := lookupClientCodec(proto)
	if err != nil {
		return nil, err
	}
	return c.NewStreamEncoder(view), nil
}

// lookupClientCodec retrieves the registered clientCodec for proto or returns an error.
func lookupClientCodec(proto protocol.ProtocolID) (clientCodec, error) {
	c, ok := clientCodecs[proto]
	if !ok {
		return nil, fmt.Errorf("convert: unsupported client protocol %q", proto)
	}
	return c, nil
}

// lookupUpstreamCodec retrieves the registered upstreamCodec for proto or returns an error.
func lookupUpstreamCodec(proto protocol.ProtocolID) (upstreamCodec, error) {
	u, ok := upstreamCodecs[proto]
	if !ok {
		return nil, fmt.Errorf("convert: unsupported upstream protocol %q", proto)
	}
	return u, nil
}
