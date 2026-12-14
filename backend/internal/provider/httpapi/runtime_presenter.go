package httpapi

import (
	"context"

	providercore "github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/provider/httpapi/dto"
)

// runtime_presenter.go combines redacted provider configuration with runtime observations.

// ProviderWithConcurrency combines a redacted provider view with live
// scheduling and usage display observations.
type ProviderWithConcurrency struct {
	*dto.Provider          // shared redacted provider view
	CurrentConcurrency int `json:"current_concurrency"` // current occupied provider request slots
	// SchedulerScore, SchedulerScores, CurrentWindowCost, ActiveSessions and
	// CurrentRPM retain pointers or slice storage from the loaded RuntimeStatus.
	// Callers keep all five observations stable until response encoding finishes.
	// optional filter-pool scheduler score
	SchedulerScore *ProviderSchedulerScore `json:"scheduler_score,omitempty"`
	// optional per-group scheduler scores
	SchedulerScores []ProviderSchedulerGroupScore `json:"scheduler_scores,omitempty"`
	// CurrentWindowCost, ActiveSessions and CurrentRPM appear when the runtime use
	// case obtains their configured Anthropic OAuth or Setup Token observations.
	// Missing optional observations remain omitted in JSON.
	CurrentWindowCost *float64 `json:"current_window_cost,omitempty"` // USD
	ActiveSessions    *int     `json:"active_sessions,omitempty"`     // current active session count
	CurrentRPM        *int     `json:"current_rpm,omitempty"`         // current counted requests per minute
}

// Provider use cases calculate these scheduler observations before the
// presenter borrows them for administrator JSON output, with no further scoring.
type (
	// ProviderSchedulerScore is the provider use case's filter-pool scheduling
	// observation, reused here for administrator response encoding.
	ProviderSchedulerScore = providercore.ProviderSchedulerScore
	// ProviderSchedulerGroupScore is the provider use case's group-specific
	// scheduling observation, reused here for administrator response encoding.
	ProviderSchedulerGroupScore = providercore.ProviderSchedulerGroupScore
)

// RuntimePresenter reads runtime status and optional Ollama usage.
type RuntimePresenter struct {
	status *providercore.RuntimeStatusReader     // borrowed runtime observation reader
	ollama *providercore.OllamaCloudUsageService // optional Ollama response-state enrichment
}

// NewRuntimePresenter binds the observation readers for provider responses.
func NewRuntimePresenter(status *providercore.RuntimeStatusReader, ollama *providercore.OllamaCloudUsageService) *RuntimePresenter {
	return &RuntimePresenter{status: status, ollama: ollama}
}

// Present reads runtime observations and builds the provider view.
func (p *RuntimePresenter) Present(ctx context.Context, v *providercore.Record) ProviderWithConcurrency {
	return p.Project(p.status.Read(ctx, v))
}

// Project maps loaded runtime state to a management view and applies optional
// Ollama display enrichment. A nil mapped record returns the wrapper as built;
// runtime pointer and slice observations remain borrowed during response
// encoding.
func (p *RuntimePresenter) Project(state providercore.RuntimeStatus) ProviderWithConcurrency {
	item := ProviderWithConcurrency{Provider: dto.ProviderFromRecord(state.Record), CurrentConcurrency: state.CurrentConcurrency, CurrentWindowCost: state.CurrentWindowCost, ActiveSessions: state.ActiveSessions, CurrentRPM: state.CurrentRPM, SchedulerScore: state.SchedulerScore, SchedulerScores: state.SchedulerScores}
	if item.Provider == nil {
		return item
	}
	if p.ollama != nil {
		p.ollama.EnrichState(item.OllamaCloudUsage)
	}
	return item
}
