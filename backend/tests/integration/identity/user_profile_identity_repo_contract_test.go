//go:build integration

package identity_test

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/suite"

	dbent "github.com/TokenFlux/TokenRouter/ent"
	identitycore "github.com/TokenFlux/TokenRouter/internal/identity"
	"github.com/TokenFlux/TokenRouter/internal/identity/postgres"
)

// Profile-repository PostgreSQL suite cases verify transactional avatar-only
// profile updates, avatar CRUD persistence, and dedicated last-activity
// timestamp writes through a shared cloned database.

// UserProfileIdentityRepoSuite retains a cloned PostgreSQL database for
// identity and profile storage cases.
type UserProfileIdentityRepoSuite struct {
	// db and client share the clone across sequential cases. SetupTest replaces
	// ctx and repo and clears selected fixture tables; clone cleanup owns
	// connection closure.
	db          *sql.DB             // borrowed suite connection pool
	suite.Suite                     // assertion and suite lifecycle support
	ctx         context.Context     // case execution context
	client      *dbent.Client       // borrowed suite Ent client
	repo        *postgres.UserStore // case profile storage fixture
}

// sqlNullTime records the driver timestamp value and whether SQL supplied a
// nonnull time.
type sqlNullTime struct {
	// Time and Valid change together during Scan. A time.Time input stores its
	// value and marks Valid true; SQL NULL clears Time and marks Valid false.
	Time  time.Time // scanned timestamp value
	Valid bool      // whether a timestamp was scanned
}

// TestUserProfileIdentityRepoSuite runs profile persistence cases against
// PostgreSQL. Its fixtures inspect transactional avatar updates, avatar CRUD,
// and last-activity timestamp writes.
func TestUserProfileIdentityRepoSuite(t *testing.T) {
	suite.Run(t, new(UserProfileIdentityRepoSuite))
}

// SetupSuite obtains one migrated PostgreSQL clone shared by the
// profile-identity suite. Its pool and Ent client remain alive across cases and
// are closed by the registered database cleanup afterward.
func (s *UserProfileIdentityRepoSuite) SetupSuite() {
	s.db, s.client = identityDatabase(s.T())
}

// SetupTest replaces the case context and user store, then truncates profile,
// identity, pending, and grant fixture tables. It registers cascading user
// truncation after each case, and both cleanup statements assert database
// success.
func (s *UserProfileIdentityRepoSuite) SetupTest() {
	s.ctx = context.Background()
	// Clear users with cascading dependencies after each case, including ID reset,
	// while keeping the shared cloned database open for the next suite fixture
	// setup.
	s.T().Cleanup(func() {
		_, err := s.db.ExecContext(context.Background(), "TRUNCATE users RESTART IDENTITY CASCADE")
		s.Require().NoError(err)
	})
	s.repo = postgres.NewUserStoreWithSQL(s.client, s.db)

	// Truncate the related identity, pending, grant, and avatar tables together
	// before the next case so fixed provider subjects and adoption references can
	// be reused.
	_, err := s.db.ExecContext(s.ctx, `
TRUNCATE TABLE
	identity_adoption_decisions,
	auth_identity_channels,
	auth_identities,
	pending_auth_sessions,
	user_provider_default_grants,
	user_avatars
RESTART IDENTITY`)
	s.Require().NoError(err)
}

// mustCreateUser inserts an active ordinary user using label and the current
// nanosecond timestamp for its email. Save failures fail the suite case before
// dependent identity fixture creation begins.
func (s *UserProfileIdentityRepoSuite) mustCreateUser(label string) *dbent.User {
	s.T().Helper()

	user, err := s.client.User.Create().
		SetEmail(fmt.Sprintf("%s-%d@example.com", label, time.Now().UnixNano())).
		SetPasswordHash("test-password-hash").
		SetRole("user").
		SetStatus("active").
		Save(s.ctx)
	s.Require().NoError(err)
	return user
}

// TestWithUserProfileIdentityTx_AllowsAvatarOnlyProfileUpdate writes an avatar
// inside the profile transaction and submits an empty user-column mask. The
// transaction succeeds and later reads return the supplied avatar URL.
func (s *UserProfileIdentityRepoSuite) TestWithUserProfileIdentityTx_AllowsAvatarOnlyProfileUpdate() {
	user := s.mustCreateUser("avatar-only-update")

	model, err := s.repo.GetByID(s.ctx, user.ID)
	s.Require().NoError(err)
	s.Require().NotNil(model)

	err = s.repo.WithUserProfileIdentityTx(s.ctx, func(txCtx context.Context) error {
		_, err := s.repo.UpsertUserAvatar(txCtx, user.ID, identitycore.UpsertUserAvatarInput{
			StorageProvider: "remote_url",
			URL:             "https://cdn.example.com/avatar.png",
		})
		if err != nil {
			return err
		}
		// Select no user columns after storing the avatar so the transaction can
		// complete a profile operation whose persistent change belongs to the avatar
		// table.
		return s.repo.Update(txCtx, model, identitycore.UserUpdateFields{})
	})
	s.Require().NoError(err)

	avatar, err := s.repo.GetUserAvatar(s.ctx, user.ID)
	s.Require().NoError(err)
	s.Require().NotNil(avatar)
	s.Require().Equal("https://cdn.example.com/avatar.png", avatar.URL)
}

// TestUserAvatarCRUDAndUserLookup stores inline avatar data, replaces it with a
// remote URL, and deletes the record. Reads return selected metadata, clear the
// replaced byte size, and finally return nil.
func (s *UserProfileIdentityRepoSuite) TestUserAvatarCRUDAndUserLookup() {
	user := s.mustCreateUser("avatar")

	inlineAvatar, err := s.repo.UpsertUserAvatar(s.ctx, user.ID, identitycore.UpsertUserAvatarInput{
		StorageProvider: "inline",
		URL:             "data:image/png;base64,QUJD",
		ContentType:     "image/png",
		ByteSize:        3,
		SHA256:          "902fbdd2b1df0c4f70b4a5d23525e932",
	})
	s.Require().NoError(err)
	s.Require().Equal("inline", inlineAvatar.StorageProvider)
	s.Require().Equal("data:image/png;base64,QUJD", inlineAvatar.URL)

	loadedAvatar, err := s.repo.GetUserAvatar(s.ctx, user.ID)
	s.Require().NoError(err)
	s.Require().NotNil(loadedAvatar)
	s.Require().Equal("image/png", loadedAvatar.ContentType)
	s.Require().Equal(3, loadedAvatar.ByteSize)

	_, err = s.repo.UpsertUserAvatar(s.ctx, user.ID, identitycore.UpsertUserAvatarInput{
		StorageProvider: "remote_url",
		URL:             "https://cdn.example.com/avatar.png",
	})
	s.Require().NoError(err)

	loadedAvatar, err = s.repo.GetUserAvatar(s.ctx, user.ID)
	s.Require().NoError(err)
	s.Require().NotNil(loadedAvatar)
	s.Require().Equal("remote_url", loadedAvatar.StorageProvider)
	s.Require().Equal("https://cdn.example.com/avatar.png", loadedAvatar.URL)
	s.Require().Zero(loadedAvatar.ByteSize)

	s.Require().NoError(s.repo.DeleteUserAvatar(s.ctx, user.ID))
	loadedAvatar, err = s.repo.GetUserAvatar(s.ctx, user.ID)
	s.Require().NoError(err)
	s.Require().Nil(loadedAvatar)
}

// TestUpdateUserLastActiveAt_UsesDedicatedColumn writes an activity timestamp
// through the dedicated repository method. A raw PostgreSQL read scans the
// nonnull column and returns the expected value exactly.
func (s *UserProfileIdentityRepoSuite) TestUpdateUserLastActiveAt_UsesDedicatedColumn() {
	user := s.mustCreateUser("activity")
	activeAt := time.Date(2026, 4, 20, 8, 5, 0, 0, time.UTC)

	s.Require().NoError(s.repo.UpdateUserLastActiveAt(s.ctx, user.ID, activeAt))

	var storedActiveAt sqlNullTime
	s.Require().NoError(s.db.QueryRowContext(s.ctx, `
SELECT last_active_at
FROM users
WHERE id = $1`,
		user.ID,
	).Scan(&storedActiveAt))
	s.Require().True(storedActiveAt.Valid)
	s.Require().True(storedActiveAt.Time.Equal(activeAt))
}

// Scan accepts a driver-supplied time.Time or SQL NULL for the fixture
// timestamp and updates its validity flag. Nil clears the time, while an
// unsupported type returns an error and retains the preceding fields.
func (t *sqlNullTime) Scan(value any) error {
	switch v := value.(type) {
	case time.Time:
		t.Time = v
		t.Valid = true
		return nil
	case nil:
		t.Time = time.Time{}
		t.Valid = false
		return nil
	default:
		return fmt.Errorf("unsupported scan type %T", value)
	}
}
