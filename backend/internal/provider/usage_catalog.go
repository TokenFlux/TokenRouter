package provider

import "github.com/TokenFlux/TokenRouter/internal/upstream/usageview"

// usage_catalog.go lists supported upstream usage adapters and filters
// administrator-selectable formats. Usage queries expose
// administrator-selectable relay formats alongside platform-selected Kimi,
// Zhipu, and DeepSeek and OpenCode Go formats. The catalog keeps those
// categories together so diagnostics can name every adapter while administrator
// choices remain limited to the manual formats.

// Wallet credential keys, default adapter selection, and dedicated management
// roots configure manual and automatic upstream usage queries.
const (
	// Wallet credentials are scoped to their own adapter and never used for forwarding.
	GeTokenBalanceQueryCredentialKey   = "getoken_balance_query_key"           // read-only balance key
	NewAPIUserAccessTokenCredentialKey = "new_api_user_access_token"           // wallet access token key
	NewAPIUserIDCredentialKey          = "new_api_user_id"                     // wallet user ID key
	UpstreamUsageDefaultAdapter        = usageview.UpstreamUsageAdapterSub2API // default relay query format

	// Default management roots apply when the resolved adapter queries a host
	// separate from model forwarding and no query address override is saved.
	DerouterUsageDefaultBaseURL   = "https://cf-api.derouter.ai" // derouter account management root
	GeTokenUsageDefaultBaseURL    = "https://www.getoken.tech"   // GeToken balance management root
	OpenCodeGoUsageDefaultBaseURL = "https://opencode.ai"        // OpenCode Go allowance root
)

// usageAdapterCatalog associates each supported format with its display name and
// automatic selection rule for catalog and administrator-option consumers.
var usageAdapterCatalog = []UsageAdapterSpec{
	{Name: usageview.UpstreamUsageAdapterOpenCodeGo, Label: "OpenCode Go", Automatic: true, DefaultBaseURL: OpenCodeGoUsageDefaultBaseURL},
	{Name: usageview.UpstreamUsageAdapterSub2API, Label: "Sub2API / TokenRouter", Automatic: false},
	{Name: usageview.UpstreamUsageAdapterNewAPI, Label: "New API", Automatic: false},
	{Name: usageview.UpstreamUsageAdapterZivv, Label: "Zivv", Automatic: false},
	{Name: usageview.UpstreamUsageAdapterDerouter, Label: "derouter.ai (Account Key)", Automatic: false, DefaultBaseURL: DerouterUsageDefaultBaseURL},
	{Name: usageview.UpstreamUsageAdapterGeToken, Label: "GeToken", DefaultBaseURL: GeTokenUsageDefaultBaseURL},
	{Name: usageview.UpstreamUsageAdapterKimiCoding, Label: "Kimi Coding Plan", Automatic: true},
	{Name: usageview.UpstreamUsageAdapterZhipuCoding, Label: "Zhipu Coding Plan", Automatic: true},
	{Name: usageview.UpstreamUsageAdapterMinimaxCoding, Label: "MiniMax M Plan", Automatic: true},
	{Name: usageview.UpstreamUsageAdapterKimiBalance, Label: "Kimi Balance", Automatic: true},
	{Name: usageview.UpstreamUsageAdapterDeepseekBalance, Label: "DeepSeek Balance", Automatic: true},
}

// UsageAdapterSpec names a usage format, its selection category, and its
// optional dedicated management root.
type UsageAdapterSpec struct {
	Name, Label string // registered adapter name and administrator display label
	// DefaultBaseURL supplies the official management root when an adapter queries
	// a host separate from model forwarding and no override is configured.
	DefaultBaseURL string
	// Automatic excludes the adapter from administrator choices because
	// PlatformUsageAdapter selects it from platform and provider mode.
	Automatic bool // platform selects adapter
}

// DefaultUsageAdapterBaseURL returns the catalog's default management root for
// name, or empty when the adapter shares the provider's forwarding host.
func DefaultUsageAdapterBaseURL(name string) string {
	spec, _ := lookupUsageAdapter(name)
	return spec.DefaultBaseURL
}

// IsManualUpstreamUsageAdapter restricts saved relay choices exposed to the editor.
func IsManualUpstreamUsageAdapter(name string) bool {
	spec, ok := lookupUsageAdapter(name)
	return ok && !spec.Automatic
}

func lookupUsageAdapter(name string) (UsageAdapterSpec, bool) {
	for _, registration := range usageAdapterCatalog {
		if registration.Name == name {
			return registration, true
		}
	}
	return UsageAdapterSpec{}, false
}

// UpstreamUsageAdapterCatalog returns a new slice containing every catalog entry
// in registration order. Entries contain strings and a boolean, so callers may
// edit the returned values independently.
func UpstreamUsageAdapterCatalog() []UsageAdapterSpec {
	return append([]UsageAdapterSpec(nil), usageAdapterCatalog...)
}
