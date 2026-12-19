package embedding

import (
	"context"
	"time"

	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/infra/telemetry"
	"github.com/TokenFlux/TokenRouter/internal/protocol"
	protocolopenai "github.com/TokenFlux/TokenRouter/internal/protocol/openai"
	"github.com/TokenFlux/TokenRouter/internal/provider"
)

// embeddings.go runs embedding attempts with provider switching, slot cleanup
// and successful usage completion.
// Embedding execution switches providers only while a classified failure
// has left output unchanged. The request adapter owns selection and writes,
// while the loop carries the last switched outcome into a later selection
// error and keeps a separate count of permitted transitions.
//
// Each provider slot ends when ForwardEmbedding returns, before scheduling
// feedback or successful usage completion. A committed-output failover
// error stops before failure reporting; ordinary forwarding failures are
// reported and returned directly. Client departure or a failed slot wait
// returns nil for adapter-owned handling, and nonpositive switch allowance
// selects three permitted transitions.

// EmbeddingResult carries embedding usage and model observations into
// gateway completion.
type EmbeddingResult struct {
	UsageState     protocol.UsageState         // retained token observation
	RequestAttempt telemetry.RequestAttemptRef `json:"-"` // originating diagnostic dispatch reference
	// RequestID identifies upstream execution; Model, BillingModel and
	// UpstreamModel describe response, settlement and provider names for that
	// attempt. A downstream completion adapter can choose among these
	// identities.
	RequestID, Model, BillingModel, UpstreamModel string // upstream request identifier, client response model, selected billing model and provider execution model
	// Headers retains the map and slices supplied by the forwarding adapter.
	// RunEmbeddings passes the same result to reporting and completion, so
	// consumers coordinate mutations or copy it.
	Headers  map[string][]string         // shared upstream response header evidence
	Usage    protocolopenai.ForwardUsage // observed embedding token usage
	Duration time.Duration               // observed embedding attempt duration
}

// EmbeddingOutcome separates attempt failure policy from observed response
// commitment.
type EmbeddingOutcome struct {
	// Result may be absent or accompany a forwarding error. Reporting and
	// completion receive its shared pointer directly, so consumers retain or
	// copy observations under adapter ownership.
	Result *EmbeddingResult // optional embedding result evidence
	Err    error            // forwarding attempt error value
	// Failover matters when Err is nonnil and requests recovery through
	// another provider. OutputChanged takes precedence on that path, ending
	// execution before scheduling failure feedback.
	Failover bool // classified provider-switch permission
	// OutputChanged forbids provider switching when a forwarding error permits
	// failover. The flag records adapter-observed writer changes, rather than
	// confirming client receipt of bytes.
	OutputChanged bool // observed downstream output change
	StatusCode    int  // observed upstream HTTP status
}

// EmbeddingEvent presents embedding execution stages to the adapter
// observer.
type EmbeddingEvent struct {
	Kind     string                    // embedding loop stage label
	Provider provider.ProviderSnapshot // stage-selected provider snapshot
	Outcome  EmbeddingOutcome          // shared forwarding result evidence
	// Excluded counts rejected provider IDs, while Switches and MaxSwitches
	// track transitions permitted by the loop. Each event populates the
	// counters relevant to its Kind.
	Excluded, Switches, MaxSwitches int           // excluded provider count, used provider transitions and allowed provider transitions
	Elapsed                         time.Duration // routing or response elapsed time
}

// EmbeddingsPorts supplies provider admission, forwarding, feedback and
// embedding completion callbacks.
type EmbeddingsPorts interface {
	// SelectEmbedding chooses a provider using ctx and the excluded IDs. An
	// error can return the last switched outcome through selection failure,
	// while absent selection has its own empty-selection stage.
	SelectEmbedding(context.Context, map[int64]struct{}) (provider.ProviderSnapshot, bool, error)
	// AcquireEmbedding waits for the selected provider and reports whether
	// forwarding may start. False leaves final handling with the adapter; any
	// nonnil release runs before scheduling feedback and completion.
	AcquireEmbedding(context.Context, provider.ProviderSnapshot) (func(), bool)
	// ForwardEmbedding sends one request using shared body bytes and returns
	// result plus recovery evidence. The adapter owns output emission and sets
	// OutputChanged when its writer observation forbids failover.
	ForwardEmbedding(context.Context, provider.ProviderSnapshot, []byte) EmbeddingOutcome
	// ReportEmbedding records success or failure after forwarding has released
	// its provider slot. A failover error with changed output returns before
	// this callback; other errors supply their optional result evidence.
	ReportEmbedding(context.Context, provider.ProviderSnapshot, *EmbeddingResult, bool, error)
	// CompleteEmbedding submits observations after successful forwarding and
	// scheduling feedback. Result can be nil because the loop does not guard
	// it; the implementation owns that case and any usage-recording failure.
	CompleteEmbedding(context.Context, provider.ProviderSnapshot, *EmbeddingResult)
	// SwitchEmbedding updates adapter state before the current provider ID
	// enters the exclusion map. It runs before checking the transition
	// allowance, including the final attempt that exhausts recovery.
	SwitchEmbedding(provider.ProviderSnapshot)
	// ObserveEmbedding handles the stage event at the point emitted by the
	// loop. Result pointers and header storage remain shared, so an observer
	// copies any data retained beyond synchronous handling.
	ObserveEmbedding(EmbeddingEvent)
	// ClientGone reports whether the adapter considers the request client
	// unavailable. It suppresses final handling for selection errors and stops
	// classified recovery after failure feedback has already been reported.
	ClientGone() bool
}

// EmbeddingFailure carries the terminal embedding stage into protocol error
// handling.
type EmbeddingFailure struct {
	Stage    string           // selection, empty_selection, forward or exhausted
	Err      error            // direct selection or forwarding error
	Outcome  EmbeddingOutcome // terminal or prior attempt evidence
	Excluded int              // excluded IDs on selection error
}

type embeddingAttempt struct {
	ports        EmbeddingsPorts
	body         []byte
	routingStart time.Time
	current      provider.ProviderSnapshot
	last         EmbeddingOutcome
	lastElapsed  time.Duration
	switches     int
	completed    bool
	stopSilently bool
	terminal     *EmbeddingFailure
}

// RunEmbeddings forwards an admitted embedding request and switches
// providers within maxSwitches, defaulting nonpositive values to
// failover.DefaultMaxSwitches. Slots are released before feedback or
// completion, and every forwarding error (including failover errors after
// output changed) is reported to ReportEmbedding before returning.
func RunEmbeddings(ctx context.Context, body []byte, maxSwitches int, ports EmbeddingsPorts) *EmbeddingFailure {
	if maxSwitches <= 0 {
		maxSwitches = failover.DefaultMaxSwitches
	}
	attempt := &embeddingAttempt{
		ports:        ports,
		body:         body,
		routingStart: time.Now(),
	}
	_ = failover.RunRequestWithOptions(ctx, maxSwitches, failover.RequestOptions{
		CheckContextBeforeSelect: true,
	}, attempt)
	if attempt.completed || attempt.stopSilently || ctx.Err() != nil {
		return nil
	}
	if attempt.terminal != nil {
		return attempt.terminal
	}
	return &EmbeddingFailure{Stage: "exhausted", Outcome: attempt.last}
}

func (a *embeddingAttempt) SelectRequest(ctx context.Context, excluded map[int64]struct{}, _ int64) (failover.Attempt[provider.ProviderSnapshot], error) {
	selected, present, err := a.ports.SelectEmbedding(ctx, excluded)
	if err != nil {
		if a.ports.ClientGone() {
			a.ports.ObserveEmbedding(EmbeddingEvent{Kind: "select_canceled", Outcome: EmbeddingOutcome{Err: err}})
			a.stopSilently = true
			return failover.Attempt[provider.ProviderSnapshot]{}, err
		}
		a.ports.ObserveEmbedding(EmbeddingEvent{Kind: "select_failed", Outcome: EmbeddingOutcome{Err: err}, Excluded: len(excluded)})
		a.terminal = &EmbeddingFailure{Stage: "selection", Err: err, Outcome: a.last, Excluded: len(excluded)}
		return failover.Attempt[provider.ProviderSnapshot]{}, err
	}
	if !present {
		a.terminal = &EmbeddingFailure{Stage: "empty_selection", Outcome: a.last, Excluded: len(excluded)}
		return failover.Attempt[provider.ProviderSnapshot]{}, nil
	}
	a.current = selected
	a.ports.ObserveEmbedding(EmbeddingEvent{Kind: "selected", Provider: selected})
	return failover.Attempt[provider.ProviderSnapshot]{Target: selected, ProviderID: selected.ID, Available: true}, nil
}

func (a *embeddingAttempt) AcquireRequest(ctx context.Context, selected provider.ProviderSnapshot) (func(), bool) {
	release, acquired := a.ports.AcquireEmbedding(ctx, selected)
	if !acquired {
		a.stopSilently = true
		return nil, false
	}
	return release, true
}

func (a *embeddingAttempt) ExchangeRequest(ctx context.Context, selected provider.ProviderSnapshot) EmbeddingOutcome {
	a.ports.ObserveEmbedding(EmbeddingEvent{Kind: "routing", Elapsed: time.Since(a.routingStart)})
	started := time.Now()
	outcome := a.ports.ForwardEmbedding(ctx, selected, a.body)
	a.lastElapsed = time.Since(started)
	return outcome
}

func (a *embeddingAttempt) FinishRequest(ctx context.Context, selected provider.ProviderSnapshot, outcome EmbeddingOutcome) (*failover.FailureInfo, error) {
	a.ports.ObserveEmbedding(EmbeddingEvent{Kind: "response", Elapsed: a.lastElapsed})
	if outcome.Err != nil {
		a.ports.ReportEmbedding(ctx, selected, outcome.Result, false, outcome.Err)
		if outcome.Failover {
			if outcome.OutputChanged {
				a.terminal = &EmbeddingFailure{Stage: "exhausted", Outcome: outcome}
				return nil, outcome.Err
			}
			if a.ports.ClientGone() {
				a.ports.ObserveEmbedding(EmbeddingEvent{Kind: "forward_canceled", Provider: selected, Outcome: outcome})
				a.stopSilently = true
				return nil, nil
			}
			a.last = outcome
			return &failover.FailureInfo{StatusCode: outcome.StatusCode, RetryNext: true}, outcome.Err
		}
		a.terminal = &EmbeddingFailure{Stage: "forward", Outcome: outcome, Err: outcome.Err}
		return nil, outcome.Err
	}
	a.ports.ReportEmbedding(ctx, selected, outcome.Result, true, nil)
	a.ports.CompleteEmbedding(ctx, selected, outcome.Result)
	a.ports.ObserveEmbedding(EmbeddingEvent{Kind: "completed", Provider: selected, Switches: a.switches})
	a.completed = true
	return nil, nil
}

func (a *embeddingAttempt) RequestSwitch() {
	a.ports.SwitchEmbedding(a.current)
}

func (a *embeddingAttempt) RequestRetried(int64, int, int, failover.RetryWindow) {}

func (a *embeddingAttempt) RequestSwitched(_ int64, _, count, limit int) {
	a.switches = count
	a.ports.ObserveEmbedding(EmbeddingEvent{Kind: "switch", Provider: a.current, Outcome: a.last, Switches: count, MaxSwitches: limit})
}
