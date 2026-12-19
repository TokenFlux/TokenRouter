package identity

import (
	"context"

	"github.com/TokenFlux/TokenRouter/internal/billing"
)

// auth_storage.go defines the persistence and grant-participation contract used
// by authentication workflows.
// Authentication workflows invoke AuthStorage for registered-user creation,
// invitation claims, provider identity ownership, and first-bind grants, while
// the adapter chooses transaction or savepoint participation and leaves
// post-commit cache and session effects to its caller.

// AuthStorage executes authentication writes within transaction and savepoint scopes.
// Storage participants leave post-commit side effects to their callers.
type AuthStorage interface {
	// HasDatabase reports whether storage has a configured database client. The
	// production adapter checks configuration presence rather than probing a live
	// connection; callers still handle operation failures separately.
	HasDatabase() bool
	// ApplyProviderDefaultSettingsOnFirstBind applies the enabled provider grant
	// for a user. The production adapter uses the supplied transaction or creates
	// one, records the first-bind claim before balance, concurrency and
	// subscription writes. A transaction created here commits their successful
	// combined result; an existing transaction remains the caller's commit scope.
	// Duplicate claims skip the grant. Missing database or settings and
	// nonpositive user IDs are successful no-ops, while transaction or grant
	// failures remain errors.
	ApplyProviderDefaultSettingsOnFirstBind(
		ctx context.Context,
		userID int64,
		providerType string,
	) error
	// AuthCreateRegisteredUser creates the supplied user with current account
	// defaults and registration guards. The production adapter rechecks an
	// enforced domain quota inside its transaction, applies normalized-email
	// locking when configured, creates the user, then consumes a supplied
	// invitation before commit. A nil user is a no-op. Database-free fixtures use
	// their repositories directly, so their rollback behavior differs from the
	// production transaction.
	AuthCreateRegisteredUser(ctx context.Context, user *User, artifacts *AuthRegistrationArtifacts) error
	// AuthEnsureEmailAuthIdentity returns the user-owned email identity and its
	// creation hint. Missing database, reserved email, lookup/write failure or
	// another owner yields nil and false. The production hint records absence
	// during preflight, which is not an insert-ownership claim after a concurrent
	// conflict.
	AuthEnsureEmailAuthIdentity(ctx context.Context, user *User, source string) (*AuthIdentity, bool)
	// AuthEnsureEmailOAuthIdentity creates or refreshes the selected provider
	// tuple for a user. The production adapter rejects another owner, updates
	// matching identity metadata and returns persistence errors; the caller has
	// already validated the profile input.
	AuthEnsureEmailOAuthIdentity(ctx context.Context, userID int64, input EmailOAuthIdentityInput) error
	// AuthFindEmailOAuthIdentityOwner resolves the exact provider type, key and
	// subject to a current user. Absent identities or missing users return nil
	// with no error; other lookup failures remain errors for the login decision.
	AuthFindEmailOAuthIdentityOwner(ctx context.Context, providerType, providerKey, providerSubject string) (*User, error)
	// AuthLoadOAuthRegistrationInvitation reads the submitted invitation snapshot
	// for account completion. The production adapter joins an existing transaction
	// when available; database-free fixtures use the injected redeem repository
	// and retain its lookup result.
	AuthLoadOAuthRegistrationInvitation(ctx context.Context, invitationCode string) (*billing.RedeemCode, error)
	// AuthRestoreOAuthRegistrationInvitation restores a used invitation owned by
	// the supplied user. Disabled invitations, blank codes, invalid users, missing
	// records or mismatching ownership are no-ops; storage failures remain errors
	// for registration recovery.
	AuthRestoreOAuthRegistrationInvitation(ctx context.Context, invitationCode string, userID int64) error
	// AuthRunFailOpenDBStep runs an optional callback within the caller's
	// persistence scope. A nil callback succeeds, and a missing transaction calls
	// it directly. With a transaction, the production adapter creates a named
	// savepoint, rolls back a failed step and releases the savepoint before
	// returning its error. Callers supply a trusted SQL identifier and decide
	// whether that returned failure should stop their surrounding authentication
	// operation.
	AuthRunFailOpenDBStep(ctx context.Context, savepointName string, fn func(context.Context) error) error
	// AuthShouldApplyEmailFirstBindDefaults selects email first-bind eligibility
	// from an optional identity and its creation hint. Nil identities and
	// login-backfill source return false; other created hints permit grants, while
	// older dual-write identities need a matching owner and no existing grant
	// claim. A failed claim lookup returns false. Callers keep a nonnil identity
	// associated with this user; a created hint bypasses the later
	// existing-identity owner branch.
	AuthShouldApplyEmailFirstBindDefaults(
		ctx context.Context,
		userID int64,
		identity *AuthIdentity,
		created bool,
	) bool
	// AuthTouchUserLogin attempts to update login and activity timestamps for a
	// positive user ID. Missing database or invalid IDs are skipped; write
	// failures are diagnosed and leave the authentication caller with no error
	// result.
	AuthTouchUserLogin(ctx context.Context, userID int64)
	// AuthUpdateBoundEmailIdentityTx coordinates account credentials and their
	// email identity in a transaction. The production adapter joins a supplied
	// transaction or opens one, rechecks alias or normalized-email ownership,
	// writes email and password, replaces the email identity and optionally
	// applies first-bind grants before returning. The working currentUser fields
	// are refreshed before commit, so a failed commit can leave that object
	// changed; callers reload after failure before reusing its account snapshot.
	// BindEmailIdentity attempts refresh-session revocation after this operation
	// returns successfully and diagnoses revocation failure. A joined
	// transaction still needs its caller's completion.
	// AuthDependencies.Invalidator and BalanceCache are not invoked by this
	// adapter operation.
	AuthUpdateBoundEmailIdentityTx(
		ctx context.Context,
		currentUser *User,
		email string,
		registrationNormalizedEmail string,
		hashedPassword string,
		applyFirstBindDefaults bool,
	) error
	// AuthUpdateOAuthSignupSource attempts a signup-source write isolated by the
	// optional savepoint helper. Missing database, invalid user IDs and blank
	// source skip work; failures are diagnosed while authentication may continue
	// independently.
	AuthUpdateOAuthSignupSource(ctx context.Context, userID int64, signupSource string)
	// AuthUpdateUserSignupSource attempts the supplied signup-source write for a
	// positive user. The production adapter skips missing database or blank source
	// and diagnoses update failure because this method exposes no error result.
	AuthUpdateUserSignupSource(ctx context.Context, userID int64, signupSource string)
	// AuthUseOAuthRegistrationInvitation consumes the invitation for the selected
	// user during completion. Existing database transactions supply the
	// participation adapter; database-free fixtures delegate to Redeem.Use, and a
	// failed claim remains an error.
	AuthUseOAuthRegistrationInvitation(ctx context.Context, invitationID, userID int64) error
}
