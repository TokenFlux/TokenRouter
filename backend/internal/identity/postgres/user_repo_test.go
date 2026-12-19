package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/lib/pq"
	"github.com/stretchr/testify/require"
	_ "modernc.org/sqlite"

	dbent "github.com/TokenFlux/TokenRouter/ent"
	"github.com/TokenFlux/TokenRouter/ent/enttest"
	"github.com/TokenFlux/TokenRouter/ent/schema/mixins"
	"github.com/TokenFlux/TokenRouter/internal/billing"
	"github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/pkg/pagination"
	"github.com/TokenFlux/TokenRouter/migrations"
)

// user_repo_test.go compares normalized email lookup, mailbox alias probes,
// registration-domain guards, user-list ID search, and two-caller creation
// results on SQLite, while PostgreSQL SQL mocks verify single-query user and
// avatar reads, null slice preservation, and redeem balance adjustments.

// currentUserWithAvatarMockColumns lists the 37 columns returned by the
// single-query PostgreSQL user and avatar read.
var currentUserWithAvatarMockColumns = []string{
	"id",
	"created_at",
	"updated_at",
	"deleted_at",
	"email",
	"password_hash",
	"role",
	"balance",
	"frozen_balance",
	"balance_recharge_multiplier",
	"concurrency",
	"status",
	"preferred_locale",
	"username",
	"notes",
	"totp_secret_encrypted",
	"totp_enabled",
	"totp_enabled_at",
	"signup_source",
	"last_login_at",
	"last_active_at",
	"balance_notify_enabled",
	"balance_notify_threshold_type",
	"balance_notify_threshold",
	"balance_notify_extra_emails",
	"total_recharged",
	"rpm_limit",
	"api_key_limit",
	"allowed_groups",
	"disabled_public_groups",
	"user_id",
	"storage_provider",
	"storage_key",
	"url",
	"content_type",
	"byte_size",
	"sha256",
}

// TestUserRepositoryExistsByEmailAlias compares stored and probed addresses
// across Gmail, plus suffixes, root dots, literal wildcards, and distinct
// mailboxes. It checks the expected alias match for each fixture.
func TestUserRepositoryExistsByEmailAlias(t *testing.T) {
	cases := []struct {
		name   string // email alias fixture case
		stored string // stored account email text
		probe  string // queried mailbox email text
		want   bool   // expected mailbox match flag
	}{
		{name: "same address", stored: "someone@gmail.com", probe: "someone@gmail.com", want: true},
		{name: "gmail plus alias", stored: "someone@gmail.com", probe: "someone+bulk@gmail.com", want: true},
		{name: "gmail dot alias", stored: "d.axis.2026@gmail.com", probe: "daxis2026@gmail.com", want: true},
		{name: "googlemail alias", stored: "someone@googlemail.com", probe: "some.one@gmail.com", want: true},
		{name: "root dot", stored: "d.axis.2026@gmail.com.", probe: "daxis2026@gmail.com", want: true},
		{name: "legacy spacing", stored: "  D.Axis.2026@Gmail.com  ", probe: "daxis2026@gmail.com", want: true},
		{name: "non gmail plus alias", stored: "first.last@qq.com", probe: "first.last+tag@qq.com", want: true},
		{name: "different inbox", stored: "someone@gmail.com", probe: "someoneelse@gmail.com", want: false},
		{name: "non gmail dots significant", stored: "first.last@qq.com", probe: "firstlast@qq.com", want: false},
		{name: "different domain", stored: "someone@gmail.com", probe: "someone@qq.com", want: false},
		{name: "leading plus locals distinct", stored: "+alice@gmail.com", probe: "+bob@gmail.com", want: false},
		{name: "underscore is literal", stored: "user_x@qq.com", probe: "userax@qq.com", want: false},
		{name: "percent is literal", stored: "a%b@qq.com", probe: "axxb@qq.com", want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			repo, _ := newUserEntRepo(t)
			seedAliasUser(t, repo, tc.stored)

			got, err := repo.ExistsByEmailAlias(context.Background(), tc.probe)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}

// TestUserRepositoryEmailAliasOwnerPrefersOtherUser stores two aliases for one
// mailbox and identifies the caller as one owner. It checks that another owner
// wins the lookup so a binding conflict can be detected.
func TestUserRepositoryEmailAliasOwnerPrefersOtherUser(t *testing.T) {
	repo, _ := newUserEntRepo(t)
	ctx := context.Background()
	self := seedAliasUser(t, repo, "inbox+own@gmail.com")
	other := seedAliasUser(t, repo, "inbox+legacy@gmail.com")

	ownerID, exists, err := repo.EmailAliasOwnerID(ctx, "inbox+new@gmail.com", self.ID)
	require.NoError(t, err)
	require.True(t, exists)
	require.Equal(t, other.ID, ownerID)
}

// TestUserRepositoryEmailAliasIgnoresMalformedInput probes malformed email
// text beside one valid stored Gmail account. It checks a false alias match
// and no lookup error for that unsupported input.
func TestUserRepositoryEmailAliasIgnoresMalformedInput(t *testing.T) {
	repo, _ := newUserEntRepo(t)
	seedAliasUser(t, repo, "someone@gmail.com")

	got, err := repo.ExistsByEmailAlias(context.Background(), "not-an-email")
	require.NoError(t, err)
	require.False(t, got)
}

// TestUserRepositoryGetByEmailNormalizesLegacySpacingAndCase stores an email
// containing surrounding spaces and mixed case. It checks normalized lookup
// success and retention of the stored email text in the returned account.
func TestUserRepositoryGetByEmailNormalizesLegacySpacingAndCase(t *testing.T) {
	repo, _ := newUserEntRepo(t)
	ctx := context.Background()

	err := repo.Create(ctx, &identity.User{
		Email:        " Legacy@Example.com ",
		Username:     "legacy-user",
		PasswordHash: "hash",
		Role:         identity.RoleUser,
		Status:       identity.StatusActive,
	})
	require.NoError(t, err)

	got, err := repo.GetByEmail(ctx, "legacy@example.com")
	require.NoError(t, err)
	require.Equal(t, " Legacy@Example.com ", got.Email)
}

// TestUserRepositoryExistsByEmailNormalizesLegacySpacingAndCase stores a
// spaced mixed-case email and probes another spelling of that address. It
// checks that exact normalized lookup reports an existing account.
func TestUserRepositoryExistsByEmailNormalizesLegacySpacingAndCase(t *testing.T) {
	repo, _ := newUserEntRepo(t)
	ctx := context.Background()

	err := repo.Create(ctx, &identity.User{
		Email:        " Legacy@Example.com ",
		Username:     "legacy-user",
		PasswordHash: "hash",
		Role:         identity.RoleUser,
		Status:       identity.StatusActive,
	})
	require.NoError(t, err)

	exists, err := repo.ExistsByEmail(ctx, "  LEGACY@example.com  ")
	require.NoError(t, err)
	require.True(t, exists)
}

// TestUserRepositoryCreateRejectsNormalizedEmailDuplicate creates one spaced
// mixed-case account before a normalized duplicate. It checks ErrEmailExists
// for the second repository create using the same normalized address.
func TestUserRepositoryCreateRejectsNormalizedEmailDuplicate(t *testing.T) {
	repo, _ := newUserEntRepo(t)
	ctx := context.Background()

	err := repo.Create(ctx, &identity.User{
		Email:        " Existing@Example.com ",
		Username:     "existing-user",
		PasswordHash: "hash",
		Role:         identity.RoleUser,
		Status:       identity.StatusActive,
	})
	require.NoError(t, err)

	err = repo.Create(ctx, &identity.User{
		Email:        "existing@example.com",
		Username:     "duplicate-user",
		PasswordHash: "hash",
		Role:         identity.RoleUser,
		Status:       identity.StatusActive,
	})
	require.ErrorIs(t, err, identity.ErrEmailExists)
}

// TestUserRepositoryUpdateRejectsNormalizedEmailDuplicate creates two accounts
// then requests the first normalized address on the second. It checks
// ErrEmailExists when the guarded update attempts that duplicate.
func TestUserRepositoryUpdateRejectsNormalizedEmailDuplicate(t *testing.T) {
	repo, _ := newUserEntRepo(t)
	ctx := context.Background()

	first := &identity.User{
		Email:        " Existing@Example.com ",
		Username:     "existing-user",
		PasswordHash: "hash",
		Role:         identity.RoleUser,
		Status:       identity.StatusActive,
	}
	require.NoError(t, repo.Create(ctx, first))

	second := &identity.User{
		Email:        "second@example.com",
		Username:     "second-user",
		PasswordHash: "hash",
		Role:         identity.RoleUser,
		Status:       identity.StatusActive,
	}
	require.NoError(t, repo.Create(ctx, second))

	second.Email = " existing@example.com "
	err := repo.Update(ctx, second, identity.UserUpdateFields{Email: true})
	require.ErrorIs(t, err, identity.ErrEmailExists)
}

// TestUserRepositoryGetByEmailReportsNormalizedEmailConflict seeds two
// conflicting email rows directly through Ent before repository lookup. It
// checks the multiple-user normalized-email error instead of choosing one row.
func TestUserRepositoryGetByEmailReportsNormalizedEmailConflict(t *testing.T) {
	repo, client := newUserEntRepo(t)
	ctx := context.Background()

	_, err := client.User.Create().
		SetEmail("Conflict@Example.com").
		SetUsername("conflict-user-1").
		SetPasswordHash("hash").
		SetRole(identity.RoleUser).
		SetStatus(identity.StatusActive).
		Save(ctx)
	require.NoError(t, err)

	_, err = client.User.Create().
		SetEmail(" conflict@example.com ").
		SetUsername("conflict-user-2").
		SetPasswordHash("hash").
		SetRole(identity.RoleUser).
		SetStatus(identity.StatusActive).
		Save(ctx)
	require.NoError(t, err)

	_, err = repo.GetByEmail(ctx, "conflict@example.com")
	require.Error(t, err)
	require.ErrorContains(t, err, "normalized email lookup matched multiple users")
}

// TestUserRepositoryCreateSerializesNormalizedEmailConflictsUnderConcurrency
// gates one create while another call uses the same normalized address. It
// checks one success, one ErrEmailExists result, and one stored matching
// account.
func TestUserRepositoryCreateSerializesNormalizedEmailConflictsUnderConcurrency(t *testing.T) {
	repo, client := newUserEntRepo(t)
	ctx := context.Background()

	// Pause the first create after entering mutation and start the other caller
	// against the same normalized email. Collect both results after release to
	// inspect storage serialization.
	firstCreateStarted := make(chan struct{})
	releaseFirstCreate := make(chan struct{})
	var firstCreate sync.Once
	client.User.Use(func(next dbent.Mutator) dbent.Mutator {
		return dbent.MutateFunc(func(ctx context.Context, m dbent.Mutation) (dbent.Value, error) {
			blocked := false
			if m.Op().Is(dbent.OpCreate) {
				firstCreate.Do(func() {
					blocked = true
					close(firstCreateStarted)
				})
			}
			if blocked {
				<-releaseFirstCreate
			}
			return next.Mutate(ctx, m)
		})
	})

	// createResult carries one concurrent account-create failure back to the
	// assertion goroutine.
	type createResult struct {
		err error // returned account creation failure
	}

	results := make(chan createResult, 2)
	go func() {
		results <- createResult{err: repo.Create(ctx, &identity.User{
			Email:        " Race@Example.com ",
			Username:     "race-user-1",
			PasswordHash: "hash",
			Role:         identity.RoleUser,
			Status:       identity.StatusActive,
		})}
	}()

	<-firstCreateStarted

	go func() {
		results <- createResult{err: repo.Create(ctx, &identity.User{
			Email:        "race@example.com",
			Username:     "race-user-2",
			PasswordHash: "hash",
			Role:         identity.RoleUser,
			Status:       identity.StatusActive,
		})}
	}()

	// Give the second caller time to be scheduled before releasing the first
	// create. This delay supplies overlap opportunity, while row counts and
	// returned errors establish the observed result.
	time.Sleep(100 * time.Millisecond)
	close(releaseFirstCreate)

	first := <-results
	second := <-results

	errors := []error{first.err, second.err}
	successes := 0
	conflicts := 0
	for _, err := range errors {
		switch err {
		case nil:
			successes++
		case identity.ErrEmailExists:
			conflicts++
		default:
			t.Fatalf("unexpected create error: %v", err)
		}
	}
	require.Equal(t, 1, successes)
	require.Equal(t, 1, conflicts)

	count, err := client.User.Query().Where(IdentityUserEmailLookupPredicate("race@example.com")).Count(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, count)
}

// TestUserRepositoryCountUsersByEmailDomain stores root-domain, subdomain, and
// unrelated accounts before a subdomain probe. It checks that
// registrable-domain counting includes the root and its subdomain together.
func TestUserRepositoryCountUsersByEmailDomain(t *testing.T) {
	repo, _ := newUserEntRepo(t)
	ctx := context.Background()

	for index, email := range []string{"first@custom.example", "second@sub.custom.example", "other@example.com"} {
		require.NoError(t, repo.Create(ctx, &identity.User{
			Email:        email,
			Username:     fmt.Sprintf("domain-user-%d", index),
			PasswordHash: "hash",
			Role:         identity.RoleUser,
			Status:       identity.StatusActive,
		}))
	}

	count, err := repo.CountUsersByEmailDomain(ctx, "sub.custom.example")
	require.NoError(t, err)
	require.Equal(t, 2, count)
}

// TestUserRepositoryCountUsersByEmailDomainIgnoresDeletedAndEscapesWildcards
// stores literal-underscore domain accounts plus a similar wildcard-looking
// domain and deletes one match. It checks one current literal-domain account
// in the count.
func TestUserRepositoryCountUsersByEmailDomainIgnoresDeletedAndEscapesWildcards(t *testing.T) {
	repo, _ := newUserEntRepo(t)
	ctx := context.Background()

	active := &identity.User{Email: "active@foo_bar.com", Username: "active", PasswordHash: "hash", Role: identity.RoleUser, Status: identity.StatusActive}
	deleted := &identity.User{Email: "deleted@foo_bar.com", Username: "deleted", PasswordHash: "hash", Role: identity.RoleUser, Status: identity.StatusActive}
	other := &identity.User{Email: "other@fooxbar.com", Username: "other", PasswordHash: "hash", Role: identity.RoleUser, Status: identity.StatusActive}
	require.NoError(t, repo.Create(ctx, active))
	require.NoError(t, repo.Create(ctx, deleted))
	require.NoError(t, repo.Create(ctx, other))
	require.NoError(t, repo.Delete(ctx, deleted.ID))

	count, err := repo.CountUsersByEmailDomain(ctx, "foo_bar.com")
	require.NoError(t, err)
	require.Equal(t, 1, count)
}

// TestUserRepositoryCreateWithRegistrationEmailGuardsRejectsSecondDomainAccount
// creates one custom-domain account then attempts its subdomain with the
// registration guard. It checks the shared registrable-domain quota error on
// the second account.
func TestUserRepositoryCreateWithRegistrationEmailGuardsRejectsSecondDomainAccount(t *testing.T) {
	repo, _ := newUserEntRepo(t)
	ctx := context.Background()

	first := &identity.User{Email: "first@custom.example.", Username: "first", PasswordHash: "hash", Role: identity.RoleUser, Status: identity.StatusActive}
	second := &identity.User{Email: "second@sub.custom.example", Username: "second", PasswordHash: "hash", Role: identity.RoleUser, Status: identity.StatusActive}
	require.NoError(t, repo.CreateWithRegistrationEmailGuards(ctx, first, "", "custom.example"))

	err := repo.CreateWithRegistrationEmailGuards(ctx, second, "", "sub.custom.example")
	require.ErrorIs(t, err, identity.ErrEmailDomainRegistrationLimit)
}

// TestNormalizedUserEmailSQLMatchesMigrationIndex loads the published
// normalized-email index migration and removes whitespace from it and the
// query expression. It checks inclusion of the complete current query
// expression in that migration.
func TestNormalizedUserEmailSQLMatchesMigrationIndex(t *testing.T) {
	content, err := migrations.FS.ReadFile("220_users_registration_email_normalized_index_notx.sql")
	require.NoError(t, err)

	stripWhitespace := func(value string) string {
		return strings.Map(func(r rune) rune {
			if unicode.IsSpace(r) {
				return -1
			}
			return r
		}, value)
	}
	compactMigration := stripWhitespace(string(content))
	compactQueryExpression := stripWhitespace(IdentityNormalizedUserEmailSQL)
	require.Contains(t, compactMigration, compactQueryExpression)
}

// TestApplyRedeemBalanceAdjustment_UsesAtomicFloor submits a negative redeem
// amount through the account facade with a SQL mock. It checks the zero-floor
// expression, current-row filter, arguments, and completed expectation.
func TestApplyRedeemBalanceAdjustment_UsesAtomicFloor(t *testing.T) {
	repo, mock := newRedeemAdjustmentRepoMock(t)
	mock.ExpectExec(`UPDATE users SET balance = GREATEST\(balance \+ \$1, 0\), updated_at = NOW\(\) WHERE id = \$2 AND deleted_at IS NULL`).
		WithArgs(-7.0, int64(42)).
		WillReturnResult(sqlmock.NewResult(0, 1))

	require.NoError(t, repo.ApplyRedeemBalanceAdjustment(context.Background(), 42, -7))
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestApplyRedeemAdjustment_MissingUser returns zero affected rows for a
// mocked redeem balance adjustment. It checks ErrUserNotFound and completed
// SQL expectations for the missing-account result.
func TestApplyRedeemAdjustment_MissingUser(t *testing.T) {
	repo, mock := newRedeemAdjustmentRepoMock(t)
	mock.ExpectExec(`UPDATE users SET balance = GREATEST\(balance \+ \$1, 0\), updated_at = NOW\(\) WHERE id = \$2 AND deleted_at IS NULL`).
		WithArgs(-1.0, int64(404)).
		WillReturnResult(sqlmock.NewResult(0, 0))

	err := repo.ApplyRedeemBalanceAdjustment(context.Background(), 404, -1)
	require.ErrorIs(t, err, billing.ErrUserNotFound)
	require.NoError(t, mock.ExpectationsWereMet())
}

// TestUserServiceGetByIDConsolidatesPostgresReadAndPreservesNullSlices exercises
// UserService.GetByID over PostgreSQL sqlmock rows with absent avatar and empty
// group sets, blank-URL avatar rows, populated groups, missing accounts, and DB
// errors. It verifies one SQL query per read and JSON null group slices.
func TestUserServiceGetByIDConsolidatesPostgresReadAndPreservesNullSlices(t *testing.T) {
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

	t.Run("nil group slices and absent avatar serialize null", func(t *testing.T) {
		repo, mock := newRedeemAdjustmentRepoMock(t)
		svc := identity.NewUserService(repo, nil, nil, nil, nil)

		rows := sqlmock.NewRows(currentUserWithAvatarMockColumns).AddRow(
			int64(42), now, now, nil,
			"panel@example.com", "pw-hash", identity.RoleUser,
			12.5, 1.25, 1.5,
			5, identity.StatusActive, "zh-CN", "panel-user", "note",
			nil, false, nil, "email", nil, now,
			true, "fixed", 3.0, `["extra@example.com"]`,
			20.0, 60, 10,
			nil, nil,
			nil, nil, nil, nil, nil, nil, nil,
		)
		mock.ExpectQuery(`SELECT[\s\S]*FROM users u\s+LEFT JOIN user_avatars a ON a\.user_id = u\.id\s+WHERE u\.id = \$1 AND u\.deleted_at IS NULL`).
			WithArgs(int64(42)).
			WillReturnRows(rows)

		got, err := svc.GetByID(context.Background(), 42)
		require.NoError(t, err)
		require.Nil(t, got.AllowedGroups)
		require.Nil(t, got.DisabledPublicGroups)
		require.True(t, got.GroupRestrictionsLoaded)
		require.True(t, got.TokenVersionResolved)
		require.Empty(t, got.AvatarURL)
		require.Empty(t, got.AvatarSource)
		require.NotNil(t, got.BalanceRechargeMultiplier)
		require.Equal(t, 1.5, *got.BalanceRechargeMultiplier)
		require.Len(t, got.BalanceNotifyExtraEmails, 1)

		encoded, err := json.Marshal(struct {
			AllowedGroups        []int64 `json:"allowed_groups"`
			DisabledPublicGroups []int64 `json:"disabled_public_groups"`
		}{
			AllowedGroups:        got.AllowedGroups,
			DisabledPublicGroups: got.DisabledPublicGroups,
		})
		require.NoError(t, err)
		require.JSONEq(t, `{"allowed_groups":null,"disabled_public_groups":null}`, string(encoded))
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("avatar row with empty URL is distinguished from NULL user_id", func(t *testing.T) {
		repo, mock := newRedeemAdjustmentRepoMock(t)
		svc := identity.NewUserService(repo, nil, nil, nil, nil)

		rows := sqlmock.NewRows(currentUserWithAvatarMockColumns).AddRow(
			int64(7), now, now, nil,
			"avatar@example.com", "pw-hash", identity.RoleUser,
			0.0, 0.0, nil,
			5, identity.StatusActive, nil, "avatar-user", "",
			nil, false, nil, "email", nil, nil,
			false, "fixed", nil, "[]",
			0.0, 0, 0,
			pq.Array([]int64{3, 9}), pq.Array([]int64{5}),
			int64(7), "database", "key-7", "", "image/png", int64(128), "abc123",
		)
		mock.ExpectQuery(`LEFT JOIN user_avatars a ON a\.user_id = u\.id`).
			WithArgs(int64(7)).
			WillReturnRows(rows)

		got, err := svc.GetByID(context.Background(), 7)
		require.NoError(t, err)
		require.Equal(t, []int64{3, 9}, got.AllowedGroups)
		require.Equal(t, []int64{5}, got.DisabledPublicGroups)
		require.Equal(t, "database", got.AvatarSource)
		require.Equal(t, "", got.AvatarURL)
		require.Equal(t, "image/png", got.AvatarMIME)
		require.Equal(t, 128, got.AvatarByteSize)
		require.Equal(t, "abc123", got.AvatarSHA256)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("close error on valid row is propagated via ScanSingleRow", func(t *testing.T) {
		repo, mock := newRedeemAdjustmentRepoMock(t)
		svc := identity.NewUserService(repo, nil, nil, nil, nil)

		closeBoom := errors.New("trailing stream close failure")
		rows := sqlmock.NewRows(currentUserWithAvatarMockColumns).AddRow(
			int64(42), now, now, nil,
			"panel@example.com", "pw-hash", identity.RoleUser,
			12.5, 1.25, 1.5,
			5, identity.StatusActive, "zh-CN", "panel-user", "note",
			nil, false, nil, "email", nil, now,
			true, "fixed", 3.0, `["extra@example.com"]`,
			20.0, 60, 10,
			nil, nil,
			nil, nil, nil, nil, nil, nil, nil,
		).CloseError(closeBoom)
		mock.ExpectQuery(`LEFT JOIN user_avatars a ON a\.user_id = u\.id`).
			WithArgs(int64(42)).
			WillReturnRows(rows)

		got, err := svc.GetByID(context.Background(), 42)
		require.Nil(t, got)
		require.ErrorIs(t, err, closeBoom)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("missing user and joined-table errors preserve sequential error precedence", func(t *testing.T) {
		repo, mock := newRedeemAdjustmentRepoMock(t)
		svc := identity.NewUserService(repo, nil, nil, nil, nil)

		mock.ExpectQuery(`LEFT JOIN user_avatars a ON a\.user_id = u\.id`).
			WithArgs(int64(404)).
			WillReturnRows(sqlmock.NewRows(currentUserWithAvatarMockColumns))

		_, err := svc.GetByID(context.Background(), 404)
		require.ErrorIs(t, err, billing.ErrUserNotFound)

		// Missing user + user_avatars permission failure on combined SQL falls back
		// to Ent users lookup so ErrUserNotFound still wins over relation error.
		permBoom := &pq.Error{Code: "42501", Message: "permission denied for table user_avatars"}
		mock.ExpectQuery(`LEFT JOIN user_avatars a ON a\.user_id = u\.id`).
			WithArgs(int64(405)).
			WillReturnError(permBoom)
		mock.ExpectQuery(`SELECT .* FROM "users" WHERE "users"\."id" = \$1 AND "users"\."deleted_at" IS NULL`).
			WithArgs(int64(405)).
			WillReturnRows(sqlmock.NewRows([]string{"id"}))

		_, err = svc.GetByID(context.Background(), 405)
		require.ErrorIs(t, err, billing.ErrUserNotFound)

		// Existing user + user_avatars permission failure on combined SQL falls back
		// to Ent user read followed by GetUserAvatar so "get user avatar:" is preserved.
		mock.ExpectQuery(`LEFT JOIN user_avatars a ON a\.user_id = u\.id`).
			WithArgs(int64(500)).
			WillReturnError(permBoom)
		mock.ExpectQuery(`SELECT .* FROM "users" WHERE "users"\."id" = \$1 AND "users"\."deleted_at" IS NULL`).
			WithArgs(int64(500)).
			WillReturnRows(sqlmock.NewRows([]string{"id", "email", "role", "status"}).AddRow(int64(500), "u500@example.com", identity.RoleUser, identity.StatusActive))
		mock.ExpectQuery(`SELECT .* FROM "user_allowed_groups"`).
			WithArgs(int64(500)).
			WillReturnRows(sqlmock.NewRows([]string{"user_id", "group_id"}))
		mock.ExpectQuery(`SELECT .* FROM "user_disabled_public_groups"`).
			WithArgs(int64(500)).
			WillReturnRows(sqlmock.NewRows([]string{"user_id", "group_id"}))
		mock.ExpectQuery(`SELECT storage_provider, storage_key, url, content_type, byte_size, sha256\s+FROM user_avatars\s+WHERE user_id = \$1`).
			WithArgs(int64(500)).
			WillReturnError(permBoom)

		_, err = svc.GetByID(context.Background(), 500)
		require.ErrorIs(t, err, permBoom)
		require.Contains(t, err.Error(), "get user avatar:")

		// PostgreSQL statement cancellation (57014) while caller ctx is still active
		// must propagate directly without issuing any follow-up Ent queries.
		queryCanceledErr := &pq.Error{Code: "57014", Message: "canceling statement due to statement timeout"}
		mock.ExpectQuery(`LEFT JOIN user_avatars a ON a\.user_id = u\.id`).
			WithArgs(int64(501)).
			WillReturnError(queryCanceledErr)

		_, err = svc.GetByID(context.Background(), 501)
		require.ErrorIs(t, err, queryCanceledErr)
		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("SkipSoftDelete and context, client-bound, or entsql.NewDriver transactions use multi-query path", func(t *testing.T) {
		db, mock, err := sqlmock.New()
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })

		drv := entsql.OpenDB(dialect.Postgres, db)
		repo := NewUserStoreWithSQL(dbent.NewClient(dbent.Driver(drv)), db)
		mock.ExpectQuery(`SELECT .* FROM "users" WHERE "users"\."id" = \$1`).
			WithArgs(int64(99)).
			WillReturnRows(sqlmock.NewRows([]string{"id"}))

		_, err = repo.GetByID(mixins.SkipSoftDelete(context.Background()), 99)
		require.ErrorIs(t, err, billing.ErrUserNotFound)

		mock.ExpectBegin()
		tx, err := repo.client.Tx(context.Background())
		require.NoError(t, err)
		mock.ExpectQuery(`SELECT .* FROM "users" WHERE "users"\."id" = \$1 AND "users"\."deleted_at" IS NULL`).
			WithArgs(int64(99)).
			WillReturnRows(sqlmock.NewRows([]string{"id"}))
		_, err = repo.GetByID(dbent.NewTxContext(context.Background(), tx), 99)
		require.ErrorIs(t, err, billing.ErrUserNotFound)

		txBoundRepo := NewUserStoreWithSQL(tx.Client(), tx)
		mock.ExpectQuery(`SELECT .* FROM "users" WHERE "users"\."id" = \$1 AND "users"\."deleted_at" IS NULL`).
			WithArgs(int64(99)).
			WillReturnRows(sqlmock.NewRows([]string{"id"}))
		_, err = txBoundRepo.GetByID(context.Background(), 99)
		require.ErrorIs(t, err, billing.ErrUserNotFound)

		// NewUserStore(tx.Client(), nil) and typed-nil SQLExecutor inputs must keep
		// r.sql nil so UserService.GetByID hydrates an existing user's avatar via the
		// transaction driver rather than calling QueryContext on (*sql.DB)(nil).
		txNilPoolRepo := NewUserStore(tx.Client(), nil)
		require.Nil(t, txNilPoolRepo.sql)
		typedNilRepo := NewUserStoreWithSQL(tx.Client(), (*sql.DB)(nil))
		require.Nil(t, typedNilRepo.sql)
		require.NotNil(t, IdentityTxAwareSQLExecutor(context.Background(), (*sql.DB)(nil), tx.Client()))

		txNilPoolSvc := identity.NewUserService(txNilPoolRepo, nil, nil, nil, nil)
		mock.ExpectQuery(`SELECT .* FROM "users" WHERE "users"\."id" = \$1 AND "users"\."deleted_at" IS NULL`).
			WithArgs(int64(101)).
			WillReturnRows(sqlmock.NewRows([]string{"id", "email", "role", "status"}).AddRow(int64(101), "u101@example.com", identity.RoleUser, identity.StatusActive))
		mock.ExpectQuery(`SELECT .* FROM "user_allowed_groups"`).
			WithArgs(int64(101)).
			WillReturnRows(sqlmock.NewRows([]string{"user_id", "group_id"}).AddRow(int64(101), int64(7)))
		mock.ExpectQuery(`SELECT .* FROM "user_disabled_public_groups"`).
			WithArgs(int64(101)).
			WillReturnRows(sqlmock.NewRows([]string{"user_id", "group_id"}))
		mock.ExpectQuery(`SELECT storage_provider, storage_key, url, content_type, byte_size, sha256\s+FROM user_avatars\s+WHERE user_id = \$1`).
			WithArgs(int64(101)).
			WillReturnRows(sqlmock.NewRows([]string{"storage_provider", "storage_key", "url", "content_type", "byte_size", "sha256"}).
				AddRow("s3", "avatars/101.png", "https://cdn.example.com/u101.png", "image/png", int64(512), "deadbeef"))
		var gotTxUser *identity.User
		require.NotPanics(t, func() {
			gotTxUser, err = txNilPoolSvc.GetByID(context.Background(), 101)
		})
		require.NoError(t, err)
		require.Equal(t, int64(101), gotTxUser.ID)
		require.Equal(t, []int64{7}, gotTxUser.AllowedGroups)
		require.Equal(t, "https://cdn.example.com/u101.png", gotTxUser.AvatarURL)
		require.Equal(t, "s3", gotTxUser.AvatarSource)
		require.Equal(t, "image/png", gotTxUser.AvatarMIME)

		mock.ExpectRollback()
		require.NoError(t, tx.Rollback())

		// Wrapping a raw *sql.Tx via entsql.NewDriver must not panic in drv.DB()
		// and must fall back cleanly to Ent's sequential read path and avatar driver.
		mock.ExpectBegin()
		sqlTx, err := db.BeginTx(context.Background(), nil)
		require.NoError(t, err)
		rawTxDriver := entsql.NewDriver(dialect.Postgres, entsql.Conn{ExecQuerier: sqlTx})
		rawTxRepo := NewUserStore(dbent.NewClient(dbent.Driver(rawTxDriver)), nil)
		mock.ExpectQuery(`SELECT .* FROM "users" WHERE "users"\."id" = \$1 AND "users"\."deleted_at" IS NULL`).
			WithArgs(int64(100)).
			WillReturnRows(sqlmock.NewRows([]string{"id"}))
		require.NotPanics(t, func() {
			_, err = rawTxRepo.GetByID(context.Background(), 100)
		})
		require.ErrorIs(t, err, billing.ErrUserNotFound)

		rawTxSvc := identity.NewUserService(rawTxRepo, nil, nil, nil, nil)
		mock.ExpectQuery(`SELECT .* FROM "users" WHERE "users"\."id" = \$1 AND "users"\."deleted_at" IS NULL`).
			WithArgs(int64(102)).
			WillReturnRows(sqlmock.NewRows([]string{"id", "email", "role", "status"}).AddRow(int64(102), "u102@example.com", identity.RoleUser, identity.StatusActive))
		mock.ExpectQuery(`SELECT .* FROM "user_allowed_groups"`).
			WithArgs(int64(102)).
			WillReturnRows(sqlmock.NewRows([]string{"user_id", "group_id"}))
		mock.ExpectQuery(`SELECT .* FROM "user_disabled_public_groups"`).
			WithArgs(int64(102)).
			WillReturnRows(sqlmock.NewRows([]string{"user_id", "group_id"}))
		mock.ExpectQuery(`SELECT storage_provider, storage_key, url, content_type, byte_size, sha256\s+FROM user_avatars\s+WHERE user_id = \$1`).
			WithArgs(int64(102)).
			WillReturnRows(sqlmock.NewRows([]string{"storage_provider", "storage_key", "url", "content_type", "byte_size", "sha256"}).
				AddRow("local", "avatars/102.webp", "https://cdn.example.com/u102.webp", "image/webp", int64(256), "cafebabe"))
		var gotRawTxUser *identity.User
		require.NotPanics(t, func() {
			gotRawTxUser, err = rawTxSvc.GetByID(context.Background(), 102)
		})
		require.NoError(t, err)
		require.Equal(t, int64(102), gotRawTxUser.ID)
		require.Equal(t, "https://cdn.example.com/u102.webp", gotRawTxUser.AvatarURL)

		mock.ExpectRollback()
		require.NoError(t, sqlTx.Rollback())

		require.NoError(t, mock.ExpectationsWereMet())
	})

	t.Run("NewUserStore with tx.Client and nil pool reads uncommitted user and avatar", func(t *testing.T) {
		ctx := context.Background()
		db, err := sql.Open("sqlite", t.TempDir()+"/tx_visibility.db")
		require.NoError(t, err)
		t.Cleanup(func() { _ = db.Close() })
		db.SetMaxOpenConns(4)

		_, err = db.Exec(`PRAGMA journal_mode = WAL; PRAGMA foreign_keys = ON;`)
		require.NoError(t, err)

		drv := entsql.OpenDB(dialect.SQLite, db)
		client := enttest.NewClient(t, enttest.WithOptions(dbent.Driver(drv)))
		t.Cleanup(func() { _ = client.Close() })

		_, err = db.Exec(`CREATE TABLE user_avatars (
			user_id INTEGER PRIMARY KEY,
			storage_provider TEXT NOT NULL,
			storage_key TEXT NOT NULL,
			url TEXT NOT NULL,
			content_type TEXT NOT NULL,
			byte_size INTEGER NOT NULL,
			sha256 TEXT NOT NULL,
			updated_at TIMESTAMP NOT NULL
		)`)
		require.NoError(t, err)

		poolRepo := NewUserStore(client, db)
		poolSvc := identity.NewUserService(poolRepo, nil, nil, nil, nil)
		committed := seedAliasUser(t, poolRepo, "committed@example.com")
		_, err = db.ExecContext(ctx, `INSERT INTO user_avatars (
			user_id, storage_provider, storage_key, url, content_type, byte_size, sha256, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, CURRENT_TIMESTAMP)`,
			committed.ID, "s3", "avatars/v1.png", "https://cdn.example.com/v1.png", "image/png", 128, "hash-v1",
		)
		require.NoError(t, err)

		tx, err := client.Tx(ctx)
		require.NoError(t, err)
		t.Cleanup(func() { _ = tx.Rollback() })

		txRepo := NewUserStore(tx.Client(), nil)
		txSvc := identity.NewUserService(txRepo, nil, nil, nil, nil)

		_, err = tx.User.UpdateOneID(committed.ID).SetUsername("uncommitted-rename").Save(ctx)
		require.NoError(t, err)
		_, err = tx.Client().ExecContext(ctx, `UPDATE user_avatars
			SET storage_key = $1, url = $2, byte_size = $3, sha256 = $4
			WHERE user_id = $5`,
			"avatars/v2-tx.png", "https://cdn.example.com/v2-tx.png", 256, "hash-v2", committed.ID,
		)
		require.NoError(t, err)

		uncommittedEntity, err := tx.User.Create().
			SetEmail("uncommitted@example.com").
			SetUsername("tx-only-user").
			SetPasswordHash("hash").
			SetRole(identity.RoleUser).
			SetStatus(identity.StatusActive).
			Save(ctx)
		require.NoError(t, err)
		_, err = tx.Client().ExecContext(ctx, `INSERT INTO user_avatars (
			user_id, storage_provider, storage_key, url, content_type, byte_size, sha256, updated_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, CURRENT_TIMESTAMP)`,
			uncommittedEntity.ID, "s3", "avatars/new-tx.png", "https://cdn.example.com/new-tx.png", "image/png", 64, "hash-new",
		)
		require.NoError(t, err)

		// Outside pool service sees committed state only while tx remains open.
		outsideCommitted, err := poolSvc.GetByID(ctx, committed.ID)
		require.NoError(t, err)
		require.Equal(t, "committed@example.com", outsideCommitted.Username)
		require.Equal(t, "https://cdn.example.com/v1.png", outsideCommitted.AvatarURL)
		_, err = poolSvc.GetByID(ctx, uncommittedEntity.ID)
		require.ErrorIs(t, err, billing.ErrUserNotFound)

		// Transaction-bound service created via NewUserStore(tx.Client(), nil) reads
		// both uncommitted user mutations and uncommitted avatar rows without panicking.
		insideCommitted, err := txSvc.GetByID(ctx, committed.ID)
		require.NoError(t, err)
		require.Equal(t, "uncommitted-rename", insideCommitted.Username)
		require.Equal(t, "https://cdn.example.com/v2-tx.png", insideCommitted.AvatarURL)

		insideNew, err := txSvc.GetByID(ctx, uncommittedEntity.ID)
		require.NoError(t, err)
		require.Equal(t, "tx-only-user", insideNew.Username)
		require.Equal(t, "https://cdn.example.com/new-tx.png", insideNew.AvatarURL)

		require.NoError(t, tx.Rollback())
		afterRollback, err := poolSvc.GetByID(ctx, committed.ID)
		require.NoError(t, err)
		require.Equal(t, "committed@example.com", afterRollback.Username)
		require.Equal(t, "https://cdn.example.com/v1.png", afterRollback.AvatarURL)
		_, err = poolSvc.GetByID(ctx, uncommittedEntity.ID)
		require.ErrorIs(t, err, billing.ErrUserNotFound)
	})
}

// TestParseIdentityUserSearchID passes canonical positive integers, padded
// whitespace, signs, leading zeros, non-digits, and overflowing numbers into
// parseIdentityUserSearchID. It checks that only valid positive decimal int64
// spellings produce an exact ID search branch.
func TestParseIdentityUserSearchID(t *testing.T) {
	cases := []struct {
		name   string // search ID parser case
		input  string // raw search string input
		wantID int64  // expected parsed account ID
		wantOK bool   // expected exact-ID match flag
	}{
		{name: "single digit", input: "1", wantID: 1, wantOK: true},
		{name: "multi digit", input: "42", wantID: 42, wantOK: true},
		{name: "surrounding whitespace", input: " 42 \t", wantID: 42, wantOK: true},
		{name: "max int64", input: "9223372036854775807", wantID: 9223372036854775807, wantOK: true},
		{name: "empty", input: "", wantID: 0, wantOK: false},
		{name: "blank", input: "   ", wantID: 0, wantOK: false},
		{name: "zero", input: "0", wantID: 0, wantOK: false},
		{name: "leading zero", input: "007", wantID: 0, wantOK: false},
		{name: "negative", input: "-1", wantID: 0, wantOK: false},
		{name: "plus sign", input: "+42", wantID: 0, wantOK: false},
		{name: "hash prefix", input: "#42", wantID: 0, wantOK: false},
		{name: "alphanumeric", input: "42a", wantID: 0, wantOK: false},
		{name: "int64 overflow", input: "9223372036854775808", wantID: 0, wantOK: false},
		{name: "fullwidth digits", input: "１２３", wantID: 0, wantOK: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotID, gotOK := parseIdentityUserSearchID(tc.input)
			require.Equal(t, tc.wantOK, gotOK)
			require.Equal(t, tc.wantID, gotID)
		})
	}
}

// TestUserRepositoryListWithFiltersSearchByUserID seeds active and soft-deleted
// SQLite accounts whose text fields either overlap or avoid stored IDs. It
// verifies exact positive ID matches, combined text matches, leading-zero and
// signed exclusions, and soft-delete visibility.
func TestUserRepositoryListWithFiltersSearchByUserID(t *testing.T) {
	repo, _ := newUserEntRepo(t)
	ctx := context.Background()

	first := &identity.User{
		Email:        "alpha@example.com",
		Username:     "alpha",
		Notes:        "plain",
		PasswordHash: "hash",
		Role:         identity.RoleUser,
		Status:       identity.StatusActive,
	}
	require.NoError(t, repo.Create(ctx, first))

	second := &identity.User{
		Email:        fmt.Sprintf("user%d@example.com", first.ID),
		Username:     "beta",
		Notes:        fmt.Sprintf("ref 00%d", first.ID),
		PasswordHash: "hash",
		Role:         identity.RoleUser,
		Status:       identity.StatusActive,
	}
	require.NoError(t, repo.Create(ctx, second))

	deleted := &identity.User{
		Email:        "gone@example.com",
		Username:     "gone",
		Notes:        "archived",
		PasswordHash: "hash",
		Role:         identity.RoleUser,
		Status:       identity.StatusActive,
	}
	require.NoError(t, repo.Create(ctx, deleted))
	require.NoError(t, repo.Delete(ctx, deleted.ID))

	noSubscriptions := false
	params := pagination.PaginationParams{Page: 1, PageSize: 20, SortBy: "id", SortOrder: "asc"}

	cases := []struct {
		name           string  // user ID search scenario
		search         string  // filter search query text
		includeDeleted bool    // soft-deleted row visibility flag
		wantIDs        []int64 // expected ordered account identifiers
	}{
		{
			name:    "combines exact id match and text match",
			search:  strconv.FormatInt(first.ID, 10),
			wantIDs: []int64{first.ID, second.ID},
		},
		{
			name:    "exact id match without text overlap and surrounding spaces",
			search:  " " + strconv.FormatInt(second.ID, 10) + " ",
			wantIDs: []int64{second.ID},
		},
		{
			name:    "leading zero does not match numeric id",
			search:  fmt.Sprintf("00%d", first.ID),
			wantIDs: []int64{second.ID},
		},
		{
			name:    "plus sign does not match numeric id",
			search:  fmt.Sprintf("+%d", first.ID),
			wantIDs: nil,
		},
		{
			name:           "soft deleted account excluded by default",
			search:         strconv.FormatInt(deleted.ID, 10),
			includeDeleted: false,
			wantIDs:        nil,
		},
		{
			name:           "soft deleted account matched when include deleted is true",
			search:         strconv.FormatInt(deleted.ID, 10),
			includeDeleted: true,
			wantIDs:        []int64{deleted.ID},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			users, page, err := repo.ListWithFilters(ctx, params, identity.UserListFilters{
				Search:               tc.search,
				IncludeDeleted:       tc.includeDeleted,
				IncludeSubscriptions: &noSubscriptions,
			})
			require.NoError(t, err)
			var gotIDs []int64
			for _, u := range users {
				gotIDs = append(gotIDs, u.ID)
			}
			require.EqualValues(t, len(tc.wantIDs), page.Total)
			require.Equal(t, tc.wantIDs, gotIDs)
		})
	}
}

// seedAliasUser creates an active account with the supplied email for alias
// probes. Repository creation errors fail the test, and the returned account
// contains its stored ID and timestamps.
func seedAliasUser(t *testing.T, repo *UserStore, email string) *identity.User {
	t.Helper()
	user := &identity.User{
		Email:        email,
		Username:     email,
		PasswordHash: "hash",
		Role:         identity.RoleUser,
		Status:       identity.StatusActive,
	}
	require.NoError(t, repo.Create(context.Background(), user))
	return user
}
