package searchtools

import (
	"context"
	"errors"

	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
	"github.com/TokenFlux/TokenRouter/internal/search/contract"
)

var (
	errProviderSlotUnavailable = errors.New("provider slot unavailable")
	errEmptySearchResponse     = errors.New("web search returned empty response")
)

// standalone.go selects providers, acquires attempt resources, and retries
// standalone search execution. A replayable failure releases that attempt early
// before another candidate is selected.
//
// The request lease owns each attached attempt lease, including successful or
// terminal-error execution; callers release that parent on request exit. Four
// selection iterations bound this orchestration, including rejected
// acquisition, while initial selection/concurrency failures retain their stage.
// Later selection/acquisition failures can leave earlier execution evidence for
// final error handling. Search request fields are retained by value with shared
// slices/pointers, and forwarding policy decides whether an error permits
// switching.

// Selection contains a captured provider and its acquired/waiting resource
// evidence.
type Selection struct {
	ProviderID int64 // captured gateway-provider identifier
	Acquired   bool  // provider slot already acquired
	// Release belongs to captured acquisition evidence. Acquire interprets it and
	// returns the release attached to the request lease before forwarding
	// executes.
	Release func() // release already acquired provider slot
	// WaitPlan is used by the acquisition adapter when selection has not already
	// acquired a slot. Keep its captured fields stable until admission finishes.
	WaitPlan *scheduler.ProviderWaitPlan // optional provider admission wait plan
}

// StandalonePorts supplies selection, provider admission and synchronous
// search execution with caller-owned output handling.
type StandalonePorts interface {
	// Select captures a candidate respecting failed IDs and reports its
	// availability/error. The loop supplies model and context each iteration;
	// acquired or waiting resource evidence is interpreted by Acquire before
	// execution.
	Select(context.Context, string, map[int64]struct{}) (Selection, bool, error)
	// Acquire obtains the selected provider resource and returns release,
	// admission success and optional error. A successful result supplies the
	// release attached to the parent lease; rejected admission retires its own
	// unfinished resources.
	Acquire(context.Context, Selection) (func(), bool, error)
	// Execute runs search for the acquired provider using retained request fields
	// and resolved model/result limit. It returns response/vendor/error evidence
	// while the attached attempt lease remains owned by request cleanup.
	Execute(context.Context, int64, StandaloneRequest, string, int) (*contract.SearchResponse, string, error)
	// CanSwitch reports whether a failed standalone execution is replayable on
	// another provider. False retains its attempt under the request lease until
	// caller cleanup; true permits early release before reselection.
	CanSwitch(error) bool
}

// StandaloneResult retains provider identity and the latest executed search
// response/vendor observations.
type StandaloneResult struct {
	ProviderID int64 // most recent acquired gateway provider
	// Response retains Execute's pointer even when an error accompanies it.
	// Callers inspect the returned error before treating response data as
	// successful search output.
	Response *contract.SearchResponse // latest shared search response pointer
	Provider string                   // external search vendor label
}

// StandaloneFailure labels search failure stage while retaining its optional
// cause.
type StandaloneFailure struct {
	Stage string // selection, concurrency or execute stage
	Cause error  // optional retained failure cause
}

// noAvailableProvidersError supplies the HTTP message for missing
// standalone-search candidates.
type noAvailableProvidersError struct{}

// StandaloneRequest carries query and native Web/X search options to platform
// builders. Its slices and optional pointers remain caller-owned during
// synchronous execution.
type StandaloneRequest struct {
	Query string `json:"query"` // explicit search query spelling
	Input string `json:"input"` // alternate search input spelling
	// MaxResults, AllowedXHandles, ExcludedXHandles, EnableImageUnderstanding and
	// EnableVideoUnderstanding retain caller storage. Keep their slices and pointed
	// values stable while Execute or a platform builder reads this request; the
	// loop copies their references with the request value.
	//
	// MaxResults retains client presence for platform builders. RunStandalone
	// separately passes its resolved maxResults argument; this field is not
	// resolved by the loop.
	MaxResults               *int     `json:"max_results"`                // optional requested result limit
	AllowedXHandles          []string `json:"allowed_x_handles"`          // shared allowed X-handle names
	ExcludedXHandles         []string `json:"excluded_x_handles"`         // shared excluded X-handle names
	FromDate                 string   `json:"from_date"`                  // lower native search date spelling
	ToDate                   string   `json:"to_date"`                    // upper native search date spelling
	EnableImageUnderstanding *bool    `json:"enable_image_understanding"` // optional image understanding choice
	EnableVideoUnderstanding *bool    `json:"enable_video_understanding"` // optional video understanding choice
}

type standaloneOutcome struct {
	response *contract.SearchResponse
	provider string
	err      error
}

type standaloneAttempt struct {
	ports          StandalonePorts
	lease          *scheduler.Lease
	request        StandaloneRequest
	model          string
	maxResults     int
	attempts       int
	attemptLease   *scheduler.AttemptLease
	result         StandaloneResult
	hasProvider    bool
	executed       bool
	lastErr        error
	lastSelectErr  error
	lastAcquireErr error
	terminal       *StandaloneFailure
}

// Error returns a retained standalone cause's text, or the generic
// search-failed message when Cause is nil. Callers provide a nonnil receiver;
// stage remains separate metadata for HTTP formatting.
func (e *StandaloneFailure) Error() string {
	if e.Cause != nil {
		return e.Cause.Error()
	}
	return "web search failed"
}

// Unwrap exposes the optional standalone cause to error-chain inspection.
// Callers provide a nonnil receiver, and nil Cause remains nil rather than
// being replaced by the generic Error message.
func (e *StandaloneFailure) Unwrap() error { return e.Cause }

// Error returns the fixed no-candidate message used by standalone HTTP failure
// formatting.
func (noAvailableProvidersError) Error() string { return "No available providers" }

// RunStandalone delegates to RunStandaloneWithMaxSwitches with
// failover.DefaultMaxSwitches provider transitions (up to four attempts).
func RunStandalone(ctx context.Context, request StandaloneRequest, model string, maxResults int, ports StandalonePorts, lease *scheduler.Lease) (StandaloneResult, error) {
	return RunStandaloneWithMaxSwitches(ctx, request, model, maxResults, failover.DefaultMaxSwitches, ports, lease)
}

// RunStandaloneWithMaxSwitches performs bounded selection and synchronous
// standalone search execution via failover.RunRequestWithOptions. Successful
// and terminal-error attempts remain attached to lease for caller cleanup,
// while replayable failures release their attempt lease before switching.
// Returned StandaloneFailure values always carry a non-nil Cause.
func RunStandaloneWithMaxSwitches(ctx context.Context, request StandaloneRequest, model string, maxResults, maxSwitches int, ports StandalonePorts, lease *scheduler.Lease) (StandaloneResult, error) {
	attempt := &standaloneAttempt{
		ports:      ports,
		lease:      lease,
		request:    request,
		model:      model,
		maxResults: maxResults,
	}
	_ = failover.RunRequestWithOptions(ctx, max(0, maxSwitches), failover.RequestOptions{
		CheckContextBeforeSelect: true,
		ReturnCanceledError:      true,
	}, attempt)
	if attempt.terminal != nil {
		return attempt.result, attempt.terminal
	}
	if attempt.lastErr != nil {
		return attempt.result, &StandaloneFailure{Stage: "execute", Cause: attempt.lastErr}
	}
	if attempt.result.Response == nil {
		if attempt.executed {
			return attempt.result, &StandaloneFailure{Stage: "execute", Cause: errEmptySearchResponse}
		}
		if attempt.lastSelectErr != nil {
			return attempt.result, &StandaloneFailure{Stage: "selection", Cause: attempt.lastSelectErr}
		}
		if attempt.lastAcquireErr != nil {
			return attempt.result, &StandaloneFailure{Stage: "concurrency", Cause: attempt.lastAcquireErr}
		}
		if ctx.Err() != nil {
			return attempt.result, &StandaloneFailure{Stage: "selection", Cause: ctx.Err()}
		}
		return attempt.result, &StandaloneFailure{Stage: "selection", Cause: noAvailableProvidersError{}}
	}
	if !attempt.hasProvider {
		return attempt.result, &StandaloneFailure{Stage: "selection", Cause: noAvailableProvidersError{}}
	}
	return attempt.result, nil
}

func (a *standaloneAttempt) SelectRequest(ctx context.Context, excluded map[int64]struct{}, _ int64) (failover.Attempt[int64], error) {
	a.attempts++
	selection, present, err := a.ports.Select(ctx, a.model, excluded)
	if err != nil {
		if a.attempts == 1 {
			a.terminal = &StandaloneFailure{Stage: "selection", Cause: err}
		} else {
			a.lastSelectErr = err
		}
		return failover.Attempt[int64]{}, err
	}
	if !present {
		if a.attempts == 1 {
			a.terminal = &StandaloneFailure{Stage: "selection", Cause: noAvailableProvidersError{}}
		} else {
			a.lastSelectErr = noAvailableProvidersError{}
		}
		return failover.Attempt[int64]{}, nil
	}
	release, ok, err := a.ports.Acquire(ctx, selection)
	if !ok {
		if a.attempts == 1 && err != nil {
			a.terminal = &StandaloneFailure{Stage: "concurrency", Cause: err}
			return failover.Attempt[int64]{}, err
		}
		if err != nil {
			a.lastAcquireErr = err
		} else {
			a.lastAcquireErr = errProviderSlotUnavailable
		}
		return failover.Attempt[int64]{ProviderID: selection.ProviderID, Ineligible: true}, nil
	}
	// Attach cleanup before executing so successful and terminal-error paths
	// retain provider ownership until the caller has captured completion and finished output.
	a.attemptLease = scheduler.NewAttemptLease(a.lease, nil, release)
	a.result.ProviderID = selection.ProviderID
	a.hasProvider = true
	return failover.Attempt[int64]{Target: selection.ProviderID, ProviderID: selection.ProviderID, Available: true}, nil
}

func (a *standaloneAttempt) AcquireRequest(context.Context, int64) (func(), bool) {
	return nil, true
}

func (a *standaloneAttempt) ExchangeRequest(ctx context.Context, providerID int64) standaloneOutcome {
	a.executed = true
	resp, prov, err := a.ports.Execute(ctx, providerID, a.request, a.model, a.maxResults)
	return standaloneOutcome{response: resp, provider: prov, err: err}
}

func (a *standaloneAttempt) FinishRequest(_ context.Context, _ int64, out standaloneOutcome) (*failover.FailureInfo, error) {
	a.result.Response = out.response
	a.result.Provider = out.provider
	a.lastErr = out.err
	if out.err == nil || !a.ports.CanSwitch(out.err) {
		return nil, out.err
	}
	return &failover.FailureInfo{RetryNext: true}, out.err
}

func (a *standaloneAttempt) RequestSwitch() {
	if a.attemptLease != nil {
		a.attemptLease.Release()
		a.attemptLease = nil
	}
	a.result.ProviderID = 0
	a.hasProvider = false
}

func (a *standaloneAttempt) RequestRetried(int64, int, int, failover.RetryWindow) {}

func (a *standaloneAttempt) RequestSwitched(int64, int, int, int) {}
