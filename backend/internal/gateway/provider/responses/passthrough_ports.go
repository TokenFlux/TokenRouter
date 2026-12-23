package responses

import (
	"context"
	"net/http"

	"github.com/TokenFlux/TokenRouter/internal/gateway/compact"
	gatewayimage "github.com/TokenFlux/TokenRouter/internal/gateway/image"
	"github.com/TokenFlux/TokenRouter/internal/provider/modelrules"
	"github.com/TokenFlux/TokenRouter/internal/upstream/openai"
)

// passthrough_ports.go defines the callbacks for Responses passthrough
// preparation, transport, recovery, and output observations.
// Responses passthrough prepares body bytes with provider credentials, client
// tools, fingerprints, and image controls while retaining the client's output
// protocol. Request-bound callbacks supply platform policy and response
// observations; the runner decides when to replay rejected fields, recover
// agent tasks, or adopt a Compact model repair before final client output.

// PassthroughPorts binds stateful provider policy, request preparation, recovery, and output for one attempt.
type PassthroughPorts interface {
	ResponsesExchange
	RejectInstructions(ctx context.Context, model, reason string, body []byte)
	RejectImages()
	ApplyCodexIdentity(body []byte, compact bool) ([]byte, error)
	ImageBilling(body []byte) (gatewayimage.OpenAIResponsesImageBillingConfig, error)
	StartPassthrough([]byte) *openai.ResponsesRejectedFieldRetryState
	PassthroughFailure(context.Context, *http.Response, []byte, []byte) error
	CompactFailure(context.Context, *http.Response, []byte, *compact.Failure) error
	ResponseOptions(context.Context, *http.Response) openai.PassthroughOptions

	// ForwardModel selects the provider-mapped vendor identity for the incoming
	// model and Compact mode.
	ForwardModel(model string, compact bool) string
	// MergeToolNames merges supplied reverse names over active-turn names and
	// publishes a copied map. Keep supplied entries stable during copying; later
	// restoration reads the newly published map for this request.
	MergeToolNames(value map[string]string)
	// AdaptClientTools lowers unsupported API Key client tools via
	// AdaptResponsesTools and stores the resulting ToolMap on request state for
	// response restoration. Tool validation or collision failures write a local
	// HTTP 400 rejection on tools before returning the error.
	AdaptClientTools(ctx context.Context, model string, body []byte) ([]byte, error)
	// ModelAttributes resolves the final passthrough route and retains its
	// capabilities for image billing. Lookup failures stop this attempt before
	// permission checks or transport can use incomplete model information.
	ModelAttributes(context.Context, string) (modelrules.Resolution, error)
	// ApplyFastPass applies provider fast-tier policy to the prepared outgoing
	// body and model.
	ApplyFastPass(ctx context.Context, model string, body []byte) ([]byte, error)
	// ImageIntent resolves broad image intent from canonical evidence and the
	// currently prepared payload.
	ImageIntent(model string, canonical []byte, policy string, body []byte, invalidated bool) bool
	// WarnTimeoutHeaders records streaming timeout-header diagnostics before the
	// authenticated exchange begins.
	WarnTimeoutHeaders(ctx context.Context)
	// AccessToken resolves the current selected provider's credential for upstream
	// request construction.
	AccessToken(ctx context.Context) (string, error)
	// UpstreamModelObserved records the body's actual model before each
	// passthrough exchange.
	UpstreamModelObserved(model string)
	// BuildPass constructs an authenticated passthrough request using this
	// selected provider and body. Callers release the returned upstream context
	// handle after construction and retain request state until sending finishes.
	BuildPass(ctx context.Context, body []byte, token string) (*http.Request, error)
	// CompactRetry selects eligible repaired bytes and a model using captured HTTP
	// failure evidence. The runner supplies whether its Compact budget is spent
	// and adopts the result only when retry is true.
	CompactRetry(model string, body []byte, status int, message string, payload []byte, tried bool) ([]byte, string, bool)
	// CompactObserved records the selected provider's captured Compact rejection
	// before model replay.
	CompactObserved(r *http.Response, body []byte, message string)
	// CompactFromSignal selects recovery for a recognized reader failure using the
	// prior-retry guard. An adopted repair closes the rejected response through
	// the installed recovery helper before returning bytes for another exchange.
	CompactFromSignal(model string, body []byte, err error, tried bool, r *http.Response) ([]byte, string, bool)
	// BindOwner records accepted response ownership and provider affinity for
	// this selected provider and authenticated request.
	BindOwner(ctx context.Context, id string)
	// ObservedServiceTier reads the vendor-declared service tier recorded during
	// response processing.
	ObservedServiceTier() string
	// PrepareNativeResponsesReplay unpacks matching trc1 continuity envelopes or
	// strips incompatible reasoning items for the prepared outgoing model.
	// Requests without token-path carriers return body byte-for-byte unchanged.
	PrepareNativeResponsesReplay(ctx context.Context, model string, body []byte) ([]byte, error)
}
