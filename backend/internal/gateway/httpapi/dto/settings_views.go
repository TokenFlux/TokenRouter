package dto

// settings_views.go defines JSON response views for request correction
// settings. Runtime-setting responses expose correction toggles and patterns
// using stable JSON field names. HTTP handlers build these views from the
// owning settings values while validation remains in the gateway runtime.

// RectifierSettings is the HTTP representation of request correction settings.
type RectifierSettings struct {
	// After successful settings reads, Enabled gates ThinkingSignatureEnabled
	// and ThinkingBudgetEnabled in RuntimeSettings accessors and
	// APIKeySignatureEnabled in Messages forwarding. Each path also consults its
	// specific feature toggle before enabling correction.
	Enabled                  bool `json:"enabled"`                    // global request correction toggle
	ThinkingSignatureEnabled bool `json:"thinking_signature_enabled"` // thinking signature correction enabled
	ThinkingBudgetEnabled    bool `json:"thinking_budget_enabled"`    // thinking budget correction enabled
	APIKeySignatureEnabled   bool `json:"apikey_signature_enabled"`   // API-key signature correction enabled
	// APIKeySignaturePatterns supplies API-key error patterns to signature matching.
	// RuntimeSettingsHandler returns an empty array when the setting's slice is nil.
	APIKeySignaturePatterns []string `json:"apikey_signature_patterns"`
}
