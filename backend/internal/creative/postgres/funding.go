package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/creative"
)

// funding.go writes creative reservation snapshots and allowance markers through
// the SQL transaction supplied by billing. The funds owner commits or rolls back
// these run metadata writes together with its ledger changes, keeping their
// transaction lifetime under billing ownership.

// FundingParticipant writes task funding metadata in the caller-owned transaction.
// The caller commits or rolls back the transaction.
type FundingParticipant struct {
	// tx is borrowed from billing and remains usable through participant writes.
	// The billing owner commits or rolls back the transaction after those writes.
	tx *sql.Tx // borrowed billing SQL transaction
	id string  // funding task run identifier
}

// NewFundingParticipant binds a run identifier to the supplied SQL
// transaction. Billing owns the transaction lifetime and commits or rolls back
// all participant writes together with its funds changes.
func NewFundingParticipant(tx *sql.Tx, id string) *FundingParticipant {
	return &FundingParticipant{tx: tx, id: id}
}

// SaveReservation writes allocation JSON and USD funding amounts for the bound
// run in the borrowed transaction. It returns billing.ErrTaskNotFound when no
// row matches; the billing caller owns commit or rollback.
func (p *FundingParticipant) SaveReservation(ctx context.Context, balance float64, allocations []billing.BillingAllocation, hold, estimated float64) error {
	encoded, err := json.Marshal(allocations)
	if err != nil {
		return err
	}
	result, err := p.tx.ExecContext(ctx, `UPDATE creative_runs
 SET balance_hold_amount = $2, subscription_hold_allocations = $3::jsonb,
 hold_amount = $4, estimated_cost = $5, updated_at = NOW()
 WHERE run_id = $1`, p.id, balance, string(encoded), hold, estimated)
	return fundingAffected(result, err)
}

// SetAllowanceReserved writes the run allowance marker in the borrowed funding
// transaction. An absent run returns billing.ErrTaskNotFound, and successful
// writes become durable only when the billing caller commits.
func (p *FundingParticipant) SetAllowanceReserved(ctx context.Context, reserved bool) error {
	result, err := p.tx.ExecContext(ctx, `UPDATE creative_runs SET allowance_reserved = $2, updated_at = NOW() WHERE run_id = $1`, p.id, reserved)
	return fundingAffected(result, err)
}

// fundingAffected returns an execution error or validates the SQL affected-row
// count. Zero affected rows mean the creative task was missing; every positive
// count succeeds without committing the transaction.
func fundingAffected(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return billing.ErrTaskNotFound
	}
	return nil
}

// LockFunding fences conflicting actions and replaces stale client-held
// reservation and allowance data with the committed task snapshot.
func (p *FundingParticipant) LockFunding(ctx context.Context, cmd *billing.TaskFundsCommand, action string) (billing.TaskFundingState, error) {
	var state billing.TaskFundingState
	var expected string
	switch action {
	case billing.TaskFundingReserved:
		expected = creative.CreativeHoldRequestID(p.id)
	case billing.TaskFundingCaptured:
		expected = creative.CreativeCaptureRequestID(p.id)
	case billing.TaskFundingReleased:
		expected = creative.CreativeReleaseRequestID(p.id)
	}
	if cmd.Task != creative.FundingReference(p.id) || expected == "" || cmd.RequestID != expected {
		return state, billing.ErrTaskFundingConflict
	}
	var actor, key, group int64
	var data, receipt []byte
	var status string
	err := p.tx.QueryRowContext(ctx, `SELECT user_id,api_key_id,group_id,status,provider_result_recorded_at IS NOT NULL,
 funding_state,funding_receipt,COALESCE(hold_amount,0),balance_hold_amount,subscription_hold_allocations,allowance_reserved
 FROM creative_runs WHERE run_id=$1 FOR UPDATE`, p.id).Scan(&actor, &key, &group, &status, &state.Confirmed, &state.State, &receipt,
		&cmd.HoldAmount, &cmd.BalanceHoldAmount, &data, &cmd.AllowanceReserved)
	if errors.Is(err, sql.ErrNoRows) {
		return state, billing.ErrTaskNotFound
	}
	if err != nil {
		return state, err
	}
	owner := cmd.UserID
	if cmd.TeamID != nil {
		owner = cmd.ActorUserID
	}
	if actor != owner || key != cmd.APIKeyID || cmd.GroupID != nil && group != *cmd.GroupID {
		return state, billing.ErrTaskFundingConflict
	}
	state.Closed = creative.IsTerminalCreativeRunStatus(status) || status == creative.CreativeRunStatusReleasePending
	if len(receipt) > 0 {
		if err = json.Unmarshal(receipt, &state.Receipt); err != nil {
			return state, err
		}
	}
	cmd.SubscriptionHoldAllocations = nil
	if err = json.Unmarshal(data, &cmd.SubscriptionHoldAllocations); err != nil {
		return state, err
	}
	return state, nil
}

// SaveFunding writes the receipt in the same transaction as all counters.
func (p *FundingParticipant) SaveFunding(ctx context.Context, state string, receipt *billing.TaskFundingReceipt) error {
	data, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	result, err := p.tx.ExecContext(ctx, `UPDATE creative_runs SET funding_state=$2,funding_receipt=$3::jsonb,updated_at=NOW() WHERE run_id=$1`, p.id, state, string(data))
	return fundingAffected(result, err)
}
