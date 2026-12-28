package plugin

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// wallet_test.go verifies grant checks and independent credit policies.

// creditTotals records exactly which daily scopes were queried.
type creditTotals struct {
	LedgerTransaction
	recipients []int64
}

func (tx *creditTotals) Totals(_ context.Context, query LedgerQuery) (LedgerTotals, error) {
	tx.recipients = append(tx.recipients, query.UserID)
	return LedgerTotals{Amount: "4"}, nil
}

// TestWalletCreditLimitScopes verifies that suspended ceilings skip only their
// own lookups, while active zeroes and the independent debit ceiling still apply.
func TestWalletCreditLimitScopes(t *testing.T) {
	wallet := NewWalletService(nil, nil, nil, time.UTC, nil)
	limits := DefaultLimits().Wallet
	limits.UnlimitedCreditPerOp = true
	limits.UnlimitedCreditPerUserPerDay = true
	limits.UnlimitedCreditPerDay = true
	check := func(value string, kind LedgerKind, recipients ...int64) error {
		t.Helper()
		tx := &creditTotals{}
		amount, err := ParseAmount(value)
		require.NoError(t, err)
		err = wallet.checkQuota(t.Context(), tx, limits, time.Now(), 7, amount, kind)
		require.Equal(t, recipients, tx.recipients)
		return err
	}
	require.NoError(t, check("1000", LedgerWalletCredit))
	require.ErrorIs(t, check("101", LedgerWalletDebit), ErrLimitExceeded)
	limits.UnlimitedCreditPerUserPerDay = false
	require.NoError(t, check("1", LedgerWalletCredit, 7))
	require.ErrorIs(t, check("1.00000001", LedgerWalletCredit, 7), ErrLimitExceeded)
	limits.UnlimitedCreditPerUserPerDay = true
	limits.UnlimitedCreditPerDay = false
	require.NoError(t, check("196", LedgerWalletCredit, 0))
	require.ErrorIs(t, check("197", LedgerWalletCredit, 0), ErrLimitExceeded)
	limits.UnlimitedCreditPerOp = false
	limits.MaxCreditPerOp = "0"
	require.ErrorIs(t, check("0.00000001", LedgerWalletCredit), ErrLimitExceeded)
}

// TestWalletValidatesPermissionAndParametersBeforeCallerGrant submits malformed debits without valid caller authorization.
// Permission failures take precedence, then argument validation, and only a valid business request reaches grant verification or ledger work.
func TestWalletValidatesPermissionAndParametersBeforeCallerGrant(t *testing.T) {
	grants, err := NewGrants("wallet-validation-fixture", nil)
	require.NoError(t, err)
	wallet := NewWalletService(nil, grants, nil, nil, nil)
	input := WalletInput{UserID: 1, Amount: "0", Key: "call"}
	_, err = wallet.Debit(t.Context(), Binding{PluginID: "test.wallet"}, input)
	require.ErrorIs(t, err, ErrPermissionNotGranted)
	binding := Binding{PluginID: "test.wallet", Permissions: []string{"wallet.debit"}}
	_, err = wallet.Debit(t.Context(), binding, input)
	require.ErrorIs(t, err, ErrInvalidArgument)
	input.Amount = "1"
	_, err = wallet.Debit(t.Context(), binding, input)
	require.ErrorIs(t, err, ErrGrantInvalid)
	input.UserID = 0
	_, err = wallet.Debit(t.Context(), binding, input)
	require.ErrorIs(t, err, ErrInvalidArgument)
}
