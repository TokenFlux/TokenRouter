package conversation

// reply.go shares exchange metadata and synchronous error observations
// across Messages and Gemini provider attempts.

// Notice describes a source failure submitted to the request observation adapter.
type Notice struct {
	RuleBody    []byte // borrowed upstream failure evidence for synchronous matching
	UpstreamURL string // diagnostic upstream URL
	Passthrough bool   // API-key passthrough mode
	// upstream platform identifier; provider display name; source request identifier;
	// observation event kind; extracted error summary; optional body detail
	Platform, ProviderName, UpstreamRequestID, Kind, Message, Detail string
	ProviderID                                                       int64 // observed upstream provider
	UpstreamStatusCode                                               int   // observed source status
}

// ExchangeResponse retains HTTP metadata supplied before successful response processing begins.
type ExchangeResponse struct {
	StatusCode int // upstream HTTP status
	// Headers retains the adapter's map and value slices. gatewayexecution.NativeResult construction
	// carries these references forward, so later mutation is visible to consumers.
	Headers   map[string][]string
	RequestID string // upstream request identifier
}
