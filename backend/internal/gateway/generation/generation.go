package generation

import (
	"context"
	"errors"
	"time"

	gatewayexecution "github.com/TokenFlux/TokenRouter/internal/gateway/execution"
	"github.com/TokenFlux/TokenRouter/internal/gateway/failover"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing/capability"
	"github.com/TokenFlux/TokenRouter/internal/scheduler"
)

// generation.go owns provider selection and recovery for image requests,
// video submission. Only images support partial output
// completion. Submitted tasks defer billing until a later status observation.
// An attempt releases its slot before any feedback or completion callback.

// GenerationSelection pairs provider snapshot with the selected
// same-provider retry policy.
type GenerationSelection struct {
	Provider   provider.ProviderSnapshot // selected media provider snapshot
	RetryLimit int                       // configured same-provider retry limit
}

// GenerationOutcome carries result evidence and adapter-owned media
// recovery classifications.
type GenerationOutcome struct {
	// Result retains forwarding observations and can be nil on success or
	// failure. Run completes a failed attempt when this result has
	// positive ImageCount; consumers own copying retained mutable fields.
	Result *gatewayexecution.Observation // optional shared media result observations
	Err    error                         // media forwarding attempt error
	// Failure supplies retry and status evidence on the ordinary
	// forwarding-error path. Nil classification takes each loop's
	// unexpected-error path; positive partial-image completion in Run
	// bypasses that classification.
	Failure *failover.FailureInfo // classified media recovery failure
	// OutputChanged closes classified-error recovery when a loop reaches that
	// check; positive partial-image completion bypasses it. ReportFailure
	// controls Grok failure feedback, while Run reports classified
	// failures before its output check.
	OutputChanged, ReportFailure bool // observed writer state change and selected Grok failure report
	// ImageError selects OpenAI image-error handling only when Err has no
	// positive image result. The loop reports health according to
	// ImageErrorRetryable and ends without completion or switching.
	ImageError          bool // classified OpenAI image response error
	ImageErrorRetryable bool // image error is provider-retryable
	ImageErrorStatus    int  // classified image error HTTP status
	// ImageErrorType and ImageErrorCode retain the classified image
	// exception's strings. The observer uses them with ImageErrorStatus on the
	// image_error event after recovery has ended.
	ImageErrorType, ImageErrorCode string // classified image error type and classified image error code
}

// GenerationRequest borrows the original input for all generation attempts.
type GenerationRequest struct {
	Operation        capability.Operation
	Body             []byte
	Stream           bool
	CheckEligibility bool // invoke GenerationEligible for non-job lifecycles too
	MaxSwitches      int
	RoutingStarted   time.Time
}

// GenerationEvent carries the current media-loop stage and its available
// observations.
type GenerationEvent struct {
	Kind      string              // media execution stage label
	Selection GenerationSelection // stage-selected provider and retry policy
	Outcome   GenerationOutcome   // shared forwarding outcome evidence
	// Excluded, Switches and MaxSwitches describe selection/transition state,
	// while RetryCount and RetryLimit describe one provider's repeat attempts.
	// Observers interpret the counters according to Kind because unrelated
	// event fields stay zero.
	Excluded, Switches, MaxSwitches, RetryCount, RetryLimit int           // excluded provider count, used transition count, configured transition allowance, used same-provider retries and configured repeat limit
	Elapsed, Delay                                          time.Duration // observed phase elapsed time and selected same-provider retry delay
	Reason                                                  string        // Grok eligibility rejection explanation
	ProbeFailed                                             bool          // eligibility probe returned an error
}

// GenerationFailure carries terminal media routing state into adapter-owned
// protocol handling.
type GenerationFailure struct {
	Stage               string            // terminal media execution stage
	Err                 error             // direct selection or forwarding error
	Outcome             GenerationOutcome // terminal or last switched outcome
	Excluded            int               // excluded IDs at selection failure
	EligibilityRejected bool              // prior eligibility rejection was observed
}

// GenerationPorts supplies media selection, admission, output handling,
// feedback and completion.
type GenerationPorts interface {
	// SelectGeneration chooses a provider under ctx using excluded IDs. Error
	// or absence ends selection; loops may include their prior outcome and
	// eligibility evidence in the adapter's terminal handling.
	SelectGeneration(context.Context, map[int64]struct{}) (GenerationSelection, bool, error)
	// ActivateGeneration installs the selected provider in adapter request
	// state before slot acquisition. Video execution performs bound-provider and
	// requested eligibility checks first; image execution activates immediately
	// after successful selection.
	ActivateGeneration(GenerationSelection)
	// GenerationEligible reports selected Grok provider eligibility and
	// optional reason/probe error. Video submissions and requests with
	// CheckEligibility set invoke this probe, excluding a rejected provider and
	// spending transition allowance without acquiring its slot.
	GenerationEligible(context.Context, GenerationSelection) (bool, string, error)
	// AcquireGeneration waits for the selected provider slot and reports
	// admission. False ends the loop with adapter-owned handling; any nonnil
	// release runs after forwarding and before feedback or completion.
	AcquireGeneration(context.Context, GenerationSelection) (func(), bool)
	// StartGenerationKeepalive starts nonstream image output activity and
	// returns its stopper. Return a usable stop function for started activity;
	// Run retains it across attempts and invokes it on exit.
	StartGenerationKeepalive() func()
	// ForwardGeneration executes one selected media attempt with shared
	// request bytes. The outcome carries writer observations, media results
	// and classified recovery rules; the adapter owns protocol conversion,
	// output and result storage.
	ForwardGeneration(context.Context, GenerationSelection, []byte) GenerationOutcome
	// ReportGeneration supplies scheduling feedback after the slot is
	// released. Image user errors can report healthy status, while Grok
	// classified errors use ReportFailure; partial image completion follows a
	// separate callback path.
	ReportGeneration(context.Context, GenerationSelection, *gatewayexecution.Observation, bool, error)
	// CompleteGeneration handles successful observations and retained partial
	// image results after slot release. Result can be nil on nil-error
	// forwarding; the implementation owns missing observations and the outcome
	// of usage persistence.
	CompleteGeneration(context.Context, GenerationSelection, *gatewayexecution.Observation)
	// SwitchGeneration records adapter transition state before exclusion and
	// allowance checking. It runs even on the classified attempt that exhausts
	// transitions; eligibility rejection uses its separate exclusion path
	// without this callback.
	SwitchGeneration(GenerationSelection)
	// GenerationClientGone reports adapter-observed client departure for early
	// termination. Grok checks it before selection, while image execution
	// checks selection/forwarding failure paths; it is distinct from ctx
	// cancellation during retry waits.
	GenerationClientGone() bool
	// ObserveGeneration handles a stage event synchronously when the loop
	// emits it. Outcome pointers and selected provider data remain shared, so
	// observers copy data they retain for independent later processing.
	ObserveGeneration(GenerationEvent)
	// EndGeneration performs final protocol handling for terminal routing or
	// forwarding state. The loop releases any attempt slot first, while a
	// retained image keepalive stops through the deferred exit callback.
	EndGeneration(GenerationFailure)
}

type generationAttempt struct {
	p             GenerationPorts
	req           GenerationRequest
	image         bool
	submit        bool
	stopKeepalive *func()
	current       GenerationSelection
	last          GenerationOutcome
	lastElapsed   time.Duration
	rejected      bool
	switches      int
	completed     bool
	stopSilently  bool
	terminal      *GenerationFailure
}

// Run retains one dispatch budget for image generation and video submission.
// @project-doc docs/architecture/gateway_request_lifecycle.md#upstream_attempt_ownership
func Run(ctx context.Context, request GenerationRequest, p GenerationPorts) {
	image := request.Operation.IsImage()
	submit := request.Operation.Lifecycle() == capability.JobLifecycle
	if !image && !submit {
		p.EndGeneration(GenerationFailure{Stage: "unexpected", Err: errors.New("unsupported generation operation")})
		return
	}
	if !image && request.MaxSwitches <= 0 {
		request.MaxSwitches = failover.DefaultMaxSwitches
	}
	if request.MaxSwitches < 0 {
		request.MaxSwitches = 0
	}
	var stopKeepalive func()
	// Keep nonstream output activity alive across attempts, then invoke its
	// retained stopper on every exit after any forwarding slot has been
	// released.
	defer func() {
		if stopKeepalive != nil {
			stopKeepalive()
		}
	}()
	attempt := &generationAttempt{
		p:             p,
		req:           request,
		image:         image,
		submit:        submit,
		stopKeepalive: &stopKeepalive,
	}
	_ = failover.RunRequestWithOptions(ctx, request.MaxSwitches, failover.RequestOptions{
		CheckContextBeforeSelect: true,
	}, attempt)
	if attempt.completed || attempt.stopSilently || ctx.Err() != nil {
		return
	}
	if attempt.terminal != nil {
		p.EndGeneration(*attempt.terminal)
		return
	}
	if p.GenerationClientGone() {
		return
	}
	p.EndGeneration(GenerationFailure{Stage: "exhausted", Outcome: attempt.last})
}

func (a *generationAttempt) SelectRequest(ctx context.Context, excluded map[int64]struct{}, pin int64) (failover.Attempt[GenerationSelection], error) {
	if a.image {
		a.p.ObserveGeneration(GenerationEvent{Kind: "selecting", Excluded: len(excluded)})
	} else if a.p.GenerationClientGone() {
		a.stopSilently = true
		return failover.Attempt[GenerationSelection]{}, nil
	}
	selected, present, err := a.p.SelectGeneration(scheduler.WithRetryProvider(ctx, pin), excluded)
	if pin != 0 && (errors.Is(err, scheduler.ErrNoAvailableProviders) || (err == nil && !present)) {
		return failover.Attempt[GenerationSelection]{}, err
	}
	if err != nil {
		if a.p.GenerationClientGone() {
			a.p.ObserveGeneration(GenerationEvent{Kind: "select_canceled", Outcome: GenerationOutcome{Err: err}})
			a.stopSilently = true
			return failover.Attempt[GenerationSelection]{}, err
		}
		a.p.ObserveGeneration(GenerationEvent{Kind: "select_failed", Outcome: GenerationOutcome{Err: err}, Excluded: len(excluded)})
		a.terminal = &GenerationFailure{Stage: "selection", Err: err, Outcome: a.last, Excluded: len(excluded), EligibilityRejected: a.rejected}
		return failover.Attempt[GenerationSelection]{}, err
	}
	if !present {
		a.terminal = &GenerationFailure{Stage: "empty_selection", Outcome: a.last, Excluded: len(excluded)}
		return failover.Attempt[GenerationSelection]{}, nil
	}
	if !a.image {
		a.p.ObserveGeneration(GenerationEvent{Kind: "schedule", Selection: selected})
	}
	if a.submit || a.req.CheckEligibility {
		eligible, reason, probeErr := a.p.GenerationEligible(ctx, selected)
		if !eligible {
			a.rejected = true
			a.p.ObserveGeneration(GenerationEvent{Kind: "ineligible", Selection: selected, Reason: reason, ProbeFailed: probeErr != nil})
			return failover.Attempt[GenerationSelection]{ProviderID: selected.Provider.ID, Ineligible: true}, nil
		}
	}
	a.current = selected
	a.p.ActivateGeneration(selected)
	limit := selected.RetryLimit
	return failover.Attempt[GenerationSelection]{Target: selected, ProviderID: selected.Provider.ID, Available: true, PoolRetryLimit: &limit}, nil
}

func (a *generationAttempt) AcquireRequest(ctx context.Context, selected GenerationSelection) (func(), bool) {
	release, acquired := a.p.AcquireGeneration(ctx, selected)
	if !acquired {
		a.stopSilently = true
		return nil, false
	}
	return release, true
}

func (a *generationAttempt) ExchangeRequest(ctx context.Context, selected GenerationSelection) GenerationOutcome {
	a.p.ObserveGeneration(GenerationEvent{Kind: "routing", Elapsed: time.Since(a.req.RoutingStarted)})
	// Start a nonstream keepalive only while no stopper has been retained, so
	// a valid returned callback spans recovery and is closed by the loop
	// defer.
	if a.image && !a.req.Stream && *a.stopKeepalive == nil {
		*a.stopKeepalive = a.p.StartGenerationKeepalive()
	}
	started := time.Now()
	result := a.p.ForwardGeneration(ctx, selected, a.req.Body)
	a.lastElapsed = time.Since(started)
	return result
}

func (a *generationAttempt) FinishRequest(ctx context.Context, selected GenerationSelection, result GenerationOutcome) (*failover.FailureInfo, error) {
	a.p.ObserveGeneration(GenerationEvent{Kind: "response", Selection: selected, Outcome: result, Elapsed: a.lastElapsed})
	if result.Err == nil || (a.image && result.Result != nil && result.Result.ImageCount > 0) {
		if !a.image {
			a.p.ReportGeneration(ctx, selected, result.Result, true, nil)
		} else if result.Err != nil {
			a.p.ObserveGeneration(GenerationEvent{Kind: "partial", Selection: selected, Outcome: result})
		}
		a.p.CompleteGeneration(ctx, selected, result.Result)
		a.p.ObserveGeneration(GenerationEvent{Kind: "completed", Selection: selected, Switches: a.switches})
		a.completed = true
		return nil, nil
	}
	if a.image {
		if !retryImage(ctx, a.p, selected, result) {
			a.stopSilently = true
			return nil, nil
		}
	} else if !retryVideo(ctx, a.p, selected, result) {
		a.stopSilently = true
		return nil, nil
	}
	// Retain the classified failure before same-provider retry so a subsequent
	// selection error with zero exclusions still surfaces the upstream cause.
	a.last = result
	return result.Failure, result.Err
}

func (a *generationAttempt) RequestSwitch() {
	a.p.SwitchGeneration(a.current)
}

func (a *generationAttempt) RequestRetried(_ int64, _, limit int, retry failover.RetryWindow) {
	a.p.ObserveGeneration(GenerationEvent{Kind: "retry", Selection: a.current, Outcome: a.last, RetryCount: retry.Count, RetryLimit: limit, Delay: retry.Delay})
}

func (a *generationAttempt) RequestSwitched(_ int64, _, count, limit int) {
	a.switches = count
	a.p.ObserveGeneration(GenerationEvent{Kind: "switch", Selection: a.current, Outcome: a.last, Switches: count, MaxSwitches: limit})
}

func (a *generationAttempt) RequestIneligibleExhausted() {
	a.terminal = &GenerationFailure{Stage: "ineligible"}
}

// retryImage reports the original result even when committed output prevents
// another attempt. User errors count as healthy provider responses.
func retryImage(ctx context.Context, p GenerationPorts, selected GenerationSelection, result GenerationOutcome) bool {
	if result.ImageError {
		if result.ImageErrorRetryable {
			p.ReportGeneration(ctx, selected, result.Result, false, result.Err)
		} else {
			p.ReportGeneration(ctx, selected, result.Result, true, nil)
		}
		p.ObserveGeneration(GenerationEvent{Kind: "image_error", Selection: selected, Outcome: result})
		return false
	}
	if result.Failure == nil {
		p.EndGeneration(GenerationFailure{Stage: "unexpected", Err: result.Err, Outcome: result})
		return false
	}
	p.ReportGeneration(ctx, selected, result.Result, false, result.Err)
	// Failure feedback has already been sent when writer changes stop
	// recovery, preventing another image attempt from appending output after
	// this response has progressed.
	if result.OutputChanged || !result.Failure.RetryNext {
		if result.OutputChanged {
			p.ObserveGeneration(GenerationEvent{Kind: "after_output", Selection: selected, Outcome: result})
		}
		p.EndGeneration(GenerationFailure{Stage: "exhausted", Outcome: result})
		return false
	}
	if p.GenerationClientGone() {
		p.ObserveGeneration(GenerationEvent{Kind: "forward_canceled", Selection: selected, Outcome: result})
		return false
	}
	return true
}

// retryVideo checks feedback and output before retrying a submission.
func retryVideo(ctx context.Context, p GenerationPorts, selected GenerationSelection, result GenerationOutcome) bool {
	if result.Failure == nil {
		p.ReportGeneration(ctx, selected, nil, false, nil)
		p.EndGeneration(GenerationFailure{Stage: "unexpected", Err: result.Err, Outcome: result})
		return false
	}
	if p.GenerationClientGone() {
		p.ObserveGeneration(GenerationEvent{Kind: "forward_canceled", Selection: selected, Outcome: result})
		return false
	}
	if result.ReportFailure {
		p.ReportGeneration(ctx, selected, nil, false, nil)
	}
	if result.OutputChanged || !result.Failure.RetryNext {
		p.EndGeneration(GenerationFailure{Stage: "exhausted", Outcome: result})
		return false
	}
	return true
}
