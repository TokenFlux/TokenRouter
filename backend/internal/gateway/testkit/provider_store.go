package testkit

import (
	"context"
	"time"

	gatewayprovider "github.com/TokenFlux/TokenRouter/internal/gateway/provider"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
)

// provider_store.go combines only the gateway fixture capabilities used by
// shared selection, credentials and health scenarios. Implementations embed
// unused operations so unexpected calls remain visible as test failures.

// ProviderReader reloads one test execution target.
type ProviderReader interface {
	GetByID(context.Context, int64) (*gatewayprovider.ExecutionProvider, error)
}

// AvailabilityReader supplies candidates for persistent availability diagnosis.
type AvailabilityReader interface {
	ListModelAvailabilityCandidates(context.Context, *int64, []string, bool) ([]gatewayprovider.ExecutionProvider, error)
}

// ProviderStore supports fixtures shared by selection and health scenarios.
type ProviderStore interface {
	provider.OpenAIPlanWriter
	ProviderReader
	AvailabilityReader
	Update(ctx context.Context, provider *gatewayprovider.ExecutionProvider) error
	ListByPlatform(ctx context.Context, platform string) ([]gatewayprovider.ExecutionProvider, error)
	SetError(ctx context.Context, id int64, errorMsg string) error
	ClearError(ctx context.Context, id int64) error
	ListSchedulableByPlatform(ctx context.Context, platform string) ([]gatewayprovider.ExecutionProvider, error)
	ListSchedulableByGroupIDAndPlatform(ctx context.Context, groupID int64, platform string) ([]gatewayprovider.ExecutionProvider, error)
	ListSchedulableByPlatforms(ctx context.Context, platforms []string) ([]gatewayprovider.ExecutionProvider, error)
	ListSchedulableByGroupIDAndPlatforms(ctx context.Context, groupID int64, platforms []string) ([]gatewayprovider.ExecutionProvider, error)
	ListSchedulableUngroupedByPlatform(ctx context.Context, platform string) ([]gatewayprovider.ExecutionProvider, error)
	ListSchedulableUngroupedByPlatforms(ctx context.Context, platforms []string) ([]gatewayprovider.ExecutionProvider, error)
	SetRateLimited(ctx context.Context, id int64, resetAt time.Time) error
	SetModelRateLimit(ctx context.Context, id int64, scope string, resetAt time.Time, reason ...string) error
	SetOverloaded(ctx context.Context, id int64, until time.Time) error
	SetTempUnschedulable(ctx context.Context, id int64, until time.Time, reason string) error
	ClearTempUnschedulable(ctx context.Context, id int64) error
	ClearRateLimit(ctx context.Context, id int64) error
	ClearAntigravityQuotaScopes(ctx context.Context, id int64) error
	ClearModelRateLimits(ctx context.Context, id int64) error
	UpdateSessionWindow(ctx context.Context, id int64, start, end *time.Time, status string) error
	UpdateExtra(ctx context.Context, id int64, updates map[string]any) error
}

// ModelAttributeRepo returns a configured group attribute value and counts its
// reads.
type ModelAttributeRepo struct {
	// unused attribute repository operations
	routing.ModelAttributeRepository
	// config is returned by reference for service snapshot capture. Keep it
	// stable while the service reads and copies the configured rules for each request.
	Config *routing.ModelAttributeConfig // configured group attribute value
	Reads  int                           // observed group configuration reads
}

// ForGroup increments the fixture read count and returns its configured
// attribute pointer. The value remains borrowed for the service to snapshot;
// other repository methods stay unused through the embedded interface.
func (r *ModelAttributeRepo) ForGroup(context.Context, int64) (*routing.ModelAttributeConfig, error) {
	r.Reads++
	return r.Config, nil
}

// OllamaChatTarget constructs a cloud API Key target
// with explicit forced Chat routing.
func OllamaChatTarget() *gatewayprovider.ExecutionProvider {
	return &gatewayprovider.ExecutionProvider{
		Record: provider.Record{
			LoadLocation: time.LoadLocation, ID: 143,
			Name:     "DeepSeek Ollama",
			Platform: capability.PlatformOpenAI,
			Type:     capability.ProviderTypeAPIKey,
			Credentials: map[string]any{
				"api_key":  "sk-test",
				"base_url": "https://ollama.com",
			},
			Extra: map[string]any{
				provider.ExtraKeyTextRouteMode: string(provider.TextRouteModeForceChatCompletions),
			},
		},
	}
}
