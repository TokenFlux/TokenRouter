package telemetry

// context.go defines context keys for request identity and gateway timing
// observations.
// Request identity and transport-stage observations travel with the request
// context so middleware and detached completion work can read the same
// values. The caller's external ID has its own parent-client key.

// Telemetry context keys connect request middleware, gateway observation, and
// completion readers while keeping internal identity separate from external caller IDs.
const (
	RequestID             ContextKey = "ctx_request_id"               // internal request ID string
	ParentRequestID       ContextKey = "ctx_parent_request_id"        // parent logical request ID string
	ParentClientRequestID ContextKey = "ctx_parent_client_request_id" // external caller ID string
	RequestStartedAt      ContextKey = "ctx_request_started_at"       // request start time.Time
	Model                 ContextKey = "ctx_model"                    // observed request model string
	ClientModel           ContextKey = "ctx_client_model"             // client display model override string
	Platform              ContextKey = "ctx_platform"                 // observed upstream platform string
	ProviderID            ContextKey = "ctx_provider_id"              // observed provider int64 ID
)

// ContextKey separates telemetry keys from ordinary string context keys.
type ContextKey string
