//go:build integration

package billing_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/apikey"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	billingpg "github.com/TokenFlux/TokenRouter/internal/billing/postgres"
	"github.com/TokenFlux/TokenRouter/internal/billing/pricing"
	billingredis "github.com/TokenFlux/TokenRouter/internal/billing/rediscache"
	"github.com/TokenFlux/TokenRouter/internal/creative"
	creativepg "github.com/TokenFlux/TokenRouter/internal/creative/postgres"
	"github.com/TokenFlux/TokenRouter/internal/creative/rediscache"
	"github.com/TokenFlux/TokenRouter/internal/gateway/image"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/pkg/timezone"
	"github.com/TokenFlux/TokenRouter/internal/provider"
	"github.com/TokenFlux/TokenRouter/internal/routing"
	"github.com/TokenFlux/TokenRouter/internal/testutil/rediscontainer"
)

// task_funding_outcome_integration_test.go verifies creative outcome persistence and funding against PostgreSQL.
//
// Creative provider outcomes connect a run and its output state to a settlement
// outbox record. A PostgreSQL trigger rejects that outbox insert so the fixture
// can check that the run remains running, its output remains pending, and its
// outcome timestamp remains absent.
//
// Removing the trigger permits the original outcome and a conflicting replay
// while leaving one settlement operation. Completion then records lost delivery
// and actual cost. Separate funding cases delegate the task reservation write
// before injecting failure, inspect payer funds and request claims, and retry
// through a working task writer. Native capture replay checks an unapplied
// second result with one persisted charge. Token cases store output bytes in
// Redis and settle from PostgreSQL metadata to verify both overage and refund.

// failingProjection injects reservation failure after its delegate persists
// task funding metadata.
type failingProjection struct {
	// TaskProjection uses the funding transaction for its writes;
	// SaveReservation injects failure after that delegate succeeds so its
	// caller can exercise rollback.
	billingpg.TaskProjection
}

// fundingBalanceReader reads spendable and frozen amounts from the same row.
type fundingBalanceReader struct{}

// TestProviderOutcomeRollbackAndDeliveryLost rejects a creative outbox insert
// through a PostgreSQL trigger. Outcome state rolls back, retry creates one
// settle record, and completion records lost delivery with actual cost. A conflicting replay
// cannot replace the original estimated token source and charge.
func TestProviderOutcomeRollbackAndDeliveryLost(t *testing.T) {
	ctx := context.Background()
	client := committedEntitlementClient(t)
	user := mustCreateUser(t, client, &identity.User{Email: "test-" + uuid.NewString() + "@example.com", Balance: 10})
	group := mustCreateGroup(t, client, &routing.Group{Name: "test-outcome-" + uuid.NewString()})
	key := mustCreateApiKey(t, client, &apikey.APIKey{UserID: user.ID, Key: "sk-test-" + uuid.NewString(), Name: "test"})
	repo := creativepg.NewCreativeRunRepository(client)
	id := "crun_" + uuid.NewString()
	_, err := repo.CreateCreativeRun(ctx, creative.CreateCreativeRunParams{RunID: id, PricingMode: string(pricing.BillingModeToken), UserID: user.ID, GroupID: group.ID, APIKeyID: key.ID, Model: "image", RequestedModel: "image", Operation: image.OperationGenerate, RequestedOutputCount: 1, ImageSize: "1K", ResponseMIMEType: "image/png", PromptHash: "hash", RequestFingerprint: "fingerprint"})
	require.NoError(t, err)
	require.NoError(t, repo.MarkCreativeRunRunning(ctx, id, 0, time.Now()))
	outcomes, ok := repo.(creative.ProviderOutcomeStore)
	require.True(t, ok)
	// Reject the outbox insert after outcome writes have begun so the
	// subsequent raw task reads can detect effects that escaped the
	// enclosing PostgreSQL transaction.
	_, err = integrationDB.ExecContext(ctx, `CREATE FUNCTION test_reject_outcome() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'test outcome audit failure'; END $$;
 CREATE TRIGGER test_reject_outcome BEFORE INSERT ON creative_run_outbox FOR EACH ROW EXECUTE FUNCTION test_reject_outcome();`)
	require.NoError(t, err)
	cleanup := func() {
		_, err := integrationDB.ExecContext(context.Background(), `DROP TRIGGER IF EXISTS test_reject_outcome ON creative_run_outbox; DROP FUNCTION IF EXISTS test_reject_outcome();`)
		require.NoError(t, err)
	}
	// Retain trigger removal for failing assertions, then also remove it
	// before the successful retry; IF EXISTS makes the final cleanup safe
	// to repeat.
	t.Cleanup(cleanup)
	now := time.Now()
	expires := now.Add(time.Minute)
	mime := "image/png"
	size := int64(3)
	code := creative.OutputDeliveryPending
	metadata := []creative.CreativeRunOutput{{OutputIndex: 0, Status: creative.CreativeRunOutputStatusSucceeded, MimeType: &mime, ByteSize: &size, TransientExpiresAt: &expires, ErrorCode: &code}}
	base := 0.2
	estimate := creative.CreativeOutcomeMetadata{
		UsageSource:         creative.CreativeUsageSourceEstimated,
		OutputTokens:        1449,
		ImageOutputTokens:   1449,
		ActualBaseAmountUSD: &base,
	}
	err = outcomes.RecordProviderOutcome(ctx, id, 0, metadata, now, estimate)
	require.ErrorContains(t, err, "test outcome audit failure")
	run, err := repo.GetCreativeRunByRunID(ctx, id)
	require.NoError(t, err)
	require.Nil(t, run.ProviderResultRecordedAt)
	require.Empty(t, run.UsageSource)
	require.Nil(t, run.ActualBaseAmountUSD)
	require.Zero(t, run.ImageOutputTokens)
	require.Equal(t, creative.CreativeRunStatusRunning, run.Status)
	output, err := repo.GetCreativeRunOutput(ctx, id, 0)
	require.NoError(t, err)
	require.Equal(t, creative.CreativeRunOutputStatusPending, output.Status)
	// Remove the injected failure before recording the estimate. A later
	// report must preserve the original source, counters, amount and outbox row.
	cleanup()
	require.NoError(t, outcomes.RecordProviderOutcome(ctx, id, 0, metadata, now, estimate))
	require.NoError(t, outcomes.RecordProviderOutcome(ctx, id, 0, metadata, now, creative.CreativeOutcomeMetadata{
		UsageSource:  creative.CreativeUsageSourceUpstream,
		OutputTokens: 22,
	}))
	var count int
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM creative_run_outbox WHERE run_id=$1 AND operation='settle'`, id).Scan(&count))
	require.Equal(t, 1, count)
	require.NoError(t, outcomes.CompleteProviderOutcome(ctx, id, 0.2, true, time.Now()))
	run, err = repo.GetCreativeRunByRunID(ctx, id)
	require.NoError(t, err)
	require.Equal(t, creative.CreativeRunStatusResultLost, run.Status)
	require.Equal(t, creative.CreativeUsageSourceEstimated, run.UsageSource)
	require.Equal(t, 1449, run.ImageOutputTokens)
	require.Equal(t, &base, run.ActualBaseAmountUSD)
	require.NotNil(t, run.ActualCost)
	// Allow a small floating-point gap after reading persisted actual cost.
	require.InDelta(t, 0.2, *run.ActualCost, 1e-10)
}

// SaveReservation delegates task reservation metadata persistence and returns
// an injected error after successful writing. Delegate failures return
// directly, letting the funding transaction exercise rollback after the real
// task write.
func (p failingProjection) SaveReservation(ctx context.Context, balance float64, alloc []billing.BillingAllocation, hold, estimated float64) error {
	if err := p.TaskProjection.SaveReservation(ctx, balance, alloc, hold, estimated); err != nil {
		return err
	}
	return errors.New("test projection failure")
}

// TestTaskFundingProjectionRollback fails after task reservation metadata has
// been written in PostgreSQL. Payer balance, frozen funds, and request claims
// remain unchanged, and retry through a working writer applies.
func TestTaskFundingProjectionRollback(t *testing.T) {
	ctx := context.Background()
	client := committedEntitlementClient(t)
	user := mustCreateUser(t, client, &identity.User{Email: "test-funds-" + uuid.NewString() + "@example.com", Balance: 10})
	group := mustCreateGroup(t, client, &routing.Group{Name: "test-funds-" + uuid.NewString()})
	key := mustCreateApiKey(t, client, &apikey.APIKey{UserID: user.ID, Key: "sk-test-funds-" + uuid.NewString(), Name: "test"})
	repo := creativepg.NewCreativeRunRepository(client)
	id := "crun_" + uuid.NewString()
	_, err := repo.CreateCreativeRun(ctx, creative.CreateCreativeRunParams{RunID: id, UserID: user.ID, GroupID: group.ID, APIKeyID: key.ID, Model: "image", RequestedModel: "image", Operation: image.OperationGenerate, RequestedOutputCount: 1, ImageSize: "1K", ResponseMIMEType: "image/png", PromptHash: "hash", RequestFingerprint: "fingerprint", EstimatedCost: 0.2})
	require.NoError(t, err)
	store := billingpg.NewSettlementStore(integrationDB, timezone.NewCalendar(time.Local),

		nil, billingpg.TaskProjectionFactories{creative.FundingScope: func(tx *sql.Tx, ref billing.TaskReference) billingpg.TaskProjection {
			return failingProjection{creativepg.NewFundingParticipant(tx, ref.ID)}
		}})
	cmd := &billing.TaskFundsCommand{Task: creative.FundingReference(id), UserID: user.ID, APIKeyID: key.ID, RequestID: "creative_hold:" + id, BaseAmountUSD: 0.2, SubscriptionRateMultiplier: 1, BalanceRateMultiplier: 1}
	// Let the task writer persist before its injected error aborts
	// reservation, then inspect payer balances and the request claim before
	// a working retry.
	_, err = store.Reserve(ctx, cmd)
	require.ErrorContains(t, err, "test projection failure")
	var balance, frozen float64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT balance,COALESCE(frozen_balance,0) FROM users WHERE id=$1`, user.ID).Scan(&balance, &frozen))
	require.Equal(t, 10.0, balance)
	require.Zero(t, frozen)
	var count int
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM usage_billing_dedup WHERE request_id=$1`, cmd.RequestID).Scan(&count))
	require.Zero(t, count)
	good := billingpg.NewSettlementStore(integrationDB, timezone.NewCalendar(time.Local),

		nil, billingpg.TaskProjectionFactories{creative.FundingScope: func(tx *sql.Tx, ref billing.TaskReference) billingpg.TaskProjection {
			return creativepg.NewFundingParticipant(tx, ref.ID)
		}})
	funds := billing.NewFunds(good)
	result, err := funds.Reserve(ctx, cmd)
	require.NoError(t, err)
	require.True(t, result.Applied, fmt.Sprint(result))
}

// TestNativeCreativeFundingReplay reserves creative funding and captures the
// same request twice. The first applies, replay does not, balance is charged
// once, frozen funds clear, and one claim remains.
func TestNativeCreativeFundingReplay(t *testing.T) {
	ctx := context.Background()
	client := committedEntitlementClient(t)
	user := mustCreateUser(t, client, &identity.User{Email: "test-native-" + uuid.NewString() + "@example.com", Balance: 10})
	group := mustCreateGroup(t, client, &routing.Group{Name: "test-native-" + uuid.NewString()})
	key := mustCreateApiKey(t, client, &apikey.APIKey{UserID: user.ID, Key: "sk-test-native-" + uuid.NewString(), Name: "native"})
	repo := creativepg.NewCreativeRunRepository(client)
	run, err := repo.CreateCreativeRun(ctx, creative.CreateCreativeRunParams{RunID: "crun_" + uuid.NewString(), UserID: user.ID, GroupID: group.ID, APIKeyID: key.ID, Model: "image", RequestedModel: "image", Operation: image.OperationGenerate, RequestedOutputCount: 1, ImageSize: "1K", ResponseMIMEType: "image/png", PromptHash: "hash", RequestFingerprint: "fingerprint", EstimatedCost: 0.2, HoldAmount: 0.2, BaseUnitPrice: 0.2, EstimatedBaseAmountUSD: 0.2, SubscriptionRateMultiplier: 1, BalanceRateMultiplier: 1, PeakMultiplier: 1})
	require.NoError(t, err)
	store := billingpg.NewSettlementStore(integrationDB, timezone.NewCalendar(time.Local),

		nil, billingpg.TaskProjectionFactories{creative.FundingScope: func(tx *sql.Tx, ref billing.TaskReference) billingpg.TaskProjection {
			return creativepg.NewFundingParticipant(tx, ref.ID)
		}})
	funding := creative.Funding{Store: billing.NewFunds(store)}
	require.NoError(t, funding.Reserve(ctx, run))
	_, err = funding.Capture(ctx, run, 1)
	require.ErrorIs(t, err, billing.ErrTaskFundingConflict)
	confirmTaskOutcome(t, run.RunID)
	first, err := funding.Capture(ctx, run, 1)
	require.NoError(t, err)
	require.True(t, first.Applied)
	// Keep the same task capture identity on retry so the stored request
	// claim can reject repeated charging while final payer balances expose
	// any duplicate effect.
	replay, err := funding.Capture(ctx, run, 1)
	require.NoError(t, err)
	require.False(t, replay.Applied)
	var balance, frozen float64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT balance,COALESCE(frozen_balance,0) FROM users WHERE id=$1`, user.ID).Scan(&balance, &frozen))
	// Compare the decimal wallet result with its floating-point scan value.
	require.InDelta(t, 9.8, balance, 1e-10)
	require.Zero(t, frozen)
	var count int
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM usage_billing_dedup WHERE request_id=$1`, creative.CreativeCaptureRequestID(run.RunID)).Scan(&count))
	require.Equal(t, 1, count)
}

// TestCreativeGIFFrameFunding reserves requested frames and captures actual frames.
// Reloaded PostgreSQL metadata preserves animation controls and provider output
// counts, while repeated capture charges once and releases the unused reservation.
func TestCreativeGIFFrameFunding(t *testing.T) {
	ctx := context.Background()
	client := committedEntitlementClient(t)
	user := mustCreateUser(t, client, &identity.User{Email: "test-gif-" + uuid.NewString() + "@example.com", Balance: 10})
	group := mustCreateGroup(t, client, &routing.Group{Name: "test-gif-" + uuid.NewString()})
	key := mustCreateApiKey(t, client, &apikey.APIKey{UserID: user.ID, Key: "sk-test-gif-" + uuid.NewString(), Name: "gif"})
	repo := creativepg.NewCreativeRunRepository(client)
	run, err := repo.CreateCreativeRun(ctx, creative.CreateCreativeRunParams{RunID: "crun_" + uuid.NewString(), UserID: user.ID, GroupID: group.ID, APIKeyID: key.ID, Model: "gpt-image-2.6-flare", RequestedModel: "gpt-image-2.6-flare", Operation: image.OperationGenerate, RequestedOutputCount: 1, ImageSize: "1K", ResponseMIMEType: "image/gif", FrameCount: 4, FrameDurationMS: 200, PromptHash: "hash", RequestFingerprint: "gif-fingerprint", EstimatedCost: 1, HoldAmount: 1, BaseUnitPrice: 0.25, EstimatedBaseAmountUSD: 1, SubscriptionRateMultiplier: 1, BalanceRateMultiplier: 1, PeakMultiplier: 1})
	require.NoError(t, err)
	store := billingpg.NewSettlementStore(integrationDB, timezone.NewCalendar(time.Local), nil, billingpg.TaskProjectionFactories{creative.FundingScope: func(tx *sql.Tx, ref billing.TaskReference) billingpg.TaskProjection {
		return creativepg.NewFundingParticipant(tx, ref.ID)
	}})
	funding := creative.Funding{Store: billing.NewFunds(store)}
	require.NoError(t, funding.Reserve(ctx, run))
	require.NoError(t, repo.MarkCreativeRunRunning(ctx, run.RunID, 0, time.Now()))
	mime := "image/gif"
	outcomes, ok := repo.(creative.ProviderOutcomeStore)
	require.True(t, ok)
	require.NoError(t, outcomes.RecordProviderOutcome(ctx, run.RunID, 0, []creative.CreativeRunOutput{{OutputIndex: 0, Status: creative.CreativeRunOutputStatusSucceeded, MimeType: &mime, FrameCount: 2}}, time.Now()))
	restored, err := repo.GetCreativeRunByRunID(ctx, run.RunID)
	require.NoError(t, err)
	require.Equal(t, 4, restored.FrameCount)
	require.Equal(t, 200, restored.FrameDurationMS)
	output, err := repo.GetCreativeRunOutput(ctx, run.RunID, 0)
	require.NoError(t, err)
	require.Equal(t, 2, output.FrameCount)
	restored.ActualFrameCount = output.FrameCount
	first, err := funding.Capture(ctx, restored, 1)
	require.NoError(t, err)
	require.True(t, first.Applied)
	replay, err := funding.Capture(ctx, restored, 1)
	require.NoError(t, err)
	require.False(t, replay.Applied)
	var balance, frozen float64
	require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT balance,COALESCE(frozen_balance,0) FROM users WHERE id=$1`, user.ID).Scan(&balance, &frozen))
	require.InDelta(t, 9.5, balance, 1e-10)
	require.Zero(t, frozen)
}

// TestCreativeTokenFundingRecovery reserves an automatic quote and replays
// settlement after a durable outcome. Credits can be returned, charged above
// the hold or fully released when no output was produced.
func TestCreativeTokenFundingRecovery(t *testing.T) {
	ctx := t.Context()
	client := committedEntitlementClient(t)
	transient := rediscache.NewCreativeTransientStore(rediscontainer.New(t), &rediscache.TransientOptions{TransientTTLSeconds: 60})
	repo := creativepg.NewCreativeRunRepository(client)
	store := billingpg.NewSettlementStore(integrationDB, timezone.NewCalendar(time.UTC), nil,
		billingpg.TaskProjectionFactories{creative.FundingScope: func(tx *sql.Tx, ref billing.TaskReference) billingpg.TaskProjection {
			return creativepg.NewFundingParticipant(tx, ref.ID)
		}})
	results := &creative.Results{Repo: repo, Funding: creative.Funding{Store: billing.NewFunds(store)}, TransientStore: transient, TransientTTL: time.Minute}
	for _, tc := range []struct {
		name   string  // recovery case name
		source string  // empty on failure
		tokens int     // billable output tokens
		base   float64 // base USD charge
		charge float64 // expected wallet debit
	}{
		{"refund", "upstream", 824, 0.024815, 1.9852},
		{"overage", "estimated", 2855, 0.08581, 6.8648},
		{"release", "", 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			user := mustCreateUser(t, client, &identity.User{Email: uuid.NewString() + "@example.com", Balance: 10})
			group := mustCreateGroup(t, client, &routing.Group{Name: "token-" + uuid.NewString()})
			key := mustCreateApiKey(t, client, &apikey.APIKey{UserID: user.ID, GroupID: &group.ID, Key: "sk-" + uuid.NewString(), Name: "token"})
			upstream := mustCreateProvider(t, client, &provider.Record{Name: "token-" + uuid.NewString(), Platform: "openai", Type: "apikey"})
			run, err := repo.CreateCreativeRun(ctx, creative.CreateCreativeRunParams{
				UserID: user.ID, GroupID: group.ID, APIKeyID: key.ID,
				Model: "gpt-image-2.6-flare", RequestedModel: "gpt-image-2.6-flare", Operation: "generate",
				ImageSize: "auto", PricingMode: "token", RequestedOutputCount: 1, ResponseMIMEType: "image/png",
				PromptHash: "hash", RequestFingerprint: uuid.NewString(), EstimatedCost: 3.4904, HoldAmount: 3.4904,
				EstimatedBaseAmountUSD: 0.04363, BalanceRateMultiplier: 80, SubscriptionRateMultiplier: 80, PeakMultiplier: 1,
			})
			require.NoError(t, err)
			require.NoError(t, results.Funding.Reserve(ctx, run))
			var frozen, balance float64
			require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT frozen_balance FROM users WHERE id=$1", user.ID).Scan(&frozen))
			// Wallet amounts have a fixed decimal precision in storage.
			require.InDelta(t, 3.4904, frozen, 1e-9)
			if tc.source == "" {
				require.NoError(t, results.Funding.Release(ctx, run))
				require.NoError(t, results.Funding.Release(ctx, run))
			} else {
				require.NoError(t, repo.MarkCreativeRunRunning(ctx, run.RunID, upstream.ID, time.Now()))
				input := 19
				if tc.source == "estimated" {
					input = 32
				}
				// Save the confirmed result before either recovery call. The
				// second call must leave both the first charge and source intact.
				err = results.CreativeDelivery().Record(ctx, run.RunID, upstream.ID,
					[]creative.ProviderOutput{{Success: true, Mime: "image/png", Bytes: []byte("fixture")}},
					creative.CreativeOutcomeMetadata{
						UsageSource: tc.source, InputTokens: input,
						OutputTokens: tc.tokens, ImageOutputTokens: tc.tokens, ActualBaseAmountUSD: &tc.base,
					})
				require.NoError(t, err)
				require.NoError(t, results.SettleRun(ctx, run.RunID))
				require.NoError(t, results.SettleRun(ctx, run.RunID))
				saved, err := results.GetRunPublic(ctx, run.RunID)
				require.NoError(t, err)
				require.Equal(t, creative.CreativeRunStatusSucceeded, saved.Status)
				require.Equal(t, tc.source, saved.UsageSource)
				require.NotNil(t, saved.Usage)
				require.Equal(t, tc.tokens, saved.Usage.ImageOutputTokens)
				require.NotNil(t, saved.ActualCost)
				// Allow only the storage rounding of the decimal capture.
				require.InDelta(t, tc.charge, *saved.ActualCost, 1e-9)
			}
			require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT balance,frozen_balance FROM users WHERE id=$1", user.ID).Scan(&balance, &frozen))
			require.Zero(t, frozen)
			// A repeated debit cannot hide within decimal rounding tolerance.
			require.InDelta(t, 10-tc.charge, balance, 1e-9)
		})
	}
}

// TestCreativeCaptureUsesAvailableSubscriptions exercises both a quote overrun
// and an earlier task releasing its hold between reservation and capture.
// Replaying after another quota change must return the original breakdown.
func TestCreativeCaptureUsesAvailableSubscriptions(t *testing.T) {
	ctx := t.Context()
	client := committedEntitlementClient(t)
	store := newSettlementFixture(integrationDB)
	repo := creativepg.NewCreativeRunRepository(client)
	funds := creative.Funding{Store: billing.NewFunds(store)}
	for _, tc := range []struct {
		mode                         string
		prior, quote, actual, wallet float64
	}{
		{"token", 0, 3.4904, 6.8648, 0},
		{"token", 8, 4, 3, 0},
		{"image", 8, 4, 5, 0},
		{"per_request", 8, 4, 4, 0},
		{"token", 8, 4, 12, 2},
		{"token", 0, 0, 3, 0},
	} {
		t.Run(fmt.Sprintf("%s_%g", tc.mode, tc.actual), func(t *testing.T) {
			u := mustCreateUser(t, client, &identity.User{Email: uuid.NewString() + "@example.com", Balance: 20})
			g := mustCreateGroup(t, client, &routing.Group{Name: uuid.NewString()})
			k := mustCreateApiKey(t, client, &apikey.APIKey{UserID: u.ID, GroupID: &g.ID, Key: "sk-" + uuid.NewString(), Name: "test"})
			plan := mustCreatePlan(t, client, &billing.SubscriptionPlan{Name: uuid.NewString(), GroupIDs: []int64{g.ID}, DailyLimitUSD: float64Ptr(10)})
			sub := mustCreateSubscription(t, client, &billing.UserSubscription{UserID: u.ID, PlanID: plan.ID, DailyLimitUSD: float64Ptr(10), ExpiresAt: time.Now().Add(72 * time.Hour)})
			reserve := func(base float64) *creative.CreativeRun {
				t.Helper()
				run, err := repo.CreateCreativeRun(ctx, creative.CreateCreativeRunParams{
					UserID: u.ID, GroupID: g.ID, APIKeyID: k.ID, Model: "image", RequestedModel: "image", Operation: "generate",
					PricingMode: tc.mode, ImageSize: "auto", RequestedOutputCount: 1, ResponseMIMEType: "image/png", PromptHash: "hash", RequestFingerprint: uuid.NewString(),
					EstimatedCost: base, HoldAmount: base, BaseUnitPrice: base, EstimatedBaseAmountUSD: base, SubscriptionRateMultiplier: 1, BalanceRateMultiplier: 1, PeakMultiplier: 1,
				})
				require.NoError(t, err)
				require.NoError(t, funds.Reserve(ctx, run))
				return run
			}
			var first *creative.CreativeRun
			if tc.prior > 0 {
				first = reserve(tc.prior)
			}
			run := reserve(tc.quote)
			if first != nil {
				require.Equal(t, 2.0, run.BalanceHoldAmount)
				require.NoError(t, funds.Release(ctx, first))
			}
			confirmTaskOutcome(t, run.RunID)
			run.ActualBaseAmountUSD = &tc.actual
			result, err := funds.Capture(ctx, run, 1)
			require.NoError(t, err)
			require.True(t, result.Applied)
			require.InDelta(t, tc.wallet, result.BalanceAmountUSD, 1e-9)
			require.InDelta(t, tc.actual-tc.wallet, result.SubscriptionAmountUSD, 1e-9)
			var balance, frozen, used float64
			require.NoError(t, integrationDB.QueryRowContext(ctx, `SELECT u.balance,u.frozen_balance,s.daily_usage_usd FROM users u JOIN user_subscriptions s ON u.id=s.user_id WHERE s.id=$1`, sub.ID).Scan(&balance, &frozen, &used))
			require.InDelta(t, tc.actual-tc.wallet, used, 1e-9)
			require.Equal(t, 20-tc.wallet, balance)
			require.Zero(t, frozen)
			_, err = integrationDB.ExecContext(ctx, "UPDATE user_subscriptions SET daily_usage_usd=10 WHERE id=$1", sub.ID)
			require.NoError(t, err)
			replay, err := funds.Capture(ctx, run, 1)
			require.NoError(t, err)
			require.False(t, replay.Applied)
			require.Equal(t, result.BillingAllocations, replay.BillingAllocations)
		})
	}
}

func (fundingBalanceReader) GetByID(ctx context.Context, id int64) (*billing.UserSummary, error) {
	u := &billing.UserSummary{ID: id}
	err := integrationDB.QueryRowContext(ctx, "SELECT balance, frozen_balance FROM users WHERE id=$1", id).Scan(&u.Balance, &u.FrozenBalance)
	return u, err
}

// TestCreativeCoordinatedHolds races Redis admission with durable reservation.
// Either request may win. The loser must see contention, including when its
// cached wallet value predates the successful reservation.
func TestCreativeCoordinatedHolds(t *testing.T) {
	ctx := t.Context()
	client := committedEntitlementClient(t)
	rdb := rediscontainer.New(t)
	cache := billingredis.NewBillingCache(rdb)
	eligibility := billing.NewEligibility(cache, fundingBalanceReader{}, nil, func() billing.EligibilityOptions { return billing.EligibilityOptions{} }, nil)
	manager := billing.NewCostHoldManager(billingredis.NewCostHoldStore(rdb), eligibility, 0, nil)
	funds := creative.Funding{Store: billing.NewCoordinatedFunds(newSettlementFixture(integrationDB), manager, nil)}
	repo := creativepg.NewCreativeRunRepository(client)
	for _, order := range []string{"gateway", "task", "concurrent"} {
		t.Run(order, func(t *testing.T) {
			u := mustCreateUser(t, client, &identity.User{Email: uuid.NewString() + "@example.com", Balance: 10})
			g := mustCreateGroup(t, client, &routing.Group{Name: uuid.NewString()})
			k := mustCreateApiKey(t, client, &apikey.APIKey{UserID: u.ID, GroupID: &g.ID, Key: "sk-" + uuid.NewString(), Name: "test"})
			run, err := repo.CreateCreativeRun(ctx, creative.CreateCreativeRunParams{
				UserID: u.ID, GroupID: g.ID, APIKeyID: k.ID, Model: "image", RequestedModel: "image", Operation: "generate",
				PricingMode: "image", ImageSize: "auto", RequestedOutputCount: 1, ResponseMIMEType: "image/png", PromptHash: "hash", RequestFingerprint: uuid.NewString(),
				EstimatedCost: 8, HoldAmount: 8, BaseUnitPrice: 8, EstimatedBaseAmountUSD: 8, SubscriptionRateMultiplier: 1, BalanceRateMultiplier: 1, PeakMultiplier: 1,
			})
			require.NoError(t, err)
			req := billing.CostHoldRequest{PayerID: u.ID, GroupID: g.ID, RequestID: uuid.NewString(), BillingMode: billing.APIKeyBillingModeBalance, EstimatedCost: 8}
			var lease *billing.CostHoldLease
			var softErr, hardErr error
			soft := func() { lease, softErr = manager.Acquire(ctx, req) }
			hard := func() { hardErr = funds.Reserve(ctx, run) }
			require.NoError(t, cache.SetUserBalance(ctx, u.ID, 10))
			switch order {
			case "gateway":
				soft()
				hard()
				require.NoError(t, softErr)
			case "task":
				hard()
				require.NoError(t, hardErr)
				require.NoError(t, cache.SetUserBalance(ctx, u.ID, 10))
				soft()
			default:
				done := make(chan struct{})
				go func() { defer close(done); soft() }()
				hard()
				<-done
			}
			if hardErr == nil {
				require.ErrorIs(t, softErr, billing.ErrConcurrentCostLimitExceeded)
				require.NoError(t, funds.Release(ctx, run))
				soft()
				require.NoError(t, softErr)
				require.NotNil(t, lease)
				lease.Release(ctx)
			} else {
				require.NoError(t, softErr)
				require.ErrorIs(t, hardErr, billing.ErrConcurrentCostLimitExceeded)
				lease.Release(ctx)
				require.NoError(t, funds.Reserve(ctx, run))
				require.NoError(t, funds.Release(ctx, run))
			}
			after, err := fundingBalanceReader{}.GetByID(ctx, u.ID)
			require.NoError(t, err)
			require.Equal(t, 10.0, after.Balance)
			require.Zero(t, after.FrozenBalance)
		})
	}
}

// TestCreativeFundingLateSuccess verifies that a cancelled run can be billed
// after its hold has been returned without borrowing a second run's freeze.
// Recovery after archival must reuse the original components and allocations.
func TestCreativeFundingLateSuccess(t *testing.T) {
	ctx := t.Context()
	client := committedEntitlementClient(t)
	u := mustCreateUser(t, client, &identity.User{Email: uuid.NewString() + "@example.com", Balance: 20})
	g := mustCreateGroup(t, client, &routing.Group{Name: uuid.NewString()})
	k := mustCreateApiKey(t, client, &apikey.APIKey{UserID: u.ID, GroupID: &g.ID, Key: "sk-" + uuid.NewString(), Name: "test"})
	repo := creativepg.NewCreativeRunRepository(client)
	priced := 0
	funds := creative.Funding{Store: newTaskFundsFixture(integrationDB), ResolveUsageCosts: func(context.Context, *creative.CreativeRun, float64, int) (*billing.TaskUsageCosts, error) {
		priced++
		return &billing.TaskUsageCosts{InputCost: 0.1, ImageOutputCost: 4.9, ProviderRateMultiplier: new(0.5), ProviderStatsCost: new(1.5)}, nil
	}}
	reserve := func() *creative.CreativeRun {
		t.Helper()
		run, err := repo.CreateCreativeRun(ctx, creative.CreateCreativeRunParams{
			UserID: u.ID, GroupID: g.ID, APIKeyID: k.ID, Model: "image", RequestedModel: "image", Operation: "generate", PricingMode: "token",
			RequestedOutputCount: 1, ImageSize: "1K", ResponseMIMEType: "image/png", PromptHash: "hash", RequestFingerprint: uuid.NewString(),
			EstimatedCost: 8, HoldAmount: 8, EstimatedBaseAmountUSD: 8, SubscriptionRateMultiplier: 1, BalanceRateMultiplier: 1, PeakMultiplier: 1,
		})
		require.NoError(t, err)
		require.NoError(t, funds.Reserve(ctx, run))
		return run
	}
	cancelled, other := reserve(), reserve()
	require.NoError(t, repo.TransitionCreativeRunStatus(ctx, cancelled.RunID, creative.CreativeRunStatusReleasePending, creative.CreativeRunTransitionOptions{ReleaseTargetStatus: creative.CreativeRunStatusCancelled}))
	require.NoError(t, funds.Release(ctx, cancelled))
	require.NoError(t, funds.Release(ctx, cancelled))
	require.NoError(t, repo.TransitionCreativeRunStatus(ctx, cancelled.RunID, creative.CreativeRunStatusCancelled, creative.CreativeRunTransitionOptions{}))
	outcome, ok := repo.(creative.ProviderOutcomeStore)
	require.True(t, ok)
	require.NoError(t, outcome.RecordProviderOutcome(ctx, cancelled.RunID, 0, []creative.CreativeRunOutput{{OutputIndex: 0, Status: creative.CreativeRunOutputStatusSucceeded}}, time.Now(), creative.CreativeOutcomeMetadata{ActualBaseAmountUSD: new(5.0)}))
	reload := func() *creative.CreativeRun {
		t.Helper()
		run, err := repo.GetCreativeRunByRunID(ctx, cancelled.RunID)
		require.NoError(t, err)
		run.ProviderID = new(int64(12))
		return run
	}
	first, err := funds.Capture(ctx, reload(), 1)
	require.NoError(t, err)
	require.True(t, first.Applied)
	require.Equal(t, 5.0, first.BalanceAmountUSD)
	_, err = integrationDB.ExecContext(ctx, `WITH moved AS (DELETE FROM usage_billing_dedup WHERE request_id=$1 RETURNING request_id,api_key_id,request_fingerprint,created_at)
 INSERT INTO usage_billing_dedup_archive(request_id,api_key_id,request_fingerprint,created_at) SELECT * FROM moved`, creative.CreativeCaptureRequestID(cancelled.RunID))
	require.NoError(t, err)
	again, err := funds.Capture(ctx, reload(), 1)
	require.NoError(t, err)
	require.False(t, again.Applied)
	require.Equal(t, first.UsageCosts, again.UsageCosts)
	require.Equal(t, first.BillingAllocations, again.BillingAllocations)
	require.Equal(t, 1, priced)
	changed := reload()
	changed.ActualBaseAmountUSD = new(6.0)
	_, err = funds.Capture(ctx, changed, 1)
	require.ErrorIs(t, err, billing.ErrUsageBillingRequestConflict)
	require.ErrorIs(t, funds.Release(ctx, cancelled), billing.ErrTaskFundingConflict)
	wallet, err := fundingBalanceReader{}.GetByID(ctx, u.ID)
	require.NoError(t, err)
	require.Equal(t, 7.0, wallet.Balance)
	require.Equal(t, 8.0, wallet.FrozenBalance)
	require.NoError(t, funds.Release(ctx, other))
	_, err = integrationDB.ExecContext(ctx, "UPDATE creative_runs SET funding_receipt=NULL WHERE run_id=$1", cancelled.RunID)
	require.NoError(t, err)
	_, err = funds.Capture(ctx, reload(), 1)
	require.ErrorIs(t, err, billing.ErrTaskFundingConflict)
	wallet, err = fundingBalanceReader{}.GetByID(ctx, u.ID)
	require.NoError(t, err)
	require.Equal(t, 15.0, wallet.Balance)
	require.Zero(t, wallet.FrozenBalance)
}

// TestCreativeFundingWindowRollovers protects each new counter separately.
// One old hold is returned while another request's usage remains visible.
func TestCreativeFundingWindowRollovers(t *testing.T) {
	ctx := t.Context()
	client := committedEntitlementClient(t)
	repo := creativepg.NewCreativeRunRepository(client)
	funds := creative.Funding{Store: newTaskFundsFixture(integrationDB)}
	for _, period := range []string{"daily", "weekly", "monthly"} {
		t.Run(period, func(t *testing.T) {
			u := mustCreateUser(t, client, &identity.User{Email: uuid.NewString() + "@example.com", Balance: 20})
			g := mustCreateGroup(t, client, &routing.Group{Name: uuid.NewString()})
			k := mustCreateApiKey(t, client, &apikey.APIKey{UserID: u.ID, GroupID: &g.ID, Key: "sk-" + uuid.NewString(), Name: "test"})
			plan := mustCreatePlan(t, client, &billing.SubscriptionPlan{Name: uuid.NewString(), GroupIDs: []int64{g.ID}, DailyLimitUSD: new(100.0), WeeklyLimitUSD: new(100.0), MonthlyLimitUSD: new(100.0)})
			sub := mustCreateSubscription(t, client, &billing.UserSubscription{UserID: u.ID, PlanID: plan.ID, DailyLimitUSD: new(100.0), WeeklyLimitUSD: new(100.0), MonthlyLimitUSD: new(100.0), ExpiresAt: time.Now().Add(90 * 24 * time.Hour)})
			run, err := repo.CreateCreativeRun(ctx, creative.CreateCreativeRunParams{
				UserID: u.ID, GroupID: g.ID, APIKeyID: k.ID, Model: "image", RequestedModel: "image", Operation: "generate", PricingMode: "image",
				RequestedOutputCount: 1, ImageSize: "1K", ResponseMIMEType: "image/png", PromptHash: "hash", RequestFingerprint: uuid.NewString(),
				EstimatedCost: 8, HoldAmount: 8, EstimatedBaseAmountUSD: 8, SubscriptionRateMultiplier: 1, BalanceRateMultiplier: 1, PeakMultiplier: 1,
			})
			require.NoError(t, err)
			require.NoError(t, funds.Reserve(ctx, run))
			require.Zero(t, run.BalanceHoldAmount)
			_, err = integrationDB.ExecContext(ctx, `UPDATE user_subscriptions SET
    daily_usage_usd=CASE WHEN $2='daily' THEN 3 ELSE daily_usage_usd+3 END,
    weekly_usage_usd=CASE WHEN $2='weekly' THEN 3 ELSE weekly_usage_usd+3 END,
    monthly_usage_usd=CASE WHEN $2='monthly' THEN 3 ELSE monthly_usage_usd+3 END,
    daily_window_start=daily_window_start+CASE WHEN $2='daily' THEN 1 ELSE 0 END * INTERVAL '1 day',
    weekly_window_start=weekly_window_start+CASE WHEN $2='weekly' THEN 1 ELSE 0 END * INTERVAL '7 days',
    monthly_window_start=monthly_window_start+CASE WHEN $2='monthly' THEN 1 ELSE 0 END * INTERVAL '30 days'
    WHERE id=$1`, sub.ID, period)
			require.NoError(t, err)
			require.NoError(t, funds.Release(ctx, run))
			require.NoError(t, funds.Release(ctx, run))
			var day, week, month float64
			require.NoError(t, integrationDB.QueryRowContext(ctx, "SELECT daily_usage_usd,weekly_usage_usd,monthly_usage_usd FROM user_subscriptions WHERE id=$1", sub.ID).Scan(&day, &week, &month))
			require.Equal(t, []float64{3, 3, 3}, []float64{day, week, month})
		})
	}
}
