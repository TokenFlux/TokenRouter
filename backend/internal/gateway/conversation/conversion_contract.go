package conversation

import (
	"context"
	"encoding/json"
	"time"

	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/protocol/convert"
	"github.com/TokenFlux/TokenRouter/internal/protocol/ir"
)

// conversion_contract.go defines adapter operations and upstream response
// handles for sending OpenAI and Gemini client requests through Anthropic,
// Vertex, and Bedrock Messages targets. Conversion always requests an upstream
// stream, then selects event output or buffered JSON using the client's
// original stream setting while delegating transport, credentials, and health
// checks to ports.

// ConversionInput selects provider preparation rules and optional out-of-band
// client metadata before the converted request is exchanged.
type ConversionInput struct {
	OAuth   bool // OAuth mimic eligibility
	Bedrock bool // AWS Bedrock route and EventStream mode
	// ClientModel and MappedModel supply URL-routed logical and group-mapped
	// model names when the raw client JSON omits a top-level model field.
	ClientModel  string // out-of-band requested client model name
	MappedModel  string // out-of-band group-mapped model name
	ClientStream *bool  // out-of-band client streaming mode override
}

// Response holds upstream HTTP response metadata and the transport close callback.
type Response struct {
	StatusCode int // upstream HTTP status
	// Close releases the exchange response resource. Successful exchange adapters
	// provide this callback because conversion defers it before consuming the response.
	Close func()
}

// messagesExchange owns the IR dialect, transport and ordered observations
// for a single converted call, independent of the provider's auth scheme.
type messagesExchange interface {
	ConversionRuntime() ir.Runtime
	WriteClientError(int, string, string)
	Mimic(context.Context, []byte, json.RawMessage, string) []byte
	Send(context.Context) (Response, error)
	ReadRejection() ([]byte, string)
	IsSignatureError(context.Context, []byte) bool
	ObserveSignatureRetry(int, []byte, string)
	ClientEffort([]byte, bool, string, string) *string
	ThinkingFallback(*string, []byte, string) *string
	ReadConverted(context.Context, *convert.Exchange, bool, string, string, *string, time.Time) (*gatewayexecution.NativeResult, error)
}

// MessagesTarget owns a selected provider's preparation and rejection policy.
// The runner retains closure of the first response through signature recovery.
type MessagesTarget interface {
	messagesExchange
	Open(context.Context, MessagesConversion, bool) error
	Prepare(context.Context, []byte, string, bool) ([]byte, error)
	Reject(context.Context, int, string, []byte, string) error
}

// NativeMessages supplies Anthropic, Vertex and Bedrock policy. These three
// targets share credential ordering, cache placement and health precedence.
// Compatible endpoints supply their own implementations of those stages.
type NativeMessages interface {
	messagesExchange
	NormalizeResponses([]byte) ([]byte, bool, error)
	ResolveModel(context.Context, string) (string, error)
	ResolveDialect(context.Context, string, []byte) (ir.Dialect, bool, error)
	ModelNotice(string, string, string, bool)
	Credential(context.Context) error
	CachePolicy(context.Context, []byte, string) []byte
	Build(context.Context, []byte, string, bool, bool) ([]byte, error)
	Health(context.Context, int, []byte, string) failover.ErrorDecision
	Failover(int, string, []byte, bool) error
	WriteRejection(int, []byte, string)
}
