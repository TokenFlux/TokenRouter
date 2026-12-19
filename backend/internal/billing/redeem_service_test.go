package billing

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/pkg/apperror"
)

// redeemAuthInvalidatorStub captures requested user authentication
// invalidations from redemption cache effects.
type redeemAuthInvalidatorStub struct {
	userIDs []int64 // requested user invalidation sequence
}

// redeemValidationRepoStub embeds RedeemCodeRepository and serves programmed
// lookup responses while counting unexpected write or usage-read calls.
type redeemValidationRepoStub struct {
	RedeemCodeRepository
	code        *RedeemCode      // record returned by GetByCodeForUpdate
	usage       *RedeemCodeUsage // record returned by GetUsageByRedeemCodeAndUser
	usageReads  int              // recorded GetUsageByRedeemCodeAndUser calls
	createCalls int              // recorded CreateUsage calls
	updateCalls int              // recorded Update calls
}

// redeemValidationTxStub runs callbacks inline and records grant-write calls.
type redeemValidationTxStub struct {
	RedeemTransactions
	balanceCalls int // recorded ApplyBalance calls
}

// TestRedeemService_RedeemRejectsDisabledAndUnavailableStatuses runs Redeem
// through its transaction wrapper for disabled, disabled-and-expired, expired,
// already-used and exhausted records. It checks the structured error mapping
// and verifies no grant or usage mutation occurs.
func TestRedeemService_RedeemRejectsDisabledAndUnavailableStatuses(t *testing.T) {
	now := time.Now().UTC()
	future := now.Add(time.Hour)
	past := now.Add(-time.Hour)

	tests := []struct {
		name           string           // test case display name
		code           *RedeemCode      // locked record returned by repository
		existingUsage  *RedeemCodeUsage // prior usage row for this user
		wantErr        error            // expected sentinel application error
		wantReason     string           // expected application error reason
		wantUsageReads int              // expected per-user usage lookups
	}{
		{
			name: "disabled unexpired code with remaining capacity",
			code: &RedeemCode{
				ID:        1,
				Code:      "DISABLED-1",
				Type:      RedeemTypeBalance,
				Value:     10,
				Status:    StatusDisabled,
				MaxUses:   5,
				UsedCount: 0,
				ExpiresAt: &future,
			},
			wantErr:        ErrRedeemCodeDisabled,
			wantReason:     "REDEEM_CODE_DISABLED",
			wantUsageReads: 0,
		},
		{
			name: "disabled and expired code prefers disabled",
			code: &RedeemCode{
				ID:        2,
				Code:      "DISABLED-EXP",
				Type:      RedeemTypeBalance,
				Value:     10,
				Status:    StatusDisabled,
				MaxUses:   1,
				ExpiresAt: &past,
			},
			wantErr:        ErrRedeemCodeDisabled,
			wantReason:     "REDEEM_CODE_DISABLED",
			wantUsageReads: 0,
		},
		{
			name: "expired code returns expired",
			code: &RedeemCode{
				ID:        3,
				Code:      "EXPIRED-1",
				Type:      RedeemTypeBalance,
				Value:     10,
				Status:    StatusUnused,
				MaxUses:   1,
				ExpiresAt: &past,
			},
			wantErr:        ErrRedeemCodeExpired,
			wantReason:     "REDEEM_CODE_EXPIRED",
			wantUsageReads: 0,
		},
		{
			name: "exhausted single-use code already redeemed by same user",
			code: &RedeemCode{
				ID:        4,
				Code:      "USED-SELF",
				Type:      RedeemTypeBalance,
				Value:     10,
				Status:    StatusUsed,
				MaxUses:   1,
				UsedCount: 1,
				ExpiresAt: &future,
			},
			existingUsage:  &RedeemCodeUsage{ID: 99, RedeemCodeID: 4, UserID: 7},
			wantErr:        ErrRedeemCodeAlreadyUsed,
			wantReason:     "REDEEM_CODE_ALREADY_USED",
			wantUsageReads: 1,
		},
		{
			name: "exhausted single-use code redeemed by another user",
			code: &RedeemCode{
				ID:        5,
				Code:      "USED-OTHER",
				Type:      RedeemTypeBalance,
				Value:     10,
				Status:    StatusUsed,
				MaxUses:   1,
				UsedCount: 1,
				ExpiresAt: &future,
			},
			wantErr:        ErrRedeemCodeMaxUsed,
			wantReason:     "REDEEM_CODE_MAX_USED",
			wantUsageReads: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := &redeemValidationRepoStub{code: tt.code, usage: tt.existingUsage}
			tx := &redeemValidationTxStub{}
			svc := NewRedeemService(repo, nil, nil, nil, nil, tx, nil, nil, RedeemRuntime{})

			got, err := svc.Redeem(context.Background(), 7, tt.code.Code)
			require.Nil(t, got)
			require.ErrorIs(t, err, tt.wantErr)
			require.Equal(t, tt.wantReason, apperror.Reason(err))
			if tt.wantErr == ErrRedeemCodeDisabled {
				require.Equal(t, apperror.CategoryBadRequest, apperror.CategoryOf(err))
			}
			require.Equal(t, tt.wantUsageReads, repo.usageReads)
			require.Zero(t, repo.createCalls)
			require.Zero(t, repo.updateCalls)
			require.Zero(t, tx.balanceCalls)
		})
	}
}

// GetByCodeForUpdate returns the programmed code snapshot.
func (s *redeemValidationRepoStub) GetByCodeForUpdate(_ context.Context, _ string) (*RedeemCode, error) {
	return s.code, nil
}

// GetUsageByRedeemCodeAndUser records the lookup and returns the programmed row.
func (s *redeemValidationRepoStub) GetUsageByRedeemCodeAndUser(_ context.Context, _, _ int64) (*RedeemCodeUsage, error) {
	s.usageReads++
	return s.usage, nil
}

// CreateUsage records an unexpected usage-row insertion.
func (s *redeemValidationRepoStub) CreateUsage(_ context.Context, _ *RedeemCodeUsage) error {
	s.createCalls++
	return nil
}

// Update records an unexpected code-summary update.
func (s *redeemValidationRepoStub) Update(_ context.Context, _ *RedeemCode) error {
	s.updateCalls++
	return nil
}

// Within executes fn directly on the supplied context without opening a transaction.
func (s *redeemValidationTxStub) Within(ctx context.Context, fn func(context.Context) error) error {
	return fn(ctx)
}

// ApplyBalance records an unexpected balance-grant call.
func (s *redeemValidationTxStub) ApplyBalance(_ context.Context, _ int64, _ float64) error {
	s.balanceCalls++
	return nil
}

// TestRedeemService_InvalidateRedeemCaches_AuthCache applies balance,
// concurrency and subscription cache effects for one user. It checks all three
// paths request that user's authentication invalidation with the supplied
// narrow dependencies.
func TestRedeemService_InvalidateRedeemCaches_AuthCache(t *testing.T) {
	invalidator := &redeemAuthInvalidatorStub{}
	svc := &RedeemService{authCacheInvalidator: invalidator}

	svc.invalidateRedeemCaches(context.Background(), 11, &RedeemCode{Type: RedeemTypeBalance})
	svc.invalidateRedeemCaches(context.Background(), 11, &RedeemCode{Type: RedeemTypeConcurrency})
	planID := int64(3)
	svc.invalidateRedeemCaches(context.Background(), 11, &RedeemCode{Type: RedeemTypeSubscription, PlanID: &planID})

	require.Equal(t, []int64{11, 11, 11}, invalidator.userIDs)
}

// InvalidateAuthCacheByUserID appends the requested user ID for cache-effect
// assertions. Context is ignored, and the synchronous test observes request
// order through the retained slice; this stub performs no cache operation.
func (s *redeemAuthInvalidatorStub) InvalidateAuthCacheByUserID(_ context.Context, id int64) {
	s.userIDs = append(s.userIDs, id)
}

// TestRedeemService_IssueAndRedeem_TermMismatchAndIdempotent verifies that
// IssueAndRedeem rejects an existing code with mismatched Value/Type/PlanID or
// MaxUses != 1, and returns idempotently without re-granting when the same user
// already consumed a matching code.
func TestRedeemService_IssueAndRedeem_TermMismatchAndIdempotent(t *testing.T) {
	owner := int64(7)
	other := int64(8)
	planA := int64(1)
	planB := int64(2)

	t.Run("idempotent for same user", func(t *testing.T) {
		repo := &redeemValidationRepoStub{code: &RedeemCode{
			ID: 1, Code: "ORD-1", Type: RedeemTypeBalance, Value: 50,
			MaxUses: 1, UsedCount: 1, UsedBy: &owner, Status: StatusUsed,
		}}
		tx := &redeemValidationTxStub{}
		svc := NewRedeemService(repo, nil, nil, nil, nil, tx, nil, nil, RedeemRuntime{})

		got, err := svc.IssueAndRedeem(context.Background(), IssueAndRedeemInput{
			UserID: owner, Code: "ORD-1", Type: RedeemTypeBalance, Value: 50,
		})
		require.NoError(t, err)
		require.Equal(t, int64(1), got.ID)
		require.Zero(t, tx.balanceCalls)
	})

	for _, tc := range []struct {
		name     string
		existing *RedeemCode
		input    IssueAndRedeemInput
	}{
		{
			name:     "value mismatch",
			existing: &RedeemCode{ID: 1, Code: "C1", Type: RedeemTypeBalance, Value: 50, MaxUses: 1, Status: StatusUnused},
			input:    IssueAndRedeemInput{UserID: owner, Code: "C1", Type: RedeemTypeBalance, Value: 100},
		},
		{
			name:     "type mismatch",
			existing: &RedeemCode{ID: 1, Code: "C2", Type: RedeemTypeConcurrency, Value: 1, MaxUses: 1, Status: StatusUnused},
			input:    IssueAndRedeemInput{UserID: owner, Code: "C2", Type: RedeemTypeBalance, Value: 1},
		},
		{
			name:     "plan mismatch",
			existing: &RedeemCode{ID: 1, Code: "C3", Type: RedeemTypeSubscription, PlanID: &planA, MaxUses: 1, Status: StatusUnused},
			input:    IssueAndRedeemInput{UserID: owner, Code: "C3", Type: RedeemTypeSubscription, PlanID: &planB},
		},
		{
			name:     "unlimited max uses rejected",
			existing: &RedeemCode{ID: 1, Code: "C4", Type: RedeemTypeBalance, Value: 50, MaxUses: 0, Status: StatusUnused},
			input:    IssueAndRedeemInput{UserID: owner, Code: "C4", Type: RedeemTypeBalance, Value: 50},
		},
		{
			name:     "used by another user",
			existing: &RedeemCode{ID: 1, Code: "C5", Type: RedeemTypeBalance, Value: 50, MaxUses: 1, UsedCount: 1, UsedBy: &other, Status: StatusUsed},
			input:    IssueAndRedeemInput{UserID: owner, Code: "C5", Type: RedeemTypeBalance, Value: 50},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := &redeemValidationRepoStub{code: tc.existing}
			tx := &redeemValidationTxStub{}
			svc := NewRedeemService(repo, nil, nil, nil, nil, tx, nil, nil, RedeemRuntime{})

			got, err := svc.IssueAndRedeem(context.Background(), tc.input)
			require.Nil(t, got)
			require.Error(t, err)
			require.Equal(t, "REDEEM_CODE_CONFLICT", apperror.Reason(err))
			require.Zero(t, tx.balanceCalls)
		})
	}
}
