package billing

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/shopspring/decimal"
)

// settlement.go normalizes billing commands, builds replay fingerprints and
// plans task fund capture.
// A financial operation key identifies a settlement independently of the local
// request displayed in usage records. Fingerprints retain supplied funding and
// usage facts before storage-bound counters are rounded, so ordinary request
// replay compares the raw charge while wallet and Key arithmetic share
// eight-decimal amounts.
//
// Tasks use one base-amount contract. Storage loads reserved shares under
// lock. Mutable allocations and allowance flags never enter replay identity.

const (
	// UsageBillingMonetaryScale is the decimal scale for balance and API key monetary counters,
	// matching NUMERIC(20,8) columns such as users.balance and api_keys.quota_used.
	UsageBillingMonetaryScale = 8
)

var (
	ErrTaskInsufficientBalance       = errors.New("insufficient balance for task hold")
	ErrTaskNotFound                  = errors.New("funding task not found")
	ErrUsageBillingRequestIDRequired = errors.New("usage billing request_id is required")
	ErrUsageBillingRequestConflict   = errors.New("usage billing request fingerprint conflict")
	ErrTaskFundingConflict           = errors.New("task funding state or receipt conflict")
)

// UsageBillingCommand records one request financial identity, payer and
// captured usage for transactional settlement. Callers retain its optional
// pointers and give Normalize exclusive access to the command while storage
// uses it.
type UsageBillingCommand struct {
	// RequestID is trimmed by Normalize. SettlementStore rejects an empty key for
	// a nonnil command before starting financial transaction work.
	RequestID string // financial operation key
	APIKeyID  int64  // credential accounting identity
	// RequestFingerprint remains verbatim when nonblank. Normalize computes a
	// missing digest before rounding monetary counters, using the captured raw
	// amount facts.
	RequestFingerprint string // financial replay digest
	// RequestPayloadHash contributes trimmed nonempty text to an automatically
	// computed fingerprint. Normalize leaves the stored field unchanged, so
	// callers supply any payload hashing themselves.
	RequestPayloadHash string // optional request payload digest
	// APIKeyBillingMode and PreferredSubscriptionID preserve admission funding
	// together. Normalize defaults unsupported or omitted modes to auto and
	// clears the pinned identity outside subscription mode.
	APIKeyBillingMode       string // captured request funding mode
	PreferredSubscriptionID *int64 // optional pinned grant identity

	// UserID pays the charge, while ActorUserID and TeamID retain the actor.
	// PostgreSQL accumulates member usage only for a present TeamID and positive
	// actor distinct from the payer.
	UserID      int64  // financial payer user identity
	ActorUserID int64  // request acting user identity
	TeamID      *int64 // optional acting team identity
	ProviderID  int64  // executing provider record identity
	// GroupID selects subscription coverage and plan rate overrides when
	// positive. The request fingerprint omits this field; callers retain the
	// captured final-group selection.
	GroupID *int64 // optional final funding group
	// BillableAmountUSD and BaseAmountUSD select the allocation basis. A positive
	// BaseAmountUSD drives rate-dependent source coverage; otherwise
	// BillableAmountUSD supplies the monetary amount directly.
	BillableAmountUSD float64 // USD
	BaseAmountUSD     float64 // USD
	// SubscriptionRateMultiplier and SubscriptionRateMultiplierScale choose
	// subscription cost, while BalanceRateMultiplier prices uncovered base usage.
	// The scale applies to selected plan overrides; the supplied default
	// subscription factor is already scaled.
	SubscriptionRateMultiplier      float64 // default subscription charge factor
	SubscriptionRateMultiplierScale float64 // plan override scaling factor
	BalanceRateMultiplier           float64 // uncovered balance charge factor
	// HoldRequestID links this completion to its local admission even when
	// a provider operation supplies a different financial deduplication key.
	HoldRequestID string
	// SoftHolds describes concurrent reservations, outside the replay identity.
	SoftHolds SoftHolds
	// IncludeAllocationPricing asks AllocateSubscriptions to retain covered base
	// amount and chosen factor on returned subscription allocations. Request
	// fingerprinting omits this storage-detail flag.
	IncludeAllocationPricing bool // allocation pricing detail flag
	// ProviderType is fingerprinted after trimming. PostgreSQL quota writes
	// compare the supplied value to API Key and Bedrock types ignoring case,
	// without trimming that comparison.
	ProviderType         string // captured executing provider type
	Model                string // captured full billing model
	ServiceTier          string // captured billing service tier
	ReasoningEffort      string // captured final reasoning effort
	BillingType          int8   // usage record billing category
	InputTokens          int    // reported input token count
	OutputTokens         int    // reported output token count
	CacheCreationTokens  int    // reported aggregate cache writes
	CacheReadTokens      int    // reported cache read count
	ImageCacheReadTokens int    // explicit cached image token subset
	ImageFrameCount      int    // observed animation frame units
	ImageCount           int    // reported generated image count
	MediaType            string // captured billed media category

	// APIKeyQuotaCost, APIKeyRateLimitCost and ProviderQuotaCost are rounded
	// after fingerprinting. Their positive values enable respective writes; base
	// allocation substitutes the final user charge for the two Key amounts.
	APIKeyQuotaCost     float64 // USD
	APIKeyRateLimitCost float64 // USD
	ProviderQuotaCost   float64 // USD
}

// ProviderQuotaState contains post-increment provider usage and configured
// limits returned from the funding transaction.
type ProviderQuotaState struct {
	// TotalUsed and TotalLimit describe cumulative quota, DailyUsed and
	// DailyLimit the daily window, and WeeklyUsed and WeeklyLimit the weekly
	// window, and MonthlyUsed and MonthlyLimit the monthly window. Positive
	// limits govern threshold-crossing notifications against
	// these post-update observations.
	TotalUsed    float64 // USD
	TotalLimit   float64 // USD
	DailyUsed    float64 // USD
	DailyLimit   float64 // USD
	WeeklyUsed   float64 // USD
	WeeklyLimit  float64 // USD
	MonthlyUsed  float64 // USD
	MonthlyLimit float64 // USD
}

// UsageBillingApplyResult reports whether request funding was newly applied
// and the resulting source charges and quota observations.
type UsageBillingApplyResult struct {
	// Exchanges are post-commit lease transfers, never replayed.
	Exchanges     []HoldExchange
	balanceSynced bool
	// Applied distinguishes newly committed financial work from a matching
	// replay. Settlement effects are triggered by the owning caller after
	// examining this application result.
	Applied bool // new financial application flag
	// APIKeyQuotaExhausted reports a positive Key quota crossing returned by SQL.
	// It can report the crossing while a soft-deleted Key keeps its stored
	// status.
	APIKeyQuotaExhausted bool // new quota crossing observation
	// NewBalance is present for a positive deducted balance amount. Nil leaves
	// callers without a new wallet observation, including matching replay
	// results.
	NewBalance *float64 // optional resulting wallet balance
	// QuotaState is present after an eligible positive provider increment. Nil
	// causes notification consumers to use their separate repository-read path
	// when needed.
	QuotaState            *ProviderQuotaState // optional updated provider quota
	SubscriptionAmountUSD float64             // USD
	BalanceAmountUSD      float64             // USD
	// BillingAllocations lists subscription sources before any positive balance
	// charge. Each returned record retains its pricing detail only when requested
	// during allocation.
	BillingAllocations []BillingAllocation // ordered committed funding records
	// EffectiveRateMultiplier is the combined billed amount divided by a positive
	// BaseAmountUSD. Legacy monetary allocation leaves this optional factor
	// absent.
	EffectiveRateMultiplier *float64 // optional effective source factor
}

// TaskFundsCommand describes a financial action. Storage supplies the prior
// reservation from the locked task, never from a possibly stale worker copy.
type TaskFundsCommand struct {
	UsageCosts                      *TaskUsageCosts
	RequestID                       string
	RequestFingerprint              string
	RequestPayloadHash              string
	UserID                          int64
	ActorUserID                     int64
	TeamID                          *int64
	APIKeyID                        int64
	GroupID                         *int64
	APIKeyBillingMode               string
	PreferredSubscriptionID         *int64
	Task                            TaskReference
	ReservedAt                      time.Time
	BaseAmountUSD                   float64
	ActualBaseAmountUSD             float64
	SubscriptionRateMultiplier      float64
	SubscriptionRateMultiplierScale float64
	BalanceRateMultiplier           float64
	ProviderID                      int64
	ProviderType                    string
	ProviderQuotaCost               float64
	// Current reservation pressure is never included in the replay identity.
	SoftHolds SoftHolds
	// The following amounts are populated by the funding transaction.
	HoldAmount                  float64
	ActualAmount                float64
	BalanceHoldAmount           float64
	SubscriptionHoldAllocations []BillingAllocation
	AllowanceReserved           bool
}

// SoftHolds contains existing in-flight API reservations for the payer.
type SoftHolds struct {
	restricted bool
	// Only the settling request can spend its owned reservations. An offered
	// share remains protected until the planner funds its replacement.
	owned         map[int64]float64
	budget        float64
	offers        map[int64][]quotaOffer
	Wallet        float64
	Subscriptions map[int64]float64
}

// TaskFundsResult carries the committed breakdown on both first application
// and replay. Wallet and provider observations are only valid on first commit.
type TaskFundsResult struct {
	// Exchanges apply only to the first successful capture.
	Exchanges             []HoldExchange
	BaseAmountUSD         float64 // unmultiplied amount captured
	UsageCosts            *TaskUsageCosts
	Applied               bool
	NewBalance            *float64
	FrozenBalance         *float64
	QuotaState            *ProviderQuotaState
	HoldAmountUSD         float64
	EstimatedAmountUSD    float64
	ActualAmountUSD       float64
	SubscriptionAmountUSD float64
	BalanceAmountUSD      float64
	BillingAllocations    []BillingAllocation
}

// TaskScope identifies the task family registered with the funding store for
// transaction participation.
type TaskScope string

// TaskReference ties each action to the registered participant and hold.
type TaskReference struct {
	Scope            TaskScope
	ID               string
	ReserveRequestID string
}

// Normalize trims the financial key, resolves funding mode and prepares
// request replay data in place. Nil commands return immediately, unsupported
// modes select auto, and the pinned ID survives only subscription funding.
//
// A supplied nonblank fingerprint remains verbatim. For a missing one, a
// shallow command copy keeps an omitted mode empty for compatibility while
// supplied modes use their normalized value; raw amounts enter the digest
// before the three storage-bound counters are quantized. Callers supply
// exclusive command access and retain the raw captured values when
// constructing another replay command.
func (c *UsageBillingCommand) Normalize() {
	if c == nil {
		return
	}
	c.RequestID = strings.TrimSpace(c.RequestID)
	rawMode := strings.TrimSpace(c.APIKeyBillingMode)
	mode, ok := NormalizeAPIKeyBillingMode(c.APIKeyBillingMode)
	// Unsupported funding text selects auto allocation, so later mode handling
	// clears the unrelated pinned identity instead of treating invalid text as
	// subscription-only funding.
	if !ok {
		mode = APIKeyBillingModeAuto
	}
	if strings.TrimSpace(c.RequestFingerprint) == "" {
		// Build the digest from a shallow raw-amount copy. Keeping omitted mode text
		// empty lets historical auto-mode retries retain their established financial
		// identity encoding.
		fingerprintCommand := *c
		if rawMode == "" {
			fingerprintCommand.APIKeyBillingMode = ""
		} else {
			fingerprintCommand.APIKeyBillingMode = mode
		}
		if mode != APIKeyBillingModeSubscription {
			fingerprintCommand.PreferredSubscriptionID = nil
		}
		c.RequestFingerprint = buildUsageBillingFingerprint(&fingerprintCommand)
	}
	c.APIKeyBillingMode = mode
	if mode != APIKeyBillingModeSubscription {
		c.PreferredSubscriptionID = nil
	}
	// Round storage counters after retaining their raw fingerprint facts.
	// Reversing these phases can turn an unchanged captured request into a replay
	// conflict across precision changes.
	c.quantizeMonetaryFields()
}

// quantizeMonetaryFields rounds the three directly stored monetary counters to
// UsageBillingMonetaryScale on a nonnil command. Normalize calls it after
// fingerprinting; billable and base amounts retain their precision, and
// PostgreSQL rounds the eventual balance deduction after allocation.
func (c *UsageBillingCommand) quantizeMonetaryFields() {
	c.APIKeyQuotaCost = QuantizeUsageBillingAmount(c.APIKeyQuotaCost)
	c.APIKeyRateLimitCost = QuantizeUsageBillingAmount(c.APIKeyRateLimitCost)
	c.ProviderQuotaCost = QuantizeUsageBillingAmount(c.ProviderQuotaCost)
}

// QuantizeUsageBillingAmount rounds finite nonzero amounts to eight decimals
// with decimal half-away-from-zero arithmetic. Zero, NaN and either infinity
// pass through unchanged; callers perform financial validity checks separately
// from precision normalization.
func QuantizeUsageBillingAmount(v float64) float64 {
	return quantizeAmount(v, UsageBillingMonetaryScale)
}

// QuantizeTaskAmount matches PostgreSQL NUMERIC(20,10) for durable task
// amounts and rates. Format rounding of a binary float can differ at ties.
// @project-doc docs/domains/routing_and_billing.md#usage_settlement
func QuantizeTaskAmount(v float64) float64 {
	return quantizeAmount(v, 10)
}

func quantizeAmount(v float64, scale int32) float64 {
	if v == 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return v
	}
	// Use the float's shortest decimal representation before rounding. The
	// conversion's exactness result is discarded because the public result
	// remains a float64 monetary amount.
	quantized, _ := decimal.NewFromFloat(v).Round(scale).Float64()
	return quantized
}

// buildUsageBillingFingerprint returns a SHA-256 hex digest of the supplied
// request funding and usage facts. Nil input returns empty text; absent team
// and pinned identities encode as zero. Selected text fields and an optional
// payload digest are trimmed, while amounts use ten digits after the decimal
// point.
//
// Normalize supplies the compatibility mode and raw counters before storage
// rounding. The financial key, final GroupID and allocation-detail flags are
// excluded, so callers keep those request facts consistent when retrying the
// same key. Callers supply valid captured financial facts; selected text
// fields use the established pipe-delimited encoding before hashing.
func buildUsageBillingFingerprint(c *UsageBillingCommand) string {
	if c == nil {
		return ""
	}
	teamID := int64(0)
	if c.TeamID != nil {
		teamID = *c.TeamID
	}
	preferredSubscriptionID := int64(0)
	if c.PreferredSubscriptionID != nil {
		preferredSubscriptionID = *c.PreferredSubscriptionID
	}
	// Encode amounts to ten decimal places for the established request identity.
	// Smaller differences can collapse to the same text, while crossing a printed
	// rounding boundary still changes it.
	raw := fmt.Sprintf(
		"%d|%d|%d|%d|%d|%s|%s|%s|%s|%d|%d|%d|%d|%d|%d|%s|%0.10f|%0.10f|%0.10f|%0.10f|%0.10f|%0.10f|%0.10f|%0.10f",
		c.UserID,
		c.ActorUserID,
		teamID,
		c.ProviderID,
		c.APIKeyID,
		strings.TrimSpace(c.ProviderType),
		strings.TrimSpace(c.Model),
		strings.TrimSpace(c.ServiceTier),
		strings.TrimSpace(c.ReasoningEffort),
		c.BillingType,
		c.InputTokens,
		c.OutputTokens,
		c.CacheCreationTokens,
		c.CacheReadTokens,
		c.ImageCount,
		strings.TrimSpace(c.MediaType),
		c.BillableAmountUSD,
		c.BaseAmountUSD,
		c.SubscriptionRateMultiplier,
		c.SubscriptionRateMultiplierScale,
		c.BalanceRateMultiplier,
		c.APIKeyQuotaCost,
		c.APIKeyRateLimitCost,
		c.ProviderQuotaCost,
	)
	// Extend only animated identities so replaying an older static settlement
	// retains its original fingerprint after the new frame field is introduced.
	if c.ImageCacheReadTokens > 0 {
		raw += fmt.Sprintf("|image_cache:%d", c.ImageCacheReadTokens)
	}
	if c.ImageFrameCount > 0 {
		raw += fmt.Sprintf("|image_frames:%d", c.ImageFrameCount)
	}
	raw += fmt.Sprintf("|%s|%d", c.APIKeyBillingMode, preferredSubscriptionID)
	if payloadHash := strings.TrimSpace(c.RequestPayloadHash); payloadHash != "" {
		raw += "|" + payloadHash
	}
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// HashUsageRequestPayload hashes the supplied nonempty payload bytes with
// SHA-256 and returns lowercase hex. Empty input returns empty text, letting
// callers omit payload identity from their financial fingerprint.
func HashUsageRequestPayload(payload []byte) string {
	if len(payload) == 0 {
		return ""
	}
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

// Normalize derives the fingerprint from immutable facts using the timestamp
// precision stored by PostgreSQL. Reusing a command cannot retain a stale hash.
func (c *TaskFundsCommand) Normalize() {
	if c == nil {
		return
	}
	c.RequestID = strings.TrimSpace(c.RequestID)
	c.Task.ID = strings.TrimSpace(c.Task.ID)
	mode, ok := NormalizeAPIKeyBillingMode(c.APIKeyBillingMode)
	if !ok {
		mode = APIKeyBillingModeAuto
	}
	c.APIKeyBillingMode = mode
	if mode != APIKeyBillingModeSubscription {
		c.PreferredSubscriptionID = nil
	}
	// Use the same decimal inputs before and after a database round trip.
	c.BaseAmountUSD = QuantizeTaskAmount(c.BaseAmountUSD)
	c.ActualBaseAmountUSD = QuantizeTaskAmount(c.ActualBaseAmountUSD)
	c.SubscriptionRateMultiplier = QuantizeTaskAmount(c.SubscriptionRateMultiplier)
	c.SubscriptionRateMultiplierScale = QuantizeTaskAmount(c.SubscriptionRateMultiplierScale)
	c.BalanceRateMultiplier = QuantizeTaskAmount(c.BalanceRateMultiplier)
	c.RequestFingerprint = buildTaskFundsFingerprint(c)
}

// buildTaskFundsFingerprint excludes live quotas and mutable funding results.
func buildTaskFundsFingerprint(c *TaskFundsCommand) string {
	id := func(v *int64) int64 {
		if v != nil {
			return *v
		}
		return 0
	}
	raw := fmt.Sprintf("%q|%q|%q|%q|%d|%d|%d|%d|%d|%s|%d|%.10f|%.10f|%.10f|%.10f|%.10f|%d|%q",
		c.Task.Scope, c.Task.ID, c.Task.ReserveRequestID, c.RequestID, c.UserID, c.ActorUserID, id(c.TeamID), c.APIKeyID, id(c.GroupID),
		c.APIKeyBillingMode, id(c.PreferredSubscriptionID), c.BaseAmountUSD, c.ActualBaseAmountUSD, c.SubscriptionRateMultiplier,
		c.SubscriptionRateMultiplierScale, c.BalanceRateMultiplier, c.ReservedAt.UnixMicro(), strings.TrimSpace(c.RequestPayloadHash))
	return HashUsageRequestPayload([]byte(raw))
}

// CloneBillingAllocation copies an allocation, replaces its monetary AmountUSD
// and clones present subscription and plan ID pointers. BaseAmountUSD and
// RateMultiplier remain copied as supplied, so this helper does not rescale
// pricing detail to the replacement amount.
func CloneBillingAllocation(allocation BillingAllocation, amount float64) BillingAllocation {
	cloned := allocation
	cloned.AmountUSD = amount
	// Clone optional source IDs before returning the replacement allocation,
	// allowing callers to retain its identity pointers independently while scalar
	// pricing detail remains as supplied.
	if allocation.SubscriptionID != nil {
		value := *allocation.SubscriptionID
		cloned.SubscriptionID = &value
	}
	if allocation.PlanID != nil {
		value := *allocation.PlanID
		cloned.PlanID = &value
	}
	return cloned
}

// CloneBillingAllocations copies a slice of billing allocations and clones each
// entry's optional subscription and plan ID pointers. Nil input returns nil,
// while nonnil empty input returns an allocated empty slice.
func CloneBillingAllocations(values []BillingAllocation) []BillingAllocation {
	if values == nil {
		return nil
	}
	out := make([]BillingAllocation, len(values))
	for i, v := range values {
		out[i] = CloneBillingAllocation(v, v.AmountUSD)
	}
	return out
}

// SubscriptionHoldAllocations filters positive subscription allocations that
// carry a nonnil subscription ID and returns independent copies with cloned
// identity pointers. Non-subscription entries and zero-amount rows are omitted.
func SubscriptionHoldAllocations(values []BillingAllocation) []BillingAllocation {
	out := make([]BillingAllocation, 0, len(values))
	for _, v := range values {
		if v.Type == BillingAllocationTypeSubscription && v.AmountUSD > 0 && v.SubscriptionID != nil {
			out = append(out, CloneBillingAllocation(v, v.AmountUSD))
		}
	}
	return out
}
