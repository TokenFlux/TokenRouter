package creative

import (
	"context"
	"errors"
	"math"
	"strings"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
)

// billing.go builds and submits creative reservation, capture, and release
// commands from saved run funding data.
// Creative tasks reserve estimated funds before their inputs enter the worker
// queue. Capture and release address the same reservation through a task
// reference, while each action has its own stable billing request identifier.
// The funds store owns deduplication and persistent funding updates; this
// adapter constructs commands from the saved run snapshot.
const (
	// Funds operations use the hold, capture, and release identifiers for billing
	// deduplication. The settlement identifier names the separately recorded usage
	// row and its stable local request identity.
	// reservation funds action prefix.
	creativeHoldRequestPrefix = "creative_hold:"
	// successful work charge prefix.
	creativeCaptureRequestPrefix = "creative_capture:"
	// unused reservation release prefix.
	creativeReleaseRequestPrefix = "creative_release:"
	// usage recording billing prefix.
	creativeSettlementRequestPrefix = "creative_settle:"

	// FundingScope identifies the creative task registration used by billing
	// transaction participant selection and the saved task funds reference.
	FundingScope billing.TaskScope = "creative"
)

// FundingStore applies creative task reservations and their later funding actions.
type FundingStore interface {
	// Reserve freezes funds using the command reservation identifier and task
	// reference. Implementations return the funding allocation snapshot for later
	// capture or release and report admission failures before success.
	Reserve(context.Context, *billing.TaskFundsCommand) (*billing.TaskFundsResult, error)
	// Capture charges confirmed task work against the reservation referenced by
	// the command. Implementations use the capture identifier to handle retries
	// and return actual amounts and allocations for usage recording.
	Capture(context.Context, *billing.TaskFundsCommand) (*billing.TaskFundsResult, error)
	// Release returns unused task reservations using the command task reference.
	// Implementations identify repeated release actions through RequestID and
	// report billing fingerprint conflicts for the creative recovery caller to
	// classify.
	Release(context.Context, *billing.TaskFundsCommand) (*billing.TaskFundsResult, error)
}

// Funding translates saved creative pricing and reservation metadata into
// billing funds actions.
type Funding struct {
	Store FundingStore // task reservation funds implementation
	// ResolveUsageCosts prices provider quota and usage components once before capture.
	ResolveUsageCosts func(context.Context, *CreativeRun, float64, int) (*billing.TaskUsageCosts, error)
}

// CreativeHoldRequestID returns the stable reservation identifier for runID
// after trimming whitespace. Reserve uses this value to associate repeat
// processing with that run action; an empty identifier suffix is not rejected
// here.
func CreativeHoldRequestID(runID string) string {
	return creativeHoldRequestPrefix + strings.TrimSpace(runID)
}

// CreativeCaptureRequestID returns the stable capture identifier for runID
// after trimming whitespace. Capture uses this value to associate repeat
// processing with that run action; an empty identifier suffix is not rejected
// here.
func CreativeCaptureRequestID(runID string) string {
	return creativeCaptureRequestPrefix + strings.TrimSpace(runID)
}

// CreativeReleaseRequestID returns the stable release identifier for runID
// after trimming whitespace. Release uses this value to associate repeat
// processing with that run action; an empty identifier suffix is not rejected
// here.
func CreativeReleaseRequestID(runID string) string {
	return creativeReleaseRequestPrefix + strings.TrimSpace(runID)
}

// CreativeSettlementRequestID returns the stable usage settlement identifier
// for runID after trimming whitespace. RecordCreativeUsageLog uses this value
// to associate repeat processing with that run action; an empty identifier
// suffix is not rejected here.
func CreativeSettlementRequestID(runID string) string {
	return creativeSettlementRequestPrefix + strings.TrimSpace(runID)
}

// BuildHoldCommand pins the task identity and immutable pricing. The store
// locks and loads the original reservation before capture or release.
func BuildHoldCommand(run *CreativeRun, requestID string, actualBaseAmount float64) (*billing.TaskFundsCommand, error) {
	if run == nil || run.APIKeyID <= 0 {
		return nil, ErrCreativeBillingHoldFailed
	}
	peak := run.PeakMultiplier
	if peak <= 0 {
		peak = 1
	}
	groupID := run.GroupID
	cmd := &billing.TaskFundsCommand{
		RequestID:                       requestID,
		APIKeyID:                        run.APIKeyID,
		UserID:                          run.UserID,
		ActorUserID:                     run.UserID,
		GroupID:                         &groupID,
		Task:                            FundingReference(run.RunID),
		APIKeyBillingMode:               billing.APIKeyBillingModeAuto,
		HoldAmount:                      run.EstimatedCost,
		BaseAmountUSD:                   run.EstimatedBaseAmountUSD,
		ActualBaseAmountUSD:             actualBaseAmount,
		SubscriptionRateMultiplier:      math.Max(run.SubscriptionRateMultiplier, 0),
		SubscriptionRateMultiplierScale: peak,
		BalanceRateMultiplier:           math.Max(run.BalanceRateMultiplier, 0),
		ReservedAt:                      run.CreatedAt,
		RequestPayloadHash:              strings.TrimSpace(run.RequestFingerprint),
	}
	return cmd, nil
}

// Reserve applies the estimated reservation and updates the supplied nonnil
// run with returned funding amounts. A configured store is required even for
// zero-cost runs, which clear balance and subscription holds directly.
// Successful paid reservations mark AllowanceReserved so later compensation
// uses the reserved allowance state.
func (funding Funding) Reserve(ctx context.Context, run *CreativeRun) error {
	if funding.Store == nil {
		return ErrCreativeBillingHoldFailed.WithCause(errors.New("creative billing repository is not configured"))
	}
	if run.EstimatedBaseAmountUSD == 0 && run.EstimatedCost == 0 {
		// Free task creation clears these funding sources before
		// provisioning continues.
		// The caller can use the resulting run snapshot for the same
		// recovery flow as
		// paid tasks even though no funds-store reservation was submitted.
		run.BalanceHoldAmount = 0
		run.SubscriptionHoldAllocations = nil
		return nil
	}
	cmd, err := BuildHoldCommand(run, CreativeHoldRequestID(run.RunID), 0)
	if err != nil {
		return err
	}
	// Reservation counts toward key and member quotas and persists that
	// fact on the run.
	// Capture and release use the persisted run.AllowanceReserved flag.
	cmd.AllowanceReserved = true
	result, err := funding.Store.Reserve(ctx, cmd)
	if err != nil {
		if errors.Is(err, billing.ErrTaskNotFound) {
			return ErrCreativeRunNotFound.WithCause(err)
		}
		if errors.Is(err, billing.ErrTaskInsufficientBalance) {
			return ErrCreativeInsufficientBalance.WithCause(err)
		}
		if errors.Is(err, billing.ErrConcurrentCostLimitExceeded) || errors.Is(err, billing.ErrBillingServiceUnavailable) {
			return err
		}
		if errors.Is(err, billing.ErrAPIKeyQuotaExhausted) || errors.Is(err, billing.ErrAPIKeyRateLimit5hExceeded) || errors.Is(err, billing.ErrAPIKeyRateLimit1dExceeded) ||
			errors.Is(err, billing.ErrAPIKeyRateLimit7dExceeded) || errors.Is(err, billing.ErrTeamMemberDailyExceeded) || errors.Is(err, billing.ErrTeamMemberWeeklyExceeded) ||
			errors.Is(err, billing.ErrTeamMemberMonthlyExceeded) {
			return err
		}
		return ErrCreativeBillingHoldFailed.WithCause(err)
	}
	if result != nil {
		run.BalanceHoldAmount = result.BalanceAmountUSD
		run.SubscriptionHoldAllocations = billing.SubscriptionHoldAllocations(result.BillingAllocations)
		holdAmount := result.HoldAmountUSD
		run.HoldAmount = &holdAmount
		run.EstimatedCost = result.EstimatedAmountUSD
	}
	// The store may persist allowance reservation through its transaction
	// participant.
	// Update this caller snapshot as well so creation compensation carries the same
	// reservation state into the later release command.
	run.AllowanceReserved = true
	return nil
}

// Capture charges the nonnegative successful-image count using the run base
// price and saved funding sources. Callers supply a nonnil run; a returned
// funds result carries the actual cost for settlement completion. GIF calls
// require ActualFrameCount rebuilt from durable successful output metadata;
// requested frames determine only the hold, never the actual capture quantity.
func (funding Funding) Capture(ctx context.Context, run *CreativeRun, successCount int) (*billing.TaskFundsResult, error) {
	if funding.Store == nil {
		return nil, ErrCreativeSettlementBillingFail.WithCause(errors.New("creative billing repository is not configured"))
	}
	var actualBase float64
	switch NormalizeCreativePricingMode(run.PricingMode) {
	case string(pricing.BillingModeToken):
		if successCount > 0 {
			if run.ActualBaseAmountUSD != nil {
				actualBase = math.Max(*run.ActualBaseAmountUSD, 0)
			} else {
				actualBase = math.Max(run.EstimatedBaseAmountUSD, 0)
			}
		}
	case string(pricing.BillingModePerRequest):
		if successCount > 0 {
			actualBase = math.Max(run.BaseUnitPrice, 0)
		}
	default:
		if successCount > 0 && run.ActualBaseAmountUSD != nil {
			actualBase = math.Max(*run.ActualBaseAmountUSD, 0)
		} else {
			actualBase = pricing.ComputeImageBaseAmountUSD(pricing.ImageBaseCostInput{
				ImageUsage:          run.ImageUsage,
				BaseUnitPrice:       run.BaseUnitPrice,
				OutputCount:         successCount,
				RequestedFrameCount: run.FrameCount,
				ActualFrameCount:    run.ActualFrameCount,
			}).BaseAmountUSD
		}
	}
	cmd, err := BuildHoldCommand(run, CreativeCaptureRequestID(run.RunID), actualBase)
	if err != nil {
		return nil, err
	}
	if successCount > 0 && run.ProviderID != nil && *run.ProviderID > 0 {
		cmd.ProviderID = *run.ProviderID
		cmd.UsageCosts = run.CapturedCosts
		if cmd.UsageCosts == nil && funding.ResolveUsageCosts != nil {
			cmd.UsageCosts, err = funding.ResolveUsageCosts(ctx, run, actualBase, successCount)
			if err != nil {
				return nil, ErrCreativeSettlementBillingFail.WithCause(err)
			}
		}
		if costs := cmd.UsageCosts; costs != nil {
			cmd.ProviderType, cmd.ProviderQuotaCost = costs.ProviderType, costs.ProviderQuotaCost
		}
	}
	result, err := funding.Store.Capture(ctx, cmd)
	if err != nil {
		if errors.Is(err, billing.ErrTaskNotFound) {
			return nil, ErrCreativeRunNotFound.WithCause(err)
		}
		return nil, ErrCreativeSettlementBillingFail.WithCause(err)
	}
	if result == nil {
		return nil, ErrCreativeSettlementBillingFail.WithCause(billing.ErrTaskFundingConflict)
	}
	run.CapturedCosts = result.UsageCosts
	run.AllowanceReserved = false
	return result, nil
}

// Release returns only an existing hold. Never infer a refund from a
// conflicting fingerprint, which needs reconciliation against the receipt.
func (funding Funding) Release(ctx context.Context, run *CreativeRun) error {
	if run == nil {
		return nil
	}
	if funding.Store == nil {
		return ErrCreativeBillingHoldFailed
	}
	holdAmount := run.EstimatedCost
	if run.HoldAmount != nil {
		holdAmount = *run.HoldAmount
	}
	if holdAmount <= 0 && run.EstimatedBaseAmountUSD <= 0 && !run.AllowanceReserved {
		return nil
	}
	cmd, err := BuildHoldCommand(run, CreativeReleaseRequestID(run.RunID), 0)
	if err != nil {
		return err
	}
	if _, err := funding.Store.Release(ctx, cmd); err != nil {
		if errors.Is(err, billing.ErrTaskNotFound) {
			return ErrCreativeRunNotFound.WithCause(err)
		}
		return ErrCreativeBillingHoldFailed.WithCause(err)
	}
	run.AllowanceReserved = false
	return nil
}

// FundingReference identifies a creative run and its original reservation
// request after trimming whitespace. Capture and release use this reference to
// find the reserved funds even though their own action identifiers differ.
func FundingReference(id string) billing.TaskReference {
	id = strings.TrimSpace(id)
	return billing.TaskReference{Scope: FundingScope, ID: id, ReserveRequestID: CreativeHoldRequestID(id)}
}
