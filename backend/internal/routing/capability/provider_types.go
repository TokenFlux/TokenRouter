package capability

// provider_types.go defines provider authentication identifiers for capability
// options and scoped policy.
// Provider authentication types participate in native protocol eligibility
// separately from platform names.

// Provider authentication identifiers select capability options and scoped
// policy; OpenAI mode identifiers further distinguish OAuth protocol
// availability.
const (
	ProviderTypeOAuth      = "oauth"       // OAuth provider authentication
	ProviderTypeSetupToken = "setup-token" // inference setup-token authentication
	ProviderTypeAPIKey     = "apikey"      // static API-key authentication
	// legacy upstream passthrough authentication.
	ProviderTypeUpstream = "upstream"
	ProviderTypeBedrock  = "bedrock" // Bedrock provider authentication
	// Google service-account authentication.
	ProviderTypeServiceAccount = "service_account"
	ProviderTypeCosy           = "cosy" // Qoder COSY provider authentication

	// OpenAIAuthModePersonalAccessToken and OpenAIAuthModeAgentIdentity
	// distinguish OAuth credential modes. NativeProtocolOptions uses them to limit
	// Alpha Search support within an OAuth provider type.
	//
	// OpenAIAuthModePersonalAccessToken: personal-access-token authentication
	// mode.
	OpenAIAuthModePersonalAccessToken = "personalAccessToken"
	// OpenAI agent-identity OAuth mode.
	OpenAIAuthModeAgentIdentity = "agentIdentity"
)
